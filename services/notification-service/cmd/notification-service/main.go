// Command notification-service owns tenant check definitions and runs scheduled probes.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/bytepharaoh/infrapilot/pkg/config"

	"github.com/bytepharaoh/infrapilot/pkg/log"
	"github.com/bytepharaoh/infrapilot/services/notification-service/internal/app"
	"github.com/bytepharaoh/infrapilot/services/notification-service/migrations"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		log.Fallback(os.Stderr).Error("notification-service exited with error", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	cfg, err := config.Load[app.Config]()
	if err != nil {
		return err
	}
	logger, err := log.New(log.Config{Level: cfg.Log.Level, Format: cfg.Log.Format, AddSource: cfg.Log.AddSource},
		os.Stdout, cfg.ServiceName, cfg.Version, string(cfg.Environment), nil)
	if err != nil {
		return err
	}
	mode := "serve"
	if len(args) > 0 {
		mode = args[0]
	}
	switch mode {
	case "migrate":
		if cfg.MigrationURL == "" {
			return errors.New("MIGRATION_DATABASE_URL is required")
		}
		bounded, cancel := context.WithTimeout(ctx, 9*time.Minute)
		defer cancel()
		return migrations.Migrate(bounded, cfg.MigrationURL, logger)
	case "serve":
		return app.Serve(ctx, cfg)
	default:
		return fmt.Errorf("unknown command %q", mode)
	}
}
