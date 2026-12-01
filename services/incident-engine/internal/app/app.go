// Package app connects the incident engine's scheduled observations, API and independent outbox destinations.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric"

	checks "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/checks/v1"
	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	api "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	lifecycle "github.com/bytepharaoh/infrapilot/pkg/app"
	"github.com/bytepharaoh/infrapilot/pkg/config"
	"github.com/bytepharaoh/infrapilot/pkg/grpcclient"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/pkg/servicehost"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/transport"
)

// Config contains broker, database and service settings.
type Config struct {
	servicehost.Settings
	Runner    config.GRPCClient `envPrefix:"CHECK_RUNNER_"`
	Brokers   []string          `env:"KAFKA_BROKERS" envSeparator:"," envDefault:""`
	KafkaCA   string            `env:"KAFKA_CA_FILE" envDefault:""`
	KafkaCert string            `env:"KAFKA_CERT_FILE" envDefault:""`
	KafkaKey  string            `env:"KAFKA_KEY_FILE" envDefault:""`
}

// Serve starts the service and drains its workers on shutdown.
func Serve(ctx context.Context, c Config) error {
	if (c.Environment == config.EnvProd || c.Environment == config.EnvStaging) && c.KafkaCert == "" {
		return errors.New("kafka mTLS required")
	}
	cfg := kafka.Config{Brokers: c.Brokers, ClientID: "incident-engine", CAFile: c.KafkaCA, CertFile: c.KafkaCert, KeyFile: c.KafkaKey}
	return servicehost.Run(ctx, c.Settings, "infrapilot.incidents.v1.IncidentService", func(h *servicehost.Host) error {
		db, batch := store.Store{Pool: h.Tenant}, store.Store{Pool: h.Batch}
		runner, err := grpcclient.New(c.Runner, c.Environment, grpcclient.WithLogger(h.Log), grpcclient.WithUpstream("check-runner"), grpcclient.WithTracerProvider(h.Telemetry.TracerProvider()), grpcclient.WithMeterProvider(h.Telemetry.MeterProvider()))
		if err != nil {
			return fmt.Errorf("check lifecycle client: %w", err)
		}
		h.App.Add(lifecycle.Closer("check-lifecycle", func(context.Context) error { return runner.Close() }))
		inventory := cp.NewResourceLifecycleServiceClient(h.Control)
		checksClient := checks.NewCheckLifecycleServiceClient(runner)
		db.ResourceStatus = func(ctx context.Context, r store.ResourceChange) (cp.ResourceStateStatus, error) {
			bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			resp, e := inventory.GetResourceLifecycle(bounded, &cp.GetResourceLifecycleRequest{OrganizationId: r.Org.String(), ProjectId: r.Project.String(), ResourceId: r.Resource.String()})
			if e != nil {
				return 0, e
			}
			switch state := resp.GetStatus(); state {
			case cp.ResourceStateStatus_RESOURCE_STATE_STATUS_ACTIVE, cp.ResourceStateStatus_RESOURCE_STATE_STATUS_INACTIVE, cp.ResourceStateStatus_RESOURCE_STATE_STATUS_PURGED:
				return state, nil
			default:
				return 0, errors.New("invalid authoritative resource status")
			}
		}
		db.CheckStatus = func(ctx context.Context, r store.CheckChange) (*checks.CheckLifecycle, error) {
			bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			resp, e := checksClient.GetCheckLifecycle(bounded, &checks.GetCheckLifecycleRequest{OrganizationId: r.Org.String(), ProjectId: r.Project.String(), CheckId: r.Check.String()})
			if e != nil {
				return nil, e
			}
			return resp.GetState(), nil
		}
		db.VerifyBinding = func(ctx context.Context, r store.Rule) (bool, error) {
			status, e := db.ResourceStatus(ctx, store.ResourceChange{Org: r.Organization, Project: r.Project, Resource: r.Resource})
			if e != nil || status != cp.ResourceStateStatus_RESOURCE_STATE_STATUS_ACTIVE {
				return false, e
			}
			check, e := db.CheckStatus(ctx, store.CheckChange{Org: r.Organization, Project: r.Project, Check: r.Check})
			if e != nil {
				return false, e
			}
			// #nosec G115 -- positive binding version is enforced by the incident schema.
			return check.GetActive() && check.GetCheckId() == r.Check.String() && check.GetProjectId() == r.Project.String() && check.GetResourceId() == r.Resource.String() && check.GetBindingVersion() == uint64(r.BindingVersion), nil
		}
		h.App.Add(lifecycle.Func("binding-reconciliation", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "binding-reconciliation", func(ctx context.Context) error {
				return servicehost.Periodic(ctx, 5*time.Second, func(ctx context.Context) error { return db.Reconcile(ctx, batch) })
			})
		}, nil))
		api.RegisterIncidentServiceServer(h.RPC.Registrar(), &transport.Server{DB: db, CP: cp.NewAuthorizationServiceClient(h.Control)})
		meter := h.Telemetry.Meter("incident-engine")
		count, err := meter.Int64ObservableGauge("incident_outbox_pending")
		if err != nil {
			return err
		}
		age, err := meter.Float64ObservableGauge("incident_outbox_oldest_seconds")
		if err != nil {
			return err
		}
		_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
			bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			n, a, e := batch.Backlog(bounded)
			if e == nil {
				o.ObserveInt64(count, n)
				o.ObserveFloat64(age, a)
			}
			return e
		}, age, count)
		if err != nil {
			return err
		}
		client, err := kafka.NewClient(cfg)
		if err != nil {
			return err
		}
		h.App.Add(lifecycle.Closer("kafka", func(context.Context) error { client.Close(); return nil }))
		h.App.Add(lifecycle.Func("observe", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "observations", func(ctx context.Context) error { return transport.Consume(ctx, cfg, db) })
		}, nil))
		h.App.Add(lifecycle.Func("lifecycle-events", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "lifecycle-events", func(ctx context.Context) error {
				return dispatch(ctx, batch, "incident.lifecycle.v1", func(ctx context.Context, r store.Record) error {
					return kafka.Publish(ctx, client, &kgo.Record{Topic: "incident.lifecycle.v1", Key: []byte(r.Key), Value: r.Body, Headers: []kgo.RecordHeader{{Key: "traceparent", Value: []byte(r.Trace)}}})
				})
			})
		}, nil))
		h.App.Add(lifecycle.Func("notification-tasks", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "notification-tasks", func(ctx context.Context) error {
				s, e := amqp.Open(ctx, c.AMQPURL, amqp.NotificationQueue())
				if e != nil {
					return e
				}
				defer s.Close()
				return dispatch(ctx, batch, "notifications.deliver", func(ctx context.Context, r store.Record) error {
					return s.Publish(ctx, amqp.Message{ID: r.ID, TraceParent: r.Trace, Body: r.Body})
				})
			})
		}, nil))
		h.App.Add(lifecycle.Func("retention", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "incident-retention", func(ctx context.Context) error {
				return servicehost.Periodic(ctx, time.Hour, batch.Prune)
			})
		}, nil))
		return nil
	})
}

func dispatch(ctx context.Context, db store.Store, dest string, publish func(context.Context, store.Record) error) error {
	for ctx.Err() == nil {
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		sent, err := db.Dispatch(bounded, dest, publish)
		cancel()
		if err != nil {
			return err
		}
		if !sent {
			select {
			case <-ctx.Done():
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	return ctx.Err()
}
