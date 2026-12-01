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
	"net"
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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	stream "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/stream/v1"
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
	for _, topic := range []string{"check.results.v1", "signals.v1", "resource.state.v1", "checks.lifecycle.v1", "incident.lifecycle.v1"} {
		topics = append(topics, kafkatest.Topic{Name: topic, Partitions: 1})
	}
	bus := kafkatest.Start(t, topics...)
	incidentDB, notifyDB := pgtest.Start(t), pgtest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	inventory := prepareOwner(ctx, t, "control-plane", nil)
	inventory.start()
	runner := prepareOwner(ctx, t, "check-runner", []string{"CONTROL_PLANE_INSECURE=true", "CONTROL_PLANE_TARGET=" + inventory.addr, "KAFKA_BROKERS=127.0.0.1:1"})

	env := append(os.Environ(), "SERVICE_NAME=incident-engine", "ENVIRONMENT=test", "DATABASE_URL="+incidentDB.AppURL, "BATCH_DATABASE_URL="+incidentDB.BatchURL, "MIGRATION_DATABASE_URL="+incidentDB.MigratorURL,
		"AMQP_URL="+broker.Address, "KAFKA_BROKERS="+bus.Address, "EDGE_IDENTITIES=spiffe://infrapilot.local/ns/test/sa/gateway", "GRPC_ADDR=localhost:0", "ADMIN_ADDR=127.0.0.1:0", "CHECK_RUNNER_INSECURE=true", "CHECK_RUNNER_TARGET="+runner.addr, "CONTROL_PLANE_INSECURE=true", "CONTROL_PLANE_TARGET="+inventory.addr, "SHUTDOWN_DELAY=0s")
	migrate := exec.CommandContext(ctx, exe, "migrate")
	migrate.Env = env
	output, err := migrate.CombinedOutput()
	require.NoError(t, err, string(output)) // #nosec G204 -- executable was built from the sibling service in this checkout.
	engine := exec.CommandContext(ctx, exe, "serve")
	logFile, err := os.CreateTemp(t.TempDir(), "engine-*.json")
	require.NoError(t, err)
	defer func() { require.NoError(t, logFile.Close()) }()
	engine.Stdout = logFile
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
		_, e := tx.Exec(ctx, `INSERT INTO routes(organization_id,project_id,channel_id,state) SELECT $1,$2,$3,unnest(ARRAY['triggered','resolved','reopened'])`, org, project, channel)
		return e
	}))
	var sub *amqp.Session
	// A newly started RabbitMQ process can accept TCP before every quorum queue has elected a leader.
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		var openErr error
		sub, openErr = amqp.Open(ctx, broker.Address, amqp.NotificationQueue())
		require.NoError(collect, openErr)
	}, 30*time.Second, 250*time.Millisecond)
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
	// Publish both owning services' committed lifecycle facts and wait until they are applied before the first result.
	for _, fact := range []struct {
		topic, kind, producer string
		id                    uuid.UUID
		payload               proto.Message
	}{
		{"resource.state.v1", "controlplane.resource.changed", "control-plane", resource, &cp.ResourceStateChanged{ProjectId: project.String(), Revision: 1, Status: cp.ResourceStateStatus_RESOURCE_STATE_STATUS_ACTIVE}},
		{"checks.lifecycle.v1", "checks.lifecycle.changed", "check-runner", check, &checks.CheckLifecycle{ProjectId: project.String(), ResourceId: resource.String(), CheckId: check.String(), BindingVersion: 1, Active: true}},
	} {
		message, e := envelope.New(ctx, envelope.Params{Type: fact.kind, Producer: fact.producer, OrganizationID: org.String(), SubjectID: fact.id.String(), SchemaVersion: 1, Payload: fact.payload})
		require.NoError(t, e)
		raw, e := proto.Marshal(message)
		require.NoError(t, e)
		require.NoError(t, kafka.Publish(ctx, client, &kgo.Record{Topic: fact.topic, Key: []byte(org.String() + "/" + fact.id.String()), Value: raw}))
	}
	engineStore, e := postgres.Open(ctx, postgres.Config{URL: incidentDB.AppURL, ApplicationName: "m04-inventory-ready", MaxConns: 1})
	require.NoError(t, e)
	defer func() { require.NoError(t, engineStore.Shutdown(context.WithoutCancel(ctx))) }()
	require.Eventually(t, func() bool {
		var ready bool
		err := engineStore.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM incident_resources WHERE resource_id=$1) AND EXISTS(SELECT FROM incident_checks WHERE check_id=$2 AND authoritative_at IS NOT NULL)`, resource, check).Scan(&ready)
		})
		return err == nil && ready
	}, 20*time.Second, 30*time.Millisecond)

	start := time.Now().UTC()
	publishResult := func(at *timestamppb.Timestamp, status checks.CheckOutcome) {
		e, makeErr := envelope.New(ctx, envelope.Params{Type: "checks.result.observed", OrganizationID: org.String(), SubjectID: check.String(), Producer: "check-runner", SchemaVersion: 1, Payload: &checks.CheckResult{ProjectId: project.String(), ResourceId: resource.String(), CheckId: check.String(), ScheduledAt: at, ObservedAt: at, LeaseEpoch: 1, Outcome: status}})
		require.NoError(t, makeErr)
		body, marshalErr := proto.Marshal(e)
		require.NoError(t, marshalErr)
		require.NoError(t, kafka.Publish(ctx, client, &kgo.Record{Topic: "check.results.v1", Key: []byte(org.String() + "/" + check.String()), Value: body}))
	}
	for i, status := range []checks.CheckOutcome{checks.CheckOutcome_CHECK_OUTCOME_FAILURE, checks.CheckOutcome_CHECK_OUTCOME_FAILURE, checks.CheckOutcome_CHECK_OUTCOME_SUCCESS} {
		publishResult(timestamppb.New(start.Add(time.Duration(i)*time.Millisecond)), status)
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

	// Simulate resuming with stale active inventory after the purge marker has been compacted.
	// An empty, real control plane is authoritative for the missing resource.
	publishResult(timestamppb.Now(), checks.CheckOutcome_CHECK_OUTCOME_FAILURE)
	select {
	case n := <-received:
		require.Equal(t, "reopened", n.State)
	case <-time.After(20 * time.Second):
		t.Fatal("missing reopened webhook")
	}
	require.NoError(t, engineStore.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		_, e := tx.Exec(ctx, `UPDATE incident_resources SET verified_at=now()-interval '7 days' WHERE resource_id=$1`, resource)
		return e
	}))
	select {
	case n := <-received:
		require.Equal(t, "resolved", n.State)
		require.EqualValues(t, 4, n.Revision)
	case <-time.After(20 * time.Second):
		t.Fatal("stale open incident was not reconciled")
	}
	publishResult(timestamppb.Now(), checks.CheckOutcome_CHECK_OUTCOME_FAILURE)
	require.Eventually(t, func() bool {
		var repaired bool
		err := engineStore.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT NOT active AND revision=9223372036854775807 FROM incident_resources WHERE resource_id=$1`, resource).Scan(&repaired)
		})
		return err == nil && repaired
	}, 10*time.Second, 30*time.Millisecond)

	t.Run("one-shot legacy threshold survives a failed lookup before lifecycle backfill", func(t *testing.T) {
		checkB, oldResource, liveResource := uuid.New(), uuid.New(), uuid.New()
		// Seed only the owning stores. The runner's broker is deliberately offline so its backfill cannot
		// overtake the one threshold record whose offset the incident engine must retain and replay.
		seed := func(url string, statements func(pgx.Tx) error) {
			conn, e := pgx.Connect(ctx, url)
			require.NoError(t, e)
			defer func() { require.NoError(t, conn.Close(ctx)) }()
			require.NoError(t, pgx.BeginFunc(ctx, conn, statements))
		}
		seed(inventory.db.SuperuserURL, func(tx pgx.Tx) error {
			if _, e := tx.Exec(ctx, `INSERT INTO organizations(id,name) VALUES($1,'Acceptance')`, org); e != nil {
				return e
			}
			if _, e := tx.Exec(ctx, `INSERT INTO projects(id,organization_id,name,slug) VALUES($1,$2,'Incidents','incidents')`, project, org); e != nil {
				return e
			}
			_, e := tx.Exec(ctx, `INSERT INTO resources(id,organization_id,project_id,kind,name) VALUES($1,$2,$3,'host','live')`, liveResource, org, project)
			return e
		})
		seed(runner.db.SuperuserURL, func(tx pgx.Tx) error {
			if _, e := tx.Exec(ctx, `INSERT INTO check_organizations(organization_id) VALUES($1)`, org); e != nil {
				return e
			}
			_, e := tx.Exec(ctx, `INSERT INTO checks(id,organization_id,project_id,resource_id,kind,target,port,interval_seconds,timeout_seconds,enabled,next_run_at)
 VALUES($1,$2,$3,$4,1,'example.com',443,30,1,true,now()+interval '1 day')`, checkB, org, project, liveResource)
			return e
		})
		publish := func(topic, kind, producer string, subject uuid.UUID, payload proto.Message) {
			ev, e := envelope.New(ctx, envelope.Params{Type: kind, OrganizationID: org.String(), SubjectID: subject.String(), Producer: producer, SchemaVersion: 1, Payload: payload})
			require.NoError(t, e)
			raw, e := proto.Marshal(ev)
			require.NoError(t, e)
			require.NoError(t, kafka.Publish(ctx, client, &kgo.Record{Topic: topic, Key: []byte(org.String() + "/" + subject.String()), Value: raw}))
		}
		publish("check.results.v1", "checks.result.observed", "check-runner", checkB, &checks.CheckResult{CheckId: checkB.String(), ResourceId: oldResource.String(), ProjectId: project.String(), LeaseEpoch: 1, ScheduledAt: timestamppb.Now(), ObservedAt: timestamppb.Now(), Outcome: checks.CheckOutcome_CHECK_OUTCOME_SUCCESS})
		require.Eventually(t, func() bool {
			var inferred bool
			e := engineStore.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT authoritative_at IS NULL FROM incident_checks WHERE check_id=$1 AND resource_id=$2`, checkB, oldResource).Scan(&inferred)
			})
			return e == nil && inferred
		}, 10*time.Second, 30*time.Millisecond)
		info, e := logFile.Stat()
		require.NoError(t, e)
		offset := info.Size()
		publish("signals.v1", "checks.threshold.changed", "stream-processor", liveResource, &stream.ThresholdSignal{CheckId: checkB.String(), ProjectId: project.String(), ResourceId: liveResource.String(), ScheduledAt: timestamppb.Now(), ThresholdKind: "duration_ms", Firing: true})
		require.Eventually(t, func() bool {
			buf := make([]byte, 64*1024)
			n, _ := logFile.ReadAt(buf, offset)
			return strings.Contains(string(buf[:n]), "observations") && strings.Contains(string(buf[:n]), "Unavailable")
		}, 15*time.Second, 100*time.Millisecond)
		runner.start()
		select {
		case n := <-received:
			require.Equal(t, "triggered", n.State)
			require.Equal(t, checkB.String(), n.CheckID)
			require.Equal(t, liveResource.String(), n.ResourceID)
		case <-time.After(25 * time.Second):
			t.Fatal("the sole threshold was lost while the binding owner was unavailable")
		}
	})

}

type ownerFixture struct {
	addr  string
	db    *pgtest.DB
	start func()
}

func prepareOwner(ctx context.Context, t *testing.T, name string, extra []string) ownerFixture {
	t.Helper()
	db := pgtest.Start(t)
	binary := filepath.Join(t.TempDir(), name)
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/"+name) // #nosec G204 -- checkout-local test fixture.
	build.Dir = "../../../" + name
	output, err := build.CombinedOutput()
	require.NoError(t, err, string(output))
	listener, err := net.Listen("tcp", "127.0.0.1:0") // #nosec G102 -- loopback-only integration fixture.
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	const peer = "spiffe://infrapilot.local/ns/test/sa/incident-engine"
	env := append(os.Environ(), "ENVIRONMENT=test", "SERVICE_NAME="+name, "DATABASE_URL="+db.AppURL, "BATCH_DATABASE_URL="+db.BatchURL,
		"MIGRATION_DATABASE_URL="+db.MigratorURL, "GRPC_ADDR="+addr, "ADMIN_ADDR=127.0.0.1:0",
		"EDGE_IDENTITIES=spiffe://infrapilot.local/ns/test/sa/gateway", "RESOURCE_LIFECYCLE_IDENTITIES="+peer, "INCIDENT_IDENTITIES="+peer,
		"GRPC_INSECURE_PEER_IDENTITY="+peer, "SHUTDOWN_DELAY=0s")
	env = append(env, extra...)
	migrate := exec.CommandContext(ctx, binary, "migrate") // #nosec G204 -- locally built fixture.
	migrate.Env = env
	output, err = migrate.CombinedOutput()
	require.NoError(t, err, string(output))
	return ownerFixture{addr: addr, db: db, start: func() {
		server := exec.CommandContext(ctx, binary, "serve") // #nosec G204 -- locally built fixture.
		server.Env = env
		server.Stderr = os.Stderr
		require.NoError(t, server.Start())
		t.Cleanup(func() { _ = server.Process.Signal(syscall.SIGTERM); _ = server.Wait() })
	}}
}
