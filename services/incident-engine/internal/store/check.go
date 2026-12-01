package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"
)

var errInferredBindingConflict = errors.New("observation conflicts with an unconfirmed check binding")

// CheckChange identifies a scheduling binding. A moved or re-enabled check starts a new binding.
type CheckChange struct {
	Org, Project, Resource, Check uuid.UUID
	Version                       int64
	Active, Deleted               bool
	At                            time.Time
	EventID                       string
}

// applyCheck locks a check across resources, so a delayed result cannot overtake its retirement.
func applyCheck(ctx context.Context, tx pgx.Tx, change CheckChange, authoritative bool) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "check/"+change.Org.String()+"/"+change.Check.String()); err != nil {
		return false, err
	}
	var version int64
	var active bool
	var project, resource uuid.UUID
	var confirmed bool
	tag, err := tx.Exec(ctx, `INSERT INTO incident_checks(organization_id,check_id,project_id,resource_id,binding_version,active,changed_at,authoritative_at,deleted)
VALUES($1,$2,$3,$4,$5,$6,$7,CASE WHEN $8::boolean THEN $7::timestamptz END,$9)
ON CONFLICT(organization_id,check_id) DO UPDATE SET binding_version=excluded.binding_version,active=excluded.active,
project_id=excluded.project_id,resource_id=excluded.resource_id,changed_at=excluded.changed_at,authoritative_at=excluded.authoritative_at,deleted=excluded.deleted
WHERE incident_checks.binding_version<excluded.binding_version
   OR (incident_checks.binding_version=excluded.binding_version AND $8 AND (incident_checks.authoritative_at IS NULL OR ($9 AND NOT incident_checks.deleted)))`, change.Org, change.Check, change.Project, change.Resource, change.Version, change.Active, change.At, authoritative, change.Deleted)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		err = tx.QueryRow(ctx, `SELECT binding_version,active,project_id,resource_id,authoritative_at IS NOT NULL FROM incident_checks WHERE organization_id=$1 AND check_id=$2`, change.Org, change.Check).Scan(&version, &active, &project, &resource, &confirmed)
		if err != nil {
			return false, err
		}
		matches := active == change.Active && project == change.Project && resource == change.Resource
		if change.Version == version && !matches && !confirmed && !authoritative {
			return false, errInferredBindingConflict
		}
		return active && matches && change.Version == version, nil
	}
	// A binding change invalidates every cursor on the former scope, even when its resource remains live.
	rows, err := tx.Query(ctx, `SELECT a.project_id,a.resource_id,a.kind FROM alert_rules a JOIN incident_cursors c ON c.organization_id=a.organization_id AND c.rule_id=a.id WHERE a.organization_id=$1 AND a.check_id=$2 AND (NOT $3::boolean OR a.project_id<>$4 OR a.resource_id<>$5 OR c.binding_version<$6) AND c.state IN ('triggered','acknowledged','reopened') ORDER BY a.id`, change.Org, change.Check, change.Active, change.Project, change.Resource, change.Version)
	if err != nil {
		return false, err
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Rule, error) {
		r := Rule{Organization: change.Org, Check: change.Check}
		e := row.Scan(&r.Project, &r.Resource, &r.Kind)
		return r, e
	})
	if err != nil {
		return false, err
	}
	for _, r := range rules {
		if resolveErr := mutate(ctx, tx, r, change.EventID, func(c domain.Cursor) (domain.Cursor, error) { return c.Resolve(), nil }); resolveErr != nil {
			return false, resolveErr
		}
	}
	return change.Active, nil
}

// ApplyCheck commits a lifecycle record and any resulting incident transitions together.
func (s Store) ApplyCheck(ctx context.Context, change CheckChange) error {
	return s.Pool.WithTx(ctx, change.Org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := applyCheck(ctx, tx, change, true)
		if err != nil {
			return fmt.Errorf("reconcile check binding: %w", err)
		}
		return nil
	})
}
