package plugins_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/secrets"
)

const hooksManifest = `{"schema":1,"name":"hooks","version":"1.0.0","provides":["events"],
"events":["revision.created","publication.published"],"scopes":["read"]}`

// installed returns an enabled plugin that listens for events, and its signing secret.
func (f *fixture) installed(t *testing.T, ws identity.ID) (plugins.Plugin, string) {
	t.Helper()
	f.manifest.Store(hooksManifest)
	p, secret, err := f.svc.Install(context.Background(), ws, owner, f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if p, err = f.svc.Approve(context.Background(), ws, owner, p.ID, []string{"read"}); err != nil {
		t.Fatal(err)
	}
	return p, secret
}

func (f *fixture) store() postgres.DeliveryStore { return postgres.DeliveryStore{DB: f.db.Runtime} }

func (f *fixture) fanout() *plugins.Fanout {
	return &plugins.Fanout{Store: f.store(), IDs: f.ids, Clock: f.now}
}

func (f *fixture) dispatcher() *plugins.Dispatcher {
	return &plugins.Dispatcher{Deliveries: f.store(), Plugins: postgres.PluginStore{DB: f.db.Runtime},
		Secrets: secrets.Combined{Env: secrets.Env{Getenv: func(string) string { return "" }}, Stored: f.secrets},
		HTTP:    plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()), Clock: f.now,
		Jitter: func() float64 { return 0.5 }, BackoffBase: time.Minute}
}

func (f *fixture) event(ws identity.ID, typ string) plugins.Event {
	return plugins.Event{ID: f.ids.New(), WorkspaceID: ws, Type: typ, AggregateID: f.ids.New(), At: f.now(),
		Payload: json.RawMessage(`{"asset_id":"A","revision_id":"R","sequence":3,"content_hash":"abc","title":"Secret title","body":"Secret body","error":"stack trace"}`)}
}

func (f *fixture) delivery(t *testing.T, id string) (status string, attempts int, lastStatus *int) {
	t.Helper()
	err := f.db.Owner.QueryRow(context.Background(), `SELECT status, attempts, last_status FROM webhook_deliveries WHERE event_id=$1`, id).
		Scan(&status, &attempts, &lastStatus)
	if err != nil {
		t.Fatal(err)
	}
	return
}

// The signature is the one gokit's webhook package computes. The expected value
// was produced by gokit's webhook.ComputeSignature for these inputs.
func TestSignMatchesGokit(t *testing.T) {
	got := plugins.Sign([]byte(`{"id":"x"}`), "1766048400", []byte("s3cret"))
	if want := "b5aeaf002cb7f9aa074925f630358d90efba37be41169044f1c7691c3a8e67dc"; got != want {
		t.Fatalf("signature changed: %s", got)
	}
}

func TestEnvelopeCarriesOnlyListedFields(t *testing.T) {
	e := plugins.Event{ID: identity.MustParse("01J0000000000000000000E001"), WorkspaceID: identity.MustParse(wsA), Type: "revision.created",
		AggregateID: identity.MustParse("01J0000000000000000000E002"), At: now,
		Payload: json.RawMessage(`{"asset_id":"A","revision_id":"R","sequence":3,"content_hash":"abc","title":"T","body":"B","email":"x@y.z"}`)}
	env, ok, err := plugins.BuildEnvelope(e)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	b, _ := json.Marshal(env.Data)
	if string(b) != `{"asset_id":"A","content_hash":"abc","revision_id":"R","sequence":3}` {
		t.Fatalf("data = %s", b)
	}
	e.Type = "publication.operation.enqueued"
	if _, ok, _ := plugins.BuildEnvelope(e); ok {
		t.Fatal("internal events must not reach plugins")
	}
	e.Type = "publication.delivered"
	if env, ok, _ := plugins.BuildEnvelope(e); !ok || env.Type != "publication.published" {
		t.Fatalf("delivered is announced as published: %+v", env)
	}
}

