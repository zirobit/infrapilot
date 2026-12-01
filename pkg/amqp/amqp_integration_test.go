//go:build integration

package amqp

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/bytepharaoh/infrapilot/pkg/testutil/rabbittest"

	rabbit "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestF09ConfirmedRetryAndDeadLetter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	address := rabbittest.Start(t).Address
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	q := Queue{Name: "test.deliver", Delays: []time.Duration{80 * time.Millisecond, 150 * time.Millisecond}}
	pub, err := Open(ctx, address, q)
	require.NoError(t, err)
	defer pub.Close()
	sub, err := Open(ctx, address, q)
	require.NoError(t, err)
	defer sub.Close()
	var calls atomic.Int32
	done := make(chan error, 1)
	run, stop := context.WithCancel(ctx)
	go func() {
		done <- sub.Consume(run, func(_ context.Context, m Message) error {
			if string(m.Body) != "payload" || m.ID != "fixed" {
				return ErrPermanent
			}
			calls.Add(1)
			return errors.New("HTTP 503")
		})
	}()
	t.Cleanup(func() {
		stop()
		select {
		case consumeErr := <-done:
			if consumeErr != nil && !errors.Is(consumeErr, context.Canceled) && !errors.Is(consumeErr, rabbit.ErrClosed) {
				t.Logf("consumer shutdown: %v", consumeErr)
			}
		case <-time.After(4 * time.Second):
			t.Error("consumer did not terminate")
		}
	})
	require.NoError(t, pub.Publish(ctx, Message{ID: "fixed", Body: []byte("payload")}))
	var dead rabbit.Delivery
	require.Eventually(t, func() bool { var ok bool; dead, ok, err = pub.ch.Get(q.Name+".dlq", true); return err == nil && ok }, 10*time.Second, 50*time.Millisecond)
	require.EqualValues(t, len(q.Delays)+1, calls.Load())
	require.Equal(t, "fixed", dead.MessageId)
	for i := range q.Delays {
		state, inspectErr := pub.ch.QueueDeclarePassive(q.Name+".retry."+strconv.Itoa(i+1), true, false, false, false, nil)
		require.NoError(t, inspectErr)
		require.Zero(t, state.Messages)
	}
}
