package plugins_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	wsA = "01J00000000000000000000A01"
	wsB = "01J00000000000000000000B01"
)

var (
	owner = plugins.Actor{Type: "user", ID: "owner"}
	now   = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
)

type fixture struct {
	svc      *plugins.Service
	db       *pgtest.DB
	manifest atomic.Value // string served at the well-known path
	srv      *httptest.Server
}

func setup(t *testing.T) *fixture {
	t.Helper()
	db := pgtest.New(t)
	db.Workspace(t, wsA, "A")
	db.Workspace(t, wsB, "B")
	f := &fixture{db: db}
	f.manifest.Store(goodManifest)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != plugins.ManifestPath {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(f.manifest.Load().(string)))
	}))
	t.Cleanup(f.srv.Close)
	f.svc = &plugins.Service{UoW: db.Runtime, Store: postgres.PluginStore{DB: db.Runtime}, Audit: postgres.AuditRepo{},
		HTTP: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()),
		IDs:  identity.NewGenerator(func() time.Time { return now }, rand.Reader), Clock: func() time.Time { return now }}
	return f
}

func (f *fixture) audit(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := f.db.Owner.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE action=$1`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInstallIsInertUntilApproved(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	p, err := f.svc.Install(ctx, ws, owner, f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != plugins.StatusPending || len(p.ApprovedScopes) != 0 || p.DestinationKind != "hashnode" {
		t.Fatalf("%+v", p)
	}
	if _, err := f.svc.SetEnabled(ctx, ws, owner, p.ID, true); !errors.Is(err, plugins.ErrNeedsApproval) {
		t.Fatalf("an unapproved plugin must not enable: %v", err)
	}
	if _, err := f.svc.Approve(ctx, ws, owner, p.ID, []string{"draft"}); !errors.Is(err, plugins.ErrScopeNotAsked) {
		t.Fatalf("scope it did not ask for: %v", err)
	}
	if _, err := f.svc.Approve(ctx, ws, owner, p.ID, nil); !errors.Is(err, plugins.ErrNeedsApproval) {
		t.Fatalf("must approve everything it asked for: %v", err)
	}
	p, err = f.svc.Approve(ctx, ws, owner, p.ID, []string{"read"})
	if err != nil || p.Status != plugins.StatusEnabled {
		t.Fatalf("%+v %v", p, err)
	}
	if f.audit(t, "plugin.installed") != 1 || f.audit(t, "plugin.approved") != 1 {
		t.Fatal("install and approval must be audited")
	}
	if p, err = f.svc.SetEnabled(ctx, ws, owner, p.ID, false); err != nil || p.Status != plugins.StatusDisabled {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = f.svc.SetEnabled(ctx, ws, owner, p.ID, true); err != nil || p.Status != plugins.StatusEnabled {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestOnlyPeopleManagePlugins(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	for _, typ := range []string{"agent", "service", "system", ""} {
		if _, err := f.svc.Install(ctx, ws, plugins.Actor{Type: typ, ID: "x"}, f.srv.URL); !errors.Is(err, plugins.ErrForbidden) {
			t.Fatalf("%q: %v", typ, err)
		}
	}
}

func TestRefreshThatAsksForMoreWaitsForTheOwner(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	p, _ := f.svc.Install(ctx, ws, owner, f.srv.URL)
	if _, err := f.svc.Approve(ctx, ws, owner, p.ID, []string{"read"}); err != nil {
		t.Fatal(err)
	}
	f.manifest.Store(`{"schema":1,"name":"hashnode","version":"0.2.0","provides":["destination"],"scopes":["read","draft"],
		"destination":{"kind":"hashnode"}}`)
	p, err := f.svc.Refresh(ctx, ws, owner, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != plugins.StatusPending || p.Version != "0.2.0" || len(p.ApprovedScopes) != 1 {
		t.Fatalf("more scopes must put it back to pending with approval unchanged: %+v", p)
	}
	if f.audit(t, "plugin.scopes_requested") != 1 {
		t.Fatal("scope request must be audited")
	}
	// Asking for less keeps it running.
	if p, err = f.svc.Approve(ctx, ws, owner, p.ID, []string{"draft", "read"}); err != nil {
		t.Fatal(err)
	}
	f.manifest.Store(`{"schema":1,"name":"hashnode","version":"0.3.0","provides":["destination"],"scopes":["read"],
		"destination":{"kind":"hashnode"}}`)
	if p, err = f.svc.Refresh(ctx, ws, owner, p.ID); err != nil || p.Status != plugins.StatusEnabled {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestRefreshRefusesAnotherPluginOrKind(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	p, _ := f.svc.Install(ctx, ws, owner, f.srv.URL)
	f.manifest.Store(`{"schema":1,"name":"other","version":"1.0.0","provides":["events"],"events":["revision.created"]}`)
	if _, err := f.svc.Refresh(ctx, ws, owner, p.ID); !errors.Is(err, plugins.ErrNameChanged) {
		t.Fatalf("%v", err)
	}
	f.manifest.Store(`{"schema":1,"name":"hashnode","version":"1.0.0","provides":["destination"],"destination":{"kind":"medium"}}`)
	if _, err := f.svc.Refresh(ctx, ws, owner, p.ID); !errors.Is(err, plugins.ErrKindChanged) {
		t.Fatalf("%v", err)
	}
}

func TestDuplicatesAndWorkspaceIsolation(t *testing.T) {
	f, ctx, a, b := setup(t), context.Background(), identity.MustParse(wsA), identity.MustParse(wsB)
	p, err := f.svc.Install(ctx, a, owner, f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Install(ctx, a, owner, f.srv.URL); !errors.Is(err, plugins.ErrExists) {
		t.Fatalf("same name twice: %v", err)
	}
	if _, err := f.svc.Install(ctx, b, owner, f.srv.URL); err != nil {
		t.Fatalf("another workspace may install it: %v", err)
	}
	if _, err := f.svc.Approve(ctx, b, owner, p.ID, []string{"read"}); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("workspace B must not touch A's plugin: %v", err)
	}
	if err := f.svc.Remove(ctx, b, owner, p.ID); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	la, _ := f.svc.List(ctx, a)
	lb, _ := f.svc.List(ctx, b)
	if len(la) != 1 || len(lb) != 1 || la[0].ID == lb[0].ID {
		t.Fatalf("%d %d", len(la), len(lb))
	}
	if err := f.svc.Remove(ctx, a, owner, p.ID); err != nil {
		t.Fatal(err)
	}
	if f.audit(t, "plugin.removed") != 1 {
		t.Fatal("removal must be audited")
	}
}

func TestInstallRefusesBadAddressAndManifest(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	for _, u := range []string{"", "not a url", "ftp://x", f.srv.URL + "?x=1"} {
		if _, err := f.svc.Install(ctx, ws, owner, u); !errors.Is(err, plugins.ErrBaseURLInvalid) {
			t.Errorf("%q: %v", u, err)
		}
	}
	f.manifest.Store(`{"schema":1}`)
	if _, err := f.svc.Install(ctx, ws, owner, f.srv.URL); !errors.Is(err, plugins.ErrManifest) {
		t.Fatalf("%v", err)
	}
	if l, _ := f.svc.List(ctx, ws); len(l) != 0 {
		t.Fatal("nothing may be stored for a refused manifest")
	}
}
