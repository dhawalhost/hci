package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	ErrInUse          = errors.New("destinations still use this plugin; they cannot be deleted, so disable the plugin instead")
	ErrBuiltinRefused = errors.New("the address did not accept the test message")
	ErrNoKeys         = errors.New("this plugin needs the blog key store, which this server does not have")
	ErrNotBundled     = errors.New("there is no bundled plugin with that name")
	ErrBuiltinAction  = errors.New("a bundled plugin has no manifest or signing secret to refresh")
	ErrNoSecrets      = errors.New("plugins cannot be installed until HCI_SECRETS_KEY is set: the signing secret has nowhere to be kept")
)

// SecretStore keeps the signing secret. *secrets.Store satisfies it.
type SecretStore interface {
	Put(ctx context.Context, ws identity.ID, name, value string) (string, error)
	Delete(ctx context.Context, ws identity.ID, ref string) error
}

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
	// ByDestinationKind finds the plugin that provides a destination kind.
	ByDestinationKind(ctx context.Context, tx uow.Tx, ws identity.ID, kind string) (Plugin, error)
	// DestinationCount says how many destinations of kind the workspace has.
	DestinationCount(ctx context.Context, tx uow.Tx, ws identity.ID, kind string) (int, error)
}

// Actor is who asked. Plugins are managed by people, never by agents or services.
type Actor struct{ Type, ID string }

// Service installs and manages plugins.
type Service struct {
	UoW     uow.UnitOfWork
	Store   Store
	Audit   audit.Recorder
	Secrets SecretStore // nil: plugins cannot be installed
	HTTP    *Client
	IDs     *identity.Generator
	Clock   func() time.Time

	// Optional. Mail lets "Email me" test itself, Keys lets the blog serve
	// IndexNow's key, and BlogURL says where the blog is.
	Mail    Mailer
	Keys    KeyStore
	BlogURL string
}

// SecretName is the name a plugin's signing secret has in the secret store.
func SecretName(id identity.ID) string { return "PLUGIN_" + id.String() }

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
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
// is inert until the owner approves it. The signing secret is returned here and
// nowhere else: it is kept encrypted and cannot be read back, only replaced.
func (s *Service) Install(ctx context.Context, ws identity.ID, a Actor, baseURL string) (Plugin, string, error) {
	if err := s.guard(a); err != nil {
		return Plugin{}, "", err
	}
	if s.Secrets == nil {
		return Plugin{}, "", ErrNoSecrets
	}
	m, raw, base, err := s.fetch(ctx, baseURL)
	if err != nil {
		return Plugin{}, "", err
	}
	secret, err := newSecret()
	if err != nil {
		return Plugin{}, "", err
	}
	now := s.Clock().UTC()
	p := Plugin{ID: s.IDs.New(), WorkspaceID: ws, Name: m.Name, Version: m.Version, BaseURL: base, Manifest: raw,
		RequestedScopes: nonNil(m.Scopes), ApprovedScopes: []string{}, Status: StatusPending,
		InstalledByType: a.Type, InstalledByID: a.ID, CreatedAt: now, UpdatedAt: now}
	if m.Destination != nil {
		p.DestinationKind = m.Destination.Kind
	}
	if p.SecretRef, err = s.Secrets.Put(ctx, ws, SecretName(p.ID), secret); err != nil {
		return Plugin{}, "", err
	}
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := s.Store.Create(ctx, tx, p); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.installed", p, map[string]any{"requested_scopes": p.RequestedScopes, "provides": m.Provides})
	})
	if err != nil {
		_ = s.Secrets.Delete(context.WithoutCancel(ctx), ws, p.SecretRef)
		return Plugin{}, "", err
	}
	return p, secret, nil
}

// KeyStore publishes a value the blog must serve (IndexNow's key) and takes it down.
type KeyStore interface {
	Put(ctx context.Context, ws identity.ID, name, value string) error
	Delete(ctx context.Context, ws identity.ID, name string) error
}

