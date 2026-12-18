package app_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/pluginstub"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// panicDynamic fails the test if asked for anything: built-in kinds must never reach it.
type panicDynamic struct{ t *testing.T }

func (d panicDynamic) Adapter(_ context.Context, _ identity.ID, kind string) (publishing.Adapter, bool, error) {
	d.t.Fatalf("the plugin directory was asked about built-in kind %q", kind)
	return nil, false, nil
}

func TestBuiltInKindsNeverReachPlugins(t *testing.T) {
	p := setupPub(t)
	p.pub.Dynamic = panicDynamic{t}
	if _, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: identity.MustParse(wsB), Actor: alice,
		RequestID: "r", Kind: ownedblog.Kind, AccountID: "second"}); err != nil {
		t.Fatal(err)
	}
}

// A plugin may not claim the name of a destination built into HCI.
func TestManifestRefusesEveryBuiltInKind(t *testing.T) {
	for _, kind := range []string{ownedblog.Kind, devto.Kind} {
		m := `{"schema":1,"name":"shadow","version":"1.0.0","provides":["destination"],"destination":{"kind":"` + kind + `"}}`
		if _, err := plugins.ParseManifest([]byte(m)); !errors.Is(err, plugins.ErrManifest) {
			t.Errorf("kind %q is built in and must be refused: %v", kind, err)
		}
	}
}

// A plugin's destination is registered, published to by the worker, verified
// against what the plugin reports, and protected from removal while in use.
func TestPublishThroughAPlugin(t *testing.T) {
	p := setupPub(t)
	ws := identity.MustParse(wsA)
	key := "0123456789abcdef0123456789abcdef-test-master-key"
	store, err := secrets.NewStore(p.db.Runtime.Pool, key)
	if err != nil {
		t.Fatal(err)
	}
	stub := pluginstub.New("", p.clk.Now)
	srv := httptest.NewServer(stub)
	defer srv.Close()
	user := plugins.Actor{Type: "user", ID: "alice"}
	psvc := &plugins.Service{UoW: p.db.Runtime, Store: postgres.PluginStore{DB: p.db.Runtime}, Audit: postgres.AuditRepo{}, Secrets: store,
		HTTP: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()), IDs: identity.NewSystemGenerator(), Clock: p.clk.Now}
	pl, secret, err := psvc.Install(ctx, ws, user, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	stub.SetSecret(secret)
	if _, err := psvc.Approve(ctx, ws, user, pl.ID, []string{"read"}); err != nil {
		t.Fatal(err)
	}
	dir := &plugins.Directory{Store: postgres.PluginStore{DB: p.db.Runtime},
		Secrets: secrets.Combined{Env: secrets.Env{Getenv: func(string) string { return "" }}, Stored: store},
		HTTP:    plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()), Clock: p.clk.Now}
	p.pub.Dynamic, p.worker.Dynamic = dir, dir

	if _, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: ws, Actor: alice, RequestID: "r",
		Kind: "no_such_plugin", AccountID: "x"}); !errors.Is(err, publishing.ErrUnknownKind) {
		t.Fatalf("a kind nothing provides: %v", err)
	}
	if _, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: ws, Actor: alice, RequestID: "r",
		Kind: "stub_pages", AccountID: "site-1", ConfigRef: "db:KEY"}); err == nil {
		t.Fatal("a plugin destination must not take a stored key")
	}
	d, err := p.pub.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: ws, Actor: alice, RequestID: "r",
		Kind: "stub_pages", AccountID: "site-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(string(d.Capabilities), `"optimistic_concurrency":true`) {
		t.Fatalf("capabilities come from the plugin: %s", d.Capabilities)
	}
	p.dest = d

	asset, r1, r2 := p.assetWithRevs(t, "via-plugin")
	pub := p.bind(t, asset)
	p.must(t, pub.ID, publishing.OpCreate, &r1, "plug-create-001")
	p.runAll(t)
	got := p.pubState(t, pub.ID)
	if got.Status != publishing.StatusPublished || got.RemoteContentID == "" || got.DeliveredRevisionID == nil || *got.DeliveredRevisionID != r1 {
		t.Fatalf("after create: %+v", got)
	}
	p.must(t, pub.ID, publishing.OpUpdate, &r2, "plug-update-001")
	p.runAll(t)
	got = p.pubState(t, pub.ID)
	if got.Status != publishing.StatusPublished || *got.DeliveredRevisionID != r2 || stub.Pages() != 1 {
		t.Fatalf("after update: %+v, %d pages", got, stub.Pages())
	}

	if err := psvc.Remove(ctx, ws, user, pl.ID); !errors.Is(err, plugins.ErrInUse) {
		t.Fatalf("a plugin with destinations cannot be removed: %v", err)
	}
	if _, err := psvc.SetEnabled(ctx, ws, user, pl.ID, false); err != nil {
		t.Fatal(err)
	}
	asset2, s1, _ := p.assetWithRevs(t, "plugin-off")
	pub2 := p.bind(t, asset2)
	p.must(t, pub2.ID, publishing.OpCreate, &s1, "plug-create-002")
	p.runAll(t)
	if st := p.pubState(t, pub2.ID).Status; st == publishing.StatusPublished {
		t.Fatalf("a disabled plugin must not publish: %s", st)
	}
}

func contains(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}
