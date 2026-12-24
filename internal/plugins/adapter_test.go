package plugins_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/conformance"
	"github.com/dhawalhost/hci/internal/plugins/pluginstub"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// destFixture installs the stub plugin and returns its adapter.
type destFixture struct {
	*fixture
	stub   *pluginstub.Stub
	srv    *httptest.Server
	plugin plugins.Plugin
	dir    *plugins.Directory
	ws     identity.ID
}

func newDest(t *testing.T) *destFixture {
	t.Helper()
	f := setup(t)
	d := &destFixture{fixture: f, ws: identity.MustParse(wsA)}
	d.stub = pluginstub.New("", f.now)
	d.srv = httptest.NewServer(d.stub)
	t.Cleanup(d.srv.Close)
	p, secret, err := f.svc.Install(context.Background(), d.ws, owner, d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d.stub.SetSecret(secret)
	if d.plugin, err = f.svc.Approve(context.Background(), d.ws, owner, p.ID, []string{"read"}); err != nil {
		t.Fatal(err)
	}
	d.dir = &plugins.Directory{Store: postgres.PluginStore{DB: f.db.Runtime},
		Secrets: secrets.Combined{Env: secrets.Env{Getenv: func(string) string { return "" }}, Stored: f.secrets},
		HTTP:    plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()), Clock: f.now}
	return d
}

func (d *destFixture) adapter(t *testing.T) publishing.Adapter {
	t.Helper()
	ad, ok, err := d.dir.Adapter(context.Background(), d.ws, "stub_pages")
	if err != nil || !ok {
		t.Fatalf("adapter: %v %v", ok, err)
	}
	return ad
}

func (d *destFixture) target() publishing.Target {
	return publishing.Target{WorkspaceID: d.ws, DestinationID: identity.MustParse("01J0000000000000000000D001"), AccountID: "site-1"}
}

// The same checks the worker's promises rest on pass against a plugin reached over HTTP.
func TestRemoteAdapterConformance(t *testing.T) {
	d := newDest(t)
	results := conformance.Run(context.Background(), d.adapter(t), d.target())
	for _, r := range results {
		if r.Err != nil {
			t.Errorf("%s: %v", r.Name, r.Err)
		}
		if r.Skipped != "" {
			t.Errorf("%s was skipped (%s) although the stub claims every capability", r.Name, r.Skipped)
		}
	}
	if len(results) < 10 {
		t.Fatalf("only %d checks ran", len(results))
	}
	if d.stub.Pages() != 0 {
		t.Fatalf("the checks must clean up after themselves: %d pages left", d.stub.Pages())
	}
}

func TestConformanceCatchesABrokenPlugin(t *testing.T) {
	d := newDest(t)
	// A plugin whose get never reports what fingerprint promised.
	d.stub.SetFail(func(m string) (int, string) {
		if m == plugins.MethodGet {
			return 200, `{"remote_id":"x","url":"u","content_hash":"not-the-fingerprint"}`
		}
		return 0, ""
	})
	if len(conformance.Failed(conformance.Run(context.Background(), d.adapter(t), d.target()))) == 0 {
		t.Fatal("a plugin that fails the fidelity promise must fail the checks")
	}
}

