package admin_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// hand is one of the team, in a browser of their own.
type hand struct {
	browser
	d    *desk
	csrf string
}

// as signs somebody in. ok is false if they were not let in.
func (d *desk) as(email, subject string) (*hand, bool) {
	d.t.Helper()
	d.idp.claims = map[string]any{"sub": subject, "email": email}
	defer func() { d.idp.claims = nil }()
	jar, _ := cookiejar.New(nil)
	h := &hand{browser: browser{d.t, d.srv, &http.Client{Jar: jar}}, d: d}
	if code, _, _ := h.do("GET", "/login", nil, ""); code != 200 {
		return nil, false
	}
	_, page, _ := h.do("GET", "/new", nil, "")
	h.csrf = field(d.t, page, "csrf")
	return h, true
}

func (h *hand) post(path string, kv ...string) (int, string, string) {
	h.d.t.Helper()
	v := url.Values{"csrf": {h.csrf}}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	code, page, at := h.do("POST", path, v, h.d.srv)
	return code, page, at.Path
}

func (h *hand) get(path string) (int, string) {
	h.d.t.Helper()
	code, page, _ := h.do("GET", path, nil, "")
	return code, page
}

func (h *hand) write(kv ...string) (string, string) {
	h.d.t.Helper()
	code, page, at := h.post("/new", append([]string{"do", "save"}, kv...)...)
	if code != 200 || !strings.HasPrefix(at, "/posts/") {
		h.d.t.Fatalf("save: %d %s", code, page)
	}
	return at, field(h.d.t, page, "base")
}

func (p *postbox) invite(name, email, role string) {
	p.t.Helper()
	if code, page, _ := p.post("/team", "name", name, "email", email, "role", role); code != 200 || !strings.Contains(page, name) {
		p.t.Fatalf("invite %s: %d %s", name, code, page)
	}
}

