package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// Status of an installed plugin.
type Status string

const (
	// StatusPending: installed, or asking for more than the owner allowed. Inert.
	StatusPending Status = "pending"
	// StatusEnabled: the owner approved every scope it asks for.
	StatusEnabled Status = "enabled"
	// StatusDisabled: the owner turned it off.
	StatusDisabled Status = "disabled"
)

// ManifestPath is where a plugin publishes its manifest, relative to its base URL.
const ManifestPath = "/.well-known/hci-plugin.json"

var (
	ErrNotFound       = errors.New("plugin not found")
	ErrExists         = errors.New("a plugin with this name or destination kind is already installed")
	ErrForbidden      = errors.New("only the owner may manage plugins")
	ErrScopeNotAsked  = errors.New("the plugin did not ask for one of those scopes")
	ErrNeedsApproval  = errors.New("the plugin asks for scopes the owner has not approved")
	ErrNameChanged    = errors.New("the manifest at this address belongs to a different plugin")
	ErrKindChanged    = errors.New("a plugin may not change its destination kind; remove it and install it again")
	ErrBaseURLInvalid = errors.New("plugin address is not valid")
)

// Plugin is an installed plugin.
type Plugin struct {
	ID              identity.ID
	WorkspaceID     identity.ID
	Name            string
	Version         string
	BaseURL         string
	Manifest        json.RawMessage
	RequestedScopes []string
	ApprovedScopes  []string
	Status          Status
	DestinationKind string
	// SecretRef points at the signing secret in the secret store.
	SecretRef       string
	InstalledByType string
	InstalledByID   string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Store persists plugins. Every method is scoped to one workspace.
type Store interface {
	Create(ctx context.Context, tx uow.Tx, p Plugin) error
	Get(ctx context.Context, tx uow.Tx, ws, id identity.ID) (Plugin, error)
	List(ctx context.Context, ws identity.ID) ([]Plugin, error)
	Update(ctx context.Context, tx uow.Tx, p Plugin) error
	Delete(ctx context.Context, tx uow.Tx, ws, id identity.ID) error
}

// Actor is who asked. Plugins are managed by people, never by agents or services.
type Actor struct{ Type, ID string }

// Service installs and manages plugins.
type Service struct {
	UoW   uow.UnitOfWork
	Store Store
	Audit audit.Recorder
	HTTP  *Client
	IDs   *identity.Generator
	Clock func() time.Time
}

func (s *Service) guard(a Actor) error {
	if a.Type != "user" {
		return ErrForbidden
	}
	return nil
}

func (s *Service) emit(ctx context.Context, tx uow.Tx, ws identity.ID, a Actor, action string, p Plugin, md map[string]any) error {
	md["name"] = p.Name
	md["version"] = p.Version
	b, err := json.Marshal(md)
	if err != nil {
		return err
	}
	return s.Audit.Record(ctx, tx, audit.Event{ID: s.IDs.New(), WorkspaceID: ws, ActorType: a.Type, ActorID: a.ID,
		Action: action, ResourceType: "plugin", ResourceID: p.ID, Metadata: b, CreatedAt: s.Clock().UTC()})
}

// fetch reads and checks the manifest a base URL publishes.
func (s *Service) fetch(ctx context.Context, baseURL string) (Manifest, []byte, string, error) {
	base := strings.TrimRight(baseURL, "/")
	u, err := s.HTTP.CheckURL(base)
	if err != nil {
		return Manifest{}, nil, "", errors.Join(ErrBaseURLInvalid, err)
	}
	base = u.String()
	raw, err := s.HTTP.GetLimited(ctx, base+ManifestPath, MaxManifestBytes)
	if err != nil {
		return Manifest{}, nil, "", err
	}
	m, err := ParseManifest(raw)
	return m, raw, strings.TrimRight(base, "/"), err
}

// Install reads the manifest at baseURL and records the plugin as pending. It
// is inert until the owner approves it.
func (s *Service) Install(ctx context.Context, ws identity.ID, a Actor, baseURL string) (Plugin, error) {
	if err := s.guard(a); err != nil {
		return Plugin{}, err
	}
	m, raw, base, err := s.fetch(ctx, baseURL)
	if err != nil {
		return Plugin{}, err
	}
	now := s.Clock().UTC()
	p := Plugin{ID: s.IDs.New(), WorkspaceID: ws, Name: m.Name, Version: m.Version, BaseURL: base, Manifest: raw,
		RequestedScopes: nonNil(m.Scopes), ApprovedScopes: []string{}, Status: StatusPending,
		InstalledByType: a.Type, InstalledByID: a.ID, CreatedAt: now, UpdatedAt: now}
	if m.Destination != nil {
		p.DestinationKind = m.Destination.Kind
	}
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := s.Store.Create(ctx, tx, p); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.installed", p, map[string]any{"requested_scopes": p.RequestedScopes, "provides": m.Provides})
	})
	return p, err
}

