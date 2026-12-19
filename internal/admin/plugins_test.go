package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/admin"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/pluginstub"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

// The owner installs a plugin, reads what it asks for, approves it, adds its
// destination and removes it: all through the pages, with the CSRF rules intact.
func TestPluginsPages(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	ids := identity.NewSystemGenerator()
	wsID := identity.MustParse(ws)
	keys, err := secrets.NewStore(db.Runtime.Pool, strings.Repeat("m", 32))
	if err != nil {
		t.Fatal(err)
	}
	stub := pluginstub.New("", time.Now)
	plug := httptest.NewServer(stub)
	t.Cleanup(plug.Close)

	psvc := &plugins.Service{UoW: db.Runtime, Store: postgres.PluginStore{DB: db.Runtime}, Audit: postgres.AuditRepo{}, Secrets: keys, IDs: ids,
		Clock: time.Now, HTTP: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())}
	dir := &plugins.Directory{Store: postgres.PluginStore{DB: db.Runtime}, Secrets: secrets.Combined{Stored: keys}, Clock: time.Now,
		HTTP: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())}
	pubs := app.WithPlugins(app.NewPublishingService(db.Runtime, ids, time.Now, app.WithSites(app.NewAdapters(db.Runtime, ids, time.Now, "https://blog.test"), secrets.Combined{Stored: keys})), dir)

	idp := newProvider(t)
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	h, err := admin.NewHandler(ctx, admin.Config{BaseURL: srv.URL, Issuer: idp.URL, ClientID: "client", ClientSecret: "secret",
		AllowedEmails: []string{"owner@example.com"}, SessionKey: strings.Repeat("k", 32), WorkspaceID: wsID},
		admin.Services{Content: app.NewContentService(db.Runtime, ids, time.Now), Publishing: pubs, Plugins: psvc, Keys: keys,
			Sites: admin.DefaultSites(plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()), plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()).CheckURL),
			Posts: admin.PostList{Pool: db.Runtime.Pool}, Data: admin.Queries{Pool: db.Runtime.Pool}},
		slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	handler = h
	jar, _ := cookiejar.New(nil)
	me := browser{t, srv.URL, &http.Client{Jar: jar}}
	signedOut := browser{t, srv.URL, &http.Client{}}

	// Signed out: nothing is shown and nothing can be installed.
	if _, page, _ := signedOut.do("GET", "/plugins", nil, ""); strings.Contains(page, "Add one that runs elsewhere") || !strings.Contains(page, "Sign in") {
		t.Fatal("plugins page shown to a signed-out visitor")
	}
	if code, _, _ := signedOut.do("POST", "/plugins", url.Values{"address": {plug.URL}}, ""); code == 200 {
		t.Fatalf("a signed-out visitor installed a plugin: %d", code)
	}
	if n, _ := psvc.List(ctx, wsID); len(n) != 0 {
		t.Fatal("plugin installed without signing in")
	}

	me.do("GET", "/login", nil, "")
	_, page, _ := me.do("GET", "/plugins", nil, "")
	if !strings.Contains(page, "Add one that runs elsewhere") || !strings.Contains(page, `href="/plugins"`) ||
		!strings.Contains(page, "How it works") || !strings.Contains(page, "Chat notice") || !strings.Contains(page, "Webhook") {
		t.Fatalf("plugins page and menu entry: %s", page)
	}
	csrf := field(t, page, "csrf")

	// Writes need the token and the right origin.
	if code, _, _ := me.do("POST", "/plugins", url.Values{"address": {plug.URL}}, srv.URL); code != 403 {
		t.Fatalf("no token: %d", code)
	}
	if code, _, _ := me.do("POST", "/plugins", url.Values{"csrf": {csrf}, "address": {plug.URL}}, "https://evil.test"); code != 403 {
		t.Fatalf("other origin: %d", code)
	}
	// A bad address explains itself and installs nothing.
	code, page, _ := me.do("POST", "/plugins", url.Values{"csrf": {csrf}, "address": {"http://user:pw@host.test/"}}, srv.URL)
	if code != 422 || !strings.Contains(page, "not valid") {
		t.Fatalf("bad address: %d %s", code, page)
	}

	// Install: the secret shows once, and the plugin waits for approval.
	code, page, at := me.do("POST", "/plugins", url.Values{"csrf": {csrf}, "address": {plug.URL}}, srv.URL)
	if code != 200 || !strings.Contains(page, "Waiting for your approval") || !strings.Contains(page, "data-secret") {
		t.Fatalf("install: %d %s", code, page)
	}
	secret := regexp.MustCompile(`data-secret>([0-9a-f]{64})<`).FindStringSubmatch(page)
	if secret == nil {
		t.Fatalf("no signing secret shown: %s", page)
	}
	stub.SetSecret(secret[1])
	list, _ := psvc.List(ctx, wsID)
	if len(list) != 1 || list[0].Status != plugins.StatusPending || len(list[0].ApprovedScopes) != 0 {
		t.Fatalf("installed state: %+v", list)
	}
	id := list[0].ID.String()
	_ = at
	_, page, _ = me.do("GET", "/plugins/"+id, nil, "")
	if strings.Contains(page, secret[1]) {
		t.Fatal("the secret was shown again")
	}
	if !strings.Contains(page, "Approve and turn on") || strings.Contains(page, "Add destination") {
		t.Fatalf("a pending plugin offers approval only: %s", page)
	}
	if code, page, _ := me.do("POST", "/plugins/"+id+"/destination", url.Values{"csrf": {csrf}, "account": {"site-1"}}, srv.URL); code != 422 {
		t.Fatalf("a destination on a plugin that is not on: %d %s", code, page)
	}

	// Approve.
	code, page, _ = me.do("POST", "/plugins/"+id+"/approve", url.Values{"csrf": {csrf}}, srv.URL)
	if code != 200 || !strings.Contains(page, "Approved") || !strings.Contains(page, "Add destination") {
		t.Fatalf("approve: %d %s", code, page)
	}
	if p, _ := psvc.Get(ctx, wsID, list[0].ID); p.Status != plugins.StatusEnabled || len(p.ApprovedScopes) == 0 {
		t.Fatalf("after approve: %+v", p)
	}

	// Add the destination it provides, then it shows in the list of places to publish.
	code, page, _ = me.do("POST", "/plugins/"+id+"/destination", url.Values{"csrf": {csrf}, "account": {"site-1"}}, srv.URL)
	if code != 200 || !strings.Contains(page, "site-1") {
		t.Fatalf("destination: %d %s", code, page)
	}
	if dests, _ := pubs.ListDestinations(ctx, wsID); len(dests) != 1 || dests[0].Kind != "stub_pages" {
		t.Fatalf("destinations: %+v", dests)
	}
	if code, _, _ := me.do("POST", "/plugins/"+id+"/destination", url.Values{"csrf": {csrf}, "account": {"site-1"}}, srv.URL); code != 422 {
		t.Fatalf("the same destination twice: %d", code)
	}

	// Off and on; a new secret shows once and the old one stops working.
	if code, page, _ := me.do("POST", "/plugins/"+id+"/off", url.Values{"csrf": {csrf}}, srv.URL); code != 200 || !strings.Contains(page, "Turn on") {
		t.Fatalf("off: %d", code)
	}
	if code, _, _ := me.do("POST", "/plugins/"+id+"/on", url.Values{"csrf": {csrf}}, srv.URL); code != 200 {
		t.Fatalf("on: %d", code)
	}
	_, page, _ = me.do("POST", "/plugins/"+id+"/secret", url.Values{"csrf": {csrf}}, srv.URL)
	renewed := regexp.MustCompile(`data-secret>([0-9a-f]{64})<`).FindStringSubmatch(page)
	if renewed == nil || renewed[1] == secret[1] {
		t.Fatalf("new secret: %s", page)
	}

	// Removal needs the box ticked, and is refused while a destination uses the plugin.
	if code, _, _ := me.do("POST", "/plugins/"+id+"/remove", url.Values{"csrf": {csrf}}, srv.URL); code != 422 {
		t.Fatalf("remove unconfirmed: %d", code)
	}
	code, page, _ = me.do("POST", "/plugins/"+id+"/remove", url.Values{"csrf": {csrf}, "sure": {"yes"}}, srv.URL)
	if code != 422 || !strings.Contains(page, "cannot be deleted") {
		t.Fatalf("remove in use: %d %s", code, page)
	}
	// Unknown and foreign ids are plain not-found pages.
	if code, _, _ := me.do("GET", "/plugins/01J00000000000000000000ZZZ", nil, ""); code != 404 {
		t.Fatalf("unknown: %d", code)
	}
	if code, _, _ := me.do("GET", "/plugins/nonsense", nil, ""); code != 404 {
		t.Fatalf("malformed: %d", code)
	}

	// A plugin without destinations goes away with its secret.
	other := pluginstub.New("", time.Now)
	other.Manifest = strings.Replace(strings.Replace(pluginstub.Manifest, `"stub_pages"`, `"stub_other"`, 1), `"stubpages"`, `"stubother"`, 1)
	oserv := httptest.NewServer(other)
	t.Cleanup(oserv.Close)
	_, _, _ = me.do("POST", "/plugins", url.Values{"csrf": {csrf}, "address": {oserv.URL}}, srv.URL)
	list, _ = psvc.List(ctx, wsID)
	if len(list) != 2 {
		t.Fatalf("second plugin not installed: %+v", list)
	}
	var gone identity.ID
	for _, p := range list {
		if p.Name != "stubpages" {
			gone = p.ID
		}
	}
	code, page, _ = me.do("POST", "/plugins/"+gone.String()+"/remove", url.Values{"csrf": {csrf}, "sure": {"yes"}}, srv.URL)
	if code != 200 || !strings.Contains(page, "Removed") {
		t.Fatalf("remove: %d %s", code, page)
	}
	if list, _ = psvc.List(ctx, wsID); len(list) != 1 {
		t.Fatalf("after remove: %d", len(list))
	}

	// A bundled plugin: it needs no server. The address is tested, a bad one adds
	// nothing, and a good one is on at once and never shown again.
	var hits []string
	var refuse bool
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hits = append(hits, string(b))
		if refuse {
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(hook.Close)
	refuse = true
	code, page, _ = me.do("POST", "/plugins-bundled/chat-notice", url.Values{"csrf": {csrf}, "url": {hook.URL + "/secret-token"}}, srv.URL)
	if code != 422 || !strings.Contains(page, "test did not go through") || !strings.Contains(page, "Test it and add it") {
		t.Fatalf("a refused address: %d %s", code, page)
	}
	if list, _ = psvc.List(ctx, wsID); len(list) != 1 {
		t.Fatalf("a refused address added a plugin: %d", len(list))
	}
	refuse = false
	code, page, _ = me.do("POST", "/plugins-bundled/chat-notice", url.Values{"csrf": {csrf}, "url": {hook.URL + "/secret-token"}}, srv.URL)
	if code != 200 || !strings.Contains(page, "Added and on") || !strings.Contains(page, "Ships with HCI") ||
		strings.Contains(page, "secret-token") || strings.Contains(page, "New signing secret") {
		t.Fatalf("add bundled: %d %s", code, page)
	}
	if len(hits) < 2 || !strings.Contains(hits[len(hits)-1], "HCI is connected") {
		t.Fatalf("no test message sent: %v", hits)
	}
	if code, _, _ = me.do("POST", "/plugins-bundled/nothing", url.Values{"csrf": {csrf}, "url": {hook.URL}}, srv.URL); code != 422 {
		t.Fatalf("unknown bundled plugin: %d", code)
	}
	_, page, _ = me.do("GET", "/plugins", nil, "")
	if strings.Contains(page, `action="/plugins-bundled/chat-notice"`) || !strings.Contains(page, `action="/plugins-bundled/webhook"`) {
		t.Fatalf("catalog after adding: %s", page)
	}

	// Connecting a WordPress site: the details are checked with the site, kept
	// encrypted, never shown again, and the site becomes a destination.
	wp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wp-json/wp/v2/users/me" {
			http.NotFound(w, r)
			return
		}
		if u, p, _ := r.BasicAuth(); u != "me" || p != "app-pw-1234" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"name":"Me"}`))
	}))
	t.Cleanup(wp.Close)
	if code, out, _ := me.do("POST", "/connect-site/wordpress", url.Values{"csrf": {csrf}, "site": {wp.URL}, "user": {"me"}, "password": {"wrong-pw-9999"}}, srv.URL); code != 422 ||
		strings.Contains(out, "wrong-pw-9999") || !strings.Contains(out, "did not accept") {
		t.Fatalf("wrong credentials: %d %s", code, out)
	}
	if code, out, _ := me.do("POST", "/connect-site/wordpress", url.Values{"csrf": {csrf}, "site": {wp.URL}, "user": {"me"}}, srv.URL); code != 422 || !strings.Contains(out, "Fill in") {
		t.Fatalf("missing password: %d %s", code, out)
	}
	if code, _, _ := me.do("POST", "/connect-site/nothing", url.Values{"csrf": {csrf}}, srv.URL); code != 422 {
		t.Fatalf("unknown site: %d", code)
	}
	if code, _, _ := me.do("POST", "/connect-site/wordpress", url.Values{"site": {wp.URL}, "user": {"me"}, "password": {"app-pw-1234"}}, srv.URL); code != 403 {
		t.Fatalf("no token: %d", code)
	}
	code, out, _ := me.do("POST", "/connect-site/wordpress", url.Values{"csrf": {csrf}, "site": {wp.URL}, "user": {"me"}, "password": {"app-pw-1234"}}, srv.URL)
	if code != 200 || !strings.Contains(out, "WordPress") || strings.Contains(out, "app-pw-1234") || !strings.Contains(out, "Saved here, encrypted") {
		t.Fatalf("connect: %d %s", code, out)
	}
	dests, _ := pubs.ListDestinations(ctx, wsID)
	var wpDest bool
	for _, d := range dests {
		wpDest = wpDest || (d.Kind == "wordpress" && strings.HasPrefix(d.ConfigRef, "db:"))
	}
	if !wpDest {
		t.Fatalf("no WordPress destination: %+v", dests)
	}
	// Connecting again replaces the details and adds no second destination.
	_, _, _ = me.do("POST", "/connect-site/wordpress", url.Values{"csrf": {csrf}, "site": {wp.URL}, "user": {"me"}, "password": {"app-pw-1234"}}, srv.URL)
	n := 0
	dests, _ = pubs.ListDestinations(ctx, wsID)
	for _, d := range dests {
		if d.Kind == "wordpress" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d WordPress destinations", n)
	}
}
