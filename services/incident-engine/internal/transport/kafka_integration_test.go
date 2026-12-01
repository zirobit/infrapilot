//go:build integration

package transport

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/kafkatest"
	"github.com/bytepharaoh/infrapilot/pkg/testutil/pgtest"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/migrations"
)

func TestF06ConsumerRestartBeforeOffsetCommit(t *testing.T) {
	db := pgtest.Start(t)
	const topic = "check.results.v1"
	broker := kafkatest.Start(t, kafkatest.Topic{Name: topic, Partitions: 1})
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	require.NoError(t, migrations.Migrate(ctx, db.MigratorURL, slog.Default()))
	pool, err := postgres.Open(ctx, postgres.Config{URL: db.AppURL, ApplicationName: "f06-test", MaxConns: 3})
	require.NoError(t, err)
	defer func() {
		closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		require.NoError(t, pool.Shutdown(closeCtx))
	}()
	org, project, check, res := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	env, err := envelope.New(ctx, envelope.Params{Type: "checks.result.observed", OrganizationID: org.String(), SubjectID: check.String(), Producer: "check-runner", SchemaVersion: 1, Payload: &checks.CheckResult{ProjectId: project.String(), ResourceId: res.String(), CheckId: check.String(), ScheduledAt: timestamppb.Now(), ObservedAt: timestamppb.Now(), LeaseEpoch: 1, Outcome: checks.CheckOutcome_CHECK_OUTCOME_FAILURE}})
	require.NoError(t, err)
	body, err := proto.Marshal(env)
	require.NoError(t, err)
	cfg := kafka.Config{ClientID: "f06", Brokers: []string{broker.Address}}
	pub, err := kafka.NewClient(cfg)
	require.NoError(t, err)
	defer pub.Close()
	require.NoError(t, kafka.Publish(ctx, pub, &kgo.Record{Topic: topic, Key: []byte(org.String() + "/" + check.String()), Value: body}))
	dbStore := store.Store{Pool: pool}
	read := func(commit bool) {
		c, e := kafka.NewClient(cfg, kgo.ConsumerGroup("f06-test"), kgo.ConsumeTopics(topic), kgo.DisableAutoCommit())
		require.NoError(t, e)
		defer c.Close()
		fetched := c.PollRecords(ctx, 1)
		require.NoError(t, fetched.Err())
		records := fetched.Records()
		require.Len(t, records, 1)
		require.EqualValues(t, 0, records[0].Offset)
		require.NoError(t, process(ctx, pub, dbStore, records[0]))
		if commit {
			require.NoError(t, c.CommitRecords(ctx, records...))
		}
	}
	read(false)
	read(true)
	items, err := dbStore.Page(ctx, org, project, uuid.Nil, uuid.Nil, 0)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.EqualValues(t, 1, items[0].GetRevision())
}
