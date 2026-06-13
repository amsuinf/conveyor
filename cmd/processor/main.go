// processor is the worker. It listens for "order created" events, does the
// (simulated) work, and writes the result back. It never talks to the gateway
// and the gateway never waits on it — they only ever meet on the bus.
//
// The two things I actually care about here:
//  1. Idempotency. JetStream is at-least-once, so this handler WILL occasionally
//     see the same order twice (redelivery after a crash, a slow ack, etc.).
//     Processing it twice must be harmless.
//  2. The trace. The span this worker opens is a child of the gateway's
//     request span, even though they're different processes — because the
//     broker carried the context across for us.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/asif/conveyor/internal/broker"
	"github.com/asif/conveyor/internal/order"
	"github.com/asif/conveyor/internal/store"
	"github.com/asif/conveyor/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	subjectOrderCreated = "orders.created"
	durableName         = "processor"
)

var (
	processed = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "processor_orders_processed_total",
		Help: "Orders processed, by outcome.",
	}, []string{"outcome"})
	duplicates = promauto.NewCounter(prometheus.CounterOpts{
		Name: "processor_duplicate_deliveries_total",
		Help: "Redeliveries we skipped because the order was already terminal.",
	})
	processDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "processor_processing_seconds",
		Help:    "Wall-clock time spent processing an order.",
		Buckets: prometheus.DefBuckets,
	})
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("processor exited with error", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn := env("DATABASE_URL", "postgres://conveyor:conveyor@localhost:5432/conveyor?sslmode=disable")
	natsURL := env("NATS_URL", "nats://localhost:4222")
	otlp := env("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	metricsAddr := env("METRICS_ADDR", ":8081")

	shutdownTracing, err := telemetry.Setup(ctx, "processor", otlp)
	if err != nil {
		return err
	}
	defer func() { _ = shutdownTracing(context.Background()) }()

	pg, err := store.NewPostgres(ctx, dsn)
	if err != nil {
		return err
	}
	defer pg.Close()

	b, err := broker.Connect(natsURL, "ORDERS", []string{"orders.*"})
	if err != nil {
		return err
	}
	defer b.Close()

	w := &worker{store: pg, log: log, tracer: otel.Tracer("conveyor/processor")}

	sub, err := b.Subscribe(subjectOrderCreated, durableName, w.handle)
	if err != nil {
		return err
	}
	defer func() { _ = sub.Unsubscribe() }()
	log.Info("processor subscribed", "subject", subjectOrderCreated)

	// A bare /healthz + /metrics endpoint. The worker has no API, but k8s and
	// Prometheus both want an HTTP port to talk to.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("GET /metrics", promhttp.Handler())
	metricsSrv := &http.Server{Addr: metricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server failed", "err", err)
		}
	}()

	<-ctx.Done()
	log.Info("draining")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return metricsSrv.Shutdown(shutdownCtx)
}

type worker struct {
	store  store.Store
	log    *slog.Logger
	tracer trace.Tracer
}

func (w *worker) handle(ctx context.Context, data []byte) error {
	start := time.Now()
	defer func() { processDuration.Observe(time.Since(start).Seconds()) }()

	var evt order.CreatedEvent
	if err := json.Unmarshal(data, &evt); err != nil {
		// A malformed message will never get better on redelivery. Count it,
		// log it, and ACK it (return nil) so it doesn't poison the consumer.
		processed.WithLabelValues("malformed").Inc()
		w.log.Error("undecodable event, dropping", "err", err)
		return nil
	}

	// --- idempotency guard ---
	// If we've already taken this order to a terminal state, a redelivery is a
	// duplicate. Skipping it is the entire reason this handler is safe to retry.
	cur, err := w.store.Get(ctx, evt.OrderID)
	if err == nil && (cur.Status == order.Completed || cur.Status == order.Failed) {
		duplicates.Inc()
		w.log.Info("duplicate delivery skipped", "id", evt.OrderID, "status", cur.Status)
		return nil
	}

	// --- the "work" ---
	// Pretend to do something that takes a bit and occasionally fails, so the
	// traces, the failure metric, and the retry path all have something to show.
	// This span hangs off the consume span (which hangs off the gateway's
	// request span) — that's the full cross-process trace.
	_, span := w.tracer.Start(ctx, "process order")
	outcome := process(evt)
	span.SetAttributes(attribute.String("order.outcome", string(outcome)))
	span.End()

	if err := w.store.SetStatus(ctx, evt.OrderID, outcome); err != nil {
		// Couldn't write the result — let it redeliver and try again.
		w.log.Error("status update failed, will retry", "err", err, "id", evt.OrderID)
		return err
	}

	processed.WithLabelValues(string(outcome)).Inc()
	w.log.Info("order processed", "id", evt.OrderID, "outcome", outcome)
	return nil
}

// process is the stand-in for real business logic. ~150ms of work, with a 5%
// failure rate so the SLO dashboards and alerts aren't permanently green and
// boring.
func process(_ order.CreatedEvent) order.Status {
	time.Sleep(time.Duration(120+rand.Intn(80)) * time.Millisecond)
	if rand.Float64() < 0.05 {
		return order.Failed
	}
	return order.Completed
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
