package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/protobuf/proto"

	checksv1 "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/services/check-runner/internal/store/db"
)

// PublishBindings fences prior publishers before changing the compacted topic. A database
// connection lost during a broker commit can only cause a replay of the same stable envelope.
func (s *Store) PublishBindings(ctx context.Context, cfg kafka.Config, deployment string) (int, error) {
	var count int
	err := s.batch.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var owner bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(33104)").Scan(&owner); err != nil || !owner {
			return err
		}
		q := db.New(tx)
		rows, err := q.BindingBatch(ctx)
		if err != nil || len(rows) == 0 {
			return err
		}
		records := make([]*kgo.Record, 0, len(rows)*2)
		nonces := make([]uuid.UUID, len(rows))
		for i := range rows {
			row := &rows[i]
			record, encodeErr := bindingRecord(ctx, row)
			if encodeErr != nil {
				return encodeErr
			}
			records = append(records, record)
			if row.Deleted {
				tombstone := &kgo.Record{Topic: record.Topic, Key: record.Key, Headers: []kgo.RecordHeader{{Key: "infrapilot-envelope", Value: record.Value}}}
				records = append(records, tombstone)
			}
			nonces[i] = row.Nonce
		}
		client, err := kafka.NewClient(cfg, kgo.TransactionalID(deployment+".check-runner.bindings"), kgo.TransactionTimeout(15*time.Second))
		if err != nil {
			return err
		}
		defer client.Close()
		if err = client.BeginTransaction(); err != nil {
			return fmt.Errorf("begin binding transaction: %w", err)
		}
		if _, _, err = client.ProducerID(ctx); err != nil {
			return fmt.Errorf("acquire binding producer epoch: %w", err)
		}
		// After acquiring the broker epoch, recheck the same PostgreSQL transaction.
		if _, err = tx.Exec(ctx, "SELECT 1"); err != nil {
			return fmt.Errorf("confirm binding publisher ownership: %w", err)
		}
		if publishErr := kafka.Publish(ctx, client, records...); publishErr != nil {
			return publishErr
		}
		if err = client.EndTransaction(ctx, kgo.TryCommit); err != nil {
			return fmt.Errorf("commit binding transaction: %w", err)
		}
		count = len(rows)
		return q.AckBindingBatch(ctx, nonces)
	})
	return count, err
}

func bindingRecord(ctx context.Context, row *db.CheckBindingOutbox) (*kgo.Record, error) {
	if row.BindingVersion <= 0 {
		return nil, fmt.Errorf("invalid stored binding version %d", row.BindingVersion)
	}
	// Build a stable UUIDv7 from the capture time and database-generated random UUID.
	eventID := row.Nonce
	millis := row.CapturedAt.UnixMilli()
	for i := 5; i >= 0; i-- {
		eventID[i] = byte(millis & 0xff)
		millis >>= 8
	}
	eventID[6] = 0x70 | (eventID[6] & 0x0f)
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": row.TraceParent})
	event, err := envelope.New(ctx, envelope.Params{Type: "checks.lifecycle.changed", SchemaVersion: 1,
		OrganizationID: row.OrganizationID.String(), SubjectID: row.CheckID.String(), Producer: "check-runner", OccurredAt: row.CapturedAt,
		Payload: &checksv1.CheckLifecycle{ProjectId: row.ProjectID.String(), ResourceId: row.ResourceID.String(),
			CheckId: row.CheckID.String(), BindingVersion: uint64(row.BindingVersion), Active: row.Active, Deleted: row.Deleted}},
		envelope.WithID(eventID.String()), envelope.WithClock(func() time.Time { return row.CapturedAt }))
	if err != nil {
		return nil, err
	}
	payload, err := proto.Marshal(event)
	if err != nil {
		return nil, fmt.Errorf("encode binding event: %w", err)
	}
	record := &kgo.Record{Topic: "checks.lifecycle.v1", Key: []byte(row.OrganizationID.String() + "/" + row.CheckID.String()), Value: payload}
	if row.TraceParent != "" {
		record.Headers = []kgo.RecordHeader{{Key: "traceparent", Value: []byte(row.TraceParent)}}
	}
	return record, nil
}

// MissingResources lists scopes to verify against authoritative inventory after compaction or rebuild.
func (s *Store) MissingResources(ctx context.Context, after db.MissingResourceScopesParams) ([]db.MissingResourceScopesRow, error) {
	var rows []db.MissingResourceScopesRow
	err := s.batch.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = db.New(tx).MissingResourceScopes(ctx, after)
		return err
	})
	return rows, err
}

// PurgeResource removes checks only for the confirmed permanently deleted resource.
func (s *Store) PurgeResource(ctx context.Context, scope db.MissingResourceScopesRow) error {
	return s.app.WithTx(ctx, scope.OrganizationID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := db.New(tx).DeletePurgedResourceChecks(ctx, db.DeletePurgedResourceChecksParams(scope))
		return err
	})
}
