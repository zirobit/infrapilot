package store

import (
	"context"
	"fmt"
	"time"

	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	incidents "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
)

// Page returns a bounded page in incident ID or timeline revision order.
func (s Store) Page(ctx context.Context, org, project, incident, after uuid.UUID, revision int64) ([]*incidents.IncidentTransition, error) {
	var entries []*incidents.IncidentTransition
	err := s.Pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		sql := `SELECT c.incident_id,r.resource_id,r.check_id,r.id,c.state,c.revision,c.changed_at FROM incident_cursors c JOIN alert_rules r ON r.organization_id=c.organization_id AND r.id=c.rule_id WHERE c.organization_id=$1 AND r.project_id=$2 AND c.incident_id>$3 ORDER BY c.incident_id LIMIT 100`
		args := []any{org, project, after}
		if incident != uuid.Nil {
			sql = `SELECT c.incident_id,r.resource_id,r.check_id,r.id,t.state,t.revision,t.changed_at FROM incident_timeline t JOIN incident_cursors c USING(organization_id,incident_id) JOIN alert_rules r ON r.organization_id=c.organization_id AND r.id=c.rule_id WHERE c.organization_id=$1 AND r.project_id=$2 AND t.incident_id=$3 AND t.revision>$4 ORDER BY t.revision LIMIT 100`
			args = []any{org, project, incident, revision}
		}
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("read incident page: %w", err)
		}
		entries, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*incidents.IncidentTransition, error) {
			rec := &incidents.IncidentTransition{ProjectId: project.String()}
			var at time.Time
			scan := row.Scan(&rec.IncidentId, &rec.ResourceId, &rec.CheckId, &rec.RuleId, &rec.State, &rec.Revision, &at)
			rec.Fingerprint = rec.RuleId
			rec.ChangedAt = timestamppb.New(at)
			return rec, scan
		})
		return err
	}, postgres.ReadOnly())
	return entries, err
}

// SetRule updates a discovered condition in the selected project.
func (s Store) SetRule(ctx context.Context, org, project, id uuid.UUID, enabled bool, actor string) error {
	return s.Pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE alert_rules SET enabled=$4,updated_at=now() WHERE organization_id=$1 AND project_id=$2 AND id=$3`, org, project, id, enabled)
		if err != nil {
			return fmt.Errorf("update alert rule: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		if !enabled {
			r := Rule{Organization: org, Project: project}
			if readErr := tx.QueryRow(ctx, `SELECT resource_id,check_id,kind FROM alert_rules WHERE organization_id=$1 AND id=$2`, org, id).Scan(&r.Resource, &r.Check, &r.Kind); readErr != nil {
				return readErr
			}
			return mutate(ctx, tx, r, actor, func(c domain.Cursor) (domain.Cursor, error) { return c.Resolve(), nil })
		}
		return nil
	})
}
