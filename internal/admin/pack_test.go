package admin_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/admin"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/schedule"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

// desk is a whole site for one test: the editor, the worker and the public blog.
type desk struct {
	t         *testing.T
	db        *pgtest.DB
	me        browser
	csrf      string
	blog      browser // follows no redirects
	srv, site string
	dest      string
	runner    *schedule.Runner
	idp       *provider
	plugins   *plugins.Service
}

func newDesk(t *testing.T) *desk {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	ids, wsID := identity.NewSystemGenerator(), identity.MustParse(ws)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	var blogHandler, editor http.Handler
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { blogHandler.ServeHTTP(w, r) }))
	t.Cleanup(public.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { editor.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)

	adapters := app.NewAdapters(db.Runtime, ids, time.Now, public.URL)
	pubs := app.NewPublishingService(db.Runtime, ids, time.Now, adapters)
	dest, err := pubs.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: wsID,
		Actor: publishing.Actor{Type: "system", ID: "t"}, Kind: "owned_blog", AccountID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	wctx, stop := context.WithCancel(ctx)
	timeWake := wake.New()
	list := &newsletter.List{Pool: db.Runtime.Pool}
	runner := &schedule.Runner{Book: schedule.Book{Pool: db.Runtime.Pool}, Publishing: pubs, Newsletter: list, Clock: time.Now, Log: quiet, Wake: timeWake.C()}
	keep, err := secrets.NewStore(db.Runtime.Pool, strings.Repeat("m", 32))
	if err != nil {
		t.Fatal(err)
	}
	near := plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())
	plug := &plugins.Service{UoW: db.Runtime, Store: postgres.PluginStore{DB: db.Runtime}, Audit: postgres.AuditRepo{}, Secrets: keep, IDs: ids, Clock: time.Now, HTTP: near}
	hookWake := wake.New()
	fan := &plugins.Fanout{Store: postgres.DeliveryStore{DB: db.Runtime}, IDs: ids, Clock: time.Now}
	disp := &plugins.Dispatcher{Deliveries: postgres.DeliveryStore{DB: db.Runtime}, Plugins: postgres.PluginStore{DB: db.Runtime}, Secrets: secrets.Combined{Stored: keep},
		HTTP: near, Clock: time.Now, Log: quiet, Wake: hookWake.C(), Posts: postgres.Posts{Pool: db.Runtime.Pool}}
	hooked := make(chan struct{})
	go func() { defer close(hooked); disp.Run(wctx, time.Minute) }()
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		w := app.NewPublishingWorker(db.Runtime, ids, time.Now, adapters, "test")
		w.Drained = hookWake.Kick
		w.Run(wctx, 50*time.Millisecond, func(ctx context.Context, e publishing.OutboxEvent) error {
			return fan.Handle(ctx, plugins.Event{ID: e.ID, WorkspaceID: e.WorkspaceID, Type: e.EventType, AggregateID: e.AggregateID, Payload: e.Payload, At: e.CreatedAt})
		})
	}()
	timed := make(chan struct{})
	go func() { defer close(timed); runner.Run(wctx, time.Minute) }()
	t.Cleanup(func() { stop(); <-worked; <-timed; <-hooked })

	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE hci_blog`); return err }
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	store := blog.PostgresStore{Pool: reader, WorkspaceID: ws}
	pictures := media.Store{Pool: db.Runtime.Pool, WorkspaceID: ws}
	if blogHandler, err = blog.NewHandler(blog.Site{Subscriptions: store, BaseURL: public.URL, Title: "Blog", Author: "Me", Media: media.Store{Pool: reader, WorkspaceID: ws}, Files: files.Store{Pool: reader, WorkspaceID: ws}},
		store, quiet, nil); err != nil {
		t.Fatal(err)
	}
	idp := newProvider(t)
	if editor, err = admin.NewHandler(ctx, admin.Config{BaseURL: srv.URL, Issuer: idp.URL, ClientID: "client", ClientSecret: "secret",
		AllowedEmails: []string{"owner@example.com"}, SessionKey: strings.Repeat("k", 32), WorkspaceID: wsID},
		admin.Services{Content: app.NewContentService(db.Runtime, ids, time.Now), Publishing: pubs, Newsletter: list, Plugins: plug, Media: &pictures, Files: &files.Store{Pool: db.Runtime.Pool, WorkspaceID: ws},
			Posts: admin.PostList{Pool: db.Runtime.Pool}, Data: admin.Queries{Pool: db.Runtime.Pool}, BlogURL: public.URL, Wake: timeWake.Kick,
			Fetch: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())}, quiet, time.Now); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	d := &desk{t: t, db: db, me: browser{t, srv.URL, &http.Client{Jar: jar}}, srv: srv.URL, site: public.URL, dest: dest.ID.String(), runner: runner, plugins: plug,
		idp: idp, blog: browser{t, public.URL, &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}}
	d.me.do("GET", "/login", nil, "")
	_, page, _ := d.me.do("GET", "/new", nil, "")
	d.csrf = field(t, page, "csrf")
	return d
}

func (d *desk) post(path string, kv ...string) (int, string, string) {
	d.t.Helper()
	v := url.Values{"csrf": {d.csrf}}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	code, page, at := d.me.do("POST", path, v, d.srv)
	return code, page, at.Path
}

// write saves a new post and returns its path in the editor and its version id.
func (d *desk) write(kv ...string) (string, string) {
	d.t.Helper()
	code, page, at := d.post("/new", append([]string{"do", "save", "nonce", time.Now().String()}, kv...)...)
	if code != 200 || !strings.HasPrefix(at, "/posts/") {
		d.t.Fatalf("save: %d %s", code, page)
	}
	return at, field(d.t, page, "base")
}

func (d *desk) publish(at, base string) {
	d.t.Helper()
	if code, page, _ := d.post(at+"/publish", "base", base, "nonce", base, "destination", d.dest); code != 200 || !strings.Contains(page, ">published<") {
		d.t.Fatalf("publish: %d %s", code, page)
	}
}

func (d *desk) read(path string) (int, string) {
	d.t.Helper()
	code, page, _ := d.blog.do("GET", path, nil, "")
	return code, page
}

func (d *desk) eventually(what string, ok func() bool) {
	d.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	d.t.Fatal("never happened: " + what)
}

func has(t *testing.T, what, page string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("%s: no %q in\n%s", what, w, page)
		}
	}
}

func hasNot(t *testing.T, what, page string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(page, w) {
			t.Errorf("%s: unexpected %q", what, w)
		}
	}
}

func TestPagesDatesAndSearchFields(t *testing.T) {
	d := newDesk(t)
	at, base := d.write("title", "Work with me", "slug", "work", "page", "1", "body", "Come in.\n\n> [!TIP] Say hello\n> By **post**.")
	d.publish(at, base)
	code, page := d.read("/work")
	has(t, "page", page, "Come in.", `class="callout callout-tip"`, `"@type":"WebPage"`, `<link rel="canonical" href="`+d.site+`/work">`)
	if code != 200 {
		t.Errorf("page: %d", code)
	}
	if code, _ := d.read("/posts/work"); code != 301 {
		t.Errorf("a page under /posts: %d", code)
	}
	if code, _ := d.read("/work/"); code != 301 {
		t.Errorf("trailing slash: %d", code)
	}
	_, home := d.read("/")
	hasNot(t, "home", home, "Work with me")
	_, feed := d.read("/feed.xml")
	hasNot(t, "feed", feed, "Work with me")
	_, sitemap := d.read("/sitemap.xml")
	has(t, "sitemap", sitemap, d.site+"/work<")
	if code, page, _ := d.post("/new", "title", "x", "slug", "search", "page", "1", "body", "b", "do", "save", "nonce", "1"); code != 422 || !strings.Contains(page, "Choose another address") {
		t.Errorf("reserved address: %d", code)
	}
	// Editing a page keeps it a page.
	_, saved, _ := d.post(at, "title", "Work with me", "body", "Changed.", "base", base, "do", "save", "nonce", "2")
	d.publish(at, field(t, saved, "base"))
	if code, page := d.read("/work"); code != 200 || !strings.Contains(page, "Changed.") {
		t.Errorf("edited page: %d", code)
	}

	at, base = d.write("title", "Old news", "tags", "go", "body", "b", "date", "2020-02-03", "search_title", "Found it", "search_description", "For search",
		"canonical_url", "https://first.example/news", "social_image", "https://pics.example/s.png")
	d.publish(at, base)
	_, page = d.read("/posts/old-news")
	has(t, "post head", page, "<title>Found it</title>", `content="For search"`, `href="https://first.example/news"`, `content="https://pics.example/s.png"`,
		`"datePublished":"2020-02-03T00:00:00Z"`, "3 February 2020")
	if code, _ := d.read("/old-news"); code != 301 {
		t.Errorf("a post without /posts: %d", code)
	}
	_, sitemap = d.read("/sitemap.xml")
	hasNot(t, "sitemap", sitemap, "old-news")
	if code, feed := d.read("/topics/go/feed.xml"); code != 200 || !strings.Contains(feed, "Old news") {
		t.Errorf("topic feed: %d", code)
	}
	// The editor shows the fields again, and saving without them clears them.
	_, form, _ := d.me.do("GET", at, nil, "")
	has(t, "form", form, `value="2020-02-03"`, `value="Found it"`, `value="https://first.example/news"`)
	for name, bad := range map[string][2]string{"future": {"date", "2999-01-01"}, "address": {"canonical_url", "http://x"}, "picture": {"social_image", "x"}} {
		if code, page, _ := d.post(at, "title", "Old news", "body", "b", "base", base, "do", "save", "nonce", name, bad[0], bad[1]); code != 422 {
			t.Errorf("%s: %d %s", name, code, page)
		}
	}
	_, form, _ = d.post(at, "title", "Old news", "body", "b", "base", base, "do", "save", "nonce", "clear")
	hasNot(t, "cleared form", form, "2020-02-03", "Found it", "first.example")
}

func TestPublishLater(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	if _, err := d.db.Owner.Exec(ctx, `INSERT INTO newsletter_subscribers (workspace_id, email, status, token, confirm_due, confirmed_at)
		VALUES ($1,'r@example.com','active','tok',false,now())`, ws); err != nil {
		t.Fatal(err)
	}
	at, base := d.write("title", "Tomorrow", "body", "First words.")
	set := func(when time.Time, base string, more ...string) (int, string) {
		loc, err := time.LoadLocation("Asia/Kolkata")
		if err != nil {
			t.Fatal(err)
		}
		code, page, _ := d.post(at+"/schedule", append([]string{"at", when.In(loc).Format("2006-01-02T15:04"), "zone", "Asia/Kolkata", "base", base, "destination", d.dest}, more...)...)
		return code, page
	}
	if code, _ := set(time.Now().Add(-time.Hour), base); code != 422 {
		t.Errorf("past time: %d", code)
	}
	if code, _ := set(time.Now().Add(time.Hour), "01J00000000000000000000A09"); code != 422 {
		t.Errorf("old page: %d", code)
	}
	when := time.Now().Add(48 * time.Hour)
	code, page := set(when, base, "email", "1")
	if code != 200 {
		t.Fatalf("schedule: %d %s", code, page)
	}
	has(t, "plan", page, "Version 1 goes out", when.UTC().Format("2 Jan 2006 15:04")+" UTC", "and by email")
	_, home, _ := d.me.do("GET", "/?show=scheduled", nil, "")
	has(t, "board", home, "Tomorrow", "Blog: Scheduled", "Email: Scheduled")

	// The owner's own edit goes out; anybody else's does not.
	_, page, _ = d.post(at, "title", "Tomorrow", "body", "Better words.", "base", base, "do", "save", "nonce", "n")
	has(t, "plan follows the owner", page, "Version 2 goes out")
	head := field(t, page, "base")
	if _, err := d.db.Owner.Exec(ctx, `UPDATE scheduled_posts SET revision_id=$1`, base); err != nil { // as if version 2 came from an assistant
		t.Fatal(err)
	}
	_, page, _ = d.me.do("GET", at, nil, "")
	has(t, "newer version", page, "There is a newer version")

	if _, page, _ = d.post(at + "/unschedule"); !strings.Contains(page, "Cancelled.") {
		t.Error("not cancelled")
	}
	if code, page := set(when, head, "email", "1"); code != 200 {
		t.Fatalf("again: %d %s", code, page)
	}
	if code, _ := d.read("/posts/tomorrow"); code != 404 {
		t.Fatalf("public before its time: %d", code)
	}
	if _, err := d.db.Owner.Exec(ctx, `UPDATE scheduled_posts SET publish_at=now()`); err != nil {
		t.Fatal(err)
	}
	if err := d.runner.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if code, page := d.read("/posts/tomorrow"); code != 200 || !strings.Contains(page, "Better words.") {
		t.Fatalf("not published at its time: %d", code)
	}
	var left, mails int
	if err := d.db.Owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM scheduled_posts), (SELECT count(*) FROM newsletter_deliveries)`).Scan(&left, &mails); err != nil || left != 0 || mails != 1 {
		t.Errorf("left %d, mails %d, %v", left, mails, err)
	}
	// Running again changes nothing.
	if err := d.runner.Once(ctx); err != nil {
		t.Error(err)
	}

	// Publishing by hand replaces the plan, and a plan that cannot work says so.
	at, base = d.write("title", "By hand", "body", "b")
	set(when, base)
	d.publish(at, base)
	if _, page, _ = d.me.do("GET", at, nil, ""); strings.Contains(page, "goes out on") {
		t.Error("the plan outlived publishing by hand")
	}
	at, base = d.write("title", "Nowhere", "body", "b")
	set(when, base)
	if _, err := d.db.Owner.Exec(ctx, `UPDATE scheduled_posts SET publish_at=now(), destinations='{gone}'`); err != nil {
		t.Fatal(err)
	}
	if err := d.runner.Once(ctx); err != nil {
		t.Fatal(err)
	}
	_, page, _ = d.me.do("GET", at, nil, "")
	has(t, "problem", page, "This did not go as planned.", "no longer connected")
	_, home, _ = d.me.do("GET", "/", nil, "")
	has(t, "todo", home, "did not go out at its time")

	// A time set a moment away goes out without anybody looking.
	at, base = d.write("title", "Soon", "body", "b")
	if err := d.runner.Book.Put(ctx, schedule.Item{Workspace: ws, Asset: strings.TrimPrefix(at, "/posts/"), Revision: base, Destinations: []string{d.dest},
		At: time.Now().Add(1500 * time.Millisecond), Actor: "oidc:t"}); err != nil {
		t.Fatal(err)
	}
	set(when, base) // wakes the runner; then put the near time back
	if err := d.runner.Book.Put(ctx, schedule.Item{Workspace: ws, Asset: strings.TrimPrefix(at, "/posts/"), Revision: base, Destinations: []string{d.dest},
		At: time.Now().Add(time.Second), Actor: "oidc:t"}); err != nil {
		t.Fatal(err)
	}
	at2, base2 := d.write("title", "Other", "body", "b")
	d.post(at2+"/schedule", "at", when.UTC().Format("2006-01-02T15:04"), "base", base2, "destination", d.dest) // another wake
	d.eventually("published by the clock", func() bool { code, _ := d.read("/posts/soon"); return code == 200 })
}