func TestWritesCarryTheOperationReferenceAsIdempotencyKey(t *testing.T) {
	d := newDest(t)
	ad := d.adapter(t)
	if _, err := ad.Create(context.Background(), publishing.PublishRequest{Target: d.target(), OperationRef: "op-123", Slug: "s", ContentHash: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ad.FindByIdempotencyReference(context.Background(), d.target(), "op-123"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestPluginErrorsBecomeTheRightClass(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   publishing.Class
		retry  time.Duration
	}{
		{"bad signature", 401, ``, publishing.ClassAuth, 0},
		{"not found", 404, ``, publishing.ClassNotFound, 0},
		{"changed", 409, ``, publishing.ClassRemoteChanged, 0},
		{"rate limited", 429, `{"error":{"retry_after_seconds":90}}`, publishing.ClassRateLimited, 90 * time.Second},
		{"not implemented", 501, ``, publishing.ClassUnsupported, 0},
		{"server error may have applied", 500, ``, publishing.ClassAmbiguous, 0},
		{"validation", 422, ``, publishing.ClassTerminal, 0},
		{"plugin says retryable", 503, `{"error":{"class":"retryable","code":"warming_up","message":"try again"}}`, publishing.ClassRetryable, 0},
		{"plugin invents a class", 422, `{"error":{"class":"fatal"}}`, publishing.ClassTerminal, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDest(t)
			ad := d.adapter(t)
			d.stub.SetFail(func(m string) (int, string) {
				if m == plugins.MethodGet {
					return c.status, c.body
				}
				return 0, ""
			})
			_, err := ad.Get(context.Background(), d.target(), "x")
			var ae *publishing.AdapterError
			if !errors.As(err, &ae) || ae.Class != c.want || ae.RetryAfter != c.retry {
				t.Fatalf("got %+v", ae)
			}
		})
	}
}

func TestWriteThatMayHaveLandedIsAmbiguous(t *testing.T) {
	d := newDest(t)
	ad := d.adapter(t)
	d.stub.SetCut(func(string) bool { return true })
	_, err := ad.Create(context.Background(), publishing.PublishRequest{Target: d.target(), OperationRef: "op-cut", Slug: "s", ContentHash: "h"})
	var ae *publishing.AdapterError
	if !errors.As(err, &ae) || ae.Class != publishing.ClassAmbiguous {
		t.Fatalf("the write happened but no answer came back, so the worker must reconcile: %v", err)
	}
	d.stub.SetCut(nil)
	if _, ok, err := ad.FindByIdempotencyReference(context.Background(), d.target(), "op-cut"); err != nil || !ok {
		t.Fatalf("reconciliation finds what landed: %v %v", ok, err)
	}
}

func TestUnreachablePluginIsRetryableAndAnAnswerWithoutAHashIsRefused(t *testing.T) {
	d := newDest(t)
	ad := d.adapter(t)
	d.stub.SetFail(func(m string) (int, string) {
		if m == plugins.MethodCreate {
			return 200, `{"remote_id":"x"}`
		}
		return 0, ""
	})
	_, err := ad.Create(context.Background(), publishing.PublishRequest{Target: d.target(), OperationRef: "o", ContentHash: "h"})
	var ae *publishing.AdapterError
	if !errors.As(err, &ae) || ae.Class != publishing.ClassTerminal || ae.Code != "bad_reply" {
		t.Fatalf("%v", err)
	}
	d.srv.Close()
	// A new client: the old one may try its open connection before it notices the
	// server is gone, and then it rightly cannot tell whether the request landed.
	d.dir.HTTP = plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())
	_, err = d.adapter(t).Get(context.Background(), d.target(), "x")
	if !errors.As(err, &ae) || ae.Class != publishing.ClassRetryable || ae.Code != "unreachable" {
		t.Fatalf("a refused connection sent nothing, so it is retryable: %v", err)
	}
}

func TestBlockedAddressIsTerminal(t *testing.T) {
	d := newDest(t)
	d.dir.HTTP = plugins.NewClient(plugins.WithAllowHTTP()) // private not allowed
	ad := d.adapter(t)
	_, err := ad.Get(context.Background(), d.target(), "x")
	var ae *publishing.AdapterError
	if !errors.As(err, &ae) || ae.Class != publishing.ClassTerminal || ae.Code != "address_blocked" {
		t.Fatalf("%v", err)
	}
	if len(d.stub.Calls()) != 0 {
		t.Fatal("nothing may reach a blocked address")
	}
}

func TestBreakerStopsCallingAPluginThatKeepsFailing(t *testing.T) {
	d := newDest(t)
	ad := d.adapter(t)
	d.stub.SetFail(func(string) (int, string) { return 500, "" })
	for i := 0; i < 5; i++ {
		_, _ = ad.Get(context.Background(), d.target(), "x")
	}
	before := len(d.stub.Calls())
	_, err := ad.Get(context.Background(), d.target(), "x")
	var ae *publishing.AdapterError
	if !errors.As(err, &ae) || ae.Class != publishing.ClassRetryable || ae.Code != "circuit_open" || len(d.stub.Calls()) != before {
		t.Fatalf("%v (calls %d -> %d)", err, before, len(d.stub.Calls()))
	}
	// A refusal such as 404 means the plugin is up and does not count as failure.
	d2 := newDest(t)
	ad2 := d2.adapter(t)
	for i := 0; i < 10; i++ {
		if _, err := ad2.Get(context.Background(), d2.target(), "missing"); err == nil {
			t.Fatal("expected not found")
		}
	}
	if got := len(d2.stub.Calls()); got != 10 {
		t.Fatalf("not-found answers must not open the breaker: %d calls", got)
	}
}

func TestDirectoryOnlyOffersEnabledPluginsOfThatKind(t *testing.T) {
	d := newDest(t)
	ctx := context.Background()
	if _, ok, _ := d.dir.Adapter(ctx, d.ws, "other_kind"); ok {
		t.Fatal("unknown kind")
	}
	if _, ok, _ := d.dir.Adapter(ctx, identity.MustParse(wsB), "stub_pages"); ok {
		t.Fatal("another workspace must not reach this plugin")
	}
	if _, err := d.svc.SetEnabled(ctx, d.ws, owner, d.plugin.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.dir.Adapter(ctx, d.ws, "stub_pages"); ok {
		t.Fatal("a disabled plugin offers nothing")
	}
}

func TestPluginDestinationKeepsItsOwnCredentials(t *testing.T) {
	d := newDest(t)
	v, ok := d.adapter(t).(publishing.ConfigValidator)
	if !ok || v.ValidateConfig("") != nil || v.ValidateConfig("db:SOME_KEY") == nil {
		t.Fatal("a stored key must be refused: the plugin holds the credentials")
	}
}
