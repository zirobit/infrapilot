// Package transport handles the incident engine's broker inputs and durable outputs.
package transport

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	events "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/events/v1"
	stream "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/stream/v1"
	"github.com/bytepharaoh/infrapilot/pkg/envelope"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store"
)

var errInvalid = errors.New("invalid incident observation")

func decode(rec *kgo.Record) (*events.Envelope, store.Rule, time.Time, bool, error) {
	var env events.Envelope
	var rule store.Rule
	var zero time.Time
	if proto.Unmarshal(rec.Value, &env) != nil || envelope.Validate(&env) != nil || env.GetSchemaVersion() != 1 || env.GetOrganizationId() == "" {
		return nil, rule, zero, false, errInvalid
	}
	var project, resource, check, subject string
	var scheduled *timestamppb.Timestamp
	var firing bool
	var binding uint64
	switch rec.Topic {
	case "check.results.v1":
		var p checks.CheckResult
		if env.GetProducer() != "check-runner" || env.GetEventType() != "checks.result.observed" || envelope.Unpack(&env, &p) != nil || (p.GetOutcome() != checks.CheckOutcome_CHECK_OUTCOME_FAILURE && p.GetOutcome() != checks.CheckOutcome_CHECK_OUTCOME_SUCCESS) {
			return nil, rule, zero, false, errInvalid
		}
		binding = p.GetBindingVersion()
		project, resource, check, subject = p.GetProjectId(), p.GetResourceId(), p.GetCheckId(), p.GetCheckId()
		scheduled, firing, rule.Kind = p.GetScheduledAt(), p.GetOutcome() == checks.CheckOutcome_CHECK_OUTCOME_FAILURE, "availability"
	case "signals.v1":
		var p stream.ThresholdSignal
		if env.GetProducer() != "stream-processor" || env.GetEventType() != "checks.threshold.changed" || envelope.Unpack(&env, &p) != nil || (p.GetThresholdKind() != "duration_ms" && p.GetThresholdKind() != "tls_days_remaining") {
			return nil, rule, zero, false, errInvalid
		}
		binding = p.GetBindingVersion()
		project, resource, check, subject = p.GetProjectId(), p.GetResourceId(), p.GetCheckId(), p.GetResourceId()
		scheduled, firing, rule.Kind = p.GetScheduledAt(), p.GetFiring() && !p.GetThresholdRemoved(), p.GetThresholdKind()
	default:
		return nil, rule, zero, false, errInvalid
	}
	if binding > 1<<63-1 {
		return nil, rule, zero, false, errInvalid
	}
	// #nosec G115 -- checked against MaxInt64 above.
	rule.BindingVersion = int64(max(binding, 1))
	if scheduled.CheckValid() != nil || env.GetSubjectId() != subject || string(rec.Key) != env.GetOrganizationId()+"/"+subject {
		return nil, rule, zero, false, errInvalid
	}
	for _, pair := range []struct {
		raw string
		id  *uuid.UUID
	}{{env.GetOrganizationId(), &rule.Organization}, {project, &rule.Project}, {resource, &rule.Resource}, {check, &rule.Check}} {
		id, err := uuid.Parse(pair.raw)
		if err != nil || id == uuid.Nil {
			return nil, rule, zero, false, errInvalid
		}
		*pair.id = id
	}
	return &env, rule, scheduled.AsTime(), firing, nil
}

// Consume joins a group with manual commits. Rejoining after a transient error replays from the durable offset.
func Consume(ctx context.Context, cfg kafka.Config, db store.Store) error {
	c, err := kafka.NewClient(cfg, kgo.ConsumerGroup("incident-engine-v1"), kgo.ConsumeTopics("check.results.v1", "signals.v1", "resource.state.v1", "checks.lifecycle.v1"), kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll())
	if err != nil {
		return err
	}
	defer c.CloseAllowingRebalance()
	for ctx.Err() == nil {
		f := c.PollRecords(ctx, 16)
		if fetchErr := f.Err(); fetchErr != nil {
			return fmt.Errorf("poll observations: %w", fetchErr)
		}
		for _, rec := range f.Records() {
			op, done := context.WithTimeout(ctx, 6*time.Second)
			err = process(op, c, db, rec)
			done()
			if err != nil {
				return err
			}
		}
		if records := f.Records(); len(records) > 0 {
			commit, done := context.WithTimeout(ctx, 5*time.Second)
			err = c.CommitRecords(commit, records...)
			done()
			if err != nil {
				return fmt.Errorf("commit observation offsets: %w", err)
			}
		}
		c.AllowRebalance()
	}
	return ctx.Err()
}