func TestDraftLinks(t *testing.T) {
	d := newDesk(t)
	at, base := d.write("title", "Secret plan", "body", "Not yet.")
	_, page, _ := d.post(at + "/share")
	m := regexp.MustCompile(`class="secret">` + regexp.QuoteMeta(d.site) + `(/preview/[A-Za-z0-9_-]{32})<`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no link: %s", page)
	}
	res, err := http.Get(d.site + m[1])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	has(t, "draft", string(body), "Not yet.", `content="noindex"`, "This is a draft")
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("draft headers: %v", res.Header)
	}
	d.post(at, "title", "Secret plan", "body", "Now better.", "base", base, "do", "save", "nonce", "n")
	if _, page := d.read(m[1]); !strings.Contains(page, "Now better.") {
		t.Error("the link does not show the saved text")
	}
	if code, _ := d.read("/preview/wrong"); code != 404 {
		t.Errorf("guessed link: %d", code)
	}
	d.post(at + "/unshare")
	if code, _ := d.read(m[1]); code != 404 {
		t.Errorf("stopped link: %d", code)
	}
}

func (d *desk) upload(path string, fields map[string]string, file, name string, data []byte) (int, string) {
	d.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("csrf", d.csrf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if file != "" {
		f, _ := w.CreateFormFile(file, name)
		_, _ = f.Write(data)
	}
	_ = w.Close()
	req, _ := http.NewRequest("POST", d.srv+path, &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Origin", d.srv)
	res, err := d.me.c.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func TestSiteSettings(t *testing.T) {
	d := newDesk(t)
	at, base := d.write("title", "Hello", "tags", "go", "body", "b")
	d.publish(at, base)
	code, page := d.upload("/appearance/site", map[string]string{"own_accent": "1", "accent": "#a02020", "head_font": "serif", "announcement": "We moved <b>", "announcement_url": "/posts/hello",
		"menu_label": "Shop", "menu_url": "https://shop.example", "share": "1", "topic": "go", "topic_about_0": "All about Go.", "redirects": "/old /posts/hello\n/tmp https://x.example 302\n/posts/hello /nowhere"},
		"logo", "logo.png", hills(t, 1))
	if code != 200 || !strings.Contains(page, "Saved.") {
		t.Fatalf("save: %d %s", code, page)
	}
	_, home := d.read("/")
	has(t, "home", home, "We moved &lt;b&gt;", `<a href="https://shop.example">Shop</a>`, `src="/media/`, `href="/site.css?v=`)
	_, css := d.read("/site.css")
	has(t, "css", css, "--accent: light-dark(#a02020", "--head: \"Charter\"")
	_, post := d.read("/posts/hello") // a redirect never hides a live page
	has(t, "post", post, "linkedin.com/sharing", "bsky.app/intent")
	_, topic := d.read("/topics/go")
	has(t, "topic", topic, "All about Go.")
	for path, want := range map[string]int{"/old": 301, "/old/": 301, "/tmp": 302, "/none": 404} {
		if code, _ := d.read(path); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}
	if res, err := d.blog.c.Get(d.site + "//evil.example/"); err != nil || strings.HasPrefix(res.Header.Get("Location"), "//") || strings.Contains(res.Header.Get("Location"), "://") {
		t.Errorf("sent to another site: %v %v", res, err)
	}
	for name, bad := range map[string]map[string]string{"pale": {"own_accent": "1", "accent": "#ffee00"}, "css": {"own_accent": "1", "accent": "red;}"},
		"menu": {"menu_label": "x", "menu_url": "javascript:alert(1)"}, "loop": {"redirects": "/a /a/"}, "short": {"redirects": "/a"}, "font": {"head_font": "x"}} {
		if code, page := d.upload("/appearance/site", bad, "", "", nil); code != 422 || !strings.Contains(page, "Not saved:") {
			t.Errorf("%s: %d", name, code)
		}
	}
	// What was refused changed nothing; leaving the logo alone keeps it.
	d.upload("/appearance/site", map[string]string{}, "", "", nil)
	_, home = d.read("/")
	has(t, "logo kept", home, `src="/media/`)
	hasNot(t, "cleared", home, "Shop", "site.css")
	// A second logo for dark colours goes beside the first, and away without it.
	hasNot(t, "one logo", home, `class="dark"`)
	d.upload("/appearance/site", map[string]string{}, "logo_dark", "dark.png", hills(t, 2))
	_, home = d.read("/")
	has(t, "two logos", home, `<a class="name" href="/"><img src="/media/`, `<img class="dark" src="/media/`)
	d.upload("/appearance/site", map[string]string{"logo_dark_remove": "1"}, "", "", nil)
	_, home = d.read("/")
	has(t, "first logo stays", home, `src="/media/`)
	hasNot(t, "second logo gone", home, `class="dark"`)
}

func TestSnippetsAndLinkPreview(t *testing.T) {
	d := newDesk(t)
	if _, page, _ := d.post("/snippets", "name", " Sign  off ", "body", "Thanks for *reading*."); !strings.Contains(page, "Sign off") {
		t.Error("snippet not saved")
	}
	_, list, _ := d.me.do("GET", "/snippets.json", nil, "")
	has(t, "list", list, `"name":"Sign off"`, `"body":"Thanks for *reading*."`)
	d.post("/snippets", "name", "Sign off", "do", "delete")
	if _, list, _ = d.me.do("GET", "/snippets.json", nil, ""); strings.TrimSpace(list) != "[]" {
		t.Errorf("after delete: %s", list)
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/page", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<title>Plain</title><meta property="og:title" content="A &amp; B"><meta name="description" content="About it">`))
	}))
	defer other.Close()
	if _, out, _ := d.post("/unfurl", "url", other.URL+"/"); !strings.Contains(out, `"title":"A \u0026 B"`) || !strings.Contains(out, "About it") {
		t.Errorf("preview: %s", out)
	}
	if _, out, _ := d.post("/unfurl", "url", "file:///etc/passwd"); !strings.Contains(out, `"title":""`) {
		t.Errorf("not a page: %s", out)
	}
}

func TestImportAndExport(t *testing.T) {
	d := newDesk(t)
	d.write("title", "Mine", "slug", "hello", "body", "Here first.")
	file := []byte(`{"db":[{"data":{"posts":[
		{"id":"1","title":"Hello","slug":"hello","html":"<p>From <b>Ghost</b></p>","type":"post","status":"published","published_at":"2021-05-06T07:08:09.000Z"},
		{"id":"2","title":"Me","slug":"me","html":"<p>I</p>","type":"page","status":"published","published_at":"2021-05-06T07:08:09.000Z"}],"tags":[],"posts_tags":[]}}]}`)
	code, page := d.upload("/import", nil, "file", "ghost.json", file)
	if code != 200 || !strings.Contains(page, "2 added as drafts") {
		t.Fatalf("import: %d %s", code, page)
	}
	has(t, "redirects", page, "1 old address")
	if _, page = d.upload("/import", nil, "file", "ghost.json", file); !strings.Contains(page, "0 added as drafts, 2 already here") {
		t.Error("the second import made copies")
	}
	if code, _ := d.upload("/import", nil, "file", "x.txt", []byte("nothing")); code != 422 {
		t.Errorf("junk: %d", code)
	}
	if code, _ := d.read("/posts/hello-2"); code != 404 {
		t.Errorf("an import went public: %d", code)
	}
	_, home, _ := d.me.do("GET", "/?q=Hello", nil, "")
	m := regexp.MustCompile(`<a href="(/posts/[0-9A-Z]{26})">Hello</a>`).FindStringSubmatch(home)
	if m == nil {
		t.Fatalf("not on the board: %s", home)
	}
	_, form, _ := d.me.do("GET", m[1], nil, "")
	has(t, "imported", form, `value="2021-05-06"`, `value="hello-2"`, "From **Ghost**")
	if _, err := d.db.Owner.Exec(context.Background(), `INSERT INTO newsletter_subscribers (workspace_id, email, status, token) VALUES ($1,'=cmd@example.com','active','t')`, ws); err != nil {
		t.Fatal(err)
	}

	_, raw, _ := d.me.do("GET", "/export.zip", nil, "")
	z, err := zip.NewReader(strings.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range z.File {
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		files[f.Name] = string(b)
	}
	has(t, "own post", files["posts/hello.md"], "title: Mine", "slug: hello", "Here first.")
	has(t, "page", files["posts/me.md"], "type: page", "2021-05-06T07:08:09Z")
	has(t, "subscribers", files["subscribers.csv"], "email,name,status", "'=cmd@example.com")
	has(t, "redirects", files["redirects.txt"], "/hello /posts/hello-2")
	if files["site.json"] == "" || files["comments.csv"] == "" {
		t.Errorf("missing files: %d", len(files))
	}
	out := browser{t, d.srv, &http.Client{}}
	if _, page, _ := out.do("GET", "/export.zip", nil, ""); !strings.Contains(page, "Sign in") {
		t.Error("export without signing in")
	}
}
