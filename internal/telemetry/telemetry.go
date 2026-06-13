// Package telemetry wires up OpenTelemetry tracing once, in one place, so the
// service mains stay boring. The interesting part of this whole project lives
// just below in broker.go: getting a trace to survive the hop across NATS.
package telemetry

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// Setup configures the global tracer provider + propagator and returns a
// shutdown func you should defer in main. endpoint is an OTLP/HTTP collector
// like "otel-collector:4318". If endpoint is empty we still set up the
// propagator (so context still flows) but skip exporting — handy for local
// runs and tests where you don't want a collector.
func Setup(ctx context.Context, serviceName, endpoint string) (func(context.Context) error, error) {
	// W3C tracecontext + baggage. This is the propagator we lean on later to
	// stuff trace headers into NATS messages — keeping it global means HTTP
	// and the broker agree on the wire format for free.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	if endpoint == "" {
		// No collector configured: propagation only, no export.
		otel.SetTracerProvider(sdktrace.NewTracerProvider())
		return func(context.Context) error { return nil }, nil
	}

	exp, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpoint(endpoint),
		otlptracehttp.WithInsecure(), // in-cluster collector, no TLS on the hop
	)
	if err != nil {
		return nil, fmt.Errorf("otlp exporter: %w", err)
	}

	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(serviceName)),
	)
	if err != nil {
		return nil, fmt.Errorf("otel resource: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(2*time.Second)),
		sdktrace.WithResource(res),
		// Sample everything in this demo. In prod I'd run ParentBased on top of
		// a ratio sampler so a sampled request stays sampled end-to-end.
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	otel.SetTracerProvider(tp)

	return tp.Shutdown, nil
}
