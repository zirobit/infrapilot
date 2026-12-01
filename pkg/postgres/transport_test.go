package postgres_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bytepharaoh/infrapilot/pkg/config"
	"github.com/bytepharaoh/infrapilot/pkg/postgres"
)

func TestDatabaseTransport(t *testing.T) {
	t.Setenv("PGSSLMODE", "prefer")
	for _, env := range []config.Environment{config.EnvStaging, config.EnvProd} {
		for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca"} {
			require.Error(t, postgres.ValidateTransport(env, "host=db.example sslmode="+mode), "%s %s", env, mode)
		}
		require.Error(t, postgres.ValidateTransport(env, "host=db.example"), "implicit plaintext fallback")
		require.Error(t, postgres.ValidateTransport(env, "host=db.example,/tmp sslmode=verify-full"), "socket fallback")
		require.NoError(t, postgres.ValidateTransport(env, "", "host=db1.example,db2.example sslmode=verify-full"))
		require.Error(t, postgres.ValidateTransport(env, "host=db.example sslmode=verify-full", "host=db.example sslmode=disable"))
	}
	require.NoError(t, postgres.ValidateTransport(config.EnvTest, "host=localhost sslmode=disable"))
}
