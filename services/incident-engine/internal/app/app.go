// Package app connects the incident engine's scheduled observations, API and independent outbox destinations.
package app

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	api "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/incidents/v1"
	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	lifecycle "github.com/bytepharaoh/infrapilot/pkg/app"
	"github.com/bytepharaoh/infrapilot/pkg/config"
	"github.com/bytepharaoh/infrapilot/pkg/kafka"
	"github.com/bytepharaoh/infrapilot/pkg/servicehost"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/store"
	"github.com/bytepharaoh/infrapilot/services/incident-engine/internal/transport"
)

// Config contains broker, database and service settings.
type Config struct {
	servicehost.Settings
	Brokers   []string `env:"KAFKA_BROKERS" envSeparator:"," envDefault:""`
	KafkaCA   string   `env:"KAFKA_CA_FILE" envDefault:""`
	KafkaCert string   `env:"KAFKA_CERT_FILE" envDefault:""`
	KafkaKey  string   `env:"KAFKA_KEY_FILE" envDefault:""`
}

// Serve starts the service and drains its workers on shutdown.
func Serve(ctx context.Context, c Config) error {
	if (c.Environment == config.EnvProd || c.Environment == config.EnvStaging) && c.KafkaCert == "" {
		return errors.New("kafka mTLS required")
	}
	cfg := kafka.Config{Brokers: c.Brokers, ClientID: "incident-engine", CAFile: c.KafkaCA, CertFile: c.KafkaCert, KeyFile: c.KafkaKey}
	return servicehost.Run(ctx, c.Settings, "infrapilot.incidents.v1.IncidentService", func(h *servicehost.Host) error {
		db, batch := store.Store{Pool: h.Tenant}, store.Store{Pool: h.Batch}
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
				return servicehost.Periodic(ctx, time.Hour, func(ctx context.Context) error {
					return batch.Pool.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
						for _, stmt := range []string{`DELETE FROM incident_resources WHERE (organization_id,resource_id) IN (SELECT organization_id,resource_id FROM incident_resources WHERE NOT active AND changed_at<now()-interval '400 days' LIMIT 10000)`, `DELETE FROM incident_outbox WHERE id IN (SELECT id FROM incident_outbox WHERE sent_at<now()-interval '7 days' LIMIT 10000)`, `DELETE FROM incident_timeline WHERE (organization_id,incident_id,revision) IN (SELECT organization_id,incident_id,revision FROM incident_timeline WHERE changed_at<now()-interval '400 days' LIMIT 10000)`, `DELETE FROM alert_rules WHERE (organization_id,id) IN (SELECT organization_id,rule_id FROM incident_cursors WHERE state IN ('','resolved') AND observed_at<now()-interval '400 days' LIMIT 10000)`} {
							if _, e := tx.Exec(ctx, stmt); e != nil {
								return e
							}
						}
						return nil
					})
				})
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
