//go:build integration

package delivery_test

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/kafkatest"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/pgtest"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/rabbittest"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/service"
	"github.com/bytepharaoh/infrapilot/services/notification-service/migrations"
)

// TestM04CheckToSignedWebhook starts the production incident executable and drives its Kafka inputs.
// The notification handler uses an isolated TLS receiver in place of a customer-owned endpoint.
func TestM04CheckToSignedWebhook(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "incident-engine")
	buildCtx, stopBuild := context.WithTimeout(t.Context(), 5*time.Minute)
	defer stopBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", exe, "./cmd/incident-engine")
	build.Dir = "../../../incident-engine"
	buildLog, err := build.CombinedOutput()
	require.NoError(t, err, string(buildLog))

	broker := rabbittest.Start(t)
	topics := make([]kafkatest.Topic, 0, 4)
	for _, topic := range []string{"check.results.v1", "signals.v1", "resource.state.v1", "incident.lifecycle.v1"} {
		topics = append(topics, kafkatest.Topic{Name: topic, Partitions: 1})
	}
	bus := kafkatest.Start(t, topics...)
	incidentDB, notifyDB := pgtest.Start(t), pgtest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	env := append(os.Environ(), "SERVICE_NAME=incident-engine", "ENVIRONMENT=test", "DATABASE_URL="+incidentDB.AppURL, "BATCH_DATABASE_URL="+incidentDB.BatchURL, "MIGRATION_DATABASE_URL="+incidentDB.MigratorURL,
		"AMQP_URL="+broker.Address, "KAFKA_BROKERS="+bus.Address, "EDGE_IDENTITIES=spiffe://infrapilot.local/ns/test/sa/gateway", "GRPC_ADDR=localhost:0", "ADMIN_ADDR=127.0.0.1:0", "CONTROL_PLANE_INSECURE=true", "CONTROL_PLANE_TARGET=127.0.0.1:0", "SHUTDOWN_DELAY=0s")
	migrate := exec.CommandContext(ctx, exe, "migrate")
	migrate.Env = env
	output, err := migrate.CombinedOutput()
	require.NoError(t, err, string(output)) // #nosec G204 -- executable was built from the sibling service in this checkout.
	engine := exec.CommandContext(ctx, exe, "serve")
	engine.Stderr = os.Stderr
	engine.Env = env // #nosec G204 -- same locally built test executable.
	require.NoError(t, engine.Start())
	defer func() { _ = engine.Process.Signal(syscall.SIGTERM); _ = engine.Wait() }()
	require.NoError(t, migrations.Migrate(ctx, notifyDB.MigratorURL, slog.Default()))
	pool, err := postgres.Open(ctx, postgres.Config{URL: notifyDB.AppURL, ApplicationName: "m04-webhook", MaxConns: 4})
	require.NoError(t, err)
	defer func() {
		closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		require.NoError(t, pool.Shutdown(closeCtx))
	}()
	org, project, resource, check, channel := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	secret := rand.Text() + rand.Text()
	received := make(chan delivery.Notification, 8)
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		signature := hmac.New(sha256.New, []byte(secret))
		_, _ = signature.Write(raw)
		if !hmac.Equal([]byte(r.Header.Get("X-InfraPilot-Signature")), []byte("sha256="+hex.EncodeToString(signature.Sum(nil)))) {
			t.Error("wrong signature")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var n delivery.Notification
		if e = json.Unmarshal(raw, &n); e != nil {
			t.Error(e)
			return
		}
		if n.DeliveryID != r.Header.Get("X-InfraPilot-Delivery-Id") {
			t.Error("delivery identity mismatch")
		}
		received <- n
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, strings.Join([]string{org.String(), project.String(), channel.String(), "webhook"}, ".")), []byte(secret), 0o600))
	require.NoError(t, pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, `INSERT INTO channels(organization_id,project_id,id,kind,destination) VALUES($1,$2,$3,'webhook',$4)`, org, project, channel, receiver.URL); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, `INSERT INTO routes(organization_id,project_id,channel_id,state) SELECT $1,$2,$3,unnest(ARRAY['triggered','resolved'])`, org, project, channel)
		return e
	}))
	sub, err := amqp.Open(ctx, broker.Address, amqp.NotificationQueue())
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
			t.Error("consumer did not terminate")
		}
	}()
	client, err := kafka.NewClient(kafka.Config{ClientID: "check-result-test", Brokers: []string{bus.Address}})
	require.NoError(t, err)
	defer client.Close()
	start := time.Now().UTC()
	for i, status := range []checks.CheckOutcome{checks.CheckOutcome_CHECK_OUTCOME_FAILURE, checks.CheckOutcome_CHECK_OUTCOME_FAILURE, checks.CheckOutcome_CHECK_OUTCOME_SUCCESS} {
		at := timestamppb.New(start.Add(time.Duration(i) * time.Millisecond))
		e, makeErr := envelope.New(ctx, envelope.Params{Type: "checks.result.observed", OrganizationID: org.String(), SubjectID: check.String(), Producer: "check-runner", SchemaVersion: 1, Payload: &checks.CheckResult{ProjectId: project.String(), ResourceId: resource.String(), CheckId: check.String(), ScheduledAt: at, ObservedAt: at, LeaseEpoch: 1, Outcome: status}})
		require.NoError(t, makeErr)
		body, marshalErr := proto.Marshal(e)
		require.NoError(t, marshalErr)
		require.NoError(t, kafka.Publish(ctx, client, &kgo.Record{Topic: "check.results.v1", Key: []byte(org.String() + "/" + check.String()), Value: body}))
	}
	var opened string
	for i, state := range []string{"triggered", "resolved"} {
		select {
		case n := <-received:
			require.Equal(t, state, n.State)
			require.EqualValues(t, i+1, n.Revision)
			require.Equal(t, org.String(), n.OrganizationID)
			require.Equal(t, check.String(), n.CheckID)
			if i == 0 {
				opened = n.IncidentID
			} else {
				require.Equal(t, opened, n.IncidentID)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("missing %s webhook", state)
		}
	}
	require.Eventually(t, func() bool {
		var tasks, accepted int
		e := pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE attempts=1 AND status='sent') FROM delivery_attempts`).Scan(&tasks, &accepted)
		})
		return e == nil && tasks == 2 && accepted == 2
	}, 3*time.Second, 30*time.Millisecond)
}
