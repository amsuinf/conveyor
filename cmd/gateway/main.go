// gateway is the front door. It takes an order over HTTP, writes it down,
// puts an event on the bus, and gets out of the way. It deliberately does NOT
// do the processing itself — that's the processor's job, running async. The
// whole point of this project is that those two things are decoupled.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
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
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const subjectOrderCreated = "orders.created"

var (
	ordersReceived = promauto.NewCounter(prometheus.CounterOpts{
		Name: "gateway_orders_received_total",
		Help: "Orders accepted by the gateway.",
	})
	ordersRejected = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_orders_rejected_total",
		Help: "Orders rejected, by reason.",
	}, []string{"reason"})

	// HTTP-level metrics. The Argo Rollouts canary analysis queries these to
	// decide whether a new version is healthy enough to keep rolling out, so
	// the labels here are effectively part of the deployment contract.
	httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_http_requests_total",
		Help: "HTTP requests, by status code and method.",
	}, []string{"code", "method"})
	httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_http_request_duration_seconds",
		Help:    "HTTP request latency.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method"})
)

type server struct {
	store  store.Store
	broker *broker.Broker
	log    *slog.Logger
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := run(log); err != nil {
		log.Error("gateway exited with error", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// --- config (env, with sane local defaults) ---
	addr := env("LISTEN_ADDR", ":8080")
	dsn := env("DATABASE_URL", "postgres://conveyor:conveyor@localhost:5432/conveyor?sslmode=disable")
	natsURL := env("NATS_URL", "nats://localhost:4222")
	otlp := env("OTEL_EXPORTER_OTLP_ENDPOINT", "") // empty = don't export

	shutdownTracing, err := telemetry.Setup(ctx, "gateway", otlp)
	if err != nil {
		return err
	}
	defer func() { _ = shutdownTracing(context.Background()) }()

	pg, err := store.NewPostgres(ctx, dsn)
	if err != nil {
		return err
	}
	defer pg.Close()
	if err := pg.Migrate(ctx); err != nil {
		return err
	}

	b, err := broker.Connect(natsURL, "ORDERS", []string{"orders.*"})
	if err != nil {
		return err
	}
	defer b.Close()

	srv := &server{store: pg, broker: b, log: log}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", srv.createOrder)
	mux.HandleFunc("GET /orders/{id}", srv.getOrder)
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /readyz", srv.ready)
	mux.Handle("GET /metrics", promhttp.Handler())

	// Stack the middleware: Prometheus counters/histogram on the outside (so
	// they see the final status code), then otelhttp for tracing, then the mux.
	// otelhttp gives every request a server span without us threading
	// instrumentation through each handler.
	var handler http.Handler = otelhttp.NewHandler(mux, "http")
	handler = promhttp.InstrumentHandlerDuration(httpDuration, handler)
	handler = promhttp.InstrumentHandlerCounter(httpRequests, handler)

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Info("gateway listening", "addr", addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server failed", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	// Give in-flight requests a moment; k8s already stopped routing to us.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpServer.Shutdown(shutdownCtx)
}

type createRequest struct {
	Item     string `json:"item"`
	Quantity int    `json:"quantity"`
}

func (s *server) createOrder(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		ordersRejected.WithLabelValues("bad_json").Inc()
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	now := time.Now().UTC()
	o := order.Order{
		ID:        newID(),
		Item:      req.Item,
		Quantity:  req.Quantity,
		Status:    order.Pending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := o.Validate(); err != nil {
		ordersRejected.WithLabelValues("validation").Inc()
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// Persist BEFORE publishing. If we published first and then the DB write
	// failed, the processor could go looking for an order that doesn't exist.
	// Write-then-publish means the worst case is an orphaned row we can retry,
	// not a phantom event. (A proper outbox pattern would close even that gap;
	// noted in docs/decisions.md as a known trade-off.)
	if err := s.store.Create(r.Context(), o); err != nil {
		s.log.Error("persist order failed", "err", err, "id", o.ID)
		writeErr(w, http.StatusInternalServerError, "could not save order")
		return
	}

	evt := order.CreatedEvent{OrderID: o.ID, Item: o.Item, Quantity: o.Quantity}
	payload, _ := json.Marshal(evt)
	if err := s.broker.Publish(r.Context(), subjectOrderCreated, payload); err != nil {
		// The order is saved but the event didn't go out. Surface it; a real
		// system's outbox relay would sweep this up. For now, 500 so the caller
		// knows to retry.
		s.log.Error("publish event failed", "err", err, "id", o.ID)
		writeErr(w, http.StatusInternalServerError, "order saved but not queued")
		return
	}

	ordersReceived.Inc()
	// 202, not 201: we've accepted the order but it isn't processed yet.
	// Returning 201 "Created" would overstate what's actually happened.
	writeJSON(w, http.StatusAccepted, o)
}

func (s *server) getOrder(w http.ResponseWriter, r *http.Request) {
	o, err := s.store.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, order.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "no such order")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "lookup failed")
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func health(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	// Readiness means "can I actually do my job": DB reachable AND bus connected.
	if err := s.store.Ping(r.Context()); err != nil || !s.broker.Ping() {
		writeErr(w, http.StatusServiceUnavailable, "dependencies not ready")
		return
	}
	_, _ = w.Write([]byte("ready"))
}

// --- tiny helpers ---

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
