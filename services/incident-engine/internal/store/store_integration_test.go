//go:build integration

package store_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/rabbittest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/pgtest"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/migrations"
)

func TestF06F08F10IncidentReplayAndOutbox(t *testing.T) {
	db := pgtest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	require.NoError(t, migrations.Migrate(ctx, db.MigratorURL, slog.Default()))
	pgtest.AssertTenantSchema(t, db.AppURL, pgtest.AppRole, []string{"incident_outbox", "goose_db_version"}, nil)
	open := func(url string) store.Store {
		p, err := postgres.Open(ctx, postgres.Config{URL: url, ApplicationName: "incident-test", MaxConns: 4})
		require.NoError(t, err)
		t.Cleanup(func() {
			clean, done := context.WithTimeout(context.WithoutCancel(t.Context()), 3*time.Second)
			defer done()
			require.NoError(t, p.Shutdown(clean))
		})
		return store.Store{Pool: p}
	}
	s, batch := open(db.AppURL), open(db.BatchURL)
	r := store.Rule{Organization: uuid.New(), Project: uuid.New(), Resource: uuid.New(), Check: uuid.New(), Kind: "availability"}
	observe := func(ctx context.Context, r store.Rule, at time.Time, firing bool, eventID string) error {
		_, e := s.Observation(ctx, r, at, firing, eventID)
		return e
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- observe(ctx, r, at, true, uuid.NewString()) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.NoError(t, observe(ctx, r, at.Add(-time.Second), false, uuid.NewString()))
	n, _, err := batch.Backlog(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	var incident uuid.UUID
	require.NoError(t, s.Pool.WithTx(ctx, r.Organization, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT incident_id FROM incident_cursors").Scan(&incident)
	}))
	require.ErrorIs(t, s.Acknowledge(ctx, uuid.New(), r.Project, incident, "operator", 1), pgx.ErrNoRows)
	require.NoError(t, s.Acknowledge(ctx, r.Organization, r.Project, incident, "operator", 1))
	require.NoError(t, s.Acknowledge(ctx, r.Organization, r.Project, incident, "operator", 1))
	require.NoError(t, observe(ctx, r, at.Add(time.Second), false, uuid.NewString()))
	require.NoError(t, observe(ctx, r, at, true, uuid.NewString()))
	require.NoError(t, s.Pool.WithTx(ctx, r.Organization, func(ctx context.Context, tx pgx.Tx) error {
		var count int
		queryErr := tx.QueryRow(ctx, "SELECT count(*) FROM incident_timeline").Scan(&count)
		require.Equal(t, 3, count)
		return queryErr
	}))
	// A paused RabbitMQ process cannot acknowledge a publish. The database row must remain pending.
	broker := rabbittest.Start(t)
	q := amqp.NotificationQueue()
	pub, openErr := amqp.Open(ctx, broker.Address, q)
	require.NoError(t, openErr)
	broker.Pause(t, true)
	attempt, done := context.WithTimeout(ctx, 350*time.Millisecond)
	var first string
	ok, err := batch.Dispatch(attempt, "notifications.deliver", func(ctx context.Context, r store.Record) error {
		first = r.ID
		return pub.Publish(ctx, amqp.Message{ID: r.ID, Body: r.Body})
	})
	done()
	require.False(t, ok)
	require.Error(t, err)
	require.NotEmpty(t, first)
	broker.Pause(t, false)
	pub.Close()
	pub, openErr = amqp.Open(ctx, broker.Address, q)
	require.NoError(t, openErr)
	defer pub.Close()
	var delivered []string
	for range 3 {
		ok, err = batch.Dispatch(ctx, "notifications.deliver", func(ctx context.Context, r store.Record) error {
			delivered = append(delivered, r.ID)
			return pub.Publish(ctx, amqp.Message{ID: r.ID, Body: r.Body})
		})
		require.NoError(t, err)
		require.True(t, ok)
	}
	require.Equal(t, first, delivered[0])
	n, _, err = batch.Backlog(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 3, n)
	require.NoError(t, observe(ctx, r, at.Add(2*time.Second), true, uuid.NewString()))
	change := store.ResourceChange{Org: r.Organization, Project: r.Project, Resource: r.Resource, Revision: 3, At: at.Add(3 * time.Second), EventID: uuid.NewString()}
	require.NoError(t, s.ApplyResource(ctx, change))
	change.Revision = 2
	change.Active = true
	require.NoError(t, s.ApplyResource(ctx, change))
	reopened, observeErr := s.Observation(ctx, r, at.Add(4*time.Second), true, uuid.NewString())
	require.NoError(t, observeErr)
	require.False(t, reopened)
	page, readErr := s.Page(ctx, r.Organization, r.Project, incident, uuid.Nil, 0)
	require.NoError(t, readErr)
	require.Len(t, page, 5)
	require.Equal(t, "resolved", page[4].GetState())

}