func TestDeliveryIsSignedAndCarriesNoContent(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	_, secret := f.installed(t, ws)
	ev := f.event(ws, "revision.created")
	if err := f.fanout().Handle(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if n, err := f.dispatcher().RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	rs := f.requests()
	if len(rs) != 1 {
		t.Fatalf("requests = %d", len(rs))
	}
	h, body := rs[0].Header, rs[0].Body
	if h.Get(plugins.HeaderSignature) != plugins.Sign(body, h.Get(plugins.HeaderTimestamp), []byte(secret)) {
		t.Fatal("signature does not verify with the secret returned at install")
	}
	if ts, _ := strconv.ParseInt(h.Get(plugins.HeaderTimestamp), 10, 64); ts != now.Unix() {
		t.Fatalf("timestamp %s", h.Get(plugins.HeaderTimestamp))
	}
	if h.Get("Idempotency-Key") == "" || h.Get(plugins.HeaderEvent) != "revision.created" || h.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", h)
	}
	for _, leak := range []string{"Secret title", "Secret body", "stack trace"} {
		if bytesContain(body, leak) {
			t.Fatalf("payload leaks %q: %s", leak, body)
		}
	}
	if st, att, code := f.delivery(t, ev.ID.String()); st != "delivered" || att != 1 || code == nil || *code != 200 {
		t.Fatalf("%s %d %v", st, att, code)
	}
}

func bytesContain(b []byte, s string) bool {
	return len(s) > 0 && string(b) != "" && contains(string(b), s)
}

func contains(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}

func TestRetryKeepsTheSameIdempotencyKey(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.installed(t, ws)
	calls := 0
	f.events = func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusBadGateway)
		}
	}
	ev := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev)
	d := f.dispatcher()
	if n, _ := d.RunOnce(ctx); n != 1 {
		t.Fatal(n)
	}
	if st, att, code := f.delivery(t, ev.ID.String()); st != "pending" || att != 1 || *code != 502 {
		t.Fatalf("after a 502: %s %d %v", st, att, code)
	}
	if n, _ := d.RunOnce(ctx); n != 0 {
		t.Fatal("must wait for the backoff")
	}
	f.advance(2 * time.Minute)
	if n, _ := d.RunOnce(ctx); n != 1 {
		t.Fatal(n)
	}
	rs := f.requests()
	if len(rs) != 2 || rs[0].Header.Get("Idempotency-Key") != rs[1].Header.Get("Idempotency-Key") {
		t.Fatal("a retry must reuse the Idempotency-Key")
	}
	if st, att, _ := f.delivery(t, ev.ID.String()); st != "delivered" || att != 2 {
		t.Fatalf("%s %d", st, att)
	}
}

func TestRefusalIsFinalAndGivingUpIsBounded(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.installed(t, ws)
	f.events = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }
	ev := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev)
	_, _ = f.dispatcher().RunOnce(ctx)
	if st, att, _ := f.delivery(t, ev.ID.String()); st != "failed" || att != 1 {
		t.Fatalf("a 400 is final: %s %d", st, att)
	}

	f.events = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	ev2 := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev2)
	d := f.dispatcher()
	d.MaxAttempts = 3
	for i := 0; i < 6; i++ {
		_, _ = d.RunOnce(ctx)
		f.advance(3 * time.Hour)
	}
	if st, att, _ := f.delivery(t, ev2.ID.String()); st != "failed" || att != 3 {
		t.Fatalf("must give up after MaxAttempts: %s %d", st, att)
	}
}

