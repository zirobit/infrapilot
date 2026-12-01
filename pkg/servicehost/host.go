// Package servicehost wires internal gRPC services that own PostgreSQL databases and background workers.
package servicehost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/bytepharaoh/infrapilot/pkg/app"
	"github.com/bytepharaoh/infrapilot/pkg/config"
	"github.com/bytepharaoh/infrapilot/pkg/grpcclient"
	"github.com/bytepharaoh/infrapilot/pkg/grpcserver"
	"github.com/bytepharaoh/infrapilot/pkg/health"
	"github.com/bytepharaoh/infrapilot/pkg/httpserver"
	"github.com/bytepharaoh/infrapilot/pkg/log"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
	"github.com/bytepharaoh/infrapilot/pkg/telemetry"
)

// Settings specifies infrastructure shared by database-backed internal services.
type Settings struct {
	config.Common
	ControlPlane     config.GRPCClient `envPrefix:"CONTROL_PLANE_"`
	DatabaseURL      string            `env:"DATABASE_URL" envDefault:""`
	BatchDatabaseURL string            `env:"BATCH_DATABASE_URL" envDefault:""`
	MigrationURL     string            `env:"MIGRATION_DATABASE_URL" envDefault:""`
	AMQPURL          string            `env:"AMQP_URL" envDefault:""`
	EdgeIdentities   []string          `env:"EDGE_IDENTITIES" envSeparator:"," envDefault:""`
	DBMaxConns       int32             `env:"DB_MAX_CONNS" envDefault:"6"`
}

// Validate checks shared service configuration before either serve or migrate opens its connections.
func (c *Settings) Validate() error {
	return errors.Join(c.Common.Validate(), postgres.ValidateTransport(c.Environment, c.DatabaseURL, c.BatchDatabaseURL, c.MigrationURL))
}

// Host owns initialized infrastructure for service-specific registration.
type Host struct {
	App           *app.App
	RPC           *grpcserver.Server
	Tenant, Batch *postgres.Pool
	Control       *grpc.ClientConn
	Telemetry     *telemetry.Provider
	Log           *slog.Logger
	ready         *health.Registry
}

// SetReady updates both HTTP and gRPC readiness.
func (h *Host) SetReady(on bool) { h.ready.SetReady(on); h.RPC.SetServing(on) }

