package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"
)

// ResourceChange is a revisioned lifecycle event from the control plane.
type ResourceChange struct {
	Org, Project, Resource uuid.UUID
	Revision               int64
	Active                 bool
	At                     time.Time
	EventID                string
}

// ApplyResource serializes effective resource changes against check observations. A large retirement commits
// in bounded batches. Redelivery resumes any remaining open incidents before the broker offset advances.
func (s Store) ApplyResource(ctx context.Context, r ResourceChange) error {
	for ctx.Err() == nil {
		more := false
		err := s.Pool.WithTx(ctx, r.Org, func(ctx context.Context, tx pgx.Tx) error {
			if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, r.Org.String()+"/"+r.Resource.String()); e != nil {
				return e
			}
			_, e := tx.Exec(ctx, `INSERT INTO incident_resources(organization_id,project_id,resource_id,revision,active,changed_at,verified_at) VALUES($1,$2,$3,$4,$5,$6,$6)
   ON CONFLICT(organization_id,resource_id) DO UPDATE SET revision=excluded.revision,active=excluded.active,changed_at=excluded.changed_at,verified_at=excluded.verified_at WHERE incident_resources.revision<excluded.revision AND incident_resources.project_id=excluded.project_id`, r.Org, r.Project, r.Resource, r.Revision, r.Active, r.At)
			if e != nil {
				return fmt.Errorf("advance resource revision: %w", e)
			}
			if r.Active {
				return nil
			}
			rows, e := tx.Query(ctx, `SELECT a.check_id,a.kind FROM alert_rules a JOIN incident_cursors c ON c.organization_id=a.organization_id AND c.rule_id=a.id JOIN incident_resources s ON s.organization_id=a.organization_id AND s.resource_id=a.resource_id AND s.project_id=a.project_id WHERE a.organization_id=$1 AND a.project_id=$2 AND a.resource_id=$3 AND s.revision=$4 AND NOT s.active AND c.state IN ('triggered','acknowledged','reopened') ORDER BY a.id LIMIT 32`, r.Org, r.Project, r.Resource, r.Revision)
			if e != nil {
				return fmt.Errorf("find obsolete incidents: %w", e)
			}
			rules, e := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Rule, error) {
				rule := Rule{Organization: r.Org, Project: r.Project, Resource: r.Resource}
				scanErr := row.Scan(&rule.Check, &rule.Kind)
				return rule, scanErr
			})
			if e != nil {
				return e
			}
			for _, rule := range rules {
				if closeErr := mutate(ctx, tx, rule, r.EventID, func(c domain.Cursor) (domain.Cursor, error) { return c.Resolve(), nil }); closeErr != nil {
					return closeErr
				}
			}
			more = len(rules) == 32
			return nil
		})
		if err != nil || !more {
			return err
		}
	}
	return ctx.Err()
}
