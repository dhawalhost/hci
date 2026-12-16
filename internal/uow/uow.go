// Package uow defines the transaction abstraction shared by application
// services and persistence adapters. It deliberately exposes no SQL types.
package uow

import "context"

// Tx is an opaque transaction handle. Only the persistence adapter that
// created it can interpret it.
type Tx interface {
	IsTx()
}

// UnitOfWork runs fn inside one transaction: commit on nil, rollback on error
// or panic.
type UnitOfWork interface {
	WithinTransaction(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error
}
