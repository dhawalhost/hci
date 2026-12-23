package blog_test

import (
	"context"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	ws    = "01J00000000000000000000A01"
	dest  = "01J00000000000000000000D01"
	other = "01J00000000000000000000D02"
)

// The handler runs against PostgreSQL as the public read-only role.
func TestPublicPages(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, d := range []string{dest, other} {
		exec(`INSERT INTO destinations (id, workspace_id, kind, account_id, config_ref, capabilities, created_at)
			VALUES ($1,$2,'owned_blog',$3,'','{}',now())`, d, ws, []string{"a", "b"}[i])
	}
	add := func(id, d, slug, title string, removed bool) {
		t.Helper()
		exec(`INSERT INTO owned_blog_posts (id, workspace_id, destination_id, slug, title, html, html_sha256, document, version,
			created_at, updated_at, removed_at) VALUES ($1,$2,$3,$4,$5,'<p>body text</p>','x',
			'{"metadata":{"description":"about it","tags":["go"]}}',1,now(),now(), CASE WHEN $6 THEN now() END)`,
			id, ws, d, slug, title, removed)
	}
	add("01J00000000000000000000P01", dest, "live", `Live <script>`, false)
	add("01J00000000000000000000P02", dest, "gone", "Gone", true)
	add("01J00000000000000000000P03", other, "elsewhere", "Elsewhere", false)

	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_blog`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	// The public role can do nothing but read posts.
	for _, sql := range []string{
		`SELECT 1 FROM content_assets`, `SELECT 1 FROM content_revisions`, `SELECT 1 FROM publications`,
		`UPDATE owned_blog_posts SET title='x'`, `DELETE FROM owned_blog_posts`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil {
			t.Errorf("public role allowed: %s", sql)
		}
	}

	// No destination configured: the workspace's posts from any blog destination.
	one, err := blog.PostgresStore{Pool: pool, WorkspaceID: ws, DestinationID: dest}.List(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	all, err := blog.PostgresStore{Pool: pool, WorkspaceID: ws}.List(ctx, 100)
	if err != nil || len(all) == 0 || len(all) < len(one) {
		t.Fatalf("all destinations: %d posts, one: %d, err=%v", len(all), len(one), err)
	}

	// Search ping's key is served only while it is published, and only under its own name.
	exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'indexnow','k3y')`, ws)
	if _, err := pool.Exec(ctx, `DELETE FROM site_keys`); err == nil {
		t.Error("public role may delete site keys")
	}

	h, err := blog.NewHandler(blog.Site{BaseURL: "https://blog.test", Title: "T", Author: "A", About: "hi **there** <script>x</script>"},
		blog.PostgresStore{Pool: pool, WorkspaceID: ws, DestinationID: dest},
		slog.New(slog.NewTextHandler(io.Discard, nil)), pool.Ping)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) (int, string, http.Header) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, w.Body.String(), w.Header()
	}
	for path, want := range map[string]struct {
		code int
		has  string
	}{
		"/":                      {200, `href="/posts/live"`},
		"/posts/live":            {200, `<link rel="canonical" href="https://blog.test/posts/live">`},
		"/posts/gone":            {410, "Post removed"},
		"/posts/elsewhere":       {404, "Page not found"},
		"/posts/nope":            {404, "Page not found"},
		"/nope":                  {404, "Page not found"},
		"/about":                 {200, "<strong>there</strong>"},
		"/feed.xml":              {200, "<id>https://blog.test/posts/live</id>"},
		"/sitemap.xml":           {200, "<loc>https://blog.test/posts/live</loc>"},
		"/topics/go":             {200, `href="/posts/live"`},
		"/topics/nope":           {404, "Page not found"},
		"/fonts/OFL.txt":         {200, "SIL OPEN FONT LICENSE"},
		"/covers/live.svg":       {200, "<svg"},
		"/fonts/bricolage-1.ttf": {200, "GDEF"},
		"/covers/live":           {404, "Page not found"},
		"/robots.txt":            {200, "Sitemap: https://blog.test/sitemap.xml"},
		"/indexnow/k3y.txt":      {200, "k3y"},
		"/indexnow/other.txt":    {404, "404"},
		"/indexnow/k3y":          {404, "404"},
		"/style.css":             {200, "light-dark("},
		"/archive":               {200, `href="/posts/live"`},
		"/posts/live.md":         {200, "# Live"},
		"/posts/gone.md":         {410, "Post removed"},
		"/llms.txt":              {200, "https://blog.test/posts/live.md"},
		"/series/nope":           {404, "Page not found"},
		"/?theme=journal":        {200, `<body class="theme-journal">`},
		"/?theme=nope":           {200, `<body class="theme-studio">`},
		"/healthz":               {200, "ok"},
		"/readyz":                {200, "ready"},
	} {
		code, body, hdr := get(path)
		if code != want.code || !strings.Contains(body, want.has) {
			t.Errorf("%s: code %d, missing %q in %.600q", path, code, want.has, body)
		}
		if strings.Contains(body, "<script>") && !strings.HasSuffix(path, ".md") && path != "/llms.txt" || strings.Contains(body, "Gone") && path != "/posts/gone" {
			t.Errorf("%s: leaked content: %.600q", path, body)
		}
		if !strings.Contains(hdr.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("%s: no CSP", path)
		}
		if strings.HasSuffix(path, ".xml") {
			var v struct{ XMLName xml.Name }
			if err := xml.Unmarshal([]byte(body), &v); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
	}

	// The owner's choice dresses every page; a reader's own settings stay theirs.
	exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'theme','notebook')`, ws)
	if _, body, hdr := get("/"); !strings.Contains(body, `<body class="theme-notebook">`) || hdr.Get("Cache-Control") != "public, max-age=60" {
		t.Errorf("chosen theme: %q %.300s", hdr.Get("Cache-Control"), body)
	}
	post := func(form string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/appearance", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, away := range []string{"//evil.test", "https://evil.test", `/\evil.test`} {
		if to := post("mode=dark&back=" + url.QueryEscape(away)).Header().Get("Location"); to != "/" {
			t.Errorf("back=%s redirects to %s", away, to)
		}
	}
	res := post("mode=dark&back=/about").Result()
	if res.Header.Get("Location") != "/about" || len(res.Cookies()) != 1 || res.Cookies()[0].Value != "dark.normal" {
		t.Fatalf("appearance: %s %v", res.Header.Get("Location"), res.Cookies())
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(res.Cookies()[0])
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `data-mode="dark"`) || w.Header().Get("Cache-Control") != "private, max-age=60" {
		t.Errorf("reader's choice: %q", w.Header().Get("Cache-Control"))
	}

	// Comments are closed until the owner opens them.
	say := func(slug, name, words, origin string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/posts/"+slug+"/comments",
			strings.NewReader(url.Values{"name": {name}, "comment": {words}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	count := func() (n int) {
		if err := db.Owner.QueryRow(ctx, `SELECT count(*) FROM comments`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, body, _ := get("/posts/live"); strings.Contains(body, `id="comments"`) {
		t.Error("comment form shown while closed")
	}
	if code, _ := say("live", "Ada", "Too early.", ""); code != 503 || count() != 0 {
		t.Errorf("closed: %d, %d kept", code, count())
	}
	exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'comments','on')`, ws)
	for _, sql := range []string{`SELECT 1 FROM comments`, `UPDATE comments SET approved=true`,
		`INSERT INTO comments (workspace_id, post_id, name, body, approved) VALUES ('` + ws + `','01J00000000000000000000P01','x','xx',true)`} {
		if _, err := pool.Exec(ctx, sql); err == nil {
			t.Errorf("public role allowed: %s", sql)
		}
	}
	if code, _ := say("live", "Ada", "From elsewhere.", "https://evil.test"); code != 403 {
		t.Errorf("other origin: %d", code)
	}
	if code, _ := say("gone", "Ada", "On a removed post.", ""); code != 404 {
		t.Errorf("removed post: %d", code)
	}
	if code, body := say("live", "", "Words to keep.", ""); code != 400 || !strings.Contains(body, "Words to keep.") {
		t.Errorf("no name: %d", code)
	}
	for range 2 {
		if code, _ := say("live", "Ada", "Nice <script>one</script>.", "https://blog.test"); code != 303 {
			t.Errorf("comment: %d", code)
		}
	}
	if count() != 1 {
		t.Errorf("kept %d, want 1", count())
	}
	if _, body, _ := get("/posts/live"); strings.Contains(body, "Nice") {
		t.Error("shown before approval")
	}
	exec(`UPDATE comments SET approved=true, reply='Thank you.'`)
	_, body, _ := get("/posts/live")
	if !strings.Contains(body, "Nice &lt;script&gt;") || strings.Contains(body, "<script>") || !strings.Contains(body, "Thank you.") {
		t.Errorf("approved comment: %s", body)
	}
}
