// Package store is the persistence boundary. The rest of the app talks to the
// Store interface and never imports pgx directly, which means (a) handlers are
// trivially unit-testable against the in-memory fake and (b) if we ever
// outgrow Postgres, only this package changes.
package store

import (
	"context"
	"sync"
	"time"

	"github.com/asif/conveyor/internal/order"
)

type Store interface {
	Create(ctx context.Context, o order.Order) error
	Get(ctx context.Context, id string) (order.Order, error)
	SetStatus(ctx context.Context, id string, s order.Status) error
	// Ping is what readiness probes hang off of.
	Ping(ctx context.Context) error
}

// Memory is a tiny in-memory Store for tests and local runs without a DB.
// Not for production — no durability, obviously — but it makes the unit tests
// hermetic and fast, which matters more than people admit.
type Memory struct {
	mu   sync.RWMutex
	data map[string]order.Order
}

func NewMemory() *Memory {
	return &Memory{data: make(map[string]order.Order)}
}

func (m *Memory) Create(_ context.Context, o order.Order) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[o.ID] = o
	return nil
}

func (m *Memory) Get(_ context.Context, id string) (order.Order, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	o, ok := m.data[id]
	if !ok {
		return order.Order{}, order.ErrNotFound
	}
	return o, nil
}

func (m *Memory) SetStatus(_ context.Context, id string, s order.Status) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.data[id]
	if !ok {
		return order.ErrNotFound
	}
	o.Status = s
	o.UpdatedAt = time.Now().UTC()
	m.data[id] = o
	return nil
}

func (m *Memory) Ping(_ context.Context) error { return nil }