func TestOpenBreakerDoesNotUseUpAttempts(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.installed(t, ws)
	f.events = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
	var evs []plugins.Event
	for i := 0; i < 8; i++ {
		evs = append(evs, f.event(ws, "revision.created"))
		_ = f.fanout().Handle(ctx, evs[i])
	}
	d := f.dispatcher()
	if n, _ := d.RunOnce(ctx); n != 8 {
		t.Fatal(n)
	}
	if got := len(f.requests()); got != 5 {
		t.Fatalf("the breaker opens after 5 failures, so only 5 calls are made, got %d", got)
	}
	untried := 0
	for _, e := range evs {
		if st, att, _ := f.delivery(t, e.ID.String()); st == "pending" && att == 0 {
			untried++
		}
	}
	if untried != 3 {
		t.Fatalf("3 deliveries were never attempted and keep their attempts: %d", untried)
	}
}

func TestDisabledPluginGetsNothingMoreAndPendingIsCancelled(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	p, _ := f.installed(t, ws)
	ev := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev)
	if _, err := f.svc.SetEnabled(ctx, ws, owner, p.ID, false); err != nil {
		t.Fatal(err)
	}
	_, _ = f.dispatcher().RunOnce(ctx)
	if st, _, _ := f.delivery(t, ev.ID.String()); st != "cancelled" || len(f.requests()) != 0 {
		t.Fatalf("%s, %d requests", st, len(f.requests()))
	}
	ev2 := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev2)
	var n int
	_ = f.db.Owner.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE event_id=$1`, ev2.ID.String()).Scan(&n)
	if n != 0 {
		t.Fatal("a disabled plugin must not be queued new events")
	}
}

func TestFanoutIsOncePerEventAndOnlyForListeners(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.installed(t, ws)
	ev := f.event(ws, "revision.created")
	for i := 0; i < 3; i++ { // the outbox may hand the same event over again
		if err := f.fanout().Handle(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	other := f.event(ws, "publication.requested") // the plugin does not listen for this one
	_ = f.fanout().Handle(ctx, other)
	var n int
	_ = f.db.Owner.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries`).Scan(&n)
	if n != 1 {
		t.Fatalf("deliveries = %d", n)
	}
}

func TestPrivateAddressIsRefusedForGood(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.installed(t, ws)
	ev := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev)
	d := f.dispatcher()
	d.HTTP = plugins.NewClient(plugins.WithAllowHTTP()) // private not allowed
	_, _ = d.RunOnce(ctx)
	if st, att, _ := f.delivery(t, ev.ID.String()); st != "failed" || att != 1 || len(f.requests()) != 0 {
		t.Fatalf("%s %d, %d requests reached the server", st, att, len(f.requests()))
	}
}

