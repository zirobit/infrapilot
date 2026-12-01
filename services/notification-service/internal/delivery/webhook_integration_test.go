//go:build integration

package delivery_test

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	incidents "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/pgtest"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/rabbittest"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/service"
	"github.com/bytepharaoh/infrapilot/services/notification-service/migrations"
)

// TestF06F09SignedWebhookDelivery exercises the real TLS, HMAC, database and quorum retry path.
// The test TLS client trusts the local receiver. Production connects through pkg/ssrf.
func TestF06F09SignedWebhookDelivery(t *testing.T) {
	db := pgtest.Start(t)
	broker := rabbittest.Start(t)
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	require.NoError(t, migrations.Migrate(ctx, db.MigratorURL, slog.Default()))
	pgtest.AssertTenantSchema(t, db.AppURL, pgtest.AppRole, []string{"goose_db_version"}, nil)
	pool, err := postgres.Open(ctx, postgres.Config{URL: db.AppURL, ApplicationName: "notification-test", MaxConns: 6})
	require.NoError(t, err)
	defer func() {
		clean, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		require.NoError(t, pool.Shutdown(clean))
	}()
	org, project, incident := uuid.New(), uuid.New(), uuid.New()
	dir := t.TempDir()
	secret := rand.Text() + rand.Text()
	type call struct {
		attempts   int
		deliveryID string
		accepted   int
	}
	var mu sync.Mutex
	calls := map[string]call{}
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(expected), []byte(r.Header.Get("X-InfraPilot-Signature"))) {
			t.Error("invalid webhook signature")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		key := r.URL.Path
		received := calls[key]
		id := r.Header.Get("X-InfraPilot-Delivery-Id")
		if uuid.Validate(id) != nil || (received.deliveryID != "" && received.deliveryID != id) {
			t.Error("unstable delivery ID")
		}
		received.deliveryID = id
		received.attempts++
		if key == "/busy" && received.attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			received.accepted++
			w.WriteHeader(http.StatusNoContent)
		}
		calls[key] = received
	}))
	defer receiver.Close()
	for _, path := range []string{"/fast", "/busy"} {
		id := uuid.New()
		filename := strings.Join([]string{org.String(), project.String(), id.String(), "webhook"}, ".")
		require.NoError(t, os.WriteFile(filepath.Join(dir, filename), []byte(secret), 0o600))
		require.NoError(t, pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
			if _, e := tx.Exec(ctx, `INSERT INTO channels(organization_id,project_id,id,kind,destination) VALUES($1,$2,$3,'webhook',$4)`, org, project, id, receiver.URL+path); e != nil {
				return e
			}
			_, e := tx.Exec(ctx, `INSERT INTO routes(organization_id,project_id,channel_id,state) VALUES($1,$2,$3,'triggered')`, org, project, id)
			return e
		}))
	}
	tr := &incidents.IncidentTransition{IncidentId: incident.String(), ProjectId: project.String(), CheckId: uuid.NewString(), RuleId: uuid.NewString(), ResourceId: uuid.NewString(), Revision: 1, State: "triggered", ChangedAt: timestamppb.Now()}
	env, err := envelope.New(ctx, envelope.Params{Type: "notifications.deliver", Producer: "incident-engine", OrganizationID: org.String(), SubjectID: incident.String(), SchemaVersion: 1, Payload: &incidents.DeliverNotification{Transition: tr}})
	require.NoError(t, err)
	body, err := proto.Marshal(env)
	require.NoError(t, err)
	msg := amqp.Message{ID: env.GetEventId(), Body: body}
	q := amqp.Queue{Name: "notifications.deliver", Delays: []time.Duration{120 * time.Millisecond, time.Second}}
	pub, err := amqp.Open(ctx, broker.Address, q)
	require.NoError(t, err)
	defer pub.Close()
	sub, err := amqp.Open(ctx, broker.Address, q)
	require.NoError(t, err)
	defer sub.Close()
	h := service.Handler{Pool: pool, Providers: delivery.NewReceiverTestClient(receiver.Client(), dir)}
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- sub.Consume(run, h.Handle) }()
	defer func() {
		stop()
		select {
		case consumeErr := <-done:
			if consumeErr != nil {
				t.Logf("consumer shutdown: %v", consumeErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("AMQP consumer failed to stop")
		}
	}()
	require.NoError(t, pub.Publish(ctx, msg))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls["/fast"].accepted == 1 && calls["/busy"].accepted == 1
	}, 10*time.Second, 30*time.Millisecond)
	// Replay the original captured envelope after the provider's final response.
	require.NoError(t, h.Handle(ctx, msg))
	mu.Lock()
	fast, busy := calls["/fast"], calls["/busy"]
	mu.Unlock()
	require.Equal(t, 1, fast.attempts)
	require.Equal(t, 2, busy.attempts)
	require.NotEqual(t, fast.deliveryID, busy.deliveryID)
	require.NoError(t, pool.WithTx(ctx, uuid.New(), func(ctx context.Context, tx pgx.Tx) error {
		for _, table := range []string{"channels", "routes", "notification_tasks", "delivery_attempts"} {
			var count int
			if e := tx.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count); e != nil {
				return e
			}
			if count != 0 {
				return fmt.Errorf("cross-organization read from %s", table)
			}
		}
		return nil
	}))
}
