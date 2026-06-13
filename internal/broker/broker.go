// Package broker is a thin wrapper over NATS JetStream. There isn't much code
// here, but the bit that matters is the trace propagation: an HTTP request
// hits the gateway, we publish an event, and a *separate process* consumes it
// later — and I want all of that to show up as one trace in Jaeger.
//
// HTTP gets distributed tracing for free because everyone agrees on W3C
// traceparent headers. A message bus doesn't give you that out of the box.
// The trick is to treat NATS message headers as just another carrier and run
// the same OTel propagator over them. Inject on the way out, extract on the
// way in. That's the whole idea; the rest is plumbing.
package broker

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// headerCarrier adapts NATS headers to OTel's TextMapCarrier so the global
// propagator can read/write trace context straight onto the message.
type headerCarrier nats.Header

func (h headerCarrier) Get(key string) string  { return nats.Header(h).Get(key) }
func (h headerCarrier) Set(key, value string)  { nats.Header(h).Set(key, value) }
func (h headerCarrier) Keys() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return keys
}

type Broker struct {
	nc     *nats.Conn
	js     nats.JetStreamContext
	tracer trace.Tracer
}

// Connect dials NATS and makes sure the JetStream stream exists. JetStream
// (not core NATS) because we want orders to survive a processor restart —
// at-most-once delivery would quietly drop work, which is unacceptable for
// something pretending to be order processing.
func Connect(url, stream string, subjects []string) (*Broker, error) {
	nc, err := nats.Connect(url,
		nats.Name("conveyor"),
		nats.MaxReconnects(-1), // reconnect forever; rolling deploys happen
		nats.ReconnectWait(time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("nats connect: %w", err)
	}

	js, err := nc.JetStream()
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("jetstream: %w", err)
	}

	// Create the stream only if it isn't already there. AddStream errors on a
	// config conflict, so checking first keeps restarts quiet.
	if _, err := js.StreamInfo(stream); err != nil {
		if _, err := js.AddStream(&nats.StreamConfig{
			Name:      stream,
			Subjects:  subjects,
			Retention: nats.WorkQueuePolicy, // each msg delivered to one consumer
			Storage:   nats.FileStorage,
			MaxAge:    24 * time.Hour,
		}); err != nil {
			nc.Close()
			return nil, fmt.Errorf("add stream: %w", err)
		}
	}

	return &Broker{nc: nc, js: js, tracer: otel.Tracer("conveyor/broker")}, nil
}

func (b *Broker) Close() { _ = b.nc.Drain() }

func (b *Broker) Ping() bool { return b.nc.IsConnected() }

// Publish drops a message on the bus, carrying the current trace context with
// it via the message headers.
func (b *Broker) Publish(ctx context.Context, subject string, data []byte) error {
	ctx, span := b.tracer.Start(ctx, "publish "+subject,
		trace.WithSpanKind(trace.SpanKindProducer))
	defer span.End()

	msg := nats.NewMsg(subject)
	msg.Data = data
	// Inject the live trace context onto the message headers.
	otel.GetTextMapPropagator().Inject(ctx, headerCarrier(msg.Header))

	if _, err := b.js.PublishMsg(msg); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}

// Handler does the actual work for a message. Returning an error triggers a
// Nak + redelivery, so handlers MUST be idempotent.
type Handler func(ctx context.Context, data []byte) error

// Subscribe sets up a durable, manually-acked push consumer. Durable so the
// consumer's position survives restarts; manual ack so we only mark a message
// done once the handler actually succeeded (at-least-once).
func (b *Broker) Subscribe(subject, durable string, h Handler) (*nats.Subscription, error) {
	return b.js.Subscribe(subject, func(msg *nats.Msg) {
		// Rehydrate the trace context the publisher stamped on, then open a
		// consumer span as its child. This is what stitches the two services
		// into a single end-to-end trace.
		ctx := otel.GetTextMapPropagator().Extract(context.Background(), headerCarrier(msg.Header))
		ctx, span := b.tracer.Start(ctx, "consume "+subject,
			trace.WithSpanKind(trace.SpanKindConsumer))
		defer span.End()

		if err := h(ctx, msg.Data); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			// Back off and let JetStream redeliver. MaxDeliver caps the retries
			// so a poison message eventually stops instead of looping forever.
			_ = msg.NakWithDelay(2 * time.Second)
			return
		}
		_ = msg.Ack()
	},
		nats.Durable(durable),
		nats.ManualAck(),
		nats.AckExplicit(),
		nats.MaxDeliver(5),
	)
}
