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
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	checksv1 "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	eventsv1 "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/events/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/kafkatest"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/pgtest"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/domain"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store/db"
	"github.com/bytepharaoh/infrapilot/services/check-runner/migrations"
)

func TestBindingLifecycleAndQuota_Integration(t *testing.T) {
	const topic = "checks.lifecycle.v1"
	pg := pgtest.Start(t)
	broker := kafkatest.Start(t, kafkatest.Topic{Name: topic, Partitions: 1, Config: map[string]string{"cleanup.policy": "compact"}})
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	require.NoError(t, migrations.Migrate(ctx, pg.MigratorURL, slog.New(slog.DiscardHandler)))
	pool := func(url string) *postgres.Pool {
		p, err := postgres.Open(ctx, postgres.Config{URL: url, ApplicationName: "binding-test", MaxConns: 2})
		require.NoError(t, err)
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer stop()
			require.NoError(t, p.Shutdown(cleanup))
		})
		return p
	}
	appPool := pool(pg.AppURL)
	batchPool := pool(pg.BatchURL)
	checks, err := store.New(appPool, batchPool)
	require.NoError(t, err)
	scope := store.Scope{Organization: uuid.New(), Project: uuid.New()}
	def := domain.Definition{Resource: uuid.New(), Kind: domain.DNS, Target: "example.com", IntervalSeconds: 30, TimeoutSeconds: 1, Enabled: true}
	cfg := kafka.Config{Brokers: []string{broker.Address}, ClientID: "binding-test"}
	publish := func(want int) {
		t.Helper()
		n, e := checks.PublishBindings(ctx, cfg, "integration")
		require.NoError(t, e)
		require.Equal(t, want, n)
	}
	first := def.Resource
	c, err := checks.Create(ctx, scope, def, store.Idempotency{})
	require.NoError(t, err)
	require.EqualValues(t, 1, c.BindingVersion)
	publish(1)
	def.Target = "new.example.com"
	c, err = checks.Update(ctx, scope, c.ID, def)
	require.NoError(t, err)
	require.EqualValues(t, 1, c.BindingVersion)
	publish(0)
	def.Resource = uuid.New()
	c, err = checks.Update(ctx, scope, c.ID, def)
	require.NoError(t, err)
	require.EqualValues(t, 2, c.BindingVersion)
	publish(1)
	def.Enabled = false
	c, err = checks.Update(ctx, scope, c.ID, def)
	require.NoError(t, err)
	require.EqualValues(t, 3, c.BindingVersion)
	publish(1)
	def.Enabled = true
	c, err = checks.Update(ctx, scope, c.ID, def)
	require.NoError(t, err)
	require.EqualValues(t, 4, c.BindingVersion)
	publish(1)

	part, err := checks.PreparePartition(ctx, 0, "inventory", 0, 2)
	require.NoError(t, err)
	change := store.ProjectedChange{Organization: scope.Organization, Project: scope.Project, Resource: def.Resource, Revision: 1}
	require.NoError(t, checks.ApplyProjection(ctx, part, 0, &change))
	missing, err := checks.MissingResources(ctx, db.MissingResourceScopesParams{})
	require.NoError(t, err)
	require.Empty(t, missing, "inactive projection preserves resource through the recovery window")
	change.Revision, change.Removed = 2, true
	require.NoError(t, checks.ApplyProjection(ctx, part, 1, &change))
	_, err = checks.Get(ctx, scope, c.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	quota := func(want int64) {
		t.Helper()
		require.NoError(t, appPool.WithTx(ctx, scope.Organization, func(ctx context.Context, tx pgx.Tx) error {
			total, e := db.New(tx).CountChecks(ctx, scope.Organization)
			require.NoError(t, e)
			require.Equal(t, want, total)
			return nil
		}))
	}
	quota(1)
	publish(1)
	quota(0)
	publish(0)
	reader, err := kafka.NewClient(cfg, kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topic: {0: kgo.NewOffset().AtStart()}}))
	require.NoError(t, err)
	defer reader.Close()
	var bindings []*checksv1.CheckLifecycle
	var tombstone, terminal []byte
	for tombstone == nil && ctx.Err() == nil {
		fetches := reader.PollRecords(ctx, 5)
		require.NoError(t, fetches.Err())
		for _, record := range fetches.Records() {
			require.Equal(t, scope.Organization.String()+"/"+c.ID.String(), string(record.Key))
			if record.Value == nil {
				require.Len(t, record.Headers, 1)
				require.Equal(t, "infrapilot-envelope", record.Headers[0].Key)
				tombstone = record.Headers[0].Value
				continue
			}
			var env eventsv1.Envelope
			require.NoError(t, proto.Unmarshal(record.Value, &env))
			binding := new(checksv1.CheckLifecycle)
			require.NoError(t, envelope.Unpack(&env, binding))
			bindings = append(bindings, binding)
			if binding.GetDeleted() {
				terminal = record.Value
			}
		}
	}
	require.NotEmpty(t, terminal)
	require.Equal(t, terminal, tombstone)
	require.Len(t, bindings, 5)
	for i, b := range bindings {
		require.EqualValues(t, i+1, b.GetBindingVersion())
	}
	require.Equal(t, first.String(), bindings[0].GetResourceId())
	require.Equal(t, def.Resource.String(), bindings[1].GetResourceId())
	require.False(t, bindings[2].GetActive())
	require.False(t, bindings[2].GetDeleted(), "disablement keeps the compacted binding")
	require.True(t, bindings[3].GetActive())
	require.False(t, bindings[4].GetActive())

	// A fully rebuilt partition may omit an expired Kafka tombstone. Its definitions
	// are discoverable even if this process never saw an earlier resource snapshot.
	c, err = checks.Create(ctx, scope, def, store.Idempotency{})
	require.NoError(t, err)
	missing, err = checks.MissingResources(ctx, db.MissingResourceScopesParams{})
	require.NoError(t, err)
	require.Len(t, missing, 1)
	// Simulate an unavailable publisher. Revisions for an unpublished check coalesce.
	var previousNonce uuid.UUID
	require.NoError(t, batchPool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT nonce FROM check_binding_outbox WHERE check_id=$1", c.ID).Scan(&previousNonce)
	}))
	def.Enabled = false
	_, err = checks.Update(ctx, scope, c.ID, def)
	require.NoError(t, err)
	require.NoError(t, checks.PurgeResource(ctx, missing[0]))
	// A publisher racing these edits must only acknowledge the snapshot it actually sent.
	require.NoError(t, batchPool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return db.New(tx).AckBindingBatch(ctx, []uuid.UUID{previousNonce})
	}))
	quota(1)
	publish(1)
	quota(0)
	_, err = checks.Get(ctx, scope, c.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}