// Approve enables a pending plugin with the scopes the owner allows. The scopes
// must be among those it asked for, and must cover all of them: a plugin that
// cannot do what it said is not half-enabled.
func (s *Service) Approve(ctx context.Context, ws identity.ID, a Actor, id identity.ID, scopes []string) (Plugin, error) {
	if err := s.guard(a); err != nil {
		return Plugin{}, err
	}
	var out Plugin
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		p, err := s.Store.Get(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		if len(Added(p.RequestedScopes, scopes)) > 0 {
			return ErrScopeNotAsked
		}
		if len(Added(scopes, p.RequestedScopes)) > 0 {
			return ErrNeedsApproval
		}
		p.ApprovedScopes, p.Status, p.UpdatedAt = sorted(scopes), StatusEnabled, s.Clock().UTC()
		if err := s.Store.Update(ctx, tx, p); err != nil {
			return err
		}
		out = p
		return s.emit(ctx, tx, ws, a, "plugin.approved", p, map[string]any{"scopes": p.ApprovedScopes})
	})
	return out, err
}

// SetEnabled turns an approved plugin on or off.
func (s *Service) SetEnabled(ctx context.Context, ws identity.ID, a Actor, id identity.ID, on bool) (Plugin, error) {
	if err := s.guard(a); err != nil {
		return Plugin{}, err
	}
	var out Plugin
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		p, err := s.Store.Get(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		action := "plugin.disabled"
		if on {
			if len(Added(p.ApprovedScopes, p.RequestedScopes)) > 0 {
				return ErrNeedsApproval
			}
			p.Status, action = StatusEnabled, "plugin.enabled"
		} else {
			p.Status = StatusDisabled
		}
		p.UpdatedAt = s.Clock().UTC()
		if err := s.Store.Update(ctx, tx, p); err != nil {
			return err
		}
		out = p
		return s.emit(ctx, tx, ws, a, action, p, map[string]any{})
	})
	return out, err
}

// Refresh reads the manifest again. A plugin that now asks for more than the
// owner approved goes back to pending and stays inert until approved again.
func (s *Service) Refresh(ctx context.Context, ws identity.ID, a Actor, id identity.ID) (Plugin, error) {
	if err := s.guard(a); err != nil {
		return Plugin{}, err
	}
	cur, err := s.Store.Get(ctx, nil, ws, id)
	if err != nil {
		return Plugin{}, err
	}
	m, raw, _, err := s.fetch(ctx, cur.BaseURL)
	if err != nil {
		return Plugin{}, err
	}
	if m.Name != cur.Name {
		return Plugin{}, ErrNameChanged
	}
	kind := ""
	if m.Destination != nil {
		kind = m.Destination.Kind
	}
	if kind != cur.DestinationKind {
		return Plugin{}, ErrKindChanged
	}
	var out Plugin
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		p, err := s.Store.Get(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		more := Added(p.ApprovedScopes, m.Scopes)
		p.Version, p.Manifest, p.RequestedScopes, p.UpdatedAt = m.Version, raw, nonNil(m.Scopes), s.Clock().UTC()
		action := "plugin.refreshed"
		if len(more) > 0 && p.Status == StatusEnabled {
			p.Status, action = StatusPending, "plugin.scopes_requested"
		}
		if err := s.Store.Update(ctx, tx, p); err != nil {
			return err
		}
		out = p
		return s.emit(ctx, tx, ws, a, action, p, map[string]any{"added_scopes": more})
	})
	return out, err
}

// Remove deletes a plugin.
func (s *Service) Remove(ctx context.Context, ws identity.ID, a Actor, id identity.ID) error {
	if err := s.guard(a); err != nil {
		return err
	}
	return s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		p, err := s.Store.Get(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		if err := s.Store.Delete(ctx, tx, ws, id); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.removed", p, map[string]any{})
	})
}

// List returns the workspace's plugins.
func (s *Service) List(ctx context.Context, ws identity.ID) ([]Plugin, error) {
	return s.Store.List(ctx, ws)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return sorted(s)
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}
