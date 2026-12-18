package publishing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// Service implements publication commands. All state changes of one command
// (operation row, publication status, outbox event, audit event) share one transaction.
type Service struct {
	UoW       uow.UnitOfWork
	Store     Store
	Assets    content.AssetRepository
	Revisions content.RevisionRepository
	Audit     audit.Recorder
	Adapters  Registry
	Dynamic   Dynamic // adapters that plugins provide; optional
	IDs       *identity.Generator
	Clock     func() time.Time

	// OnEnqueue, if set, runs after a new operation is committed. It tells a
	// sleeping worker to look now; it must not block.
	OnEnqueue func()
}

type actorCtx struct {
	ws        identity.ID
	actor     Actor
	requestID string
	now       time.Time
}

func (s *Service) emit(ctx context.Context, tx uow.Tx, a actorCtx, action, rtype string, rid identity.ID, md map[string]any) error {
	b, err := json.Marshal(md)
	if err != nil {
		return err
	}
	return s.Audit.Record(ctx, tx, audit.Event{ID: s.IDs.New(), WorkspaceID: a.ws, ActorType: a.actor.Type, ActorID: a.actor.ID,
		Action: action, ResourceType: rtype, ResourceID: rid, RequestID: a.requestID, Metadata: b, CreatedAt: a.now})
}

func (s *Service) outbox(ctx context.Context, tx uow.Tx, a actorCtx, aggType string, aggID identity.ID, event string, payload map[string]any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.Store.InsertOutbox(ctx, tx, OutboxEvent{ID: s.IDs.New(), WorkspaceID: a.ws, AggregateType: aggType, AggregateID: aggID,
		EventType: event, Payload: b, AvailableAt: a.now, CreatedAt: a.now})
}

func invalid(field, reason string) error {
	return &content.ValidationError{Code: "validation_failed", Field: field, Reason: reason}
}

func checkActor(ws identity.ID, a Actor) error {
	if ws.IsZero() || a.ID == "" || a.Type == "" {
		return errors.New("publishing: workspace and actor must come from authenticated context")
	}
	return nil
}

// ---- destinations --------------------------------------------------------

var kindRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type RegisterDestinationCommand struct {
	WorkspaceID identity.ID
	Actor       Actor
	RequestID   string
	Kind        string
	AccountID   string
	ConfigRef   string // secret-manager reference, never a credential
}

func (s *Service) RegisterDestination(ctx context.Context, cmd RegisterDestinationCommand) (Destination, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor); err != nil {
		return Destination{}, err
	}
	if !kindRe.MatchString(cmd.Kind) {
		return Destination{}, invalid("kind", "must match ^[a-z][a-z0-9_]{0,63}$")
	}
	if cmd.AccountID == "" || utf8.RuneCountInString(cmd.AccountID) > 200 {
		return Destination{}, invalid("account_id", "required, at most 200 characters")
	}
	if utf8.RuneCountInString(cmd.ConfigRef) > 500 {
		return Destination{}, invalid("config_ref", "too long")
	}
	ad, ok, err := lookup(ctx, s.Adapters, s.Dynamic, cmd.WorkspaceID, cmd.Kind)
	if err != nil {
		return Destination{}, fmt.Errorf("find adapter: %w", err)
	}
	if !ok {
		return Destination{}, ErrUnknownKind
	}
	if v, ok := ad.(ConfigValidator); ok {
		if err := v.ValidateConfig(cmd.ConfigRef); err != nil {
			return Destination{}, invalid("config_ref", err.Error())
		}
	}
	caps, err := ad.Capabilities(ctx)
	if err != nil {
		return Destination{}, fmt.Errorf("read adapter capabilities: %w", err)
	}
	capJSON, _ := json.Marshal(caps)
	now := s.Clock().UTC()
	d := Destination{ID: s.IDs.New(), WorkspaceID: cmd.WorkspaceID, Kind: cmd.Kind, AccountID: cmd.AccountID,
		ConfigRef: cmd.ConfigRef, Capabilities: capJSON, CreatedAt: now}
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := s.Store.CreateDestination(ctx, tx, d); err != nil {
			return err
		}
		return s.emit(ctx, tx, actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}, "destination.registered", "destination", d.ID,
			map[string]any{"kind": d.Kind, "account_id": d.AccountID})
	})
	return d, err
}

// SetDestinationKey records that a destination's key was stored, replaced or
// removed. ref is a secret reference, never a credential.
func (s *Service) SetDestinationKey(ctx context.Context, ws identity.ID, actor Actor, requestID string, id identity.ID, ref string) error {
	if err := checkActor(ws, actor); err != nil {
		return err
	}
	return s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		d, err := s.Store.GetDestination(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		ad, found, err := lookup(ctx, s.Adapters, s.Dynamic, ws, d.Kind)
		if err != nil {
			return fmt.Errorf("find adapter: %w", err)
		}
		if v, ok := ad.(ConfigValidator); found && ok && ref != "" {
			if err := v.ValidateConfig(ref); err != nil {
				return invalid("config_ref", err.Error())
			}
		}
		if err := s.Store.SetDestinationRef(ctx, tx, ws, id, ref); err != nil {
			return err
		}
		return s.emit(ctx, tx, actorCtx{ws, actor, requestID, s.Clock().UTC()}, "destination.key_changed", "destination", id,
			map[string]any{"configured": ref != ""})
	})
}

