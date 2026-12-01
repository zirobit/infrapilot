package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// OpenMigration checks the live role before goose can take a lock or start a migration.
func OpenMigration(ctx context.Context, cfg Config) (*sql.DB, error) {
	db, err := OpenSQL(MigrationConfig(cfg))
	if err != nil {
		return nil, err
	}
	var role string
	var privileged bool
	if err := db.QueryRowContext(ctx, `SELECT rolname, rolsuper OR rolbypassrls FROM pg_roles WHERE rolname=current_user`).Scan(&role, &privileged); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("postgres: identify migration role: %w", err)
	}
	if !strings.HasSuffix(role, "_migrator") || privileged {
		_ = db.Close()
		return nil, errors.New("postgres: migrations require the service migrator role")
	}
	return db, nil
}

// OpenSQL returns a database/sql handle with the same connection settings as Open (timeouts, application
// name). It exists for libraries that require database/sql, such as the goose migration provider; request
// paths use Pool. Typically called with MigrationConfig. The caller closes it.
func OpenSQL(cfg Config) (*sql.DB, error) {
	if cfg.URL == "" {
		return nil, errors.New("postgres: URL is required")
	}
	cfg = cfg.Defaults()
	cc, err := pgx.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse url: %w", err)
	}
	applyConnConfig(cc, cfg)
	db := stdlib.OpenDB(*cc)
	db.SetMaxOpenConns(int(cfg.MaxConns))
	db.SetMaxIdleConns(int(cfg.MaxConns))
	db.SetConnMaxLifetime(cfg.MaxConnLifetime)
	return db, nil
}
