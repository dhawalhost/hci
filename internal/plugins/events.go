package plugins

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
)

// EventsPath is where a plugin receives events, relative to its base URL.
const EventsPath = "/hci/events"

// Delivery states.
const (
	DeliveryPending   = "pending"
	DeliveryDelivered = "delivered"
	DeliveryFailed    = "failed"
	DeliveryCancelled = "cancelled"
)

// Delivery is one signed POST of one event to one plugin. Its ID is the
// Idempotency-Key and does not change between retries.
type Delivery struct {
	ID            identity.ID
	WorkspaceID   identity.ID
	PluginID      identity.ID
	EventID       identity.ID
	Event         string
	Payload       json.RawMessage
	Status        string
	Attempts      int
	NextAttemptAt time.Time
	CreatedAt     time.Time
}

// DeliveryStore persists deliveries.
type DeliveryStore interface {
	// Subscribed lists enabled plugins of a workspace that listen for event.
	Subscribed(ctx context.Context, ws identity.ID, event string) ([]Plugin, error)
	// Enqueue stores d unless the plugin already has a delivery for d.EventID.
	// It joins the transaction the context is running in, if any.
	Enqueue(ctx context.Context, d Delivery) (bool, error)
	// Claim takes up to limit due deliveries, counts an attempt on each and
	// pushes its next attempt out to now+lease, so a worker that dies mid-call
	// leaves the delivery to be found again.
	Claim(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]Delivery, error)
	// Finish records the outcome of an attempt.
	Finish(ctx context.Context, id identity.ID, status string, next time.Time, httpStatus int, errText string, now time.Time) error
	// Release gives back an attempt that was never made.
	Release(ctx context.Context, id identity.ID, next time.Time) error
	// NextDue says when the earliest pending delivery falls due.
	NextDue(ctx context.Context) (time.Time, bool, error)
}

// Event is something that happened, as the outbox reports it.
type Event struct {
	ID          identity.ID
	WorkspaceID identity.ID
	Type        string
	AggregateID identity.ID
	Payload     json.RawMessage
	At          time.Time
}

// outboxToPlugin maps the outbox's event names to the names plugins see.
var outboxToPlugin = map[string]string{
	"revision.created":             "revision.created",
	"publication.requested":        "publication.requested",
	"publication.delivered":        "publication.published",
	"publication.operation_failed": "publication.failed",
}

// carried lists, per plugin event, the only fields of the outbox payload a
// plugin receives. Anything else (error text, remote addresses, titles) stays
// inside HCI; a plugin that needs more asks the API with its own token.
var carried = map[string][]string{
	"revision.created":      {"asset_id", "revision_id", "sequence", "content_hash"},
	"publication.requested": {"asset_id", "revision_id", "destination_id"},
	"publication.published": {"revision_id", "content_hash", "publication_status", "remote_content_id"},
	"publication.failed":    {"publication_status"},
}

// Envelope is the JSON body of a delivery.
type Envelope struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	WorkspaceID string         `json:"workspace_id"`
	OccurredAt  time.Time      `json:"occurred_at"`
	AggregateID string         `json:"aggregate_id"`
	Data        map[string]any `json:"data"`
}

// BuildEnvelope turns an outbox event into what a plugin receives. ok is false
// for events plugins do not hear about.
func BuildEnvelope(e Event) (env Envelope, ok bool, err error) {
	name, ok := outboxToPlugin[e.Type]
	if !ok {
		return Envelope{}, false, nil
	}
	var all map[string]any
	if len(e.Payload) > 0 {
		if err := json.Unmarshal(e.Payload, &all); err != nil {
			return Envelope{}, false, err
		}
	}
	data := map[string]any{}
	for _, k := range carried[name] {
		if v, present := all[k]; present {
			data[k] = v
		}
	}
	return Envelope{ID: e.ID.String(), Type: name, WorkspaceID: e.WorkspaceID.String(), OccurredAt: e.At.UTC(),
		AggregateID: e.AggregateID.String(), Data: data}, true, nil
}

// Fanout turns outbox events into deliveries, one per enabled plugin that
// listens for the event. It is the sink the worker hands outbox events to, so it
// must be safe to run twice for the same event: Enqueue ignores a repeat.
type Fanout struct {
	Store DeliveryStore
	IDs   *identity.Generator
	Clock func() time.Time
	// Wake tells the dispatcher there is something to send. It must not block.
	Wake func()
}

// Handle queues the event for every plugin that listens for it.
func (f *Fanout) Handle(ctx context.Context, e Event) error {
	env, ok, err := BuildEnvelope(e)
	if err != nil || !ok {
		return err
	}
	ps, err := f.Store.Subscribed(ctx, e.WorkspaceID, env.Type)
	if err != nil || len(ps) == 0 {
		return err
	}
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	now := f.Clock().UTC()
	queued := false
	for _, p := range ps {
		added, err := f.Store.Enqueue(ctx, Delivery{ID: f.IDs.New(), WorkspaceID: e.WorkspaceID, PluginID: p.ID, EventID: e.ID,
			Event: env.Type, Payload: body, Status: DeliveryPending, NextAttemptAt: now, CreatedAt: now})
		if err != nil {
			return err
		}
		queued = queued || added
	}
	if queued && f.Wake != nil {
		f.Wake()
	}
	return nil
}