func (s *Service) ListDestinations(ctx context.Context, ws identity.ID) ([]Destination, error) {
	return s.Store.ListDestinations(ctx, ws)
}

// ---- publications --------------------------------------------------------

type CreatePublicationCommand struct {
	WorkspaceID   identity.ID
	Actor         Actor
	RequestID     string
	AssetID       identity.ID
	DestinationID identity.ID
	CanonicalURL  string // optional; absolute HTTPS URL of the original
}

// CreatePublication binds an asset to a destination (one per asset/destination).
func (s *Service) CreatePublication(ctx context.Context, cmd CreatePublicationCommand) (Publication, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor); err != nil {
		return Publication{}, err
	}
	if cmd.DestinationID.IsZero() {
		return Publication{}, invalid("destination_id", "required")
	}
	if c := cmd.CanonicalURL; c != "" {
		u, err := url.Parse(c)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || len(c) > 2000 {
			return Publication{}, invalid("canonical_url", "must be an absolute https URL without credentials or fragment")
		}
	}
	now := s.Clock().UTC()
	p := Publication{ID: s.IDs.New(), WorkspaceID: cmd.WorkspaceID, AssetID: cmd.AssetID, DestinationID: cmd.DestinationID,
		RequestedCanonical: cmd.CanonicalURL, Status: StatusNotPublished, CreatedAt: now, UpdatedAt: now}
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if _, err := s.Assets.GetForUpdate(ctx, tx, cmd.WorkspaceID, cmd.AssetID); err != nil {
			return err
		}
		dest, err := s.Store.GetDestination(ctx, tx, cmd.WorkspaceID, cmd.DestinationID)
		if err != nil {
			return err
		}
		var caps Capabilities
		_ = json.Unmarshal(dest.Capabilities, &caps)
		if cmd.CanonicalURL != "" && !caps.CanonicalURL {
			return ErrCapability
		}
		if err := s.Store.CreatePublication(ctx, tx, p); err != nil {
			return err
		}
		return s.emit(ctx, tx, actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}, "publication.created", "publication", p.ID,
			map[string]any{"asset_id": cmd.AssetID.String(), "destination_id": cmd.DestinationID.String()})
	})
	return p, err
}

func (s *Service) ListPublications(ctx context.Context, ws, assetID identity.ID) ([]Publication, error) {
	if _, err := s.Assets.Get(ctx, ws, assetID); err != nil {
		return nil, err
	}
	return s.Store.ListPublications(ctx, ws, assetID)
}

func (s *Service) GetPublication(ctx context.Context, ws, id identity.ID) (Publication, error) {
	return s.Store.GetPublication(ctx, nil, ws, id, false)
}

func (s *Service) GetOperation(ctx context.Context, ws, id identity.ID) (Operation, error) {
	return s.Store.GetOperation(ctx, nil, ws, id)
}

// ---- operations ----------------------------------------------------------

type EnqueueCommand struct {
	WorkspaceID       identity.ID
	Actor             Actor
	RequestID         string
	IdempotencyKey    string
	PublicationID     identity.ID
	Type              OperationType
	DesiredRevisionID *identity.ID // required for create/update; never inferred from the head
	OverwriteRemote   bool         // update only: ignore remote drift
	Draft             bool         // create and update only: do not make it public
}

type EnqueueResult struct {
	Operation Operation
	Replayed  bool
}

