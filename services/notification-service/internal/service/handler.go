// Package service freezes channel routes and records one delivery outcome per incident revision and channel.
package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/store/db"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"

	events "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/events/v1"
	incidents "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
)

// Handler owns the notification service database and provider transports.
type Handler struct {
	Pool      *postgres.Pool
	Providers *delivery.Providers
}

func decode(msg amqp.Message) (*events.Envelope, *incidents.IncidentTransition, error) {
	var e events.Envelope
	var task incidents.DeliverNotification
	if proto.Unmarshal(msg.Body, &e) != nil || envelope.Validate(&e) != nil || e.GetEventType() != "notifications.deliver" || e.GetEventId() != msg.ID || e.GetProducer() != "incident-engine" || e.GetSchemaVersion() != 1 || envelope.Unpack(&e, &task) != nil {
		return nil, nil, amqp.ErrPermanent
	}
	tr := task.GetTransition()
	if tr == nil || tr.GetIncidentId() != e.GetSubjectId() || tr.GetRevision() == 0 || tr.GetRevision() > 1<<63-1 || tr.GetChangedAt().CheckValid() != nil || time.Since(tr.GetChangedAt().AsTime()) > 30*24*time.Hour {
		return nil, nil, amqp.ErrPermanent
	}
	switch tr.GetState() {
	case "triggered", "acknowledged", "reopened", "resolved":
	default:
		return nil, nil, amqp.ErrPermanent
	}
	for _, raw := range []string{e.GetOrganizationId(), tr.GetProjectId(), tr.GetResourceId(), tr.GetIncidentId(), tr.GetRuleId(), tr.GetCheckId()} {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil || raw != id.String() {
			return nil, nil, amqp.ErrPermanent
		}
	}
	return &e, tr, nil
}

// Handle confirms a task only after every selected channel has a durable outcome.
func (h Handler) Handle(ctx context.Context, msg amqp.Message) error {
	env, tr, err := decode(msg)
	if err != nil {
		return err
	}
	if !trace.SpanContextFromContext(ctx).IsValid() {
		ctx = envelope.ContextWithTrace(ctx, env)
	}
	org := uuid.MustParse(env.GetOrganizationId())
	var channels []uuid.UUID
	err = h.Pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		incident := uuid.MustParse(tr.GetIncidentId())
		// #nosec G115 -- decode rejects revisions greater than MaxInt64.
		revision := int64(tr.GetRevision())
		fresh, insertErr := q.RecordNotificationTask(ctx, db.RecordNotificationTaskParams{OrganizationID: org, IncidentID: incident, Revision: revision})
		if insertErr != nil {
			return fmt.Errorf("record task: %w", insertErr)
		}
		if fresh == 1 {
			if freezeErr := q.FreezeDeliveryRoutes(ctx, db.FreezeDeliveryRoutesParams{OrganizationID: org, ProjectID: uuid.MustParse(tr.GetProjectId()), IncidentID: incident, Revision: revision, State: tr.GetState()}); freezeErr != nil {
				return fmt.Errorf("freeze routes: %w", freezeErr)
			}
		}
		var queryErr error
		channels, queryErr = q.PendingDeliveryChannels(ctx, db.PendingDeliveryChannelsParams{OrganizationID: org, IncidentID: incident, Revision: revision})
		return queryErr
	})
	if err != nil {
		return err
	}
	var workers errgroup.Group
	workers.SetLimit(4)
	results := make([]error, len(channels))
	for i, id := range channels {
		workers.Go(func() error { results[i] = h.send(ctx, org, tr, id); return nil })
	}
	if waitErr := workers.Wait(); waitErr != nil {
		return waitErr
	}
	var rejected bool
	for _, result := range results {
		if errors.Is(result, delivery.ErrRejected) {
			rejected = true
		} else if result != nil {
			return result
		}
	}
	if rejected {
		return amqp.ErrPermanent
	}
	return nil
}

func (h Handler) send(ctx context.Context, org uuid.UUID, tr *incidents.IncidentTransition, id uuid.UUID) error {
	var failure error
	var kind string
	var acceptedAt time.Time
	err := h.Pool.WithTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		ch := delivery.Channel{ID: id}
		// Serialize every revision on the same route, including work requeued after a provider failure.
		if _, lockErr := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, org.String()+"/"+tr.GetIncidentId()+"/"+id.String()); lockErr != nil {
			return lockErr
		}
		var status, deliveryID string
		err := tx.QueryRow(ctx, `SELECT kind,destination,status,delivery_id FROM delivery_attempts WHERE organization_id=$1 AND incident_id=$2 AND revision=$3 AND channel_id=$4 FOR UPDATE`, org, tr.GetIncidentId(), tr.GetRevision(), id).Scan(&ch.Kind, &ch.Destination, &status, &deliveryID)
		if err != nil {
			return fmt.Errorf("lock delivery: %w", err)
		}
		switch status {
		case "sent", "superseded":
			return nil
		case "rejected":
			failure = delivery.ErrRejected
			return nil
		}
		var newerRouted bool
		if queryErr := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_attempts WHERE organization_id=$1 AND incident_id=$2 AND channel_id=$3 AND revision>$4)`, org, tr.GetIncidentId(), id, tr.GetRevision()).Scan(&newerRouted); queryErr != nil {
			return queryErr
		}
		if newerRouted {
			_, err = tx.Exec(ctx, `UPDATE delivery_attempts SET status='superseded' WHERE organization_id=$1 AND incident_id=$2 AND channel_id=$3 AND revision=$4`, org, tr.GetIncidentId(), id, tr.GetRevision())
			return err
		}
		failure = h.Providers.Send(ctx, ch, delivery.Notification{DeliveryID: deliveryID, OrganizationID: org.String(), ProjectID: tr.GetProjectId(), ResourceID: tr.GetResourceId(), CheckID: tr.GetCheckId(), IncidentID: tr.GetIncidentId(), State: tr.GetState(), Revision: tr.GetRevision(), ChangedAt: tr.GetChangedAt().AsTime()})
		kind = ch.Kind
		acceptedAt = time.Now()
		status = "sent"
		reason := ""
		if failure != nil {
			status = "pending"
			reason = "provider unavailable"
			if errors.Is(failure, delivery.ErrRejected) {
				status = "rejected"
				reason = "provider rejected notification"
			}
		}
		_, err = tx.Exec(ctx, `UPDATE delivery_attempts SET attempts=attempts+1,status=$5,last_error=$6,last_attempt_at=clock_timestamp() WHERE organization_id=$1 AND incident_id=$2 AND revision=$3 AND channel_id=$4`, org, tr.GetIncidentId(), tr.GetRevision(), id, status, reason)
		return err
	})
	if err != nil {
		return err
	}
	if kind != "" {
		meter := otel.Meter("notification-service")
		counter, metricErr := meter.Int64Counter("notification_delivery_attempts")
		result := "sent"
		if failure != nil {
			result = "failed"
		}
		if metricErr == nil {
			counter.Add(ctx, 1, metric.WithAttributes(attribute.String("channel", kind), attribute.String("result", result)))
		}
		if failure == nil {
			hist, histErr := meter.Float64Histogram("notification_delivery_latency_seconds", metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 15, 20, 30, 60, 120, 300))
			if histErr == nil {
				hist.Record(ctx, acceptedAt.Sub(tr.GetChangedAt().AsTime()).Seconds(), metric.WithAttributes(attribute.String("channel", kind)))
			}
		}
	}
	return failure
}
