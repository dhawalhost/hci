package content

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type ResolutionAction string

const (
	ResolveMerged    ResolutionAction = "merged"
	ResolveDismissed ResolutionAction = "dismissed"
)

type ResolveConflictCommand struct {
	WorkspaceID identity.ID
	Actor       Actor
	RequestID   string

	ConflictID           identity.ID
	Action               ResolutionAction
	ResolutionRevisionID *identity.ID // required for merged
	Message              string
}

// ResolveConflict closes an open conflict. "merged" requires an existing
// revision that descends from BOTH the candidate and the competing revision,
// i.e. an explicit merge already happened. "dismissed" is an explicit,
// audited decision to accept divergence. Neither creates or changes content.
func (s *Service) ResolveConflict(ctx context.Context, cmd ResolveConflictCommand) (Conflict, error) {
	if cmd.WorkspaceID.IsZero() || cmd.Actor.ID == "" || cmd.Actor.Type == "" {
		return Conflict{}, fmt.Errorf("content: workspace and actor must come from authenticated context")
	}
	if utf8.RuneCountInString(cmd.Message) > s.Limits.MaxMessageRunes {
		return Conflict{}, invalid("message", "too long")
	}
	var status ConflictStatus
	switch cmd.Action {
	case ResolveMerged:
		status = ConflictResolved
		if cmd.ResolutionRevisionID == nil {
			return Conflict{}, invalid("resolution_revision_id", "required when action is merged")
		}
	case ResolveDismissed:
		status = ConflictDismissed
		if cmd.ResolutionRevisionID != nil {
			return Conflict{}, invalid("resolution_revision_id", "not allowed when action is dismissed")
		}
	default:
		return Conflict{}, invalid("action", "must be merged or dismissed")
	}

	var out Conflict
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		c, err := s.Conflicts.Get(ctx, cmd.WorkspaceID, cmd.ConflictID)
		if err != nil {
			return err
		}
		if c.Status != ConflictOpen {
			return ErrConflictNotOpen
		}
		if status == ConflictResolved {
			if c.CompetingRevisionID == nil {
				return fmt.Errorf("%w: conflict has no competing revision; dismiss it instead", ErrResolutionInvalid)
			}
			res := *cmd.ResolutionRevisionID
			ok, err := s.Revisions.ExistsAll(ctx, tx, cmd.WorkspaceID, c.AssetID, []identity.ID{res})
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: resolution revision is not a revision of this asset", ErrResolutionInvalid)
			}
			for name, side := range map[string]identity.ID{"candidate": c.CandidateRevisionID, "competing": *c.CompetingRevisionID} {
				anc, err := s.Revisions.IsAncestor(ctx, tx, cmd.WorkspaceID, c.AssetID, side, res)
				if err != nil {
					return err
				}
				if !anc {
					return fmt.Errorf("%w: resolution revision does not descend from the %s revision", ErrResolutionInvalid, name)
				}
			}
		}
		if err := s.Conflicts.Resolve(ctx, tx, cmd.WorkspaceID, cmd.ConflictID, status, cmd.ResolutionRevisionID, now); err != nil {
			return err
		}
		c.Status, c.ResolutionRevisionID, c.ResolvedAt = status, cmd.ResolutionRevisionID, &now
		out = c
		md := map[string]any{"asset_id": c.AssetID.String(), "action": cmd.Action, "message_present": cmd.Message != ""}
		if cmd.ResolutionRevisionID != nil {
			md["resolution_revision_id"] = cmd.ResolutionRevisionID.String()
		}
		return s.emit(ctx, tx, ac, "conflict."+string(status), "conflict", c.ID, md)
	})
	return out, err
}

type ConflictPage struct {
	Items      []Conflict
	NextCursor string
}

// ListConflicts pages conflicts by ascending ID. status "" lists all.
func (s *Service) ListConflicts(ctx context.Context, ws, assetID identity.ID, status ConflictStatus, cursor string, limit int) (ConflictPage, error) {
	switch status {
	case "", ConflictOpen, ConflictResolved, ConflictDismissed, ConflictUnmergeable:
	default:
		return ConflictPage{}, invalid("status", "unknown conflict status")
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}
	after := ""
	if cursor != "" {
		id, err := identity.Parse(cursor)
		if err != nil {
			return ConflictPage{}, ErrInvalidCursor
		}
		after = id.String()
	}
	if _, err := s.Assets.Get(ctx, ws, assetID); err != nil {
		return ConflictPage{}, err
	}
	items, err := s.Conflicts.List(ctx, ws, assetID, status, after, limit+1)
	if err != nil {
		return ConflictPage{}, err
	}
	p := ConflictPage{Items: items}
	if len(items) > limit {
		p.Items = items[:limit]
		p.NextCursor = items[limit-1].ID.String()
	}
	return p, nil
}

func (s *Service) GetConflict(ctx context.Context, ws, id identity.ID) (Conflict, error) {
	return s.Conflicts.Get(ctx, ws, id)
}