func TestTeamRoles(t *testing.T) {
	d := newPostbox(t)
	if _, ok := d.as("ada@example.com", "ada"); ok {
		t.Fatal("a stranger got in")
	}
	d.invite("Ada Lovelace", "Ada@example.com", "contributor")
	m := one(t, d.mail(), "ada@example.com")
	has(t, "invitation", m.Text, "as a contributor", d.srv+"/", "ada@example.com")
	d.invite("Lin", "lin@example.com", "author")
	d.invite("Sam", "sam@example.com", "editor")
	d.invite("Kim", "kim@example.com", "administrator")
	for name, bad := range map[string][]string{"twice": {"name", "A", "email", "ada@example.com", "role", "editor"}, "owner": {"name", "A", "email", "a@example.com", "role", "owner"},
		"no role": {"name", "A", "email", "a@example.com"}, "no name": {"email", "a@example.com", "role", "author"}, "address": {"name", "A", "email", "a b", "role", "author"}} {
		if code, _, _ := d.post("/team", bad...); code != 422 {
			t.Errorf("%s: %d", name, code)
		}
	}

	// The owner's posts are nobody else's below editor.
	owners, ownersBase := d.write("title", "Mine", "slug", "mine", "body", "x")

	ada, _ := d.as("ada@example.com", "ada")
	lin, _ := d.as("lin@example.com", "lin")
	sam, _ := d.as("sam@example.com", "sam")
	kim, _ := d.as("kim@example.com", "kim")
	pages := map[string][4]int{ // contributor, author, editor, administrator
		"/": {200, 200, 200, 200}, "/new": {200, 200, 200, 200}, "/me": {200, 200, 200, 200}, "/snippets.json": {200, 200, 200, 200},
		owners: {403, 403, 200, 200}, "/approvals": {403, 403, 200, 200}, "/comments": {403, 403, 200, 200}, "/readers": {403, 403, 200, 200},
		"/activity": {403, 403, 200, 200}, "/files": {403, 403, 200, 200}, "/conflicts": {403, 403, 200, 200}, "/sources": {403, 403, 200, 200},
		"/subscribers": {403, 403, 403, 200}, "/subscribers.csv": {403, 403, 403, 200}, "/export.zip": {403, 403, 403, 200}, "/connections": {403, 403, 403, 200},
		"/appearance": {403, 403, 403, 200}, "/team": {403, 403, 403, 200}, "/log": {403, 403, 403, 200}, "/newsletters": {403, 403, 403, 200}, "/transfer": {403, 403, 403, 200},
	}
	for path, want := range pages {
		for i, h := range []*hand{ada, lin, sam, kim} {
			if code, _ := h.get(path); code != want[i] {
				t.Errorf("%s for person %d: %d, want %d", path, i, code, want[i])
			}
		}
	}
	for _, h := range []*hand{ada, lin} {
		_, home := h.get("/")
		hasNot(t, "home of a writer", home, "Mine", `href="/subscribers"`, `href="/approvals"`, `href="/team"`)
		for path, kv := range map[string][]string{owners: {"title", "Taken", "body", "y", "base", ownersBase, "do", "save"}, owners + "/publish": {"base", ownersBase, "destination", d.dest},
			owners + "/ask": {"base", ownersBase, "destination", d.dest}, owners + "/here": {}, owners + "/share": {}, "/team": {"name", "X", "email", "x@example.com", "role", "administrator"},
			"/team/1": {"role", "administrator", "name", "X"}, "/snippets": {"name", "a", "body", "b"}} {
			if code, _, _ := h.post(path, kv...); code != 403 {
				t.Errorf("POST %s: %d", path, code)
			}
		}
	}

	// A contributor writes, cannot publish, and asks.
	at, base := ada.write("title", "Engines", "slug", "engines", "body", "Notes.", "page", "1", "written", "1", "author", "sam")
	_, page := ada.get(at)
	has(t, "contributor's post", page, "Ask to publish")
	hasNot(t, "contributor's post", page, `id="publish"`, "Publish later", "Written by", "Private link", `name="page" value="1"`)
	if code, _, _ := ada.post(at+"/publish", "base", base, "destination", d.dest); code != 403 {
		t.Errorf("contributor published: %d", code)
	}
	if code, _, _ := ada.post(at+"/ask", "base", base); code != 409 {
		t.Errorf("asked for nowhere: %d", code)
	}
	_, page, _ = ada.post(at+"/ask", "base", base, "destination", d.dest, "note", "Please check the dates")
	has(t, "asked", page, "waiting for an editor")
	_, page = sam.get("/approvals")
	has(t, "approvals", page, "Engines", "asked by Ada Lovelace")
	request := regexp.MustCompile(`/approvals/[0-9A-Z]{26}`).FindString(page)
	_, page = sam.get(request)
	has(t, "approval", page, "Ada Lovelace asks to publish", "Note from Ada Lovelace", "Please check the dates")
	if code, page, _ := sam.post(request, "do", "approve"); code != 200 {
		t.Fatalf("approve: %d %s", code, page)
	}
	d.eventually("the approved post is live", func() bool { code, _ := d.read("/posts/engines"); return code == 200 })
	_, page = ada.get(at)
	has(t, "answered", page, "approved")

	// The byline and the author page are theirs; the owner's email is nowhere.
	_, live := d.read("/posts/engines")
	has(t, "byline", live, `<a href="/authors/ada-lovelace">Ada Lovelace</a>`, `"name":"Ada Lovelace"`)
	hasNot(t, "byline", live, "ada@example.com", "Written by Me")

	// An author publishes their own, but cannot email it to everybody.
	at, base = lin.write("title", "By Lin", "slug", "by-lin", "body", "Hello.")
	if code, page, _ := lin.post(at+"/publish", "base", base, "nonce", "1", "destination", d.dest); code != 200 || !strings.Contains(page, ">published<") {
		t.Fatalf("author publish: %d %s", code, page)
	}
	if code, _, _ := lin.post(at + "/email"); code != 403 {
		t.Errorf("author emailed: %d", code)
	}
	if code, _, _ := lin.post(at+"/schedule", "base", base, "destination", d.dest, "email", "1", "at", time.Now().UTC().AddDate(0, 1, 0).Format("2006-01-02T15:04")); code != 200 {
		t.Errorf("schedule: %d", code)
	}
	if n := d.number(`SELECT count(*) FROM scheduled_posts WHERE email`); n != 0 {
		t.Error("an author set a time for an email")
	}
	lin.post(at + "/unschedule")

	// An editor makes it a post by two. Somebody below cannot change that.
	_, page = sam.get(at)
	has(t, "editor's view", page, "Written by", `value="lin" checked`)
	_, page, _ = sam.post(at, "title", "By Lin", "body", "Hello, edited.", "base", base, "do", "save", "written", "1", "author", "lin", "author", "ada-lovelace")
	base = field(t, page, "base")
	_, page, _ = lin.post(at, "title", "By Lin", "body", "Hello again.", "base", base, "do", "save", "written", "1")
	base = field(t, page, "base")
	lin.post(at+"/publish", "base", base, "nonce", "2", "destination", d.dest)
	d.eventually("both names show", func() bool {
		_, live := d.read("/posts/by-lin")
		return strings.Contains(live, `<a href="/authors/lin">Lin</a> and <a href="/authors/ada-lovelace">Ada Lovelace</a>`) && strings.Contains(live, "Hello again.")
	})
	_, page = d.read("/authors/ada-lovelace")
	has(t, "author page", page, "Engines", "By Lin", "2 posts")
	_, page = d.read("/feed.xml")
	has(t, "feed", page, "<author><name>Lin</name></author><author><name>Ada Lovelace</name></author>")
	_, page = d.read("/sitemap.xml")
	has(t, "sitemap", page, d.site+"/authors/lin<")
	if code, _ := d.read("/authors/sam"); code != 404 {
		t.Errorf("an author page without posts: %d", code)
	}

	// The profile shows there. The address stays when the name changes.
	if code, _, _ := ada.post("/me", "name", "Ada", "website", "javascript:alert(1)"); code != 422 {
		t.Errorf("bad website: %d", code)
	}
	ada.post("/me", "name", "Countess Ada", "bio", "Writes about <engines>.", "website", "https://ada.example.com", "role", "administrator")
	_, page = d.read("/authors/ada-lovelace")
	has(t, "profile", page, "Countess Ada", "Writes about &lt;engines&gt;.", `href="https://ada.example.com"`)
	if code, _ := ada.get("/team"); code != 403 {
		t.Error("somebody gave themself a role")
	}

	// Roles change at once, also downwards; nobody touches the owner or themself.
	id := func(email string) string { return d.text(`SELECT id::text FROM staff WHERE email=$1`, email) }
	if code, _, _ := kim.post("/team/"+id("owner@example.com"), "name", "X", "role", "author"); code != 403 {
		t.Errorf("owner changed: %d", code)
	}
	if code, _, _ := kim.post("/team/" + id("owner@example.com") + "/remove"); code != 403 {
		t.Errorf("owner removed: %d", code)
	}
	if code, _, _ := kim.post("/team/" + id("kim@example.com") + "/remove"); code != 403 {
		t.Errorf("removed themself: %d", code)
	}
	kim.post("/team/"+id("ada@example.com"), "name", "Countess Ada", "role", "editor")
	if code, _ := ada.get("/approvals"); code != 200 {
		t.Errorf("promoted: %d", code)
	}
	kim.post("/team/" + id("sam@example.com") + "/remove")
	_, page = sam.get("/")
	has(t, "after removal", page, "Sign in")
	if _, ok := d.as("sam@example.com", "sam"); ok {
		t.Error("somebody removed signed in again")
	}

	// The log says who did what, and nothing of the text.
	_, page = kim.get("/log")
	has(t, "log", page, "<strong>Lin</strong> started", "<strong>Countess Ada</strong> asked to publish", "<strong>Kim</strong> removed", "Sam", "Lin as author", "now editor", "signed in")
	hasNot(t, "log", page, "Hello again", "oidc:")
	_, page = kim.get("/log?who=" + id("lin@example.com"))
	hasNot(t, "log of one", page, "<strong>Kim</strong>")
}

