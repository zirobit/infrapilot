package postgres

import (
	"crypto/tls"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/bytepharaoh/infrapilot/pkg/config"
)

// ValidateTransport checks each configured connection, including every pgx fallback.
// Deployments mount only the DSNs needed by their selected command.
func ValidateTransport(env config.Environment, dsns ...string) error {
	if env != config.EnvStaging && env != config.EnvProd {
		return nil
	}
	verified := func(cfg *tls.Config) bool {
		return cfg != nil && !cfg.InsecureSkipVerify && cfg.ServerName != ""
	}
	for _, dsn := range dsns {
		if dsn == "" {
			continue
		}
		cc, err := pgx.ParseConfig(dsn)
		if err != nil {
			// A parse error can contain supplied credentials or private key paths.
			return errors.New("invalid PostgreSQL connection configuration")
		}
		if !verified(cc.TLSConfig) {
			return errors.New("PostgreSQL requires certificate and hostname verification (sslmode=verify-full)")
		}
		for _, fallback := range cc.Fallbacks {
			if !verified(fallback.TLSConfig) {
				return errors.New("PostgreSQL fallbacks require certificate and hostname verification (sslmode=verify-full)")
			}
		}
	}
	return nil
}
