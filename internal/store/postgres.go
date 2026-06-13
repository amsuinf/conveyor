package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/asif/conveyor/internal/order"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Postgres is the real Store. I'm using pgxpool rather than database/sql
// because pgx's native interface is faster and gives us proper context
// cancellation on the wire, which we want when a request times out.
type Postgres struct {
	pool *pgxpool.Pool
}

func NewPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	return &Postgres{pool: pool}, nil
}

func (p *Postgres) Close() { p.pool.Close() }

// Migrate creates the schema if it isn't there yet. For a real system I'd
// reach for golang-migrate and version these properly; for one table,
// idempotent CREATE TABLE IF NOT EXISTS earns its keep and keeps the demo
// to a single binary. Calling this out so nobody thinks it's an oversight.
func (p *Postgres) Migrate(ctx context.Context) error {
	const ddl = `
CREATE TABLE IF NOT EXISTS orders (
    id          TEXT PRIMARY KEY,
    item        TEXT NOT NULL,
    quantity    INTEGER NOT NULL,
    status      TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL
);`
	_, err := p.pool.Exec(ctx, ddl)
	return err
}

func (p *Postgres) Create(ctx context.Context, o order.Order) error {
	_, err := p.pool.Exec(ctx,
		`INSERT INTO orders (id, item, quantity, status, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		o.ID, o.Item, o.Quantity, o.Status, o.CreatedAt, o.UpdatedAt)
	return err
}

func (p *Postgres) Get(ctx context.Context, id string) (order.Order, error) {
	var o order.Order
	err := p.pool.QueryRow(ctx,
		`SELECT id, item, quantity, status, created_at, updated_at
		 FROM orders WHERE id = $1`, id).
		Scan(&o.ID, &o.Item, &o.Quantity, &o.Status, &o.CreatedAt, &o.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return order.Order{}, order.ErrNotFound
	}
	return o, err
}

func (p *Postgres) SetStatus(ctx context.Context, id string, s order.Status) error {
	tag, err := p.pool.Exec(ctx,
		`UPDATE orders SET status = $1, updated_at = now() WHERE id = $2`, s, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return order.ErrNotFound
	}
	return nil
}

func (p *Postgres) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }
