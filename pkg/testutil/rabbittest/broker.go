// Package rabbittest provisions disposable quorum brokers for infrastructure integration tests.
package rabbittest

import (
	"context"
	"crypto/rand"
	"net/url"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Broker exposes one disposable broker and generated credentials for the lifetime of the test.
type Broker struct {
	Address   string
	container testcontainers.Container
}

// Start waits for the broker to accept AMQP sessions.
func Start(t *testing.T) Broker {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	password := rand.Text()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: testcontainers.ContainerRequest{
		Image: "rabbitmq:4.2-management-alpine@sha256:5b594c6ffa0c9199ca2a483898521b6b0de37bfaddf67a39faefb86209e3b9eb",
		Env:   map[string]string{"RABBITMQ_DEFAULT_USER": "integration", "RABBITMQ_DEFAULT_PASS": password, "RABBITMQ_SERVER_ADDITIONAL_ERL_ARGS": "+S 2:2"}, ExposedPorts: []string{"5672/tcp"}, WaitingFor: wait.ForLog("Server startup complete"),
	}, Started: true})
	testcontainers.CleanupContainer(t, c)
	require.NoError(t, err)
	ep, err := c.PortEndpoint(ctx, "5672/tcp", "")
	require.NoError(t, err)
	return Broker{Address: (&url.URL{Scheme: "amqp", Host: ep, User: url.UserPassword("integration", password)}).String(), container: c}
}

// Pause suspends or resumes only this test's broker, preserving the queue contents and address.
func (b Broker) Pause(t *testing.T, paused bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := testcontainers.NewDockerClientWithOpts(ctx)
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	if paused {
		_, err = client.ContainerPause(ctx, b.container.GetContainerID(), dockerclient.ContainerPauseOptions{})
	} else {
		_, err = client.ContainerUnpause(ctx, b.container.GetContainerID(), dockerclient.ContainerUnpauseOptions{})
	}
	require.NoError(t, err)
}
