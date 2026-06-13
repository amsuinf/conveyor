package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/asif/conveyor/internal/order"
	"github.com/asif/conveyor/internal/store"
	"go.opentelemetry.io/otel"
)

func newTestWorker(st store.Store) *worker {
	return &worker{
		store:  st,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		tracer: otel.Tracer("test"), // no provider set -> safe no-op tracer
	}
}

// The whole point of the worker is that processing the same order twice is
// harmless. This is the test I'd point an interviewer at.
func TestHandleIsIdempotent(t *testing.T) {
	st := store.NewMemory()
	ctx := context.Background()
	id := "deadbeef"

	now := time.Now().UTC()
	if err := st.Create(ctx, order.Order{
		ID: id, Item: "widget", Quantity: 1, Status: order.Pending,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(order.CreatedEvent{OrderID: id, Item: "widget", Quantity: 1})
	w := newTestWorker(st)

	// First delivery: order should reach a terminal state.
	if err := w.handle(ctx, payload); err != nil {
		t.Fatalf("first handle: %v", err)
	}
	first, _ := st.Get(ctx, id)
	if first.Status != order.Completed && first.Status != order.Failed {
		t.Fatalf("expected terminal status, got %q", first.Status)
	}

	// Redelivery: must be a no-op, status unchanged.
	if err := w.handle(ctx, payload); err != nil {
		t.Fatalf("redelivery handle: %v", err)
	}
	second, _ := st.Get(ctx, id)
	if second.Status != first.Status {
		t.Fatalf("redelivery changed status from %q to %q", first.Status, second.Status)
	}
}

// A garbage message should be acked (return nil), not retried forever.
func TestHandleDropsMalformed(t *testing.T) {
	w := newTestWorker(store.NewMemory())
	if err := w.handle(context.Background(), []byte("{not json")); err != nil {
		t.Fatalf("malformed payload should be dropped, got err: %v", err)
	}
}
