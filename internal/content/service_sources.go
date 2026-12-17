package content

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type RegisterSourceCommand struct {
	WorkspaceID, AssetID identity.ID
	Actor                Actor
	RequestID            string

	Kind            SourceKind
	Provider        string
	ExternalAccount string
	ExternalID      string
	Location        string
	Authority       AuthorityMode
	WriteEnabled    bool // explicit grant; default false
}

func validateSourceFields(kind SourceKind, provider, account, extID, location string, auth AuthorityMode, write bool) error {
	switch kind {
	case SourceGit, SourceNative, SourceCMS:
	default:
		return invalid("kind", "must be git, native or cms")
	}
	for name, v := range map[string]string{"provider": provider, "external_account": account, "external_id": extID} {
		if v == "" || utf8.RuneCountInString(v) > 200 {
			return invalid(name, "required, at most 200 characters")
		}
	}
	if utf8.RuneCountInString(location) > 2000 {
		return invalid("location", "too long")
	}
	switch auth {
	case AuthorityShared, AuthorityReadOnly:
	default:
		return invalid("authority", "must be shared or read_only")
	}
	if auth == AuthorityReadOnly && write {
		return invalid("write_enabled", "a read_only source cannot hold a write grant")
	}
	return nil
}

// RegisterSource binds an external origin to an asset. Writes stay disabled
// unless explicitly granted.
func (s *Service) RegisterSource(ctx context.Context, cmd RegisterSourceCommand) (Source, error) {
	if cmd.WorkspaceID.IsZero() || cmd.Actor.ID == "" {
		return Source{}, fmt.Errorf("content: workspace and actor must come from authenticated context")
	}
	if cmd.Authority == "" {
		cmd.Authority = AuthorityShared
	}
	if err := validateSourceFields(cmd.Kind, cmd.Provider, cmd.ExternalAccount, cmd.ExternalID, cmd.Location, cmd.Authority, cmd.WriteEnabled); err != nil {
		return Source{}, err
	}
	var out Source
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		if _, err := s.Assets.GetForUpdate(ctx, tx, cmd.WorkspaceID, cmd.AssetID); err != nil {
			return err
		}
		out = Source{
			ID: s.IDs.New(), WorkspaceID: cmd.WorkspaceID, AssetID: cmd.AssetID, Kind: cmd.Kind, Provider: cmd.Provider,
			ExternalAccount: cmd.ExternalAccount, ExternalID: cmd.ExternalID, Location: cmd.Location,
			Authority: cmd.Authority, WriteEnabled: cmd.WriteEnabled, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.Sources.Create(ctx, tx, out); err != nil {
			return err
		}
		return s.emit(ctx, tx, ac, "source.registered", "source", out.ID, map[string]any{
			"asset_id": cmd.AssetID.String(), "kind": cmd.Kind, "provider": cmd.Provider,
			"authority": cmd.Authority, "write_enabled": cmd.WriteEnabled,
		})
	})
	return out, err
}

type UpdateSourceCommand struct {
	WorkspaceID, SourceID identity.ID
	Actor                 Actor
	RequestID             string

	Location     *string
	Authority    *AuthorityMode
	WriteEnabled *bool
}

// UpdateSource changes location, authority or the write grant. Authority and
// grant changes are audited as their own events (spec invariant 13).
func (s *Service) UpdateSource(ctx context.Context, cmd UpdateSourceCommand) (Source, error) {
	if cmd.WorkspaceID.IsZero() || cmd.Actor.ID == "" {
		return Source{}, fmt.Errorf("content: workspace and actor must come from authenticated context")
	}
	var out Source
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		before, err := s.Sources.Get(ctx, tx, cmd.WorkspaceID, cmd.SourceID)
		if err != nil {
			return err
		}
		// Lock the asset so a grant change is ordered against in-flight proposals.
		if _, err := s.Assets.GetForUpdate(ctx, tx, cmd.WorkspaceID, before.AssetID); err != nil {
			return err
		}
		after := before
		if cmd.Location != nil {
			after.Location = *cmd.Location
		}
		if cmd.Authority != nil {
			after.Authority = *cmd.Authority
		}
		if cmd.WriteEnabled != nil {
			after.WriteEnabled = *cmd.WriteEnabled
		}
		if err := validateSourceFields(after.Kind, after.Provider, after.ExternalAccount, after.ExternalID,
			after.Location, after.Authority, after.WriteEnabled); err != nil {
			return err
		}
		after.UpdatedAt = now
		if err := s.Sources.Update(ctx, tx, after); err != nil {
			return err
		}
		md := func(extra map[string]any) map[string]any {
			extra["asset_id"] = before.AssetID.String()
			return extra
		}
		if before.Authority != after.Authority {
			if err := s.emit(ctx, tx, ac, "source.authority_changed", "source", after.ID,
				md(map[string]any{"from": before.Authority, "to": after.Authority})); err != nil {
				return err
			}
		}
		if before.WriteEnabled != after.WriteEnabled {
			if err := s.emit(ctx, tx, ac, "source.write_grant_changed", "source", after.ID,
				md(map[string]any{"from": before.WriteEnabled, "to": after.WriteEnabled})); err != nil {
				return err
			}
		}
		if before.Location != after.Location {
			if err := s.emit(ctx, tx, ac, "source.location_changed", "source", after.ID, md(map[string]any{})); err != nil {
				return err
			}
		}
		out = after
		return nil
	})
	return out, err
}

func (s *Service) ListSources(ctx context.Context, ws, assetID identity.ID) ([]Source, error) {
	if _, err := s.Assets.Get(ctx, ws, assetID); err != nil {
		return nil, err
	}
	return s.Sources.ListByAsset(ctx, ws, assetID)
}