func TestSecretRotationAndRemoval(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	p, first := f.installed(t, ws)
	second, err := f.svc.RotateSecret(ctx, ws, owner, p.ID)
	if err != nil || second == first || len(second) != 64 {
		t.Fatalf("%q %v", second, err)
	}
	ev := f.event(ws, "revision.created")
	_ = f.fanout().Handle(ctx, ev)
	_, _ = f.dispatcher().RunOnce(ctx)
	rs := f.requests()
	if len(rs) != 1 || rs[0].Header.Get(plugins.HeaderSignature) != plugins.Sign(rs[0].Body, rs[0].Header.Get(plugins.HeaderTimestamp), []byte(second)) {
		t.Fatal("deliveries are signed with the new secret")
	}
	if _, err := f.svc.RotateSecret(ctx, ws, plugins.Actor{Type: "agent", ID: "x"}, p.ID); !errors.Is(err, plugins.ErrForbidden) {
		t.Fatal(err)
	}
	if err := f.svc.Remove(ctx, ws, owner, p.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = f.db.Owner.QueryRow(ctx, `SELECT count(*) FROM secrets WHERE workspace_id=$1 AND name=$2`, wsA, plugins.SecretName(p.ID)).Scan(&n)
	if n != 0 {
		t.Fatal("removing a plugin deletes its signing secret")
	}
	_ = f.db.Owner.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries`).Scan(&n)
	if n != 0 {
		t.Fatal("removing a plugin deletes its deliveries")
	}
}

func TestInstallNeedsASecretStore(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.svc.Secrets = nil
	if _, _, err := f.svc.Install(ctx, ws, owner, f.srv.URL); !errors.Is(err, plugins.ErrNoSecrets) {
		t.Fatal(err)
	}
}

// A revision made through the content service reaches a plugin: the database
// announces it, the fan-out queues it, the dispatcher sends it.
func TestNewRevisionReachesAPlugin(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.installed(t, ws)
	svc := app.NewContentService(f.db.Runtime, f.ids, f.now)
	res, err := svc.CreateAsset(ctx, content.CreateAssetCommand{WorkspaceID: ws, Actor: content.Actor{Type: "user", ID: "alice"},
		RequestID: "r1", IdempotencyKey: "key-plugin-0001", ContentType: "article", Title: "Hello", Slug: "hello",
		Document: content.CanonicalDocument{SchemaVersion: 1, Metadata: content.DocumentMetadata{Title: "Hello"},
			Blocks: []content.Block{{ID: "b1", Type: "paragraph", Text: "Private words"}}}, Message: "first"})
	if err != nil {
		t.Fatal(err)
	}
	var id, typ string
	var payload []byte
	if err := f.db.Owner.QueryRow(ctx, `SELECT id, event_type, payload FROM outbox_events WHERE aggregate_id=$1`, res.Revision.ID.String()).
		Scan(&id, &typ, &payload); err != nil {
		t.Fatal(err)
	}
	if typ != "revision.created" || id != res.Revision.ID.String() {
		t.Fatalf("the database must announce the revision: %s %s", typ, id)
	}
	if err := f.fanout().Handle(ctx, plugins.Event{ID: res.Revision.ID, WorkspaceID: ws, Type: typ, AggregateID: res.Revision.ID,
		Payload: payload, At: f.now()}); err != nil {
		t.Fatal(err)
	}
	if n, err := f.dispatcher().RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	rs := f.requests()
	if len(rs) != 1 || !contains(string(rs[0].Body), res.Revision.ID.String()) || contains(string(rs[0].Body), "Private words") {
		t.Fatalf("%d requests: %s", len(rs), rs[0].Body)
	}
}

// A bundled plugin goes through the same fanout and dispatcher as any other, and
// its message reaches the address the owner gave, which is never stored in the
// plugins table.
func TestBundledPluginReceivesEvents(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		got = append(got, string(b))
		f.mu.Unlock()
	}))
	t.Cleanup(hook.Close)
	p, err := f.svc.InstallBundled(ctx, ws, owner, "chat-notice", map[string]string{"url": hook.URL + "/T0K3N"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != plugins.StatusEnabled || !plugins.IsBuiltin(p.BaseURL) {
		t.Fatalf("installed: %+v", p)
	}
	var stored string
	if err := f.db.Owner.QueryRow(ctx, `SELECT base_url || manifest::text || coalesce(secret_ref,'') FROM plugins WHERE id=$1`, p.ID.String()).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "T0K3N") {
		t.Fatal("the address was stored in the plugins table")
	}
	if _, err := f.svc.InstallBundled(ctx, ws, owner, "chat-notice", map[string]string{"url": hook.URL}); !errors.Is(err, plugins.ErrExists) {
		t.Fatalf("twice: %v", err)
	}
	// Not listening for revision.created: nothing is queued. Listening for published.
	if err := f.fanout().Handle(ctx, f.event(ws, "revision.created")); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.dispatcher().RunOnce(ctx); n != 0 {
		t.Fatalf("an unsubscribed event was queued: %d", n)
	}
	ev := f.event(ws, "publication.delivered")
	if err := f.fanout().Handle(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if n, err := f.dispatcher().RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if st, _, _ := f.delivery(t, ev.ID.String()); st != "delivered" {
		t.Fatalf("delivery %s", st)
	}
	f.mu.Lock()
	last, n := "", len(got)
	if n > 0 {
		last = got[n-1]
	}
	f.mu.Unlock()
	if n < 2 || !strings.Contains(last, "A post was published") {
		t.Fatalf("messages: %q", got)
	}
	// There is no manifest to refresh and no signing secret to renew.
	if _, err := f.svc.Refresh(ctx, ws, owner, p.ID); !errors.Is(err, plugins.ErrBuiltinAction) {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := f.svc.RotateSecret(ctx, ws, owner, p.ID); !errors.Is(err, plugins.ErrBuiltinAction) {
		t.Fatalf("rotate: %v", err)
	}
	if _, err := f.svc.InstallBundled(ctx, ws, owner, "no-such", nil); !errors.Is(err, plugins.ErrNotBundled) {
		t.Fatalf("unknown: %v", err)
	}
	if err := f.svc.Remove(ctx, ws, owner, p.ID); err != nil {
		t.Fatal(err)
	}
}

// The queries behind the bundled plugins run against the real schema: a post
// that does not exist is "not found", not an error, and a key round-trips.
func TestBundledPluginQueries(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	if _, ok, err := (postgres.Posts{Pool: f.db.Runtime.Pool}).Post(ctx, ws, f.ids.New()); err != nil || ok {
		t.Fatalf("unknown publication: %v %v", ok, err)
	}
	keys := postgres.SiteKeys{Pool: f.db.Runtime.Pool}
	if err := keys.Put(ctx, ws, "indexnow", "k1"); err != nil {
		t.Fatal(err)
	}
	if err := keys.Put(ctx, ws, "indexnow", "k2"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := keys.Value(ctx, ws.String(), "indexnow"); err != nil || !ok || v != "k2" {
		t.Fatalf("%q %v %v", v, ok, err)
	}
	if err := keys.Delete(ctx, ws, "indexnow"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := keys.Value(ctx, ws.String(), "indexnow"); ok {
		t.Fatal("key not deleted")
	}
}

// Adding Search ping publishes its key for the blog to serve, and removing it
// takes the key down.
func TestSearchPingPublishesItsKey(t *testing.T) {
	f, ctx, ws := setup(t), context.Background(), identity.MustParse(wsA)
	f.svc.Keys = postgres.SiteKeys{Pool: f.db.Runtime.Pool}
	f.svc.HTTP = plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())
	// A blog that serves whatever key it is asked for stands in for the real one.
	blog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, ok, _ := f.svc.Keys.(postgres.SiteKeys).Value(ctx, wsA, "indexnow")
		if !ok || r.URL.Path != "/indexnow/"+v+".txt" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(v))
	}))
	t.Cleanup(blog.Close)
	f.svc.BlogURL = blog.URL
	p, err := f.svc.InstallBundled(ctx, ws, owner, "indexnow", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.svc.Keys.(postgres.SiteKeys).Value(ctx, wsA, "indexnow"); !ok {
		t.Fatal("the key was not published")
	}
	if err := f.svc.Remove(ctx, ws, owner, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.svc.Keys.(postgres.SiteKeys).Value(ctx, wsA, "indexnow"); ok {
		t.Fatal("the key outlived the plugin")
	}
	// A blog that does not serve the key refuses it, and leaves nothing behind.
	f.svc.BlogURL = f.srv.URL
	if _, err := f.svc.InstallBundled(ctx, ws, owner, "indexnow", nil); !errors.Is(err, plugins.ErrBuiltinRefused) {
		t.Fatalf("blog without the key: %v", err)
	}
	if _, ok, _ := f.svc.Keys.(postgres.SiteKeys).Value(ctx, wsA, "indexnow"); ok {
		t.Fatal("a failed install left its key")
	}
	if list, _ := f.svc.List(ctx, ws); len(list) != 0 {
		t.Fatalf("a failed install left a plugin: %d", len(list))
	}
}
