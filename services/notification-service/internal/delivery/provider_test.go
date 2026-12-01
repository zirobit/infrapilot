package delivery

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestChatRequestContracts(t *testing.T) {
	for _, kind := range []string{"slack", "telegram"} {
		t.Run(kind, func(t *testing.T) {
			n := Notification{OrganizationID: uuid.NewString(), ProjectID: uuid.NewString(), IncidentID: uuid.NewString(), ResourceID: uuid.NewString(), CheckID: uuid.NewString(), DeliveryID: uuid.NewString(), Revision: 1, State: "triggered"}
			ch := Channel{ID: uuid.New(), Kind: kind}
			secret := rand.Text()
			host := "api.telegram.org"
			if kind == "slack" {
				host = "hooks.slack.com"
				secret = "https://" + host + "/services/" + secret
			} else {
				ch.Destination = "-123456"
			}
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, strings.Join([]string{n.OrganizationID, n.ProjectID, ch.ID.String(), kind}, ".")), []byte(secret), 0o600))
			responseCode := http.StatusServiceUnavailable
			responseBody := secret
			p := NewReceiverTestClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, host, r.URL.Host)
				require.Equal(t, "https", r.URL.Scheme)
				require.Equal(t, http.MethodPost, r.Method)
				var data map[string]string
				require.NoError(t, json.NewDecoder(r.Body).Decode(&data))
				require.Contains(t, data["text"], n.IncidentID)
				if kind == "telegram" {
					require.Equal(t, ch.Destination, data["chat_id"])
					require.Equal(t, "/bot"+secret+"/sendMessage", r.URL.Path)
				}
				require.Equal(t, n.DeliveryID, r.Header.Get("X-InfraPilot-Delivery-Id"))
				return &http.Response{StatusCode: responseCode, Body: io.NopCloser(strings.NewReader(responseBody))}, nil
			})}, dir)
			err := p.Send(context.WithoutCancel(t.Context()), ch, n)
			require.EqualError(t, err, "provider HTTP 503")
			require.NotContains(t, err.Error(), secret)
			responseCode = http.StatusOK
			responseBody = "ok"
			if kind == "telegram" {
				responseBody = `{"ok":true,"result":{"message_id":37}}`
			}
			require.NoError(t, p.Send(t.Context(), ch, n))
			responseBody = "unexpected"
			require.Error(t, p.Send(t.Context(), ch, n))
		})
	}
}
