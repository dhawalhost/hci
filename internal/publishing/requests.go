package publishing

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// A Request asks the owner to publish one revision to one destination. It does
// nothing by itself: a person approves it, and publishes that exact revision.
type Request struct {
	ID            identity.ID
	WorkspaceID   identity.ID
	AssetID       identity.ID
	RevisionID    identity.ID
	DestinationID identity.ID
	Note          string // the requester's own review, shown to the person deciding
	RequestedBy   Actor
	Status        RequestStatus
	DecidedBy     *Actor
	DecidedAt     *time.Time
	CreatedAt     time.Time
}

type RequestStatus string

const (
	RequestPending    RequestStatus = "pending"
	RequestApproved   RequestStatus = "approved"
	RequestRejected   RequestStatus = "rejected"
	RequestSuperseded RequestStatus = "superseded" // a newer request replaced it
)

// MaxNoteRunes bounds the review a requester attaches.
const MaxNoteRunes = 4000

// ActorAgent may ask for publication but never publish.
const ActorAgent = "agent"

var (
	ErrApprovalRequired  = errors.New("publishing: a person must approve this")
	ErrRequestNotFound   = errors.New("publishing: publication request not found")
	ErrRequestNotPending = errors.New("publishing: the request is already decided")
	ErrRequestStale      = errors.New("publishing: the post changed after this request")
)

type RequestCommand struct {
	WorkspaceID   identity.ID
	Actor         Actor
	RequestID     string
	AssetID       identity.ID
	RevisionID    identity.ID
	DestinationID identity.ID
	Note          string
}

// RequestPublication records a request. Asking again for the same revision
// returns the pending request; a newer revision replaces it.
func (s *Service) RequestPublication(ctx context.Context, cmd RequestCommand) (Request, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor); err != nil {
		return Request{}, err
	}
	if cmd.AssetID.IsZero() || cmd.RevisionID.IsZero() || cmd.DestinationID.IsZero() {
		return Request{}, invalid("request", "asset_id, revision_id and destination_id are required")
	}
	if utf8.RuneCountInString(cmd.Note) > MaxNoteRunes {
		return Request{}, invalid("note", "too long")
	}
	var out Request
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		asset, err := s.Assets.GetForUpdate(ctx, tx, cmd.WorkspaceID, cmd.AssetID)
		if err != nil {
			return err
		}
		if ok, err := s.Revisions.ExistsAll(ctx, tx, cmd.WorkspaceID, asset.ID, []identity.ID{cmd.RevisionID}); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: revision %s is not a revision of this asset", content.ErrParentInvalid, cmd.RevisionID)
		}
		if asset.HeadRevisionID == nil || *asset.HeadRevisionID != cmd.RevisionID {
			return ErrRequestStale
		}
		if _, err := s.Store.GetDestination(ctx, tx, cmd.WorkspaceID, cmd.DestinationID); err != nil {
			return err
		}
		if prior, found, err := s.Store.PendingRequest(ctx, tx, cmd.WorkspaceID, cmd.AssetID, cmd.DestinationID); err != nil {
			return err
		} else if found {
			if prior.RevisionID == cmd.RevisionID {
				out = prior
				return nil
			}
			prior.Status, prior.DecidedAt = RequestSuperseded, &now
			if err := s.Store.UpdateRequest(ctx, tx, prior); err != nil {
				return err
			}
		}
		out = Request{ID: s.IDs.New(), WorkspaceID: cmd.WorkspaceID, AssetID: cmd.AssetID, RevisionID: cmd.RevisionID,
			DestinationID: cmd.DestinationID, Note: cmd.Note, RequestedBy: cmd.Actor, Status: RequestPending, CreatedAt: now}
		if err := s.Store.CreateRequest(ctx, tx, out); err != nil {
			return err
		}
		md := map[string]any{
			"asset_id": cmd.AssetID.String(), "revision_id": cmd.RevisionID.String(), "destination_id": cmd.DestinationID.String()}
		if err := s.emit(ctx, tx, ac, "publication.requested", "publication_request", out.ID, md); err != nil {
			return err
		}
		return s.outbox(ctx, tx, ac, "publication_request", out.ID, "publication.requested", md)
	})
	return out, err
}

// DecideRequest approves or rejects a pending request. Approving only records
// the decision; the caller then publishes, and calls Reopen if it could not.
func (s *Service) DecideRequest(ctx context.Context, ws identity.ID, actor Actor, requestID string, id identity.ID, approve bool) (Request, error) {
	if err := checkActor(ws, actor); err != nil {
		return Request{}, err
	}
	if actor.Type != "user" {
		return Request{}, ErrApprovalRequired
	}
	var out Request
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		r, err := s.Store.GetRequest(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		if r.Status != RequestPending {
			return ErrRequestNotPending
		}
		r.Status, r.DecidedBy, r.DecidedAt = RequestRejected, &actor, &now
		action := "publication.request_rejected"
		if approve {
			asset, err := s.Assets.GetForUpdate(ctx, tx, ws, r.AssetID)
			if err != nil {
				return err
			}
			if asset.HeadRevisionID == nil || *asset.HeadRevisionID != r.RevisionID {
				return ErrRequestStale
			}
			r.Status, action = RequestApproved, "publication.request_approved"
		}
		if err := s.Store.UpdateRequest(ctx, tx, r); err != nil {
			return err
		}
		out = r
		return s.emit(ctx, tx, actorCtx{ws, actor, requestID, now}, action, "publication_request", r.ID,
			map[string]any{"revision_id": r.RevisionID.String()})
	})
	return out, err
}

// Reopen puts an approved request back when nothing could be queued for it.
func (s *Service) Reopen(ctx context.Context, ws identity.ID, actor Actor, requestID string, id identity.ID) error {
	return s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		r, err := s.Store.GetRequest(ctx, tx, ws, id)
		if err != nil || r.Status != RequestApproved {
			return err
		}
		// A newer request may have arrived meanwhile; that one stands.
		status := RequestPending
		if _, found, err := s.Store.PendingRequest(ctx, tx, ws, r.AssetID, r.DestinationID); err != nil {
			return err
		} else if found {
			status = RequestSuperseded
		}
		r.Status, r.DecidedBy, r.DecidedAt = status, nil, nil
		if err := s.Store.UpdateRequest(ctx, tx, r); err != nil {
			return err
		}
		return s.emit(ctx, tx, actorCtx{ws, actor, requestID, s.Clock().UTC()}, "publication.request_reopened", "publication_request", r.ID, nil)
	})
}

func (s *Service) GetRequest(ctx context.Context, ws, id identity.ID) (Request, error) {
	return s.Store.GetRequest(ctx, nil, ws, id)
}

// ListRequests returns pending requests first, then recent ones. A zero asset
// means the whole workspace.
func (s *Service) ListRequests(ctx context.Context, ws, assetID identity.ID) ([]Request, error) {
	return s.Store.ListRequests(ctx, ws, assetID)
}
