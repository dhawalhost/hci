// Package idempotency defines the durable request-replay store.
package idempotency

import (
	"context"
	"errors"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// ErrKeyReused: same key, different request hash.
var ErrKeyReused = errors.New("idempotency key reused with a different request")

// DefaultTTL is how long synchronous-command records are retained.
const DefaultTTL = 24 * time.Hour

type Record struct {
	ID             identity.ID
	WorkspaceID    identity.ID
	ActorID        string
	Key            string
	RequestHash    string
	ResponseStatus int
	ResponseBody   []byte
	ResourceID     *identity.ID
	ExpiresAt      time.Time
}

// Store is used inside the transaction that performs the command, so the
// record commits atomically with the effects it describes.
type Store interface {
	// Begin claims (workspace, actor, key). If the key is already claimed by a
	// committed request it returns that record with claimed=false. Concurrent
	// callers with the same key block until the first transaction finishes.
	Begin(ctx context.Context, tx uow.Tx, rec Record, now time.Time) (existing Record, claimed bool, err error)
	// Complete stores the response for a record claimed in this transaction.
	Complete(ctx context.Context, tx uow.Tx, workspaceID, id identity.ID, status int, body []byte, resourceID identity.ID) error
}
