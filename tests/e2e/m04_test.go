//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type incidentEntry struct {
	ID       string    `json:"incident_id"`
	Check    string    `json:"check_id"`
	State    string    `json:"state"`
	Revision int       `json:"revision"`
	At       time.Time `json:"changed_at"`
}

type receivedMail struct {
	ID      string
	Created time.Time
}

// TestE2E_M04 exercises the public API, real scheduled failures, Kafka, PostgreSQL, quorum tasks and TLS SMTP.
func TestE2E_M04(t *testing.T) {
	const samples = 20
	token := userToken(t)
	create := func(method, path string, payload any, want int) []byte {
		code, body := httpDo(t, method, path, token, nil, payload)
		require.Equal(t, want, code, string(body))
		return body
	}
	org := field(t, create(http.MethodPost, gatewayURL+"/organizations", map[string]string{"name": "Incident acceptance"}, 201), "id")
	project := field(t, create(http.MethodPost, gatewayURL+"/organizations/"+org+"/projects", map[string]string{"name": "On-call", "slug": "on-call"}, 201), "id")
	base := gatewayURL + "/organizations/" + org + "/projects/" + project
	resource := field(t, create(http.MethodPost, base+"/resources", map[string]string{"kind": "host", "name": "m04-probes"}, 201), "id")
	channel := uuid.NewString()
	recipient := channel + "@incident.test"
	create(http.MethodPut, base+"/notification-channels/"+channel, map[string]any{"kind": "email", "destination": recipient, "enabled": true, "states": []string{"triggered", "resolved"}}, 204)
	spec := map[string]any{"kind": "dns", "target": "failure.invalid", "resource_id": resource, "interval_seconds": 30, "timeout_seconds": 2, "enabled": true}
	checks := make([]string, 0, samples)
	defer func() {
		for _, id := range checks {
			httpDo(t, http.MethodDelete, base+"/checks/"+id, token, nil, nil)
		}
	}()
	start := time.Now().UTC()
	for range samples {
		// The check runner can see the new resource after its control-plane event arrives.
		// A stable request key makes retrying temporary projection lag safe.
		key := http.Header{"Idempotency-Key": {uuid.NewString()}}
		var created []byte
		require.Eventually(t, func() bool {
			statusCode, response := httpWithHeaders(t, http.MethodPost, base+"/checks", token, nil, spec, key)
			if statusCode == http.StatusServiceUnavailable {
				return false
			}
			require.Equal(t, http.StatusCreated, statusCode, string(response))
			created = response
			return true
		}, 20*time.Second, 200*time.Millisecond)
		checks = append(checks, field(t, created, "id"))
	}
	readIncidents := func() []incidentEntry {
		body := create(http.MethodGet, base+"/incidents", nil, 200)
		var page struct{ Items []incidentEntry }
		require.NoError(t, json.Unmarshal(body, &page))
		return page.Items
	}
	var opened []incidentEntry
	require.Eventually(t, func() bool { opened = readIncidents(); return len(opened) == samples }, 90*time.Second, time.Second)
	for _, entry := range opened {
		require.Equal(t, "triggered", entry.State)
		require.Equal(t, 1, entry.Revision)
	}
	acked := opened[0].ID
	ackPath := base + "/incidents/" + acked + "/acknowledgment"
	for range 2 {
		create(http.MethodPut, ackPath, map[string]int{"expected_revision": 1}, 204)
	}
	spec["target"] = "example.com"
	for _, id := range checks {
		create(http.MethodPut, base+"/checks/"+id, spec, 200)
	}
	require.Eventually(t, func() bool {
		current := readIncidents()
		return len(current) == samples && !slices.ContainsFunc(current, func(i incidentEntry) bool {
			want := 2
			if i.ID == acked {
				want = 3
			}
			return i.State != "resolved" || i.Revision != want
		})
	}, 90*time.Second, time.Second)
	create(http.MethodPut, ackPath, map[string]int{"expected_revision": 1}, 409)
	end := time.Now().UTC().Add(time.Minute)
	detection := make([]time.Duration, 0, len(opened))
	for _, entry := range opened {
		q := url.Values{"start_time": {start.Add(-time.Second).Format(time.RFC3339)}, "end_time": {end.Format(time.RFC3339)}}
		path := fmt.Sprintf("%s/resources/%s/checks/%s/results?%s", base, resource, entry.Check, q.Encode())
		var results struct {
			Items []struct {
				At      time.Time `json:"observed_at"`
				Outcome string
			}
		}
		require.NoError(t, json.Unmarshal(create(http.MethodGet, path, nil, 200), &results))
		var first time.Time
		for _, result := range results.Items {
			if result.Outcome == "failure" && (first.IsZero() || result.At.Before(first)) {
				first = result.At
			}
		}
		require.False(t, first.IsZero())
		detection = append(detection, entry.At.Sub(first))
		var timeline struct{ Items []incidentEntry }
		require.NoError(t, json.Unmarshal(create(http.MethodGet, base+"/incidents/"+entry.ID+"/timeline", nil, 200), &timeline))
		if entry.ID == acked {
			require.Len(t, timeline.Items, 3)
			require.Equal(t, "acknowledged", timeline.Items[1].State)
		} else {
			require.Len(t, timeline.Items, 2)
		}
		require.Equal(t, "resolved", timeline.Items[len(timeline.Items)-1].State)
	}
	proxy := "/api/v1/namespaces/" + depsNS + "/services/http:m04-mail:api/proxy/api/v1/"
	var mail []receivedMail
	require.Eventually(t, func() bool {
		raw := kube(t, depsNS, "get", "--raw", proxy+"search?"+url.Values{"query": {"to:" + recipient}, "limit": {"100"}}.Encode())
		var page struct{ Messages []receivedMail }
		require.NoError(t, json.Unmarshal([]byte(raw), &page))
		mail = page.Messages
		return len(mail) >= samples*2
	}, 40*time.Second, time.Second)
	require.Len(t, mail, samples*2)
	want := make(map[string]time.Time, samples)
	for _, entry := range opened {
		want[entry.ID] = entry.At
	}
	delivered := map[string]int{}
	var latency []time.Duration
	for _, m := range mail {
		var msg struct{ Text string }
		require.NoError(t, json.Unmarshal([]byte(kube(t, depsNS, "get", "--raw", proxy+"message/"+m.ID)), &msg))
		words := strings.Fields(msg.Text)
		require.GreaterOrEqual(t, len(words), 6)
		id, state := words[2], words[4]
		openedAt, exists := want[id]
		require.True(t, exists)
		delivered[id+"/"+state]++
		if state == "triggered" {
			latency = append(latency, m.Created.Sub(openedAt))
		}
	}
	for id := range want {
		require.Equal(t, 1, delivered[id+"/triggered"])
		require.Equal(t, 1, delivered[id+"/resolved"])
	}
	percentile := func(values []time.Duration) time.Duration {
		require.Len(t, values, samples)
		slices.Sort(values)
		require.GreaterOrEqual(t, values[0], time.Duration(0))
		return values[(95*samples+99)/100-1]
	}
	detect, notify := percentile(detection), percentile(latency)
	t.Logf("kind: %d scheduled failures, %d resolved incidents, %d TLS SMTP deliveries; p95 detection=%s notification=%s", samples, samples, len(mail), detect, notify)
	require.Less(t, detect, 30*time.Second)
	require.Less(t, notify, 15*time.Second)

	t.Run("owner retires two failing checks on a live resource", func(t *testing.T) {
		spec["target"] = "failure.invalid"
		for _, id := range checks[:2] {
			create(http.MethodPut, base+"/checks/"+id, spec, 200)
		}
		byCheck := map[string]incidentEntry{}
		require.Eventually(t, func() bool {
			for _, entry := range readIncidents() {
				byCheck[entry.Check] = entry
			}
			return byCheck[checks[0]].State == "reopened" && byCheck[checks[1]].State == "reopened"
		}, 90*time.Second, time.Second)
		disabled, deleted := byCheck[checks[0]], byCheck[checks[1]]
		spec["enabled"] = false
		create(http.MethodPut, base+"/checks/"+disabled.Check, spec, 200)
		create(http.MethodDelete, base+"/checks/"+deleted.Check, nil, 204)
		require.Eventually(t, func() bool {
			for _, entry := range readIncidents() {
				byCheck[entry.Check] = entry
			}
			return byCheck[disabled.Check].State == "resolved" && byCheck[disabled.Check].Revision == disabled.Revision+1 &&
				byCheck[deleted.Check].State == "resolved" && byCheck[deleted.Check].Revision == deleted.Revision+1
		}, 30*time.Second, time.Second)
	})

}
