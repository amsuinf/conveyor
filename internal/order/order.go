// Package order is the domain. No database, no NATS, no HTTP in here on
// purpose — just the nouns and rules of the business. Everything else in the
// codebase depends on this package; this package depends on nothing.
package order

import (
	"errors"
	"time"
)

type Status string

const (
	// An order starts life as Pending: we've durably accepted it but a worker
	// hasn't actually done the work yet.
	Pending Status = "pending"
	// Terminal states.
	Completed Status = "completed"
	Failed    Status = "failed"
)

type Order struct {
	ID        string    `json:"id"`
	Item      string    `json:"item"`
	Quantity  int       `json:"quantity"`
	Status    Status    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CreatedEvent is what the gateway drops onto the bus once an order is safely
// persisted. It's intentionally small — just enough for the processor to do
// its job and look the rest up if it needs to. Fat events age badly.
type CreatedEvent struct {
	OrderID  string `json:"order_id"`
	Item     string `json:"item"`
	Quantity int    `json:"quantity"`
}

var (
	ErrEmptyItem    = errors.New("item must not be empty")
	ErrBadQuantity  = errors.New("quantity must be between 1 and 1000")
	ErrNotFound     = errors.New("order not found")
)

// Validate guards the invariants we never want in the system, regardless of
// how the request got here. Keep this dumb and total.
func (o Order) Validate() error {
	if o.Item == "" {
		return ErrEmptyItem
	}
	if o.Quantity < 1 || o.Quantity > 1000 {
		return ErrBadQuantity
	}
	return nil
}
