package admin_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/admin"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const ws = "01J00000000000000000000A01"

// provider is a minimal OpenID Connect server that signs in whoever the test says.
type provider struct {
	*httptest.Server
	key      *rsa.PrivateKey
	claims   map[string]any // overrides for the next token
	signWith *rsa.PrivateKey
	nonce    string
	pkce     string
}

func newProvider(t *testing.T) *provider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{key: key}
	mux := http.NewServeMux()
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	send := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		send(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.nonce, p.pkce = q.Get("nonce"), q.Get("code_challenge")
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=c&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != p.pkce {
			http.Error(w, "bad verifier", http.StatusBadRequest)
			return
		}
		claims := map[string]any{"iss": p.URL, "aud": "client", "sub": "u1", "email": "Owner@example.com", "email_verified": true,
			"nonce": p.nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		for k, v := range p.claims {
			claims[k] = v
		}
		signer := p.signWith
		if signer == nil {
			signer = key
		}
		s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signer}, (&jose.SignerOptions{}).WithHeader("kid", "k"))
		if err != nil {
			t.Error(err)
		}
		body, _ := json.Marshal(claims)
		obj, err := s.Sign(body)
		if err != nil {
			t.Error(err)
		}
		tok, _ := obj.CompactSerialize()
		send(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": tok})
	})
	return p
}

type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func (b browser) do(method, path string, form url.Values, origin string) (int, string, *url.URL) {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	u := path
	if !strings.HasPrefix(u, "http") {
		u = b.base + path
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out), res.Request.URL
}

func field(t *testing.T, page, name string) string {
	t.Helper()
	m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no %s field in page:\n%s", name, page)
	}
	return m[1]
}

