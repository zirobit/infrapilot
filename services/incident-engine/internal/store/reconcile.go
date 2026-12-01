package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"
)

// Reconcile verifies a bounded page of old inventory entries and open incident cursors against their owners.
// The batch role discovers candidates; every mutation rechecks its version under tenant isolation.
func (s Store) Reconcile(ctx context.Context, batch Store) error {
	var resources []ResourceChange
	var rules []Rule
	var checks []CheckChange
	err := batch.Pool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, e := tx.Query(ctx, `SELECT organization_id,project_id,resource_id,revision FROM incident_resources WHERE active AND verified_at<now()-interval '6 days' ORDER BY verified_at,organization_id,resource_id LIMIT 32`)
		if e != nil {
			return e
		}
		resources, e = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ResourceChange, error) {
			var r ResourceChange
			err := row.Scan(&r.Org, &r.Project, &r.Resource, &r.Revision)
			return r, err
		})
		if e != nil {
			return e
		}
		rows, e = tx.Query(ctx, `SELECT a.organization_id,a.project_id,a.resource_id,a.check_id,a.kind,c.binding_version
FROM incident_cursors c JOIN alert_rules a ON a.organization_id=c.organization_id AND a.id=c.rule_id
WHERE c.state IN ('triggered','acknowledged','reopened') AND (c.verified_at IS NULL OR c.verified_at<now()-interval '1 hour' OR EXISTS (
 SELECT FROM incident_resources rs WHERE rs.organization_id=a.organization_id AND rs.resource_id=a.resource_id AND NOT rs.active))
ORDER BY c.verified_at NULLS FIRST,c.organization_id,c.rule_id LIMIT 32`)
		if e != nil {
			return e
		}
		rules, e = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Rule, error) {
			var r Rule
			err := row.Scan(&r.Organization, &r.Project, &r.Resource, &r.Check, &r.Kind, &r.BindingVersion)
			return r, err
		})
		if e != nil {
			return e
		}
		rows, e = tx.Query(ctx, `SELECT organization_id,project_id,resource_id,check_id FROM incident_checks WHERE NOT deleted AND coalesce(authoritative_at,changed_at)<now()-interval '6 days'
 ORDER BY coalesce(authoritative_at,changed_at),organization_id,check_id LIMIT 32`)
		if e != nil {
			return e
		}
		checks, e = pgx.CollectRows(rows, func(row pgx.CollectableRow) (CheckChange, error) {
			var ch CheckChange
			err := row.Scan(&ch.Org, &ch.Project, &ch.Resource, &ch.Check)
			return ch, err
		})
		return e
	})
	if err != nil {
		return err
	}
	for _, r := range resources {
		if err := s.reconcileResource(ctx, r); err != nil {
			return err
		}
	}
	for _, r := range rules {
		if err := s.reconcileRule(ctx, r); err != nil {
			return err
		}
	}
	for _, ch := range checks {
		if err := s.reconcileCheck(ctx, ch); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) reconcileResource(ctx context.Context, r ResourceChange) error {
	status, err := s.ResourceStatus(ctx, r)
	if err != nil {
		return err
	}
	var retired bool
	expected := r.Revision
	r.Active = status == cp.ResourceStateStatus_RESOURCE_STATE_STATUS_ACTIVE
	if status == cp.ResourceStateStatus_RESOURCE_STATE_STATUS_PURGED {
		r.Revision = math.MaxInt64
	}
	r.At = time.Now().UTC()
	r.EventID = "inventory-reconciliation"
	err = s.Pool.WithTx(ctx, r.Org, func(ctx context.Context, tx pgx.Tx) error {
		// If a lifecycle record advanced while the lookup was running, that revision wins.
		tag, e := tx.Exec(ctx, `UPDATE incident_resources SET active=$4,revision=$5,verified_at=now(),
 changed_at=CASE WHEN $4 THEN changed_at ELSE $6 END WHERE organization_id=$1 AND resource_id=$2 AND revision=$3 AND active`,
			r.Org, r.Resource, expected, r.Active, r.Revision, r.At)
		retired = tag.RowsAffected() > 0 && !r.Active
		return e
	})
	if err != nil || !retired {
		return err
	}
	// Reuse bounded retirement immediately. Inactive resources with open incidents also remain
	// eligible for the cursor sweep if this worker stops between commits.
	return s.ApplyResource(ctx, r)
}

func (s Store) reconcileRule(ctx context.Context, r Rule) error {
	return s.Pool.WithTx(ctx, r.Organization, func(ctx context.Context, tx pgx.Tx) error {
		// Lock the current cursor before looking up its binding so stale work cannot resolve a new recurrence.
		var version int64
		var state domain.State
		var retired bool
		if e := tx.QueryRow(ctx, `SELECT binding_version,state,EXISTS(SELECT FROM incident_resources WHERE organization_id=$1 AND resource_id=$3 AND NOT active) FROM incident_cursors WHERE organization_id=$1 AND rule_id=$2 FOR UPDATE`, r.Organization, r.ID(), r.Resource).Scan(&version, &state, &retired); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return nil
			}
			return e
		}
		if version != r.BindingVersion || (state != domain.Triggered && state != domain.Reopened && state != domain.Acknowledged) {
			return nil
		}
		current := false
		if !retired {
			var verifyErr error
			current, verifyErr = s.VerifyBinding(ctx, r)
			if verifyErr != nil {
				return fmt.Errorf("verify incident binding: %w", verifyErr)
			}
		}
		if !current {
			if resolveErr := mutate(ctx, tx, r, "binding-reconciliation", func(c domain.Cursor) (domain.Cursor, error) { return c.Resolve(), nil }); resolveErr != nil {
				return resolveErr
			}
		}
		_, e := tx.Exec(ctx, `UPDATE incident_cursors SET verified_at=now() WHERE organization_id=$1 AND rule_id=$2`, r.Organization, r.ID())
		return e
	})
}

func (s Store) reconcileCheck(ctx context.Context, ch CheckChange) error {
	current, err := s.CheckStatus(ctx, ch)
	if err != nil {
		return err
	}
	ch.At = time.Now().UTC()
	ch.EventID = "binding-reconciliation"
	if current == nil {
		ch.Version = math.MaxInt64
		ch.Deleted = true
	} else {
		resource, parseErr := uuid.Parse(current.GetResourceId())
		if parseErr != nil || resource == uuid.Nil || current.GetProjectId() != ch.Project.String() || current.GetCheckId() != ch.Check.String() || current.GetBindingVersion() == 0 || current.GetBindingVersion() > math.MaxInt64 {
			return errors.New("invalid authoritative check binding")
		}
		ch.Resource = resource
		ch.Active = current.GetActive()
		// #nosec G115 -- binding_version was bounded above.
		ch.Version = int64(current.GetBindingVersion())
	}
	return s.Pool.WithTx(ctx, ch.Org, func(ctx context.Context, tx pgx.Tx) error {
		if _, applyErr := applyCheck(ctx, tx, ch, true); applyErr != nil {
			return applyErr
		}
		_, updateErr := tx.Exec(ctx, `UPDATE incident_checks SET authoritative_at=now() WHERE organization_id=$1 AND check_id=$2 AND binding_version=$3 AND project_id=$4 AND resource_id=$5 AND active=$6`, ch.Org, ch.Check, ch.Version, ch.Project, ch.Resource, ch.Active)
		return updateErr
	})
}
