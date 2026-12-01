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
	"github.com/pressly/goose/v3"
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

func TestF10CheckRetirementAndRebinding(t *testing.T) {
	db := pgtest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// A disabled legacy rule can have neither an open incident nor a surviving source event.
	migrationDB, e := postgres.OpenMigration(ctx, postgres.Config{URL: db.MigratorURL, ApplicationName: "incident-upgrade"})
	require.NoError(t, e)
	provider, e := goose.NewProvider(goose.DialectPostgres, migrationDB, migrations.FS)
	require.NoError(t, e)
	_, e = provider.UpTo(ctx, 2)
	require.NoError(t, e)
	legacyOrg, legacyCheck := uuid.New(), uuid.New()
	legacyRule := store.Rule{Organization: legacyOrg, Project: uuid.New(), Resource: uuid.New(), Check: legacyCheck, Kind: "availability"}
	_, e = migrationDB.ExecContext(ctx, `INSERT INTO alert_rules(organization_id,project_id,resource_id,check_id,kind,id,enabled) VALUES($1,$2,$3,$4,'availability',$5,false)`, legacyOrg, legacyRule.Project, legacyRule.Resource, legacyCheck, legacyRule.ID())
	require.NoError(t, e)
	_, e = migrationDB.ExecContext(ctx, `INSERT INTO incident_cursors(organization_id,rule_id) VALUES($1,$2)`, legacyOrg, legacyRule.ID())
	require.NoError(t, e)
	require.NoError(t, migrationDB.Close())
	require.NoError(t, migrations.Migrate(ctx, db.MigratorURL, slog.Default()))
	pool, e := postgres.Open(ctx, postgres.Config{URL: db.AppURL, MaxConns: 3})
	require.NoError(t, e)
	defer func() { require.NoError(t, pool.Shutdown(context.WithoutCancel(ctx))) }()
	s := store.Store{Pool: pool}
	require.NoError(t, pool.WithTx(ctx, legacyOrg, func(ctx context.Context, tx pgx.Tx) error {
		var pending bool
		err := tx.QueryRow(ctx, `SELECT authoritative_at IS NULL AND changed_at<now()-interval '6 days' FROM incident_checks WHERE check_id=$1`, legacyCheck).Scan(&pending)
		require.True(t, pending)
		return err
	}))
	at := time.Now().UTC().Truncate(time.Microsecond)
	r := store.Rule{Organization: uuid.New(), Project: uuid.New(), Resource: uuid.New(), Check: uuid.New(), Kind: "availability", BindingVersion: 1}
	observe := func(rule store.Rule, at time.Time, want bool) {
		t.Helper()
		opened, err := s.Observation(ctx, rule, at, true, uuid.NewString())
		require.NoError(t, err)
		require.Equal(t, want, opened)
	}
	retire := store.CheckChange{Org: r.Organization, Project: r.Project, Resource: r.Resource, Check: r.Check, Version: 2, Active: false, At: at.Add(time.Second), EventID: uuid.NewString()}
	observe(r, at, true)
	require.NoError(t, s.ApplyCheck(ctx, retire))
	require.NoError(t, s.ApplyCheck(ctx, retire))
	observe(r, at.Add(2*time.Second), false)
	page, err := s.Page(ctx, r.Organization, r.Project, uuid.Nil, uuid.Nil, 0)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, "resolved", page[0].GetState())
	r.BindingVersion = 3
	observe(r, at.Add(3*time.Second), true)
	// Newer observations can establish a binding before its lifecycle record is consumed.
	next := r
	next.BindingVersion = 4
	next.Resource = uuid.New()
	observe(next, at.Add(4*time.Second), true)
	require.NoError(t, s.ApplyCheck(ctx, retire))
	observe(r, at.Add(5*time.Second), false)
	page, err = s.Page(ctx, r.Organization, r.Project, uuid.Nil, uuid.Nil, 0)
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.Equal(t, "resolved", page[0].GetState())
	require.Equal(t, "triggered", page[1].GetState())
	// During a rolling upgrade the first observed v1 may be a historical record from a former resource.
	legacy := r
	legacy.Check = uuid.New()
	legacy.BindingVersion = 0
	observe(legacy, at, true)
	canonical := legacy
	canonical.Resource = uuid.New()
	require.NoError(t, s.ApplyCheck(ctx, store.CheckChange{Org: canonical.Organization, Project: canonical.Project,
		Resource: canonical.Resource, Check: canonical.Check, Version: 1, Active: true, At: at.Add(time.Second), EventID: uuid.NewString()}))
	observe(legacy, at.Add(2*time.Second), false)
	observe(canonical, at.Add(3*time.Second), true)
	page, err = s.Page(ctx, r.Organization, r.Project, uuid.Nil, uuid.Nil, 0)
	require.NoError(t, err)
	require.Len(t, page, 4)
	require.Equal(t, "resolved", page[2].GetState())
	require.Equal(t, "triggered", page[3].GetState())

	// Retention must leave a disabled rule in place across more than 400 days of silence.
	quiet := r
	quiet.Check = uuid.New()
	old := at.AddDate(-2, 0, 0)
	observe(quiet, old, true)
	require.NoError(t, s.SetRule(ctx, quiet.Organization, quiet.Project, quiet.ID(), false, "operator"))
	batchPool, e := postgres.Open(ctx, postgres.Config{URL: db.BatchURL, MaxConns: 2})
	require.NoError(t, e)
	defer func() { require.NoError(t, batchPool.Shutdown(context.WithoutCancel(ctx))) }()
	require.NoError(t, (store.Store{Pool: batchPool}).Prune(ctx))
	observe(quiet, at, false)

	// A permanent deletion releases the disabled rule only after its full retention interval.
	require.NoError(t, s.ApplyCheck(ctx, store.CheckChange{Org: quiet.Organization, Project: quiet.Project, Resource: quiet.Resource, Check: quiet.Check,
		Version: quiet.BindingVersion + 1, Deleted: true, At: old, EventID: uuid.NewString()}))
	require.NoError(t, (store.Store{Pool: batchPool}).Prune(ctx))
	require.ErrorIs(t, s.SetRule(ctx, quiet.Organization, quiet.Project, quiet.ID(), true, "operator"), pgx.ErrNoRows)

}
