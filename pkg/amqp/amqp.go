// Package amqp provides confirmed publication and manual-ack task consumption on RabbitMQ quorum queues.
package amqp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	rabbit "github.com/rabbitmq/amqp091-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const timeout = 8 * time.Second

// Queue describes one task queue and its retry tiers. All publishers and consumers declare the same topology.
type Queue struct {
	Name   string
	Delays []time.Duration
}

func (q Queue) retry(i int) string { return q.Name + ".retry." + strconv.Itoa(i+1) }

// Session owns a single serial AMQP lane. Use separate sessions for consumption and publication.
// After an I/O failure, close the session and open a fresh one before retrying.
type Session struct {
	conn     *rabbit.Connection
	ch       *rabbit.Channel
	socket   net.Conn
	returned <-chan rabbit.Return
	queue    Queue
}

// Open bounds connection setup, authentication and topology declaration by the caller's deadline.
func Open(ctx context.Context, address string, q Queue) (*Session, error) {
	if q.Name == "" || len(q.Delays) > 12 {
		return nil, errors.New("invalid AMQP queue")
	}
	for _, delay := range q.Delays {
		if delay < time.Millisecond || delay > 24*time.Hour {
			return nil, errors.New("invalid AMQP retry delay")
		}
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var wire net.Conn
	var stop func() bool
	conn, err := rabbit.DialConfig(address, rabbit.Config{Heartbeat: 10 * time.Second, Dial: func(network, address string) (net.Conn, error) {
		var dialer net.Dialer
		c, err := dialer.DialContext(bounded, network, address)
		if err == nil {
			wire = c
			stop = context.AfterFunc(bounded, func() { _ = c.Close() })
		}
		return c, err
	}})
	if stop != nil {
		defer stop()
	}
	if err != nil {
		if wire != nil {
			_ = wire.Close()
		}
		return nil, errors.New("AMQP connection or authentication failed")
	}
	ready := false
	defer func() {
		if !ready {
			_ = wire.Close()
		}
	}()
	ch, err := conn.Channel()
	if err != nil {
		return nil, fmt.Errorf("open AMQP channel: %w", err)
	}
	s := &Session{conn: conn, ch: ch, socket: wire, queue: q}
	if topologyErr := s.declare(); topologyErr != nil {
		return nil, topologyErr
	}
	if err = ch.Confirm(false); err != nil {
		return nil, fmt.Errorf("enable publisher confirms: %w", err)
	}
	s.returned = ch.NotifyReturn(make(chan rabbit.Return, 1))
	ready = true
	return s, nil
}

func (s *Session) declare() error {
	declare := func(name string, args rabbit.Table) error {
		args["x-queue-type"] = "quorum"
		_, err := s.ch.QueueDeclare(name, true, false, false, false, args)
		if err != nil {
			return fmt.Errorf("declare task queue %s: %w", name, err)
		}
		return nil
	}
	if err := declare(s.queue.Name+".dlq", rabbit.Table{}); err != nil {
		return err
	}
	dlx := func(target string) rabbit.Table {
		return rabbit.Table{"x-overflow": "reject-publish", "x-dead-letter-strategy": "at-least-once", "x-dead-letter-exchange": "", "x-dead-letter-routing-key": target}
	}
	if err := declare(s.queue.Name, dlx(s.queue.Name+".dlq")); err != nil {
		return err
	}
	for i, delay := range s.queue.Delays {
		args := dlx(s.queue.Name)
		args["x-message-ttl"] = int32(delay.Milliseconds()) // #nosec G115 -- validated at Open (at most one day).
		if err := declare(s.queue.retry(i), args); err != nil {
			return err
		}
	}
	return nil
}

// Close terminates the lane with a bounded AMQP handshake.
func (s *Session) Close() {
	_ = s.conn.CloseDeadline(time.Now().Add(2 * time.Second))
	_ = s.socket.Close()
}

// Message contains the immutable serialized Envelope and its transport metadata.
type Message struct {
	ID          string
	TraceParent string
	Body        []byte
}

// Publish waits for routing and broker confirmation before returning success.
func (s *Session) Publish(ctx context.Context, m Message) error {
	return s.send(ctx, s.queue.Name, m, 0)
}

func (s *Session) send(ctx context.Context, key string, m Message, tier int32) error {
	if !trace.SpanContextFromContext(ctx).IsValid() && m.TraceParent != "" {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": m.TraceParent})
	}
	ctx, span := otel.Tracer("infrapilot.amqp").Start(ctx, "amqp publish", trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(attribute.String("messaging.destination.name", key)))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = s.socket.Close() })
	defer stop()
	h := rabbit.Table{"attempt": tier}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	if parent := carrier.Get("traceparent"); parent != "" {
		h["traceparent"] = parent
	} else if m.TraceParent != "" {
		h["traceparent"] = m.TraceParent
	}
	confirm, err := s.ch.PublishWithDeferredConfirmWithContext(ctx, "", key, true, false, rabbit.Publishing{
		Headers: h, ContentType: "application/x-protobuf", DeliveryMode: rabbit.Persistent, MessageId: m.ID, Body: m.Body,
	})
	if err != nil {
		return fmt.Errorf("publish AMQP task: %w", err)
	}
	if confirm == nil {
		return errors.New("AMQP confirms disabled")
	}
	ok, err := confirm.WaitContext(ctx)
	if err != nil {
		return fmt.Errorf("wait for AMQP confirm: %w", err)
	}
	if !ok {
		return errors.New("AMQP broker rejected task")
	}
	select {
	case <-s.returned:
		return errors.New("AMQP task was returned")
	default:
		return nil
	}
}