// InstallBundled adds a bundled plugin with the settings the owner typed. A test
// runs first (it may send a message), and nothing is stored if it fails. The
// owner chose the plugin and filled in its settings and it asks for no access to
// posts, so it is turned on at once.
func (s *Service) InstallBundled(ctx context.Context, ws identity.ID, a Actor, name string, values map[string]string) (Plugin, error) {
	if err := s.guard(a); err != nil {
		return Plugin{}, err
	}
	if s.Secrets == nil {
		return Plugin{}, ErrNoSecrets
	}
	b, ok := LookupBuiltin(name)
	if !ok {
		return Plugin{}, ErrNotBundled
	}
	cfg, err := b.Check(values, s.HTTP.CheckURL)
	if err != nil {
		return Plugin{}, err
	}
	if b.PublicKey != "" && s.Keys == nil {
		return Plugin{}, ErrNoKeys
	}
	if existing, err := s.Store.List(ctx, ws); err == nil {
		for _, e := range existing {
			if e.Name == b.Name {
				return Plugin{}, ErrExists
			}
		}
	}
	published := false
	if b.PublicKey != "" {
		if err := s.Keys.Put(ctx, ws, b.Name, cfg[b.PublicKey]); err != nil {
			return Plugin{}, err
		}
		published = true
	}
	undo := func() {
		if published {
			_ = s.Keys.Delete(context.WithoutCancel(ctx), ws, b.Name)
		}
	}
	if b.Test != nil {
		if err := b.Test(ctx, Exec{Cfg: cfg, HTTP: s.HTTP, Mail: s.Mail, BlogURL: s.BlogURL}); err != nil {
			undo()
			return Plugin{}, err
		}
	}
	raw, err := json.Marshal(b.Manifest())
	if err != nil {
		undo()
		return Plugin{}, err
	}
	blob, err := json.Marshal(cfg)
	if err != nil {
		undo()
		return Plugin{}, err
	}
	now := s.Clock().UTC()
	p := Plugin{ID: s.IDs.New(), WorkspaceID: ws, Name: b.Name, Version: "1.0.0", BaseURL: b.Address(), Manifest: raw,
		RequestedScopes: []string{}, ApprovedScopes: []string{}, Status: StatusEnabled,
		InstalledByType: a.Type, InstalledByID: a.ID, CreatedAt: now, UpdatedAt: now}
	// The settings are the "secret": they often hold a token.
	if p.SecretRef, err = s.Secrets.Put(ctx, ws, SecretName(p.ID), string(blob)); err != nil {
		undo()
		return Plugin{}, err
	}
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := s.Store.Create(ctx, tx, p); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.installed", p, map[string]any{"bundled": true, "provides": b.Manifest().Provides})
	})
	if err != nil {
		undo()
		_ = s.Secrets.Delete(context.WithoutCancel(ctx), ws, p.SecretRef)
		return Plugin{}, err
	}
	return p, nil
}

// RotateSecret replaces the signing secret and returns the new one once. The old
// secret stops working at once, so the plugin must be given the new one before
// it can verify another delivery.
func (s *Service) RotateSecret(ctx context.Context, ws identity.ID, a Actor, id identity.ID) (string, error) {
	if err := s.guard(a); err != nil {
		return "", err
	}
	if s.Secrets == nil {
		return "", ErrNoSecrets
	}
	secret, err := newSecret()
	if err != nil {
		return "", err
	}
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		p, err := s.Store.Get(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		if IsBuiltin(p.BaseURL) {
			return ErrBuiltinAction
		}
		if _, err := s.Secrets.Put(ctx, ws, SecretName(p.ID), secret); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.secret_rotated", p, map[string]any{})
	})
	if err != nil {
		return "", err
	}
	return secret, nil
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
	if IsBuiltin(cur.BaseURL) {
		return Plugin{}, ErrBuiltinAction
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
	var ref string
	var published string // a key the blog serves for this plugin
	err := s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		p, err := s.Store.Get(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		ref = p.SecretRef
		if b, ok := BuiltinOf(p); ok && b.PublicKey != "" {
			published = b.Name
		}
		if p.DestinationKind != "" {
			n, err := s.Store.DestinationCount(ctx, tx, ws, p.DestinationKind)
			if err != nil {
				return err
			}
			if n > 0 {
				return ErrInUse
			}
		}
		if err := s.Store.Delete(ctx, tx, ws, id); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.removed", p, map[string]any{})
	})
	if err == nil && ref != "" && s.Secrets != nil {
		_ = s.Secrets.Delete(context.WithoutCancel(ctx), ws, ref)
	}
	if err == nil && published != "" && s.Keys != nil {
		_ = s.Keys.Delete(context.WithoutCancel(ctx), ws, published)
	}
	return err
}

// Get returns one plugin of the workspace.
func (s *Service) Get(ctx context.Context, ws, id identity.ID) (Plugin, error) {
	return s.Store.Get(ctx, nil, ws, id)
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
