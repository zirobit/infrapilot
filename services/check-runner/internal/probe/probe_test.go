package probe

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bytepharaoh/infrapilot/pkg/ssrf"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestRedirectToPrivateAddressIsBlockedBeforeDial(t *testing.T) {
	policy, err := ssrf.New(nil, nil)
	require.NoError(t, err)
	executor := New(policy)
	requests := 0
	executor.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			require.Equal(t, "public.example", req.URL.Hostname())
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://127.0.0.1/private"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		_, dialErr := policy.DialContext(req.Context(), "tcp", net.JoinHostPort(req.URL.Hostname(), "443"))
		return nil, dialErr
	})
	result := executor.Run(t.Context(), domain.Definition{Kind: domain.HTTP, Target: "https://public.example/start", TimeoutSeconds: 1})
	require.Equal(t, "blocked_destination", result.Detail)
	require.Equal(t, 2, requests)
}

func TestRedirectPolicy(t *testing.T) {
	previous := []*http.Request{{URL: mustURL(t, "https://public.example/start")}}
	for _, tc := range []struct {
		name   string
		target string
		denied bool
	}{
		{"same-origin", "https://public.example/next", false},
		{"public-host", "https://another.example/next", false},
		{"downgrade", "http://public.example/next", true},
		{"credentials", "https://user:password@public.example/next", true},
		{"fragment", "https://public.example/next#fragment", true},
		{"single-label", "https://internal/next", true},
		{"non-http", "file:///etc/passwd", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &http.Request{URL: mustURL(t, tc.target), Header: http.Header{"Referer": []string{"sensitive"}}}
			err := validateRedirect(req, previous)
			if tc.denied {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Empty(t, req.Header.Get("Referer"))
			}
		})
	}
	require.Error(t, validateRedirect(&http.Request{URL: mustURL(t, "https://public.example/next")},
		[]*http.Request{previous[0], previous[0], previous[0], previous[0], previous[0], previous[0]}))
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}
