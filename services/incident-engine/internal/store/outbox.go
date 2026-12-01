package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store/db"

	"github.com/jackc/pgx/v5"
)

// Record contains a pre-encoded envelope captured by the same transaction as the incident.
type Record struct {
	ID, Key, Trace string
	Body           []byte
}

// Dispatch locks the earliest unsent revision for one correlation key, allowing other replicas to
// publish independent incidents. A broker failure rolls back only this destination's transaction.
func (s Store) Dispatch(ctx context.Context, destination string, publish func(context.Context, Record) error) (bool, error) {
	var sent bool
	err := s.Pool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		row, err := q.ClaimIncidentMessage(ctx, destination)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim %s outbox: %w", destination, err)
		}
		if publishErr := publish(ctx, Record{ID: row.ID.String(), Key: row.RoutingKey, Trace: row.TraceParent, Body: row.Payload}); publishErr != nil {
			return publishErr
		}
		if markErr := q.MarkIncidentMessageSent(ctx, row.ID); markErr != nil {
			return fmt.Errorf("mark outbox sent: %w", markErr)
		}
		sent = true
		return nil
	})
	return sent && err == nil, err
}

// Backlog reports pending rows and oldest age for the outbox alert.
func (s Store) Backlog(ctx context.Context) (int64, float64, error) {
	var result db.IncidentBacklogRow
	err := s.Pool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var queryErr error
		result, queryErr = db.New(tx).IncidentBacklog(ctx)
		return queryErr
	})
	return result.Pending, result.OldestSeconds, err
}