func TestWhoElseIsHereAndStaffAlerts(t *testing.T) {
	d := newPostbox(t)
	d.invite("Ada", "ada@example.com", "contributor")
	d.invite("Sam", "sam@example.com", "editor")
	d.mail()
	ada, _ := d.as("ada@example.com", "ada")
	sam, _ := d.as("sam@example.com", "sam")
	at, base := ada.write("title", "Shared", "slug", "shared", "body", "One.")
	_, page, _ := sam.post(at+"/here", "base", base)
	has(t, "alone", page, `"newer":false`, `"others":[]`)
	_, page, _ = ada.post(at+"/here", "base", base)
	has(t, "together", page, `"others":["Sam"]`)
	sam.post(at, "title", "Shared", "body", "Two.", "base", base, "do", "save")
	_, page, _ = ada.post(at+"/here", "base", base)
	has(t, "newer", page, `"newer":true`)

	// A set time keeps the version somebody who may publish has read.
	head := func() string {
		return d.text(`SELECT head_revision_id FROM content_assets WHERE title='Shared' OR id=$1`, strings.TrimPrefix(at, "/posts/"))
	}
	planned := func() string { return d.text(`SELECT revision_id FROM scheduled_posts`) }
	read := head()
	if code, page, _ := sam.post(at+"/schedule", "base", read, "destination", d.dest, "at", time.Now().UTC().AddDate(0, 1, 0).Format("2006-01-02T15:04")); code != 200 {
		t.Fatalf("schedule: %d %s", code, page)
	}
	ada.post(at, "title", "Shared", "body", "Not read by anybody.", "base", read, "do", "save")
	if head() == read || planned() != read {
		t.Errorf("a contributor's edit would go out by itself: head %s, planned %s, read %s", head(), planned(), read)
	}
	sam.post(at, "title", "Shared", "body", "Three.", "base", head(), "do", "save")
	if planned() != head() {
		t.Error("an editor's edit did not move the plan")
	}
	sam.post(at + "/unschedule")

	// Alerts go to whoever asked, once, and only for what is theirs to know.
	for _, h := range []*hand{ada, sam} {
		h.post("/me/alerts", "comments", "1", "requests", "1", "sign_ups", "1", "answers", "1")
	}
	past := func(table, column string) {
		d.exec(`UPDATE ` + table + ` SET ` + column + `=` + column + ` - interval '1 minute'`)
	}
	d.exec(`UPDATE staff SET requests_told=requests_told - interval '1 hour', answers_told=answers_told - interval '1 hour', comments_told=comments_told - interval '1 hour', sign_ups_told=sign_ups_told - interval '1 hour'`)
	_, page = ada.get(at)
	if code, page, _ := ada.post(at+"/ask", "base", field(t, page, "base"), "destination", d.dest); code != 200 {
		t.Fatalf("ask: %d %s", code, page)
	}
	past("publication_requests", "created_at")
	m := one(t, d.mail(), "sam@example.com")
	has(t, "request", m.Subject+m.Text, "1 publishing request", `Ada asks to publish "Shared"`)
	if again := d.mail(); len(again) != 0 {
		t.Errorf("told twice: %+v", again)
	}
	_, page = sam.get("/approvals")
	sam.post(regexp.MustCompile(`/approvals/[0-9A-Z]{26}`).FindString(page), "do", "reject")
	past("publication_requests", "decided_at")
	m = one(t, d.mail(), "ada@example.com")
	has(t, "answer", m.Text, `"Shared" was not approved.`)

	// A comment on the owner's post is news for the editor, not for a contributor.
	other, otherBase := d.write("title", "Owner's", "slug", "owners", "body", "x")
	d.publish(other, otherBase)
	d.exec(`UPDATE staff SET alerted_at=NULL, comments_told=comments_told - interval '1 hour'`)
	d.exec(`INSERT INTO comments (workspace_id, post_id, name, body, created_at) SELECT workspace_id, id, 'Reader', 'Nice', now() - interval '1 minute' FROM owned_blog_posts`)
	m = one(t, d.mail(), "sam@example.com")
	has(t, "comment", m.Text, `Reader on "Owner's":`, "Nice")
}
