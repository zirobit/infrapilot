//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestE2E_M03 follows one resource through the public checks API, fenced runner,
// Kafka result topic, TimescaleDB writer, and tenant-scoped query API.
func TestE2E_M03(t *testing.T) {
	token := userToken(t)
	st, body := httpDo(t, http.MethodPost, gatewayURL+"/organizations", token, nil, map[string]any{"name": "M03 Pipeline"})
	require.Equal(t, http.StatusCreated, st, string(body))
	org := field(t, body, "id")
	st, body = httpDo(t, http.MethodPost, gatewayURL+"/organizations/"+org+"/projects", token, nil,
		map[string]any{"name": "Pipeline", "slug": "pipeline"})
	require.Equal(t, http.StatusCreated, st, string(body))
	project := field(t, body, "id")
	base := gatewayURL + "/organizations/" + org + "/projects/" + project
	st, body = httpDo(t, http.MethodPost, base+"/resources", token, nil, map[string]any{"kind": "host", "name": "pipeline-target"})
	require.Equal(t, http.StatusCreated, st, string(body))
	resource := field(t, body, "id")
	for _, tc := range []struct {
		name             string
		timeout, tlsDays int
		duration         float64
		want             int
	}{
		{"maximums", 15, 365, 15000, http.StatusCreated},
		{"minimums", 1, 1, 0.1, http.StatusCreated},
		{"timeout above maximum", 16, 1, 1, http.StatusBadRequest},
		{"TLS days below minimum", 1, 0, 1, http.StatusBadRequest},
		{"TLS days above maximum", 1, 366, 1, http.StatusBadRequest},
		{"duration above maximum", 1, 1, 15001, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, response := httpDo(t, http.MethodPost, base+"/checks", token, nil, map[string]any{
				"resource_id": resource, "kind": "tls", "target": "example.com", "interval_seconds": 30,
				"timeout_seconds": tc.timeout, "enabled": false,
				"thresholds": map[string]any{"min_tls_days": tc.tlsDays, "max_duration_ms": tc.duration},
			})
			require.Equal(t, tc.want, code, string(response))
		})
	}
	st, body = httpDo(t, http.MethodPost, base+"/checks", token, nil, map[string]any{
		"resource_id": resource, "kind": "dns", "target": "example.com",
		"interval_seconds": 30, "timeout_seconds": 2, "enabled": true,
	})
	require.Equal(t, http.StatusCreated, st, string(body))
	checkID := field(t, body, "id")
	resultsURL := base + "/resources/" + resource + "/checks/" + checkID + "/results"
	q := url.Values{}
	q.Set("start_time", time.Now().Add(-2*time.Minute).UTC().Format(time.RFC3339))
	q.Set("end_time", time.Now().Add(3*time.Minute).UTC().Format(time.RFC3339))
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		code, data := httpDo(t, http.MethodGet, resultsURL+"?"+q.Encode(), token, nil, nil)
		require.Equal(c, http.StatusOK, code, string(data))
		var page struct {
			Items []struct {
				ScheduledAt time.Time `json:"scheduled_at"`
			} `json:"items"`
		}
		require.NoError(c, json.Unmarshal(data, &page))
		require.NotEmpty(c, page.Items, "result must traverse Kafka and TimescaleDB")
	}, 3*time.Minute, 2*time.Second)
}