func TestSignInAndEdit(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t) // services run as the least-privileged runtime role
	db.Workspace(t, ws, "w")
	ids := identity.NewSystemGenerator()
	wsID := identity.MustParse(ws)
	// A stand-in for DEV and a real encrypted key store.
	var sent []string
	var made []map[string]any
	var mu sync.Mutex
	dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != "test-only-dev-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/users/me":
			_, _ = w.Write([]byte(`{"username":"writer"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/articles":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			sent = append(sent, string(body))
			mu.Unlock()
			var in struct {
				Article map[string]any `json:"article"`
			}
			_ = json.Unmarshal(body, &in)
			mu.Lock()
			n := len(made) + 7
			mu.Unlock()
			in.Article["id"], in.Article["url"], in.Article["tag_list"] = n, fmt.Sprintf("https://dev.test/writer/%d", n), []string{}
			delete(in.Article, "tags")
			mu.Lock()
			made = append(made, in.Article)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(in.Article)
		default: // the account's article lists
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Query().Get("page") > "1" || made == nil {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode(made)
		}
	}))
	t.Cleanup(dev.Close)
	keys, err := secrets.NewStore(db.Runtime.Pool, strings.Repeat("m", 32))
	if err != nil {
		t.Fatal(err)
	}
	sec := secrets.Combined{Stored: keys}
	adapters := func() publishing.Registry {
		return app.WithDevTo(app.NewAdapters(db.Runtime, ids, time.Now, "https://blog.test"), dev.URL, sec)
	}
	pubs := app.NewPublishingService(db.Runtime, ids, time.Now, adapters())
	if _, err := pubs.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: wsID,
		Actor: publishing.Actor{Type: "system", ID: "t"}, Kind: "owned_blog", AccountID: "main"}); err != nil {
		t.Fatal(err)
	}
	// Publishing happens in the worker, as in production.
	worker := app.NewPublishingWorker(db.Runtime, ids, time.Now, adapters(), "test")
	wctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(wctx, 50*time.Millisecond, func(context.Context, publishing.OutboxEvent) error { return nil })
	}()
	t.Cleanup(func() { stop(); <-done })

	idp := newProvider(t)
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	now := time.Now
	h, err := admin.NewHandler(ctx, admin.Config{BaseURL: srv.URL, Issuer: idp.URL, ClientID: "client", ClientSecret: "secret",
		AllowedEmails: []string{" owner@example.com "}, SessionKey: strings.Repeat("k", 32), WorkspaceID: wsID},
		admin.Services{Content: app.NewContentService(db.Runtime, ids, time.Now), Publishing: pubs,
			Posts: admin.PostList{Pool: db.Runtime.Pool}, Media: &media.Store{Pool: db.Runtime.Pool, WorkspaceID: ws},
			Keys: keys, DevTo: devto.New(dev.URL, sec), Data: admin.Queries{Pool: db.Runtime.Pool}}, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return now() })
	if err != nil {
		t.Fatal(err)
	}
	handler = h
	newBrowser := func() browser {
		jar, _ := cookiejar.New(nil)
		return browser{t, srv.URL, &http.Client{Jar: jar}}
	}

	// Signed out: no content, and no writes.
	out := newBrowser()
	if code, page, _ := out.do("GET", "/", nil, ""); code != 200 || !strings.Contains(page, "Sign in to write") || strings.Contains(page, "Posts</h1>") {
		t.Fatalf("signed out home: %d", code)
	}
	if code, page, _ := out.do("POST", "/new", url.Values{"title": {"x"}, "body": {"my words"}}, ""); code != 401 || !strings.Contains(page, "my words") {
		t.Fatalf("signed out post: %d", code)
	}

	// Sign-ins that must fail.
	wrong, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, set := range map[string]func(){
		"unverified email": func() { idp.claims = map[string]any{"email_verified": false} },
		"other account":    func() { idp.claims = map[string]any{"email": "intruder@example.com"} },
		"wrong audience":   func() { idp.claims = map[string]any{"aud": "someone-else"} },
		"wrong issuer":     func() { idp.claims = map[string]any{"iss": "https://evil.test"} },
		"wrong nonce":      func() { idp.claims = map[string]any{"nonce": "replayed"} },
		"expired":          func() { idp.claims = map[string]any{"exp": time.Now().Add(-time.Hour).Unix()} },
		"wrong key":        func() { idp.signWith = wrong },
	} {
		idp.claims, idp.signWith = nil, nil
		set()
		b := newBrowser()
		if code, _, _ := b.do("GET", "/login", nil, ""); code != 403 {
			t.Errorf("%s: status %d", name, code)
		}
		if _, page, _ := b.do("GET", "/", nil, ""); !strings.Contains(page, "Sign in to write") {
			t.Errorf("%s: got a session", name)
		}
	}
	idp.claims, idp.signWith = nil, nil
	if code, _, _ := out.do("GET", "/auth/callback?code=c&state=guess", nil, ""); code != 403 {
		t.Errorf("callback without a login cookie: %d", code)
	}
	forged := newBrowser()
	u, _ := url.Parse(srv.URL)
	body := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x","email":"owner@example.com","csrf":"c","exp":99999999999}`))
	forged.c.Jar.SetCookies(u, []*http.Cookie{{Name: "hci_session", Value: body + ".AAAA"}})
	if _, page, _ := forged.do("GET", "/", nil, ""); !strings.Contains(page, "Sign in to write") {
		t.Error("forged cookie accepted")
	}

	// The owner signs in, writes and previews.
	me := newBrowser()
	code, page, _ := me.do("GET", "/login", nil, "")
	if code != 200 || !strings.Contains(page, "Nothing is out of step</h1>") {
		t.Fatalf("sign in: %d %s", code, page)
	}
	_, page, _ = me.do("GET", "/new", nil, "")
	csrf := field(t, page, "csrf")
	draft := func(extra url.Values) url.Values {
		v := url.Values{"csrf": {csrf}, "title": {`First <b>post</b>`}, "slug": {""}, "tags": {"go, notes"},
			"description": {"About it"}, "body": {"Hello **there**.\n\n<script>alert(1)</script>\n"}, "nonce": {field(t, page, "nonce")}}
		for k, x := range extra {
			v[k] = x
		}
		return v
	}
	for name, c := range map[string]struct {
		form   url.Values
		origin string
	}{
		"no token":     {draft(url.Values{"csrf": {""}}), ""},
		"other origin": {draft(nil), "https://evil.test"},
	} {
		if code, _, _ := me.do("POST", "/new", c.form, c.origin); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
	}
	code, preview, _ := me.do("POST", "/new", draft(url.Values{"do": {"preview"}}), srv.URL)
	if code != 200 || !strings.Contains(preview, "<strong>there</strong>") || strings.Contains(preview, "<script>") || strings.Contains(preview, "<b>post</b>") {
		t.Fatalf("preview: %d %s", code, preview)
	}

	// Saving twice with one form makes one post.
	first := draft(url.Values{"do": {"save"}})
	code, page, at := me.do("POST", "/new", first, srv.URL)
	if code != 200 || !strings.Contains(page, "Saved.") {
		t.Fatalf("save: %d %s", code, page)
	}
	postPath := at.Path
	if _, _, again := me.do("POST", "/new", first, srv.URL); again.Path != postPath {
		t.Errorf("double submit made a second post: %s", again.Path)
	}
	slug := field(t, page, "slug")
	if slug == "" {
		t.Fatal("no address was made from the title")
	}
	dest := field(t, page, "destination")

	publish := func(page, do string) (int, string) {
		path := postPath + "/publish"
		if do == "unpublish" {
			path = postPath + "/takedown"
		}
		code, out, _ := me.do("POST", path, url.Values{"csrf": {csrf}, "base": {field(t, page, "base")},
			"nonce": {field(t, page, "nonce")}, "destination": {dest}, "do": {do}}, srv.URL)
		return code, out
	}
	livePost := func() (title, html string, removed bool) {
		var gone *time.Time
		if err := db.Owner.QueryRow(ctx, `SELECT title, html, removed_at FROM owned_blog_posts WHERE slug=$1 ORDER BY created_at DESC LIMIT 1`, slug).
			Scan(&title, &html, &gone); err != nil {
			t.Fatal(err)
		}
		return title, html, gone != nil
	}
	if code, out := publish(page, "publish"); code != 200 || !strings.Contains(out, "s-published") {
		t.Fatalf("publish: %d %s", code, out)
	}
	if _, html, _ := livePost(); !strings.Contains(html, "<strong>there</strong>") || strings.Contains(html, "<script>") {
		t.Fatalf("published html: %s", html)
	}

	// Edit the title; publishing sends it.
	_, page, _ = me.do("GET", postPath, nil, "")
	stale := page
	code, page, _ = me.do("POST", postPath, url.Values{"csrf": {csrf}, "base": {field(t, page, "base")}, "nonce": {field(t, page, "nonce")},
		"title": {"Renamed"}, "body": {"Second version."}, "do": {"save"}}, srv.URL)
	if code != 200 || !strings.Contains(page, "changes not published") {
		t.Fatalf("save edit: %d %s", code, page)
	}
	if code, out := publish(stale, "publish"); code != 409 || !strings.Contains(out, "changed after you opened") {
		t.Errorf("publish from an old page: %d", code)
	}
	if code, out := publish(page, "publish"); code != 200 {
		t.Fatalf("republish: %d %s", code, out)
	}
	if title, html, _ := livePost(); title != "Renamed" || !strings.Contains(html, "Second version.") {
		t.Fatalf("after update: %q %s", title, html)
	}

	// Saving from an old page does not replace newer work, and keeps the text.
	code, out2, _ := me.do("POST", postPath, url.Values{"csrf": {csrf}, "base": {field(t, stale, "base")}, "nonce": {field(t, stale, "nonce")},
		"title": {"Stale"}, "body": {"stale words"}, "do": {"save"}}, srv.URL)
	if code != 409 || !strings.Contains(out2, "stale words") || !strings.Contains(out2, "changed somewhere else") {
		t.Fatalf("stale save: %d %s", code, out2)
	}
	_, page, _ = me.do("GET", postPath, nil, "")
	if !strings.Contains(page, "Second version.") {
		t.Error("stale save replaced the newer text")
	}

	// An old version can be loaded again.
	m := regexp.MustCompile(`href="[^"]*\?rev=([0-9A-Z]{26})">Version 1<`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no history link")
	}
	if _, old, _ := me.do("GET", postPath+"?rev="+m[1], nil, ""); !strings.Contains(old, "Hello **there**.") {
		t.Error("old version not loaded")
	}

	if code, out := publish(page, "unpublish"); code != 200 {
		t.Fatalf("unpublish: %d %s", code, out)
	}
	if _, _, removed := livePost(); !removed {
		t.Error("post still public")
	}
	if _, list, _ := me.do("GET", "/", nil, ""); !strings.Contains(list, "Renamed</a>") {
		t.Errorf("list does not show the new title")
	}

	// Pictures: upload needs the session and token; the cover reaches the blog.
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	upload := func(b browser, token, origin string, data []byte) (int, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		f, _ := mw.CreateFormFile("file", "a.png")
		_, _ = f.Write(data)
		_ = mw.Close()
		req, _ := http.NewRequest("POST", srv.URL+"/media", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-CSRF-Token", token)
		req.Header.Set("Origin", origin)
		res, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct{ URL string }
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out.URL
	}
	for name, c := range map[string]struct {
		b             browser
		token, origin string
		data          []byte
		want          int
	}{
		"signed out":    {out, csrf, srv.URL, pic.Bytes(), 401},
		"no token":      {me, "", srv.URL, pic.Bytes(), 403},
		"other site":    {me, csrf, "https://evil.test", pic.Bytes(), 403},
		"not a picture": {me, csrf, srv.URL, []byte("<svg onload=alert(1)>"), 415},
	} {
		if code, _ := upload(c.b, c.token, c.origin, c.data); code != c.want {
			t.Errorf("upload %s: %d", name, code)
		}
	}
	code, address := upload(me, csrf, srv.URL, pic.Bytes())
	if code != 200 || !strings.HasPrefix(address, "/media/") {
		t.Fatalf("upload: %d %q", code, address)
	}
	if code, _, _ := me.do("GET", address, nil, ""); code != 200 {
		t.Errorf("picture not served: %d", code)
	}
	if _, page, _ := out.do("GET", address, nil, ""); !strings.Contains(page, "Sign in to write") {
		t.Error("picture served to a signed-out visitor of the editor")
	}
	_, page, _ = me.do("GET", postPath, nil, "")
	code, page, _ = me.do("POST", postPath, url.Values{"csrf": {csrf}, "base": {field(t, page, "base")}, "nonce": {field(t, page, "nonce")},
		"title": {"Renamed"}, "cover": {address}, "body": {"With a picture.\n\n![a square](" + address + ")\n"}, "do": {"save"}}, srv.URL)
	if code != 200 || field(t, page, "cover") != address {
		t.Fatalf("save with cover: %d", code)
	}
	if code, out := publish(page, "publish"); code != 200 {
		t.Fatalf("publish with picture: %d %s", code, out)
	}
	var doc, html string
	if err := db.Owner.QueryRow(ctx, `SELECT document->'metadata'->>'cover', html FROM owned_blog_posts WHERE slug=$1 AND removed_at IS NULL`,
		slug).Scan(&doc, &html); err != nil || doc != address || !strings.Contains(html, `src="`+address+`"`) {
		t.Fatalf("published cover %q html %s err %v", doc, html, err)
	}
	if _, list, _ := me.do("GET", "/?show=published&q=renam", nil, ""); !strings.Contains(list, "Renamed</a>") {
		t.Error("filtered list lost the post")
	}
	if _, list, _ := me.do("GET", "/?q=zzz", nil, ""); !strings.Contains(list, "Nothing matches") {
		t.Error("search did not filter")
	}

	// Connections: a key is checked, stored encrypted and never shown.
	if code, out, _ := me.do("POST", "/connections/devto", url.Values{"csrf": {csrf}, "key": {"wrong-key"}}, srv.URL); code != 422 || strings.Contains(out, "wrong-key") {
		t.Errorf("bad key: %d", code)
	}
	code, out2, _ = me.do("POST", "/connections/devto", url.Values{"csrf": {csrf}, "key": {"test-only-dev-key"}}, srv.URL)
	if code != 200 || !strings.Contains(out2, "writer") || strings.Contains(out2, "test-only-dev-key") {
		t.Fatalf("connect: %d %s", code, out2)
	}
	// One button publishes to every ticked place, the blog first.
	_, page, _ = me.do("GET", postPath, nil, "")
	ticked := regexp.MustCompile(`name="destination" value="([0-9A-Z]{26})" checked> <strong>`).FindAllStringSubmatch(page, -1)
	if len(ticked) != 2 {
		t.Fatalf("want two places, got %d", len(ticked))
	}
	if !strings.Contains(page, `name="draft" value="1" checked`) {
		t.Error("a new DEV article must default to draft")
	}
	code, out2, _ = me.do("POST", postPath+"/publish", url.Values{"csrf": {csrf}, "base": {field(t, page, "base")},
		"nonce": {field(t, page, "nonce")}, "destination": {ticked[0][1], ticked[1][1]}}, srv.URL)
	if code != 200 || strings.Count(out2, "s-published") != 2 {
		t.Fatalf("publish to both: %d %s", code, out2)
	}
	mu.Lock()
	if len(sent) != 1 || !strings.Contains(sent[0], `"canonical_url":"https://blog.test/`) {
		t.Errorf("DEV got %v", sent)
	}
	mu.Unlock()
	// The board shows both places, and sending from it comes back to it.
	_, home, _ := me.do("GET", "/", nil, "")
	if !strings.Contains(home, `aria-label="Blog: Live"`) || !strings.Contains(home, `aria-label="Email: Not sent"`) {
		t.Errorf("board: %s", home)
	}
	code, out2, _ = me.do("GET", "/activity", nil, "")
	if code != 200 || !strings.Contains(out2, "DEV.to") || !strings.Contains(out2, "Check destination") {
		t.Errorf("activity: %d %s", code, out2)
	}

	// A DEV draft stays a draft when published again from the same page controls.
	_, page, _ = me.do("GET", postPath, nil, "")
	if strings.Contains(page, `name="draft"`) {
		t.Error("draft box offered for a public article")
	}
	_, fresh, at := me.do("POST", "/new", url.Values{"csrf": {csrf}, "title": {"Draft only"}, "body": {"words"}, "nonce": {"d1"}, "do": {"save"}}, srv.URL)
	devID := regexp.MustCompile(`value="([0-9A-Z]{26})" checked> <strong>DEV.to`).FindStringSubmatch(fresh)[1]
	_, fresh, _ = me.do("POST", at.Path+"/publish", url.Values{"csrf": {csrf}, "base": {field(t, fresh, "base")},
		"nonce": {field(t, fresh, "nonce")}, "destination": {devID}, "draft": {"1"}}, srv.URL)
	if !regexp.MustCompile(`name="draft" value="1" checked`).MatchString(fresh) {
		t.Fatalf("a draft must stay ticked as draft: %s", fresh)
	}

	// The stale save above left a conflict; merge it.
	_, list, _ := me.do("GET", "/conflicts", nil, "")
	cm := regexp.MustCompile(`href="/conflicts/([0-9A-Z]{26})"`).FindStringSubmatch(list)
	if cm == nil {
		t.Fatalf("no conflict listed: %s", list)
	}
	_, cpage, _ := me.do("GET", "/conflicts/"+cm[1], nil, "")
	if !strings.Contains(cpage, "stale words") || !strings.Contains(cpage, `class="add"`) {
		t.Fatalf("conflict page: %s", cpage)
	}
	code, out2, _ = me.do("POST", "/conflicts/"+cm[1], url.Values{"csrf": {csrf}, "head": {field(t, cpage, "head")},
		"body": {"---\ntitle: Renamed\n---\nBoth versions, merged.\n"}, "do": {"merge"}}, srv.URL)
	if code != 200 || !strings.Contains(out2, "Resolved.") {
		t.Fatalf("merge: %d %s", code, out2)
	}
	if _, merged, _ := me.do("GET", postPath, nil, ""); !strings.Contains(merged, "Both versions, merged.") {
		t.Error("merged text is not the latest")
	}

	// Sources: import a file, then update it.
	file := func(path, name, text string) (int, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("csrf", csrf)
		f, _ := mw.CreateFormFile("file", name)
		_, _ = f.Write([]byte(text))
		_ = mw.Close()
		req, _ := http.NewRequest("POST", srv.URL+path, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", srv.URL)
		res, err := me.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, out := file("/sources/import", "hello.md", "# From a file\n\nFirst.\n"); code != 200 || !strings.Contains(out, "Imported as a new post") {
		t.Fatalf("import: %d %s", code, out)
	}
	_, list, _ = me.do("GET", "/sources", nil, "")
	sm := regexp.MustCompile(`href="/sources/([0-9A-Z]{26})"`).FindStringSubmatch(list)
	if sm == nil {
		t.Fatalf("no source listed: %s", list)
	}
	if code, out := file("/sources/"+sm[1]+"/file", "hello.md", "# From a file\n\nSecond.\n"); code != 200 || !strings.Contains(out, "file&#39;s text") {
		t.Fatalf("ingest: %d %s", code, out)
	}
	if code, out, _ := me.do("POST", "/sources/"+sm[1], url.Values{"csrf": {csrf}, "location": {"hello.md"}, "authority": {"read_only"}}, srv.URL); code != 200 || !strings.Contains(out, "Saved.") {
		t.Errorf("update source: %d %s", code, out)
	}

	// A forgotten key is gone.
	_, page, _ = me.do("GET", "/connections", nil, "")
	fm := regexp.MustCompile(`/connections/([0-9A-Z]{26})/forget`).FindStringSubmatch(page)
	if code, out, _ := me.do("POST", "/connections/"+fm[1]+"/forget", url.Values{"csrf": {csrf}}, srv.URL); code != 200 || !strings.Contains(out, "No key") {
		t.Errorf("forget: %d", code)
	}
	var left int
	if err := db.Owner.QueryRow(ctx, `SELECT count(*) FROM secrets`).Scan(&left); err != nil || left != 0 {
		t.Error("key still stored", left, err)
	}

	// Sessions end.
	now = func() time.Time { return time.Now().Add(13 * time.Hour) }
	if _, page, _ := me.do("GET", "/", nil, ""); !strings.Contains(page, "Sign in to write") {
		t.Error("session did not expire")
	}
	now = time.Now
	me.do("POST", "/logout", url.Values{"csrf": {csrf}}, srv.URL)
	if _, page, _ := me.do("GET", "/", nil, ""); !strings.Contains(page, "Sign in to write") {
		t.Error("still signed in after sign out")
	}
}
