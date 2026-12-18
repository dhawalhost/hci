// Package postgres implements the persistence ports on PostgreSQL via pgx.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/uow"
)

// pgTx is the concrete transaction handle behind uow.Tx.
type pgTx struct{ tx pgx.Tx }

func (pgTx) IsTx() {}

func unwrap(tx uow.Tx) (pgx.Tx, error) {
	t, ok := tx.(pgTx)
	if !ok || t.tx == nil {
		return nil, errors.New("postgres: foreign or nil transaction handle")
	}
	return t.tx, nil
}

// DB bundles the pool and implements uow.UnitOfWork.
type DB struct{ Pool *pgxpool.Pool }

// Connect opens a pool and verifies connectivity. afterConnect may be nil.
func Connect(ctx context.Context, url string, afterConnect func(context.Context, *pgx.Conn) error) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.AfterConnect = afterConnect
	// Close idle connections before a serverless database suspends (after about
	// five idle minutes) so the next request never reuses a dead one.
	cfg.MaxConnIdleTime = 4 * time.Minute
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &DB{Pool: p}, nil
}

func (d *DB) Close() { d.Pool.Close() }

// Ping backs the readiness probe.
func (d *DB) Ping(ctx context.Context) error { return d.Pool.Ping(ctx) }

// WithinTransaction runs fn in a READ COMMITTED transaction: commit on nil,
// rollback on error or panic.
func (d *DB) WithinTransaction(ctx context.Context, fn func(context.Context, uow.Tx) error) (err error) {
	tx, err := d.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if err = fn(context.WithValue(ctx, txKey{d}, tx), pgTx{tx}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// pgErr extracts a PostgreSQL error, if any.
func pgErr(err error) *pgconn.PgError {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe
	}
	return nil
}

// queryer is satisfied by both *pgxpool.Pool and pgx.Tx.
type queryer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// txKey finds the transaction a context is running in, per database.
type txKey struct{ db *DB }

// read is for queries that take no transaction argument. Inside a transaction
// they must use it: asking the pool for a second connection while holding one
// deadlocks once every connection is held that way.
func (d *DB) read(ctx context.Context) queryer {
	if tx, ok := ctx.Value(txKey{d}).(pgx.Tx); ok {
		return tx
	}
	return d.Pool
}

// q returns the transaction's queryer, or the pool when tx is nil.
func (d *DB) q(tx uow.Tx) (queryer, error) {
	if tx == nil {
		return d.Pool, nil
	}
	return unwrap(tx)
}
