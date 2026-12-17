// Package audit defines append-only audit events.
package audit

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type Event struct {
	ID           identity.ID
	WorkspaceID  identity.ID
	ActorType    string
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   identity.ID
	RequestID    string
	Metadata     json.RawMessage // must never contain content bodies or secrets
	CreatedAt    time.Time
}

// Recorder appends an event inside the caller's transaction.
type Recorder interface {
	Record(ctx context.Context, tx uow.Tx, e Event) error
}
