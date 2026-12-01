// Package store serializes incident decisions and records their externally observable effects.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	incidents "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/domain"
)

// Rule identifies one independently recoverable condition.
type Rule struct {
	Organization, Project, Resource, Check uuid.UUID
	Kind                                   string
	BindingVersion                         int64
}

// ID is stable across replays and tenants. UUID components are fixed width.
func (r Rule) ID() uuid.UUID {
	return uuid.NewSHA1(r.Organization, []byte(r.Project.String()+"/"+r.Resource.String()+"/"+r.Check.String()+"/"+r.Kind))
}

// Store requires the least-privilege tenant connection pool.
type Store struct {
	Pool *postgres.Pool
	// VerifyBinding verifies current resource and check lifecycle before a new alert.
	VerifyBinding  func(context.Context, Rule) (bool, error)
	CheckStatus    func(context.Context, CheckChange) (*checks.CheckLifecycle, error)
	ResourceStatus func(context.Context, ResourceChange) (cp.ResourceStateStatus, error)
}

const addRule = `INSERT INTO alert_rules (organization_id,id,project_id,resource_id,check_id,kind)
 VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (organization_id,id) DO NOTHING`

// Observation accepts only validated check/threshold inputs decoded by the Kafka adapter.
func (s Store) Observation(ctx context.Context, r Rule, at time.Time, firing bool, eventID string) (bool, error) {
	var opened bool
	err := s.Pool.WithTx(ctx, r.Organization, func(ctx context.Context, tx pgx.Tx) error {
		if _, lockErr := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, r.Organization.String()+"/"+r.Resource.String()); lockErr != nil {
			return lockErr
		}
		var blocked bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM incident_resources WHERE organization_id=$1 AND resource_id=$2 AND (NOT active OR project_id<>$3 OR changed_at>$4))`, r.Organization, r.Resource, r.Project, at).Scan(&blocked); e != nil {
			return e
		}
		if blocked {
			return nil
		}
		r.BindingVersion = max(1, r.BindingVersion)
		binding := CheckChange{Org: r.Organization, Project: r.Project, Resource: r.Resource, Check: r.Check, Version: r.BindingVersion, Active: true, At: at, EventID: eventID}
		ownerVerified := false
		current, err := applyCheck(ctx, tx, binding, false)
		if errors.Is(err, errInferredBindingConflict) {
			// A historical v1 observation can precede both the current binding and its backfill.
			// A one-shot threshold transition for the true binding must survive that arrival order.
			if s.VerifyBinding == nil {
				return err
			}
			current, err = s.VerifyBinding(ctx, r)
			if err != nil || !current {
				return err
			}
			ownerVerified = true
			current, err = applyCheck(ctx, tx, binding, true)
		}
		if err != nil || !current {
			return err
		}
		id := r.ID()
		if _, err := tx.Exec(ctx, addRule, r.Organization, id, r.Project, r.Resource, r.Check, r.Kind); err != nil {
			return fmt.Errorf("ensure rule: %w", err)
		}
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT enabled FROM alert_rules WHERE organization_id=$1 AND id=$2 FOR UPDATE`, r.Organization, id).Scan(&enabled); err != nil {
			return fmt.Errorf("lock rule: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO incident_cursors(organization_id,rule_id,binding_version) VALUES ($1,$2,$3) ON CONFLICT(organization_id,rule_id) DO UPDATE SET binding_version=excluded.binding_version WHERE incident_cursors.binding_version<excluded.binding_version`, r.Organization, id, r.BindingVersion); err != nil {
			return fmt.Errorf("ensure cursor: %w", err)
		}
		return mutate(ctx, tx, r, eventID, func(c domain.Cursor) (domain.Cursor, error) {
			next := c.Observe(at, enabled && firing)
			opened = next.Revision != c.Revision && (next.State == domain.Triggered || next.State == domain.Reopened)
			if opened && !ownerVerified && s.VerifyBinding != nil {
				var fresh bool
				verifyErr := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM incident_resources rs JOIN incident_checks ch ON ch.organization_id=rs.organization_id AND ch.resource_id=rs.resource_id AND ch.project_id=rs.project_id WHERE rs.organization_id=$1 AND rs.project_id=$2 AND rs.resource_id=$3 AND ch.check_id=$4 AND ch.binding_version=$5 AND rs.active AND ch.active AND least(rs.verified_at,coalesce(ch.authoritative_at,'-infinity'))>now()-interval '6 days')`, r.Organization, r.Project, r.Resource, r.Check, r.BindingVersion).Scan(&fresh)
				if verifyErr != nil {
					return c, verifyErr
				}
				if fresh {
					return next, nil
				}
				current, verifyErr := s.VerifyBinding(ctx, r)
				if verifyErr != nil {
					return c, verifyErr
				}
				if !current {
					opened = false
					return c.Observe(at, false), nil
				}
			}
			return next, nil
		})
	})
	return opened && err == nil, err
}

// Acknowledge requires the tenant, project and incident to match in the same transaction.
func (s Store) Acknowledge(ctx context.Context, org, project, incident uuid.UUID, actor string, expected int64) error {
	return s.Pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		r := Rule{Organization: org, Project: project}
		err := tx.QueryRow(ctx, `SELECT r.resource_id,r.check_id,r.kind FROM alert_rules r JOIN incident_cursors c
 ON c.organization_id=r.organization_id AND c.rule_id=r.id WHERE r.organization_id=$1 AND r.project_id=$2 AND c.incident_id=$3 FOR UPDATE OF r`, org, project, incident).Scan(&r.Resource, &r.Check, &r.Kind)
		if err != nil {
			return fmt.Errorf("find incident: %w", err)
		}
		return mutate(ctx, tx, r, actor, func(c domain.Cursor) (domain.Cursor, error) { return c.Acknowledge(expected) })
	})
}

func mutate(ctx context.Context, tx pgx.Tx, r Rule, cause string, decide func(domain.Cursor) (domain.Cursor, error)) error {
	var old domain.Cursor
	var incident *uuid.UUID
	var observed *time.Time
	id := r.ID()
	err := tx.QueryRow(ctx, `SELECT incident_id,state,revision,observed_at FROM incident_cursors WHERE organization_id=$1 AND rule_id=$2 FOR UPDATE`, r.Organization, id).Scan(&incident, &old.State, &old.Revision, &observed)
	if err != nil {
		return fmt.Errorf("lock incident: %w", err)
	}
	if observed != nil {
		old.Observed = *observed
	}
	next, err := decide(old)
	if err != nil {
		return err
	}
	if next == old {
		return nil
	}
	if next.Revision == old.Revision {
		_, err = tx.Exec(ctx, `UPDATE incident_cursors SET observed_at=$3 WHERE organization_id=$1 AND rule_id=$2`, r.Organization, id, next.Observed)
		return err
	}
	if incident == nil {
		generated, idErr := uuid.NewV7()
		if idErr != nil {
			return fmt.Errorf("generate incident ID: %w", idErr)
		}
		incident = &generated
	}
	var changed time.Time
	err = tx.QueryRow(ctx, `UPDATE incident_cursors SET incident_id=$3,state=$4,revision=$5,observed_at=$6,changed_at=clock_timestamp(),verified_at=clock_timestamp() WHERE organization_id=$1 AND rule_id=$2 RETURNING changed_at`, r.Organization, id, incident, next.State, next.Revision, next.Observed).Scan(&changed)
	if err != nil {
		return fmt.Errorf("change incident: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO incident_timeline(organization_id,incident_id,revision,state,cause_id,changed_at) VALUES($1,$2,$3,$4,$5,$6)`, r.Organization, incident, next.Revision, next.State, cause, changed)
	if err != nil {
		return fmt.Errorf("append timeline: %w", err)
	}
	if next.Revision < 1 {
		return errors.New("invalid incident revision")
	}
	transition := &incidents.IncidentTransition{IncidentId: incident.String(), ProjectId: r.Project.String(), ResourceId: r.Resource.String(), CheckId: r.Check.String(), RuleId: id.String(), Fingerprint: id.String(), State: string(next.State), Revision: uint64(next.Revision), ChangedAt: timestamppb.New(changed)}
	for _, item := range []struct {
		destination, kind string
		payload           proto.Message
	}{
		{"incident.lifecycle.v1", "incident.incident." + string(next.State), transition}, {"notifications.deliver", "notifications.deliver", &incidents.DeliverNotification{Transition: transition}},
	} {
		env, wrapErr := envelope.New(ctx, envelope.Params{Type: item.kind, OrganizationID: r.Organization.String(), SubjectID: incident.String(), Producer: "incident-engine", SchemaVersion: 1, OccurredAt: changed, Payload: item.payload})
		if wrapErr != nil {
			return wrapErr
		}
		body, marshalErr := proto.Marshal(env)
		if marshalErr != nil {
			return fmt.Errorf("marshal incident message: %w", marshalErr)
		}
		_, err = tx.Exec(ctx, `INSERT INTO incident_outbox(id,destination,routing_key,revision,payload,trace_parent) VALUES($1,$2,$3,$4,$5,$6)`, env.GetEventId(), item.destination, r.Organization.String()+"/"+incident.String(), next.Revision, body, env.GetTraceParent())
		if err != nil {
			return fmt.Errorf("capture incident message: %w", err)
		}
	}
	return nil
}
