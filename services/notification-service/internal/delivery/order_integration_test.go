//go:build integration

package delivery_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
)

func TestF09DelayedAlertAfterDeliveredRecovery(t *testing.T) {
	delivered := make(chan uint64, 4)
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n delivery.Notification
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			t.Error(err)
			return
		}
		delivered <- n.Revision
		if n.Revision == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	fixture := newDeliveryOrderFixture(t, receiver)
	alert, recovery := fixture.message(1, "triggered"), fixture.message(2, "resolved")
	require.Error(t, fixture.handler.Handle(fixture.ctx, alert))
	require.NoError(t, fixture.handler.Handle(fixture.ctx, recovery))
	require.NoError(t, fixture.handler.Handle(fixture.ctx, alert))
	require.NoError(t, fixture.handler.Handle(fixture.ctx, alert))
	close(delivered)
	var called []uint64
	for revision := range delivered {
		called = append(called, revision)
	}
	require.Equal(t, []uint64{1, 2}, called)
	status, attempts := fixture.attempt(t, 1)
	require.Equal(t, "superseded", status)
	require.Equal(t, 1, attempts)
}

func TestF09ConcurrentRecoveryAndDelayedAlert(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	calls := make(chan uint64, 2)
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n delivery.Notification
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			t.Error(err)
			return
		}
		calls <- n.Revision
		if n.Revision == 2 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	fixture := newDeliveryOrderFixture(t, receiver)
	alert, recovery := fixture.message(1, "triggered"), fixture.message(2, "resolved")
	outcomes := make(chan error, 2)
	go func() { outcomes <- fixture.handler.Handle(fixture.ctx, recovery) }()
	select {
	case <-entered:
	case <-fixture.ctx.Done():
		t.Fatal(fixture.ctx.Err())
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	go func() { outcomes <- fixture.handler.Handle(fixture.ctx, alert) }()
	// Observe the second transaction waiting on the same per-route advisory lock.
	require.Eventually(t, func() bool {
		var waiting bool
		err := fixture.pool.WithTx(fixture.ctx, fixture.org, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted)").Scan(&waiting)
		})
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)
	close(release)
	for range 2 {
		select {
		case err := <-outcomes:
			require.NoError(t, err)
		case <-fixture.ctx.Done():
			t.Fatal(fixture.ctx.Err())
		}
	}
	close(calls)
	var revisions []uint64
	for revision := range calls {
		revisions = append(revisions, revision)
	}
	require.Equal(t, []uint64{2}, revisions)
	status, attempts := fixture.attempt(t, 1)
	require.Equal(t, "superseded", status)
	require.Zero(t, attempts)
}