func process(ctx context.Context, c *kgo.Client, db store.Store, rec *kgo.Record) error {
	if rec.Topic == "checks.lifecycle.v1" {
		env, change, e := checkLifecycle(rec)
		if e == nil {
			return db.ApplyCheck(envelope.ContextWithTrace(ctx, env), change)
		}
	}
	if rec.Topic == "resource.state.v1" {
		env, change, e := resource(rec)
		if e == nil {
			return db.ApplyResource(envelope.ContextWithTrace(ctx, env), change)
		}
	}
	env, r, at, firing, err := decode(rec)
	if err == nil {
		call, span := otel.Tracer("incident-engine").Start(envelope.ContextWithTrace(ctx, env), "incident observe", trace.WithSpanKind(trace.SpanKindConsumer))
		defer span.End()
		opened, obsErr := db.Observation(call, r, at, firing, env.GetEventId())
		if opened {
			hist, regErr := otel.Meter("incident-engine").Float64Histogram("incident_detection_latency_seconds", metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 15, 20, 30, 60, 120, 300))
			if regErr == nil {
				hist.Record(call, time.Since(env.GetOccurredAt().AsTime()).Seconds())
			}
		}
		return obsErr
	}
	// Preserve the original value in the standard envelope, even if it is undecodable.
	key := fmt.Sprintf("%s/%d/%d", rec.Topic, rec.Partition, rec.Offset)
	failed, newErr := envelope.New(ctx, envelope.Params{Type: "incident.observation.rejected", Producer: "incident-engine", SubjectID: key, SchemaVersion: 1, Payload: wrapperspb.Bytes(rec.Value)})
	if newErr != nil {
		return newErr
	}
	body, newErr := proto.Marshal(failed)
	if newErr != nil {
		return fmt.Errorf("marshal rejected observation: %w", newErr)
	}
	return kafka.Publish(ctx, c, &kgo.Record{Topic: rec.Topic + ".dlq", Key: []byte(key), Value: body})
}

func resource(rec *kgo.Record) (*events.Envelope, store.ResourceChange, error) {
	var env events.Envelope
	var state cp.ResourceStateChanged
	var change store.ResourceChange
	body, ok := lifecycleBody(rec)
	if !ok {
		return nil, change, errInvalid
	}
	if proto.Unmarshal(body, &env) != nil || envelope.Validate(&env) != nil || env.GetOccurredAt().CheckValid() != nil || env.GetProducer() != "control-plane" || env.GetEventType() != "controlplane.resource.changed" || env.GetSchemaVersion() != 1 || envelope.Unpack(&env, &state) != nil || state.GetRevision() == 0 || state.GetRevision() > 1<<63-1 {
		return nil, change, errInvalid
	}
	org, e1 := uuid.Parse(env.GetOrganizationId())
	res, e2 := uuid.Parse(env.GetSubjectId())
	proj, e3 := uuid.Parse(state.GetProjectId())
	if e1 != nil || e2 != nil || e3 != nil || org == uuid.Nil || res == uuid.Nil || proj == uuid.Nil || string(rec.Key) != org.String()+"/"+res.String() {
		return nil, change, errInvalid
	}
	active := false
	switch state.GetStatus() {
	case cp.ResourceStateStatus_RESOURCE_STATE_STATUS_ACTIVE:
		active = true
	case cp.ResourceStateStatus_RESOURCE_STATE_STATUS_INACTIVE:
	case cp.ResourceStateStatus_RESOURCE_STATE_STATUS_PURGED:
	default:
		return nil, change, errInvalid
	}
	if (rec.Value == nil) != (state.GetStatus() == cp.ResourceStateStatus_RESOURCE_STATE_STATUS_PURGED) {
		return nil, change, errInvalid
	}
	// #nosec G115 -- protobuf resource revisions are bounded above by MaxInt64.
	change = store.ResourceChange{Org: org, Project: proj, Resource: res, Active: active, Revision: int64(state.GetRevision()), At: env.GetOccurredAt().AsTime(), EventID: env.GetEventId()}
	return &env, change, nil
}

func checkLifecycle(rec *kgo.Record) (*events.Envelope, store.CheckChange, error) {
	var env events.Envelope
	var state checks.CheckLifecycle
	var change store.CheckChange
	body, ok := lifecycleBody(rec)
	if !ok || proto.Unmarshal(body, &env) != nil || envelope.Validate(&env) != nil || env.GetOccurredAt().CheckValid() != nil || env.GetSchemaVersion() != 1 || env.GetEventType() != "checks.lifecycle.changed" || env.GetProducer() != "check-runner" || envelope.Unpack(&env, &state) != nil || state.GetBindingVersion() == 0 || state.GetBindingVersion() >= 1<<63 {
		return nil, change, errInvalid
	}
	for _, item := range []struct {
		raw string
		id  *uuid.UUID
	}{{env.GetOrganizationId(), &change.Org}, {state.GetProjectId(), &change.Project}, {state.GetResourceId(), &change.Resource}, {state.GetCheckId(), &change.Check}} {
		id, err := uuid.Parse(item.raw)
		if err != nil || id == uuid.Nil || id.String() != item.raw {
			return nil, change, errInvalid
		}
		*item.id = id
	}
	if env.GetSubjectId() != change.Check.String() || string(rec.Key) != change.Org.String()+"/"+change.Check.String() {
		return nil, change, errInvalid
	}
	// #nosec G115 -- binding_version was bounded above.
	change.Version = int64(state.GetBindingVersion())
	change.Active = state.GetActive()
	change.Deleted = state.GetDeleted()
	if (change.Deleted && change.Active) || (rec.Value == nil && !change.Deleted) {
		return nil, change, errInvalid
	}
	change.At = env.GetOccurredAt().AsTime()
	change.EventID = env.GetEventId()
	return &env, change, nil
}

func lifecycleBody(rec *kgo.Record) ([]byte, bool) {
	if rec.Value != nil {
		return rec.Value, true
	}
	var body []byte
	for _, h := range rec.Headers {
		if h.Key == "infrapilot-envelope" {
			if len(h.Value) == 0 || body != nil {
				return nil, false
			}
			body = h.Value
		}
	}
	return body, body != nil
}
