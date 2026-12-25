package admin_test

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/blog"
)

// fetch asks the blog for a page with a cookie, and gives the cookies it answers with.
func (d *desk) fetch(method, path, cookie string) (int, string, http.Header) {
	d.t.Helper()
	req, err := http.NewRequest(method, d.site+path, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", d.site)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body), res.Header
}

func (d *desk) exec(sql string, args ...any) {
	d.t.Helper()
	if _, err := d.db.Owner.Exec(context.Background(), sql, args...); err != nil {
		d.t.Fatal(err)
	}
}

func (d *desk) get(path string) string {
	d.t.Helper()
	_, page, _ := d.me.do("GET", path, nil, "")
	return page
}

func TestOwnTheme(t *testing.T) {
	d := newDesk(t)
	d.publish(d.write("title", "First", "body", "b", "cover", "https://pics.example/c.png"))
	if code, page, at := d.post("/themes", "name", "Ink & Paper", "layout", "journal"); code != 200 || at != "/themes/ink-paper" || !strings.Contains(page, "Nobody sees it") {
		t.Fatalf("add: %d %s %s", code, at, page)
	}
	if code, _, _ := d.post("/themes", "name", "Ink Paper", "layout", "line"); code != 422 {
		t.Errorf("same name twice: %d", code)
	}
	if code, _ := d.read("/theme/ink-paper.css"); code != 404 {
		t.Errorf("a draft is public: %d", code)
	}
	if _, page := d.read("/?theme=own-ink-paper"); !strings.Contains(page, `<body class="theme-line"`) {
		t.Error("a draft can be seen without knowing it")
	}
	page := d.get("/themes/ink-paper")
	preview := regexp.MustCompile(`href="[^"]*(/\?draft=[^"]+)"`).FindStringSubmatch(page)
	if preview == nil {
		t.Fatalf("no preview: %s", page)
	}
	_, seen := d.read(strings.ReplaceAll(preview[1], "&amp;", "&"))
	has(t, "preview", seen, `<body class="theme-journal own-ink-paper set-lines-on">`, `content="noindex"`)
	sheet := regexp.MustCompile(`href="(/theme/[^"]+)"`).FindStringSubmatch(seen)
	if sheet == nil {
		t.Fatal("no stylesheet")
	}
	if code, css, h := d.fetch("GET", sheet[1], ""); code != 200 || !strings.Contains(css, "Name: Ink") || !strings.HasPrefix(h.Get("Content-Type"), "text/css") {
		t.Errorf("stylesheet: %d %s", code, css)
	}

	// Broken text is kept, but never reaches readers.
	broken := "/*\nName: Ink\nLayout: journal\n*/ a { background: url(https://evil.test/x) }"
	if code, page, _ := d.post("/themes/ink-paper", "css", broken, "do", "live", "use", "1"); code != 422 || !strings.Contains(page, "not live") || !strings.Contains(page, "evil.test") {
		t.Errorf("broken: %d %s", code, page)
	}
	if code, _, _ := d.post("/appearance", "theme", "own-ink-paper"); code != 422 {
		t.Errorf("a broken theme in use: %d", code)
	}
	good := "/*\nName: Ink\nLayout: studio\nOption: covers | Pictures | on: Show | off: Hide\n*/\na { color: red }\n"
	if code, page, _ := d.post("/themes/ink-paper", "css", good, "do", "live", "use", "1"); code != 200 || !strings.Contains(page, "Live. The blog") {
		t.Fatalf("live: %d %s", code, page)
	}
	_, home := d.read("/")
	has(t, "home", home, `<body class="theme-studio own-ink-paper set-covers-on">`, `/theme/ink-paper.css?v=`, "c.png")
	hasNot(t, "home", home, "noindex")
	if code, _, _ := d.post("/appearance/options", "theme", "own-ink-paper", "option_covers", "off"); code != 200 {
		t.Errorf("options: %d", code)
	}
	_, home = d.read("/")
	has(t, "options", home, "set-covers-off")
	hasNot(t, "options", home, "c.png")
	// The brand page must not lose what other pages set.
	d.post("/appearance/site", "announcement", "Hello")
	_, home = d.read("/")
	has(t, "after saving the brand", home, "set-covers-off", "Hello")
	if code, _, _ := d.post("/themes/ink-paper/remove"); code != 409 {
		t.Errorf("removing the theme in use: %d", code)
	}
	if code, _, _ := d.post("/appearance", "theme", "line"); code != 200 {
		t.Errorf("back to line: %d", code)
	}
	d.post("/themes/ink-paper/remove")
	if code, _ := d.read("/theme/ink-paper.css"); code != 404 {
		t.Errorf("removed: %d", code)
	}

	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("csrf", d.csrf)
	part, _ := mw.CreateFormFile("file", "x.css")
	_, _ = part.Write([]byte("\ufeff" + strings.ReplaceAll(good, "\n", "\r\n")))
	_ = mw.Close()
	req, _ := http.NewRequest("POST", d.srv+"/themes", &form)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := d.me.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.Request.URL.Path != "/themes/ink" {
		t.Errorf("upload: %d %s", res.StatusCode, res.Request.URL)
	}
	if css := d.get("/themes/ink/theme.css"); css != good {
		t.Errorf("download: %q", css)
	}
}

func TestCollectionsHomeAndLanguage(t *testing.T) {
	d := newDesk(t)
	d.publish(d.write("title", "Small thing", "tags", "note", "body", "b", "date", "2026-08-05"))
	d.publish(d.write("title", "Big thing", "tags", "go", "body", "b"))
	d.publish(d.write("title", "Welcome", "slug", "welcome", "page", "1", "body", "Come in."))
	if code, page, _ := d.post("/collections", "title", "Notes", "path", "/short", "about", "Short ones", "topics", "note", "apart_0", "1", "home", ""); code != 200 {
		t.Fatalf("collections: %d %s", code, page)
	}
	_, home := d.read("/")
	has(t, "home", home, "Big thing")
	hasNot(t, "home", home, "Small thing")
	_, notes := d.read("/short")
	has(t, "collection", notes, `<h1>Notes</h1>`, "Short ones", "Small thing", `href="/short/feed.xml"`)
	hasNot(t, "collection", notes, "Big thing")
	code, feed := d.read("/short/feed.xml")
	if has(t, "feed", feed, "Small thing"); code != 200 || strings.Contains(feed, "Big thing") {
		t.Errorf("feed: %d", code)
	}
	if code, _ := d.read("/nothing/feed.xml"); code != 404 {
		t.Errorf("no such feed: %d", code)
	}
	_, sitemap := d.read("/sitemap.xml")
	has(t, "sitemap", sitemap, d.site+"/short<")
	if code, _, _ := d.post("/collections", "title", "W", "path", "welcome", "about", "", "topics", "go"); code != 422 {
		t.Errorf("address of a page: %d", code)
	}
	if code, _, _ := d.post("/new", "title", "x", "slug", "short", "page", "1", "body", "b", "do", "save", "nonce", "1"); code != 422 {
		t.Errorf("a page at the address of a collection: %d", code)
	}
	if code, _, _ := d.post("/collections", "home", "welcome"); code != 200 {
		t.Errorf("home page: %d", code)
	}
	_, home = d.read("/")
	has(t, "page at the front", home, "Come in.", `<link rel="canonical" href="`+d.site+`/">`)
	if code, _ := d.read("/welcome"); code != 302 {
		t.Errorf("its old address: %d", code)
	}

	if code, page, _ := d.post("/language", "lang", "es", "phrase", "Archive", "say", "Todo", "phrase", "made up", "say", "x"); code != 200 {
		t.Fatalf("language: %d %s", code, page)
	}
	_, archive := d.read("/archive")
	has(t, "spanish", archive, `<html lang="es"`, "<title>Todo · Blog</title>", `<h1 class="heading">Todo</h1>`, "5 ago", "Ir al contenido")
	_, post := d.read("/posts/small-thing")
	has(t, "spanish post", post, "5 de agosto de 2026", "1 min de lectura")
	if code, page, _ := d.post("/language", "lang", "es", "phrase", "%s min read", "say", "minutos"); code != 422 || !strings.Contains(page, "need %s") {
		t.Errorf("lost number: %d", code)
	}
	d.post("/language", "lang", "other", "other", "ar")
	_, archive = d.read("/archive")
	has(t, "arabic", archive, `<html lang="ar" dir="rtl"`, `<h1 class="heading">Archive</h1>`)
}

func TestLayoutFiltersAndBulk(t *testing.T) {
	d := newDesk(t)
	one, base := d.write("title", "One", "tags", "go", "body", "## A\n\nx\n\n## B\n\ny", "layout", "wide")
	d.publish(one, base)
	_, post := d.read("/posts/one")
	has(t, "wide", post, "layout-wide")
	hasNot(t, "wide", post, `class="toc"`)
	has(t, "form", d.get(one), `<option value="wide" selected>`)
	two, _ := d.write("title", "Two", "tags", "rust", "body", "b", "for", "members", "limits", "1")

	page := d.get("/?topic=go")
	has(t, "topic", page, ">One</a>")
	hasNot(t, "topic", page, ">Two</a>")
	page = d.get("/?for=members")
	has(t, "members", page, ">Two</a>", "Clear")
	hasNot(t, "members", page, ">One</a>")
	page = d.get("/?order=title&q=o")
	if strings.Index(page, ">One</a>") > strings.Index(page, ">Two</a>") {
		t.Error("order")
	}

	ids := []string{"post", strings.TrimPrefix(one, "/posts/"), "post", strings.TrimPrefix(two, "/posts/")}
	bulk := func(kv ...string) (int, string) {
		code, page, _ := d.post("/posts/bulk", append(append([]string{"nonce", strings.Join(kv, "-")}, ids...), kv...)...)
		return code, page
	}
	if code, page := bulk("do", "add", "topic", "Go"); code != 200 || !strings.Contains(page, "1 post changed.") || !strings.Contains(page, "1 post had nothing to change.") {
		t.Errorf("add topic: %d %s", code, page)
	}
	has(t, "tags", d.get(two), `value="rust, Go"`)
	has(t, "history", d.get(one), `<option value="wide" selected>`)
	_, post = d.read("/posts/one")
	hasNot(t, "not sent yet", post, "/topics/new")
	if code, _ := bulk("do", "add", "topic", "new"); code != 200 {
		t.Errorf("add another: %d", code)
	}
	if code, page := bulk("do", "send"); code != 409 || !strings.Contains(page, "1 post sent.") || !strings.Contains(page, "accounts are off") {
		t.Errorf("send: %d %s", code, page)
	}
	d.eventually("the new topic is on the blog", func() bool { _, p := d.read("/posts/one"); return strings.Contains(p, "/topics/new") })
	if code, _ := d.read("/posts/two"); code != 404 {
		t.Errorf("a post that was never published went out: %d", code)
	}
	bulk("do", "drop", "topic", "RUST")
	has(t, "dropped", d.get(two), `value="Go, new"`)
	bulk("do", "access", "access", "everybody")
	hasNot(t, "open", d.get("/?for=members"), ">Two</a>")
	for _, bad := range [][]string{{"do", "access", "access", "x"}, {"do", "add"}, {"do", "nope"}} {
		if code, _ := bulk(bad...); code != 422 {
			t.Errorf("%v: %d", bad, code)
		}
	}
	if code, _, _ := d.post("/posts/bulk", "do", "add", "topic", "x"); code != 422 {
		t.Errorf("nothing chosen: %d", code)
	}
}

func TestBarOnTheBlog(t *testing.T) {
	d := newDesk(t)
	at, base := d.write("title", "First", "body", "b")
	d.publish(at, base)
	link := func() string {
		_, page, _ := d.post("/me/bar")
		m := regexp.MustCompile(`href="` + regexp.QuoteMeta(d.site) + `(/staff/[^"]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no link: %s", page)
		}
		return m[1]
	}
	first := link()
	_, _, h := d.fetch("GET", first, "")
	cookie, _, _ := strings.Cut(h.Get("Set-Cookie"), ";")
	if !strings.HasPrefix(cookie, "desk=") || !strings.Contains(h.Get("Set-Cookie"), "HttpOnly") {
		t.Fatalf("cookie: %q", h.Get("Set-Cookie"))
	}
	if _, _, h := d.fetch("GET", first, ""); h.Get("Set-Cookie") != "" {
		t.Error("the link works twice")
	}
	_, page, h := d.fetch("GET", "/posts/first", cookie)
	has(t, "bar", page, `class="deskbar"`, d.srv+"/open?at=%2fposts%2ffirst")
	if h.Get("Cache-Control") != "private, no-store" {
		t.Errorf("a page with the bar can be cached: %q", h.Get("Cache-Control"))
	}
	_, page = d.read("/posts/first")
	hasNot(t, "for readers", page, "deskbar")
	if _, _, u := d.me.do("GET", "/open?at=/posts/first", nil, ""); u.Path != at {
		t.Errorf("open: %s", u)
	}
	if code, _, _ := d.me.do("GET", "/open?at=//evil.test", nil, ""); code != 404 {
		t.Errorf("open something else: %d", code)
	}
	d.fetch("POST", "/staff/leave", cookie)
	_, page, _ = d.fetch("GET", "/posts/first", cookie)
	hasNot(t, "after hiding", page, "deskbar")

	// Somebody who left the team loses it at once.
	_, _, h = d.fetch("GET", link(), "")
	cookie, _, _ = strings.Cut(h.Get("Set-Cookie"), ";")
	d.exec(`UPDATE staff SET removed_at=now() WHERE workspace_id=$1`, ws)
	_, page, _ = d.fetch("GET", "/", cookie)
	hasNot(t, "after leaving", page, "deskbar")
}

func TestPodcastAndInvites(t *testing.T) {
	d := newDesk(t)
	d.exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'accounts','on')`, ws)
	id := strings.Repeat("ab", 16)
	d.exec(`INSERT INTO files (workspace_id, id, name, size, place) VALUES ($1,$2,'talk.mp3',12345,'database')`, ws, id)
	sound := "[Talk](/files/" + id + `/talk.mp3 "audio")`
	d.publish(d.write("title", "Open talk", "description", "All about it", "body", sound))
	d.publish(d.write("title", "Closed talk", "body", "Hello.\n\n"+sound, "for", "members", "limits", "1"))
	d.publish(d.write("title", "No sound", "body", "b"))
	if code, _ := d.read("/podcast.xml"); code != 404 {
		t.Errorf("podcast before it is on: %d", code)
	}
	if code, page, _ := d.post("/podcast", "on", "1", "title", "Talks", "about", "Me talking", "category", "Technology"); code != 422 || !strings.Contains(page, "square picture") {
		t.Errorf("no picture: %d", code)
	}
	d.exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'settings','{"podcast":{"on":true,"title":"Talks & more","about":"Me talking","category":"Technology","cover":"/media/`+strings.Repeat("0", 64)+`.png"}}')
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws)
	code, open := d.read("/podcast.xml")
	has(t, "open feed", open, "Open talk", `length="12345"`, `type="audio/mpeg"`, `url="`+d.site+"/files/"+id+"/talk.mp3\"", "<itunes:category text=\"Technology\">")
	hasNot(t, "open feed", open, "Closed talk", "No sound", "itunes:block")
	if err := xml.Unmarshal([]byte(open), new(struct{ XMLName xml.Name })); err != nil || code != 200 {
		t.Errorf("open feed: %d %v", code, err)
	}

	d.exec(`INSERT INTO newsletter_subscribers (workspace_id, email, status, token, confirm_due, confirmed_at, account_at) VALUES ($1,'ada@example.com','active','tok',false,now(),now())`, ws)
	d.exec(`INSERT INTO reader_sessions (hash, workspace_id, subscriber_id, expires_at) SELECT $2, $1, id, now() + interval '1 day' FROM newsletter_subscribers WHERE email='ada@example.com'`, ws, blog.HashSecret("s3cret"))
	const ada = "reader=s3cret"
	made := func() string {
		_, page, _ := d.fetch("POST", "/account/podcast", ada)
		m := regexp.MustCompile(regexp.QuoteMeta(d.site) + `(/podcast/[^<]+\.xml)`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no address: %s", page)
		}
		return m[1]
	}
	first := made()
	_, own := d.read(first)
	has(t, "own feed", own, "Open talk", "Closed talk", "<itunes:block>Yes</itunes:block>")
	second := made()
	if code, _ := d.read(first); code != 404 {
		t.Errorf("the old address still works: %d", code)
	}
	if code, _ := d.read(second); code != 200 {
		t.Errorf("the new address: %d", code)
	}

	// Friends.
	_, page, _ := d.fetch("GET", "/account", ada)
	hasNot(t, "before invites are on", page, "/subscribe?by=")
	d.exec(`INSERT INTO newsletter_labels (workspace_id, name) VALUES ($1,'friend')`, ws)
	label := regexp.MustCompile(`<option value="(\d+)">friend`).FindStringSubmatch(d.get("/newsletters"))
	if label == nil {
		t.Fatal("no label to choose")
	}
	if code, page, _ := d.post("/newsletters/settings", "invites", "1", "invite_count", "1", "invite_label", label[1], "alert_to", "me@example.com"); code != 200 {
		t.Fatalf("settings: %d %s", code, page)
	}
	_, page, _ = d.fetch("GET", "/account", ada)
	by := regexp.MustCompile(`/subscribe(\?by=[0-9a-f]{12})<`).FindStringSubmatch(page)
	if by == nil {
		t.Fatalf("no link: %s", page)
	}
	has(t, "account", page, "friends so far", "friend”: 1.")
	_, form := d.read("/subscribe" + by[1])
	has(t, "sign-up form", form, `name="by" value="`+strings.TrimPrefix(by[1], "?by=")+`"`)
	d.exec(`SELECT blog_sign_up($1,'bob@example.com','t2','',NULL,'',$2)`, ws, strings.TrimPrefix(by[1], "?by="))
	d.exec(`SELECT blog_sign_up($1,'ada@example.com','t3','',NULL,'',$2)`, ws, strings.TrimPrefix(by[1], "?by="))
	_, page, _ = d.fetch("GET", "/account", ada)
	has(t, "not confirmed", page, "0 friends so far")
	d.exec(`UPDATE newsletter_subscribers SET status='active', confirmed_at=now() WHERE email='bob@example.com'`)
	_, page, _ = d.fetch("GET", "/account", ada)
	has(t, "confirmed", page, "1 friend so far", "You have earned: friend.")
	var n int
	if err := d.db.Owner.QueryRow(context.Background(), `SELECT count(*) FROM newsletter_labelled l JOIN newsletter_subscribers s ON s.id=l.subscriber_id WHERE s.email='ada@example.com'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("reward: %d %v", n, err)
	}
	d.exec(`DELETE FROM newsletter_subscribers WHERE email='ada@example.com'`) // the friend stays
}
