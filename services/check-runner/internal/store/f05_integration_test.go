//go:build integration

package store_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/pgtest"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/domain"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store"
	"github.com/bytepharaoh/infrapilot/services/check-runner/migrations"
)

func TestF05_ExpiredLeaseFencesStalledWorker_Integration(t *testing.T) {
	pg := pgtest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	require.NoError(t, migrations.Migrate(ctx, pg.MigratorURL, slog.New(slog.DiscardHandler)))

	open := func(dsn, name string) *postgres.Pool {
		t.Helper()
		pool, err := postgres.Open(ctx, postgres.Config{URL: dsn, ApplicationName: name, MaxConns: 2})
		require.NoError(t, err)
		t.Cleanup(func() {
			closeCtx, stop := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
			defer stop()
			require.NoError(t, pool.Shutdown(closeCtx))
		})
		return pool
	}
	appPool := open(pg.AppURL, "f05-api")
	checks, err := store.New(appPool, open(pg.BatchURL, "f05-leases"))
	require.NoError(t, err)
	admin, err := pgx.Connect(ctx, pg.MigratorURL)
	require.NoError(t, err)
	defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()

	scope := store.Scope{Organization: uuid.New(), Project: uuid.New()}
	resource := uuid.New()
	_, err = admin.Exec(ctx, `UPDATE resource_partitions SET caught_up_at=now() WHERE kafka_partition=0`)
	require.NoError(t, err)
	_, err = admin.Exec(ctx, `INSERT INTO resource_projection
		(organization_id, resource_id, project_id, kafka_partition, generation, revision, active)
		VALUES ($1,$2,$3,0,0,1,true)`, scope.Organization, resource, scope.Project)
	require.NoError(t, err)
	definition := domain.Definition{Resource: resource, Kind: domain.DNS, Target: "example.com",
		IntervalSeconds: 30, TimeoutSeconds: 1, Enabled: true}
	row, err := checks.Create(ctx, scope, definition, store.Idempotency{})
	require.NoError(t, err)

	firstOwner, secondOwner := uuid.New(), uuid.New()
	var first, second = row, row
	require.Eventually(t, func() bool {
		claimed, claimErr := checks.Claim(ctx, firstOwner, 1, 8)
		if claimErr != nil || len(claimed) != 1 {
			return false
		}
		first = claimed[0]
		return true
	}, 4*time.Second, 50*time.Millisecond)
	require.Equal(t, int64(1), first.LeaseEpoch)

	// The first worker stalls past its database lease. A second worker must reclaim the same slot.
	require.Eventually(t, func() bool {
		claimed, claimErr := checks.Claim(ctx, secondOwner, 1, 8)
		if claimErr != nil || len(claimed) != 1 {
			return false
		}
		second = claimed[0]
		return true
	}, 10*time.Second, 100*time.Millisecond)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, first.NextRunAt, second.NextRunAt)
	require.Equal(t, first.LeaseEpoch+1, second.LeaseEpoch)

	measurement := domain.Measurement{ObservedAt: time.Now().UTC(), Success: true, DurationMS: 12}
	completed, err := checks.Complete(ctx, second, measurement)
	require.NoError(t, err)
	require.True(t, completed)
	completed, err = checks.Complete(ctx, first, measurement)
	require.NoError(t, err)
	require.False(t, completed, "stale holder must not advance the schedule or emit a result")

	stored, err := checks.Get(ctx, scope, row.ID)
	require.NoError(t, err)
	require.Equal(t, second.LeaseEpoch, stored.LeaseEpoch)
	require.True(t, stored.NextRunAt.After(second.NextRunAt))
	require.Nil(t, stored.LeaseOwner)
	// The same pooled app role must not see this tenant's row when reused for
	// another organization, even if a query omits its tenant predicate.
	var foreignRows int
	require.NoError(t, appPool.WithTx(ctx, uuid.New(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM checks WHERE id=$1", row.ID).Scan(&foreignRows)
	}))
	require.Zero(t, foreignRows)
	require.NoError(t, appPool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM checks WHERE id=$1", row.ID).Scan(&foreignRows)
	}))
	require.Zero(t, foreignRows)
	var results int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM check_result_outbox WHERE routing_key=$1`,
		scope.Organization.String()+"/"+row.ID.String()).Scan(&results))
	require.Equal(t, 1, results, "only one effective result may be committed for the run key")
}
