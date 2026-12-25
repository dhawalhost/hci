package plugins

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// webhookName is the bundled plugin that every webhook is a copy of. A webhook
// is a plugin with its own name, address, secret and list of events, so it is
// queued, retried, switched off and logged like any other.
const webhookName = "webhook"

// MaxWebhooks is how many addresses a workspace may have.
const MaxWebhooks = 30

// IsWebhook says whether p sends events to an address somebody chose.
func IsWebhook(p Plugin) bool { return p.BaseURL == BuiltinPrefix+webhookName }

// Webhook is what somebody asks for.
type Webhook struct {
	Label  string // for people: what it is for
	URL    string
	Events []string
	// Quiet leaves out the test message. A program that subscribes by itself
	// would take the test for an event.
	Quiet bool
}

// AddWebhook starts sending events to an address, and returns the secret that
// signs them, once. Unlike a plugin a webhook may also be added by a service,
// if its key allows that: that is how automation tools subscribe.
func (s *Service) AddWebhook(ctx context.Context, ws identity.ID, a Actor, h Webhook) (Plugin, string, error) {
	fail := func(err error) (Plugin, string, error) { return Plugin{}, "", err }
	if a.Type != "user" && a.Type != "service" {
		return fail(ErrForbidden)
	}
	if s.Secrets == nil {
		return fail(ErrNoSecrets)
	}
	b, _ := LookupBuiltin(webhookName)
	cfg, err := b.Check(map[string]string{"url": h.URL}, s.HTTP.CheckURL)
	if err != nil {
		return fail(err)
	}
	h.Label = strings.Join(strings.Fields(h.Label), " ")
	if h.Label == "" || utf8.RuneCountInString(h.Label) > 60 {
		return fail(fmt.Errorf("%w: a name of up to 60 characters is needed", ErrSettings))
	}
	if len(h.Events) == 0 {
		return fail(fmt.Errorf("%w: choose at least one event", ErrSettings))
	}
	if err := distinctOf("events", h.Events, Events()); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrSettings, err))
	}
	all, err := s.Store.List(ctx, ws)
	if err != nil {
		return fail(err)
	}
	if n := len(slices.DeleteFunc(all, func(p Plugin) bool { return !IsWebhook(p) })); n >= MaxWebhooks {
		return fail(fmt.Errorf("%w: there are %d webhooks already. Remove one first", ErrSettings, n))
	}
	secret, err := newSecret()
	if err != nil {
		return fail(err)
	}
	cfg["secret"] = secret
	if !h.Quiet {
		if err := b.Test(ctx, Exec{Cfg: cfg, HTTP: s.HTTP}); err != nil {
			return fail(err)
		}
	}
	m := b.Manifest()
	m.Name, m.Description, m.Events = webhookName+"-"+strings.ToLower(rand.Text()[:10]), h.Label, h.Events
	p, err := s.keep(ctx, ws, a, b.Address(), m, cfg)
	if err != nil {
		return fail(err)
	}
	return p, secret, nil
}

// keep stores a bundled plugin with its settings, switched on.
func (s *Service) keep(ctx context.Context, ws identity.ID, a Actor, address string, m Manifest, cfg map[string]string) (Plugin, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return Plugin{}, err
	}
	blob, err := json.Marshal(cfg)
	if err != nil {
		return Plugin{}, err
	}
	now := s.Clock().UTC()
	p := Plugin{ID: s.IDs.New(), WorkspaceID: ws, Name: m.Name, Version: m.Version, BaseURL: address, Manifest: raw,
		RequestedScopes: []string{}, ApprovedScopes: []string{}, Status: StatusEnabled,
		InstalledByType: a.Type, InstalledByID: a.ID, CreatedAt: now, UpdatedAt: now}
	// The settings are the "secret": they often hold a token.
	if p.SecretRef, err = s.Secrets.Put(ctx, ws, SecretName(p.ID), string(blob)); err != nil {
		return Plugin{}, err
	}
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := s.Store.Create(ctx, tx, p); err != nil {
			return err
		}
		return s.emit(ctx, tx, ws, a, "plugin.installed", p, map[string]any{"bundled": true, "provides": m.Provides})
	})
	if err != nil {
		_ = s.Secrets.Delete(context.WithoutCancel(ctx), ws, p.SecretRef)
		return Plugin{}, err
	}
	return p, nil
}

// Webhooks lists them, oldest first.
func (s *Service) Webhooks(ctx context.Context, ws identity.ID) ([]Plugin, error) {
	all, err := s.Store.List(ctx, ws)
	all = slices.DeleteFunc(all, func(p Plugin) bool { return !IsWebhook(p) })
	slices.SortFunc(all, func(a, b Plugin) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return all, err
}

// RemoveWebhook stops one for good. A service may do it too; see AddWebhook.
func (s *Service) RemoveWebhook(ctx context.Context, ws identity.ID, a Actor, id identity.ID) error {
	if a.Type != "user" && a.Type != "service" {
		return ErrForbidden
	}
	p, err := s.Store.Get(ctx, nil, ws, id)
	if err != nil {
		return err
	}
	if !IsWebhook(p) {
		return ErrNotFound
	}
	return s.remove(ctx, ws, a, id)
}

// sendWebhook posts body to a webhook's address, signed if it has a secret.
// Webhooks from before version 0.13 have none.
func sendWebhook(ctx context.Context, x Exec, what string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.Cfg["url"], strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderEvent, what)
	if x.Key != "" {
		req.Header.Set("Idempotency-Key", x.Key)
	}
	if secret := x.Cfg["secret"]; secret != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set(HeaderTimestamp, ts)
		req.Header.Set(HeaderSignature, Sign(b, ts, []byte(secret)))
	}
	_, err = call(ctx, x.HTTP, req)
	return err
}