// Run registers components on the same readiness and graceful shutdown lifecycle as other InfraPilot services.
func Run(ctx context.Context, c Settings, service string, wire func(*Host) error) error {
	if c.DatabaseURL == "" || c.BatchDatabaseURL == "" || c.DatabaseURL == c.BatchDatabaseURL || len(c.EdgeIdentities) == 0 || c.GRPC.Disabled || c.DBMaxConns < 2 || c.DBMaxConns > 32 || c.AMQPURL == "" {
		return errors.New("database roles, AMQP, bounded pools, gRPC and edge identities required")
	}
	if (c.Environment == config.EnvProd || c.Environment == config.EnvStaging) && !strings.HasPrefix(c.AMQPURL, "amqps://") {
		return errors.New("production AMQP requires TLS")
	}
	logCfg := log.Config{Level: c.Log.Level, Format: c.Log.Format, AddSource: c.Log.AddSource}
	logger, err := log.New(logCfg, os.Stdout, c.ServiceName, c.Version, string(c.Environment), nil)
	if err != nil {
		return err
	}
	tel, err := telemetry.Setup(ctx, telemetry.Config{OTLPEndpoint: c.Telemetry.ExporterOTLPEndpoint, OTLPInsecure: c.Telemetry.ExporterOTLPInsecure, TraceSampleRatio: c.Telemetry.TracesSamplerArg, MetricsPush: c.Telemetry.MetricsPush, LogsPush: c.Telemetry.LogsPush, ExportInterval: c.Telemetry.ExportInterval, ExportTimeout: c.Telemetry.ExportTimeout}, telemetry.Service{Name: c.ServiceName, Version: c.Version, Environment: string(c.Environment)}, logger)
	if err != nil {
		return err
	}
	cleanup := []func(context.Context) error{tel.Shutdown}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for i := len(cleanup) - 1; i >= 0; i-- {
			_ = cleanup[i](stop)
		}
	}()
	logger, err = log.New(logCfg, os.Stdout, c.ServiceName, c.Version, string(c.Environment), tel.LogHandler())
	if err != nil {
		return err
	}
	h := &Host{Telemetry: tel, Log: logger, ready: health.NewRegistry(health.WithLogger(logger), health.WithMeter(tel.Meter("health")))}
	h.App, err = app.New(app.Config{ShutdownDelay: c.Shutdown.Delay, ShutdownTimeout: c.Shutdown.Timeout}, app.WithLogger(logger), app.WithReadinessGate(h))
	if err != nil {
		return err
	}
	h.App.Add(app.Closer("telemetry", tel.Shutdown))
	for _, role := range []struct {
		name, url string
		pool      **postgres.Pool
	}{{"tenant", c.DatabaseURL, &h.Tenant}, {"batch", c.BatchDatabaseURL, &h.Batch}} {
		p, openErr := postgres.Open(ctx, postgres.Config{URL: role.url, ApplicationName: c.ServiceName + "-" + role.name, MaxConns: c.DBMaxConns}, postgres.WithLogger(logger), postgres.WithTracerProvider(tel.TracerProvider()), postgres.WithMeterProvider(tel.MeterProvider()))
		if openErr != nil {
			return openErr
		}
		*role.pool = p
		cleanup = append(cleanup, p.Shutdown)
		h.App.Add(app.Closer(role.name, p.Shutdown))
		h.ready.Register(role.name, p.HealthCheck(), health.Periodic(5*time.Second))
	}
	if roleErr := postgres.CheckRuntimeRoles(h.Tenant, h.Batch); roleErr != nil {
		return roleErr
	}
	h.Control, err = grpcclient.New(c.ControlPlane, c.Environment, grpcclient.WithLogger(logger), grpcclient.WithUpstream("control-plane"), grpcclient.WithTracerProvider(tel.TracerProvider()), grpcclient.WithMeterProvider(tel.MeterProvider()))
	if err != nil {
		return err
	}
	closeControl := func(context.Context) error { return h.Control.Close() }
	cleanup = append(cleanup, closeControl)
	h.App.Add(app.Closer("control-plane", closeControl))
	h.RPC, err = grpcserver.New(ctx, grpcserver.Config{Addr: c.GRPC.Addr, MaxRecvMsgBytes: c.GRPC.MaxRecvMsgBytes, ConnectionTimeout: c.GRPC.ConnectionTimeout, KeepaliveTime: c.GRPC.KeepaliveTime, KeepaliveTimeout: c.GRPC.KeepaliveTimeout, MaxConnectionAge: c.GRPC.MaxConnectionAge, MaxConnectionAgeGrace: c.GRPC.MaxConnectionAgeGrace, EnableReflection: c.GRPC.EnableReflection, MaxConcurrentStreams: c.GRPC.MaxConcurrentStreams, TLSCertFile: c.GRPC.TLSCertFile, TLSKeyFile: c.GRPC.TLSKeyFile, TLSClientCAFile: c.GRPC.TLSClientCAFile}, grpcserver.WithLogger(logger), grpcserver.WithTracerProvider(tel.TracerProvider()), grpcserver.WithMeterProvider(tel.MeterProvider()), grpcserver.WithPeerPolicy(grpcserver.PeerPolicy{Rules: map[string][]string{"/" + service + "/*": c.EdgeIdentities}, InsecureIdentity: c.GRPC.InsecurePeerIdentity}))
	if err != nil {
		return err
	}
	cleanup = append(cleanup, h.RPC.Shutdown)
	admin, err := httpserver.New(ctx, httpserver.Config{Addr: c.Admin.Addr, ReadHeaderTimeout: c.HTTP.ReadHeaderTimeout, ReadTimeout: c.HTTP.ReadTimeout, WriteTimeout: c.Admin.WriteTimeout, IdleTimeout: c.HTTP.IdleTimeout, MaxHeaderBytes: c.HTTP.MaxHeaderBytes}, httpserver.AdminHandler(h.ready.LivenessHandler(), h.ready.ReadinessHandler(), tel.MetricsHandler(), c.Admin.Pprof), httpserver.WithName("admin"), httpserver.WithLogger(logger))
	if err != nil {
		return err
	}
	cleanup = append(cleanup, admin.Shutdown)
	h.App.Add(app.Func("health", h.ready.Run, nil))
	if err = wire(h); err != nil {
		return fmt.Errorf("wire service: %w", err)
	}
	h.App.Add(admin, h.RPC)
	cleanup = nil
	return h.App.Run(ctx)
}

// Retry reconnects a worker after transient infrastructure errors, with bounded backoff and jitter.
func Retry(ctx context.Context, logger *slog.Logger, name string, run func(context.Context) error) error {
	delay := 250 * time.Millisecond
	for ctx.Err() == nil {
		start := time.Now()
		if err := run(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "worker retry", slog.String("worker", name), slog.Any("error", err))
		}
		if time.Since(start) > time.Minute {
			delay = 250 * time.Millisecond
		}
		// #nosec G404 -- decorrelating retries does not require cryptographic randomness.
		wait := time.NewTimer(delay + rand.N(delay/2))
		select {
		case <-ctx.Done():
		case <-wait.C:
		}
		wait.Stop()
		delay = min(2*delay, 8*time.Second)
	}
	return nil
}

// Periodic runs bounded maintenance immediately and at the selected interval.
func Periodic(ctx context.Context, interval time.Duration, run func(context.Context) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := run(bounded)
		cancel()
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}
