// Package app wires notification routing, provider delivery and retention.
package app

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	cp "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/controlplane/v1"
	api "github.com/bytepharaoh/infrapilot/gen/go/infrapilot/notifications/v1"
	"github.com/bytepharaoh/infrapilot/pkg/amqp"
	lifecycle "github.com/bytepharaoh/infrapilot/pkg/app"
	"github.com/bytepharaoh/infrapilot/pkg/servicehost"
	"github.com/bytepharaoh/infrapilot/pkg/ssrf"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/delivery"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/service"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/transport"
)

// Config contains broker, database and service settings.
type Config struct {
	servicehost.Settings
	SecretDir    string   `env:"CHANNEL_SECRET_DIR" envDefault:"/var/run/infrapilot/channels"`
	SMTPCAFile   string   `env:"SMTP_CA_FILE" envDefault:""`
	SMTPAddress  string   `env:"SMTP_ADDRESS" envDefault:""`
	SMTPFrom     string   `env:"SMTP_FROM" envDefault:""`
	SMTPUser     string   `env:"SMTP_USER" envDefault:""`
	SMTPPassword string   `env:"SMTP_PASSWORD" envDefault:""`
	DenyCIDRs    []string `env:"DELIVERY_DENY_CIDRS" envSeparator:"," envDefault:""`
}

// Serve starts the service and drains its workers on shutdown.
func Serve(ctx context.Context, c Config) error {
	policy, err := ssrf.New(c.DenyCIDRs, nil)
	if err != nil {
		return err
	}
	return servicehost.Run(ctx, c.Settings, "infrapilot.notifications.v1.NotificationService", func(h *servicehost.Host) error {
		handler := service.Handler{Pool: h.Tenant, Providers: delivery.New(policy, c.SecretDir, delivery.SMTP{CAFile: c.SMTPCAFile, Address: c.SMTPAddress, From: c.SMTPFrom, User: c.SMTPUser, Password: c.SMTPPassword})}
		api.RegisterNotificationServiceServer(h.RPC.Registrar(), &transport.Server{DB: h.Tenant, CP: cp.NewAuthorizationServiceClient(h.Control)})
		h.App.Add(lifecycle.Func("delivery", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "delivery", func(ctx context.Context) error {
				session, e := amqp.Open(ctx, c.AMQPURL, amqp.NotificationQueue())
				if e != nil {
					return e
				}
				defer session.Close()
				return session.Consume(ctx, handler.Handle)
			})
		}, nil))
		depth, regErr := h.Telemetry.Meter("notification-service").Int64Gauge("notification_dead_letters")
		if regErr != nil {
			return regErr
		}
		h.App.Add(lifecycle.Func("broker-monitor", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "broker-monitor", func(ctx context.Context) error {
				session, e := amqp.Open(ctx, c.AMQPURL, amqp.NotificationQueue())
				if e != nil {
					return e
				}
				defer session.Close()
				return servicehost.Periodic(ctx, 15*time.Second, func(ctx context.Context) error {
					n, inspectErr := session.DeadLetters(ctx)
					if inspectErr == nil {
						depth.Record(ctx, int64(n))
					}
					return inspectErr
				})
			})
		}, nil))
		h.App.Add(lifecycle.Func("retention", func(ctx context.Context) error {
			return servicehost.Retry(ctx, h.Log, "delivery-retention", func(ctx context.Context) error {
				return servicehost.Periodic(ctx, time.Hour, func(ctx context.Context) error {
					return h.Batch.WithSystemTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
						_, e := tx.Exec(ctx, `DELETE FROM notification_tasks WHERE (organization_id,incident_id,revision) IN (SELECT organization_id,incident_id,revision FROM notification_tasks WHERE created_at<now()-interval '30 days' LIMIT 10000)`)
						return e
					})
				})
			})
		}, nil))
		return nil
	})
}
