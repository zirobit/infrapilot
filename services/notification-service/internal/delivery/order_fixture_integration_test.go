//go:build integration

package delivery_test

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/service"
	"github.com/bytepharaoh/infrapilot/services/notification-service/migrations"
)

type deliveryOrderFixture struct {
	ctx      context.Context
	pool     *postgres.Pool
	org      uuid.UUID
	incident string
	handler  service.Handler
	message  func(uint64, string) amqp.Message
}

func newDeliveryOrderFixture(t *testing.T, receiver *httptest.Server) deliveryOrderFixture {
	t.Helper()
	db := pgtest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	require.NoError(t, migrations.Migrate(ctx, db.MigratorURL, slog.Default()))
	pool, e := postgres.Open(ctx, postgres.Config{URL: db.AppURL, MaxConns: 3})
	require.NoError(t, e)
	t.Cleanup(func() {
		closeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		require.NoError(t, pool.Shutdown(closeCtx))
	})
	org, project, id := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO channels(organization_id,project_id,id,kind,destination) VALUES($1,$2,$3,'webhook',$4)`, org, project, id, receiver.URL); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO routes(organization_id,project_id,channel_id,state) SELECT $1,$2,$3,unnest(ARRAY['triggered','resolved'])`, org, project, id)
		return err
	}))
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, strings.Join([]string{org.String(), project.String(), id.String(), "webhook"}, ".")), []byte(rand.Text()+rand.Text()), 0o600))
	handler := service.Handler{Pool: pool, Providers: delivery.NewReceiverTestClient(receiver.Client(), dir)}
	tr := &incidents.IncidentTransition{IncidentId: uuid.NewString(), ProjectId: project.String(), ResourceId: uuid.NewString(), CheckId: uuid.NewString(), RuleId: uuid.NewString()}
	msg := func(revision uint64, state string) amqp.Message {
		tr.Revision, tr.State, tr.ChangedAt = revision, state, timestamppb.Now()
		ev, err := envelope.New(ctx, envelope.Params{Type: "notifications.deliver", Producer: "incident-engine", OrganizationID: org.String(), SubjectID: tr.GetIncidentId(), SchemaVersion: 1, Payload: &incidents.DeliverNotification{Transition: tr}})
		require.NoError(t, err)
		body, err := proto.Marshal(ev)
		require.NoError(t, err)
		return amqp.Message{ID: ev.GetEventId(), Body: body}
	}
	return deliveryOrderFixture{ctx: ctx, pool: pool, org: org, incident: tr.GetIncidentId(), handler: handler, message: msg}
}

func (f deliveryOrderFixture) attempt(t *testing.T, revision int64) (string, int) {
	t.Helper()
	var status string
	var attempts int
	require.NoError(t, f.pool.WithTx(f.ctx, f.org, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT status,attempts FROM delivery_attempts WHERE incident_id=$1 AND revision=$2", f.incident, revision).Scan(&status, &attempts)
	}))
	return status, attempts
}
