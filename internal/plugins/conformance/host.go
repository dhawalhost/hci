package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
)

// Options say which plugin CheckPlugin tries, and how to reach it.
type Options struct {
	BaseURL string // https address of the plugin, without a trailing path
	Secret  string // the signing secret HCI showed when the plugin was installed
	Client  *plugins.Client
	Clock   func() time.Time
	Account string // the account name sent with destination calls
}

// CheckPlugin runs what HCI would do to a plugin it has just installed: read
// and check the manifest, deliver an event of every kind it listens for, make
// sure it refuses forged and replayed requests, and, for a destination, run the
// adapter checks. It needs no database, so an author can run it against a
// plugin on their own machine.
func CheckPlugin(ctx context.Context, o Options) []Result {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Account == "" {
		o.Account = "conformance-test"
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	var out []Result
	add := func(name string, err error) { out = append(out, Result{Name: name, Err: err}) }

	raw, err := o.Client.GetLimited(ctx, o.BaseURL+plugins.ManifestPath, plugins.MaxManifestBytes)
	if err != nil {
		add("manifest is served at "+plugins.ManifestPath, err)
		return out
	}
	add("manifest is served at "+plugins.ManifestPath, nil)
	m, err := plugins.ParseManifest(raw)
	add("manifest is served and valid", err)
	if err != nil {
		return out
	}

	h := &host{o: o}
	// Every plugin must refuse a request it cannot verify, on whichever path it serves.
	probe := plugins.EventsPath
	probeBody := []byte(`{}`)
	if !slices.Contains(m.Provides, plugins.ProvidesEvents) {
		probe = plugins.DestinationPath + "/" + plugins.MethodCapabilities
	}
	add("refuses a request signed with another secret", h.mustRefuse(ctx, probe, probeBody, func(body []byte, ts string) string {
		return plugins.Sign(body, ts, []byte(o.Secret+"x"))
	}, 0))
	add("refuses a request without a signature", h.mustRefuse(ctx, probe, probeBody, func([]byte, string) string { return "" }, 0))
	add("refuses an old request, even when correctly signed", h.mustRefuse(ctx, probe, probeBody, nil, -time.Hour))

	for _, ev := range m.Events {
		ev := ev
		add("accepts a signed "+ev+" event", h.deliver(ctx, ev, h.newEvent(ev)))
	}
	if len(m.Events) > 0 {
		id := h.newEvent(m.Events[0])
		first, second := h.deliver(ctx, m.Events[0], id), h.deliver(ctx, m.Events[0], id)
		if first == nil && second != nil {
			second = fmt.Errorf("the same event delivered twice was refused the second time: %w", second)
		}
		add("accepts the same event twice (delivery is at least once)", errors.Join(first, second))
	}

	if m.Destination != nil {
		p := plugins.Plugin{ID: identity.NewSystemGenerator().New(), WorkspaceID: identity.NewSystemGenerator().New(), Name: m.Name,
			Version: m.Version, BaseURL: o.BaseURL, DestinationKind: m.Destination.Kind, SecretRef: "static"}
		ad := plugins.NewAdapter(p, plugins.StaticSecret(o.Secret), o.Client, o.Clock)
		t := publishing.Target{WorkspaceID: p.WorkspaceID, DestinationID: identity.NewSystemGenerator().New(), AccountID: o.Account}
		out = append(out, Run(ctx, ad, t)...)
	}
	return out
}

type host struct{ o Options }

func (h *host) newEvent(typ string) []byte {
	ids := identity.NewSystemGenerator()
	data := map[string]any{}
	switch typ {
	case "revision.created":
		data = map[string]any{"asset_id": ids.New().String(), "revision_id": ids.New().String(), "sequence": 1, "content_hash": "sha256:test"}
	case "publication.requested":
		data = map[string]any{"asset_id": ids.New().String(), "revision_id": ids.New().String(), "destination_id": ids.New().String()}
	case "publication.published":
		data = map[string]any{"revision_id": ids.New().String(), "content_hash": "sha256:test", "publication_status": "published", "remote_content_id": "x"}
	case "publication.failed":
		data = map[string]any{"publication_status": "failed"}
	}
	b, _ := json.Marshal(plugins.Envelope{ID: ids.New().String(), Type: typ, WorkspaceID: ids.New().String(), OccurredAt: h.o.Clock().UTC(),
		AggregateID: ids.New().String(), Data: data})
	return b
}

// post sends body signed by sign (nil: correctly) at an offset from now.
func (h *host) post(ctx context.Context, path string, body []byte, event string, sign func([]byte, string) string, skew time.Duration) (int, error) {
	ts := strconv.FormatInt(h.o.Clock().Add(skew).UTC().Unix(), 10)
	sig := plugins.Sign(body, ts, []byte(h.o.Secret))
	if sign != nil {
		sig = sign(body, ts)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.o.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "hci-plugin-test")
	if sig != "" {
		req.Header.Set(plugins.HeaderSignature, sig)
	}
	req.Header.Set(plugins.HeaderTimestamp, ts)
	if event != "" {
		req.Header.Set(plugins.HeaderEvent, event)
	}
	resp, err := h.o.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

func (h *host) deliver(ctx context.Context, event string, body []byte) error {
	st, err := h.post(ctx, plugins.EventsPath, body, event, nil, 0)
	if err != nil {
		return err
	}
	if st < 200 || st > 299 {
		return fmt.Errorf("the plugin answered %d; a 2xx says the event was taken", st)
	}
	return nil
}

func (h *host) mustRefuse(ctx context.Context, path string, body []byte, sign func([]byte, string) string, skew time.Duration) error {
	st, err := h.post(ctx, path, body, "", sign, skew)
	if err != nil {
		return err
	}
	if st != http.StatusUnauthorized && st != http.StatusForbidden {
		return fmt.Errorf("the plugin answered %d; it must answer 401 or 403 and do nothing", st)
	}
	return nil
}