func requestHash(cmd EnqueueCommand) string {
	d := ""
	if cmd.DesiredRevisionID != nil {
		d = cmd.DesiredRevisionID.String()
	}
	m := map[string]any{"pub": cmd.PublicationID, "type": cmd.Type, "desired": d, "overwrite": cmd.OverwriteRemote}
	if cmd.Draft { // omitted when false so earlier keys still replay
		m["draft"] = true
	}
	b, _ := json.Marshal(m)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// EnqueueOperation records a publish/update/delete/reconcile request. The
// operation row is the durable idempotency record (kept indefinitely), so a
// retried request never creates a second logical operation.
func (s *Service) EnqueueOperation(ctx context.Context, cmd EnqueueCommand) (EnqueueResult, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor); err != nil {
		return EnqueueResult{}, err
	}
	if cmd.Actor.Type == ActorAgent {
		return EnqueueResult{}, ErrApprovalRequired
	}
	if l := len(cmd.IdempotencyKey); l < 8 || l > 128 {
		return EnqueueResult{}, invalid("Idempotency-Key", "required, 8-128 characters")
	}
	switch cmd.Type {
	case OpCreate, OpUpdate, OpDelete, OpReconcile:
	default:
		return EnqueueResult{}, invalid("type", "must be create, update, delete or reconcile")
	}
	if (cmd.Type == OpCreate || cmd.Type == OpUpdate) && cmd.DesiredRevisionID == nil {
		return EnqueueResult{}, invalid("desired_revision_id", "required for create and update")
	}
	if cmd.OverwriteRemote && cmd.Type != OpUpdate {
		return EnqueueResult{}, invalid("overwrite_remote", "only valid for update")
	}
	if cmd.Draft && cmd.Type != OpCreate && cmd.Type != OpUpdate {
		return EnqueueResult{}, invalid("draft", "only valid for create and update")
	}
	if cmd.Draft && cmd.OverwriteRemote { // would unpublish an article someone made public
		return EnqueueResult{}, invalid("draft", "cannot be combined with overwrite_remote")
	}
	reqHash := requestHash(cmd)
	var res EnqueueResult
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		// The publication row lock serialises operations on one publication.
		pub, err := s.Store.GetPublication(ctx, tx, cmd.WorkspaceID, cmd.PublicationID, true)
		if err != nil {
			return err
		}
		if prior, found, err := s.Store.GetOperationByKey(ctx, tx, cmd.WorkspaceID, cmd.IdempotencyKey); err != nil {
			return err
		} else if found {
			if prior.RequestHash != reqHash {
				return idempotency.ErrKeyReused
			}
			res = EnqueueResult{Operation: prior, Replayed: true}
			return nil
		}
		if active, found, err := s.Store.GetActiveOperation(ctx, tx, cmd.WorkspaceID, pub.ID); err != nil {
			return err
		} else if found {
			return &OperationInProgressError{OperationID: active.ID}
		}
		dest, err := s.Store.GetDestination(ctx, tx, cmd.WorkspaceID, pub.DestinationID)
		if err != nil {
			return err
		}
		var caps Capabilities
		_ = json.Unmarshal(dest.Capabilities, &caps)

		if cmd.Draft && !caps.Draft {
			return ErrCapability
		}
		hasRemote := pub.RemoteContentID != ""
		switch cmd.Type {
		case OpCreate:
			if hasRemote || pub.Status == StatusPublishing || pub.Status == StatusUnknown {
				return fmt.Errorf("%w: create needs a publication with no remote object and no unresolved attempt (status %s)", ErrStateInvalid, pub.Status)
			}
		case OpUpdate:
			if !hasRemote {
				return fmt.Errorf("%w: update needs a published object", ErrStateInvalid)
			}
			if !caps.Update {
				return ErrCapability
			}
			if cmd.Draft && !pub.Draft {
				return fmt.Errorf("%w: a published object cannot become a draft; delete unpublishes it", ErrStateInvalid)
			}
		case OpDelete:
			if !hasRemote {
				return fmt.Errorf("%w: nothing to delete", ErrStateInvalid)
			}
			if !caps.Delete {
				return ErrCapability
			}
		case OpReconcile:
			if !hasRemote {
				return fmt.Errorf("%w: nothing to reconcile", ErrStateInvalid)
			}
		}
		// Desired revision: explicit for create/update; delete/reconcile target what is delivered.
		var desired identity.ID
		if cmd.DesiredRevisionID != nil {
			desired = *cmd.DesiredRevisionID
			if ok, err := s.Revisions.ExistsAll(ctx, tx, cmd.WorkspaceID, pub.AssetID, []identity.ID{desired}); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("%w: revision %s is not a revision of this asset", content.ErrParentInvalid, desired)
			}
		} else if pub.DeliveredRevisionID != nil {
			desired = *pub.DeliveredRevisionID
		} else {
			asset, err := s.Assets.Get(ctx, cmd.WorkspaceID, pub.AssetID)
			if err != nil {
				return err
			}
			if asset.HeadRevisionID == nil {
				return fmt.Errorf("%w: asset has no head revision", ErrStateInvalid)
			}
			desired = *asset.HeadRevisionID
		}
		op := Operation{ID: s.IDs.New(), WorkspaceID: cmd.WorkspaceID, PublicationID: pub.ID, AssetID: pub.AssetID, Type: cmd.Type,
			DesiredRevisionID: desired, OverwriteRemote: cmd.OverwriteRemote, Draft: cmd.Draft, IdempotencyKey: cmd.IdempotencyKey, RequestHash: reqHash,
			Status: OpQueued, NextAttemptAt: &now, Actor: cmd.Actor, RequestID: cmd.RequestID, CreatedAt: now, UpdatedAt: now}
		if err := s.Store.CreateOperation(ctx, tx, op); err != nil {
			return err
		}
		if cmd.Type == OpCreate {
			pub.Status, pub.UpdatedAt = StatusPublishing, now
			if err := s.Store.UpdatePublication(ctx, tx, pub); err != nil {
				return err
			}
		}
		md := map[string]any{"operation_id": op.ID.String(), "publication_id": pub.ID.String(), "type": op.Type, "desired_revision_id": desired.String(), "draft": op.Draft}
		if err := s.outbox(ctx, tx, ac, "publication_operation", op.ID, "publication.operation.enqueued", md); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, ac, "publication.operation_enqueued", "publication", pub.ID, md); err != nil {
			return err
		}
		res = EnqueueResult{Operation: op}
		return nil
	})
	if err != nil {
		return EnqueueResult{}, err
	}
	if s.OnEnqueue != nil && !res.Replayed {
		s.OnEnqueue()
	}
	return res, nil
}
