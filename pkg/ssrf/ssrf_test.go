package ssrf_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bytepharaoh/infrapilot/pkg/ssrf"
)

type changingResolver struct {
	answers [][]netip.Addr
	calls   int
}

func (r *changingResolver) LookupNetIP(_ context.Context, _, _ string) ([]netip.Addr, error) {
	answer := r.answers[min(r.calls, len(r.answers)-1)]
	r.calls++
	return answer, nil
}

func TestDNSRebindingBlocksPrivateSecondAnswer(t *testing.T) {
	resolver := &changingResolver{answers: [][]netip.Addr{
		{netip.MustParseAddr("8.8.8.8")},
		{netip.MustParseAddr("127.0.0.1")},
	}}
	policy, err := ssrf.New(nil, resolver)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = policy.Resolve(ctx, "rebind.example")
	require.NoError(t, err)
	_, err = policy.DialContext(ctx, "tcp", "rebind.example:80")
	require.ErrorIs(t, err, ssrf.ErrBlocked)
	require.Equal(t, 2, resolver.calls)
}

func TestResolveRejectsMixedPublicAndPrivateAnswers(t *testing.T) {
	resolver := &changingResolver{answers: [][]netip.Addr{{
		netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("169.254.169.254"),
	}}}
	policy, err := ssrf.New(nil, resolver)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = policy.Resolve(ctx, "mixed.example")
	require.ErrorIs(t, err, ssrf.ErrBlocked)
}

func TestLiteralAddressRestrictions(t *testing.T) {
	policy, err := ssrf.New([]string{"8.8.8.0/24"}, nil)
	require.NoError(t, err)
	for _, address := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "::1", "::ffff:127.0.0.1", "2001:db8::1", "8.8.8.8"} {
		t.Run(address, func(t *testing.T) {
			require.ErrorIs(t, policy.ValidateAddress(netip.MustParseAddr(address)), ssrf.ErrBlocked)
		})
	}
	require.NoError(t, policy.ValidateAddress(netip.MustParseAddr("1.1.1.1")))
}

func TestResolveRequiresDeadline(t *testing.T) {
	_, err := (ssrf.Policy{}).Resolve(t.Context(), "8.8.8.8")
	require.EqualError(t, err, "destination lookup requires a deadline")
}