// ErrPermanent marks an invalid or permanently undeliverable task for immediate dead-lettering.
var ErrPermanent = errors.New("permanent task failure")

// Consume processes one delivery at a time. Retry or dead-letter copies are confirmed before acknowledgment.
// Broker redelivery after a lost acknowledgment requires idempotent handlers.
func (s *Session) Consume(ctx context.Context, handler func(context.Context, Message) error) error {
	stop := context.AfterFunc(ctx, func() { _ = s.socket.Close() })
	defer stop()
	setup, cancel := context.WithTimeout(ctx, timeout)
	guard := context.AfterFunc(setup, func() { _ = s.socket.Close() })
	err := s.ch.Qos(1, 0, false)
	if err != nil {
		guard()
		cancel()
		return fmt.Errorf("AMQP prefetch: %w", err)
	}
	deliveries, err := s.ch.ConsumeWithContext(ctx, s.queue.Name, "", false, false, false, false, nil)
	guard()
	cancel()
	if err != nil {
		return fmt.Errorf("subscribe to AMQP tasks: %w", err)
	}
	meter := otel.Meter("infrapilot.amqp")
	retryCount, retryErr := meter.Int64Counter("amqp_task_retry")
	deadCount, deadErr := meter.Int64Counter("amqp_task_dead_letter")
	if regErr := errors.Join(retryErr, deadErr); regErr != nil {
		return fmt.Errorf("register task metrics: %w", regErr)
	}
	for d := range deliveries {
		attempt, _ := d.Headers["attempt"].(int32)
		parent, _ := d.Headers["traceparent"].(string)
		msg := Message{ID: d.MessageId, Body: d.Body, TraceParent: parent}
		call, done := context.WithTimeout(ctx, 45*time.Second)
		call = propagation.TraceContext{}.Extract(call, propagation.MapCarrier{"traceparent": parent})
		call, span := otel.Tracer("infrapilot.amqp").Start(call, "amqp process", trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(attribute.String("messaging.destination.name", s.queue.Name)))
		handleErr := handler(call, msg)
		span.End()
		done()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if handleErr != nil {
			key := s.queue.Name + ".dlq"
			if !errors.Is(handleErr, ErrPermanent) && attempt >= 0 && int(attempt) < len(s.queue.Delays) {
				key = s.queue.retry(int(attempt))
				attempt++
			}
			if sendErr := s.send(ctx, key, msg, attempt); sendErr != nil {
				return sendErr
			}
			opt := metric.WithAttributes(attribute.String("queue", s.queue.Name))
			if key == s.queue.Name+".dlq" {
				deadCount.Add(ctx, 1, opt)
			} else {
				retryCount.Add(ctx, 1, opt)
			}
		}
		ackCtx, ackCancel := context.WithTimeout(ctx, timeout)
		ackGuard := context.AfterFunc(ackCtx, func() { _ = s.socket.Close() })
		err = d.Ack(false)
		ackGuard()
		ackCancel()
		if err != nil {
			return fmt.Errorf("acknowledge AMQP task: %w", err)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("AMQP subscription closed")
}

// NotificationQueue is the broker topology shared by the incident publisher and notification consumer.
func NotificationQueue() Queue {
	return Queue{Name: "notifications.deliver", Delays: []time.Duration{10 * time.Second, time.Minute, 10 * time.Minute, time.Hour}}
}

// DeadLetters measures ready tasks in the terminal queue on a separately owned monitoring session.
func (s *Session) DeadLetters(ctx context.Context) (int, error) {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(bounded, func() { _ = s.socket.Close() })
	defer stop()
	queue, err := s.ch.QueueDeclarePassive(s.queue.Name+".dlq", true, false, false, false, nil)
	if err != nil {
		return 0, fmt.Errorf("inspect dead-letter queue: %w", err)
	}
	return queue.Messages, nil
}
