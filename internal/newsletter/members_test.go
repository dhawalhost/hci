package newsletter_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

const gated = `---
title: Secret plans
slug: plans
description: What comes next
access: members
---

OPENPART for all.

> [!VISITORS]
> VISITORPART

> [!MEMBERS]
> MEMBERPART

> [!LABEL] Gold
> GOLDPART

- a list
  > [!MEMBERS]
  > NESTEDPART

> [!PREVIEWEND]

HIDDENPART for members.
`

// browser is one reader's.
type browser struct {
	h      http.Handler
	cookie *http.Cookie
	origin string
}

func (b *browser) do(method, path string, form url.Values) (int, string, http.Header) {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if b.origin != "" {
		r.Header.Set("Origin", b.origin)
	}
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if strings.HasSuffix(c.Name, "reader") {
			b.cookie = c
			if c.MaxAge < 0 {
				b.cookie = nil
			}
		}
	}
	return w.Code, w.Body.String(), w.Header()
}

var parts = []string{"OPENPART", "VISITORPART", "MEMBERPART", "GOLDPART", "NESTEDPART", "HIDDENPART"}

// sees lists the parts a page shows.
func sees(page string) string {
	var out []string
	for _, p := range parts {
		if strings.Contains(page, p) {
			out = append(out, strings.TrimSuffix(p, "PART"))
		}
	}
	return strings.Join(out, " ")
}

func TestMembers(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	number := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := db.Owner.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(`INSERT INTO destinations (id, workspace_id, kind, account_id, config_ref, capabilities, created_at)
		VALUES ($1,$2,'owned_blog','main','','{}',now())`, dest, ws)
	exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'comments','members')`, ws)
	exec(`INSERT INTO newsletter_labels (workspace_id, name) VALUES ($1,'Gold')`, ws)

	wsID, _ := identity.Parse(ws)
	destID, _ := identity.Parse(dest)
	adapter := &ownedblog.Adapter{DB: db.Runtime, IDs: identity.NewSystemGenerator(), Clock: time.Now, BaseURL: "https://blog.test"}
	target := publishing.Target{WorkspaceID: wsID, DestinationID: destID}
	parsed, err := content.ParseMarkdown([]byte(gated), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	req := publishing.PublishRequest{Target: target, OperationRef: "op1", Title: "Secret plans", Slug: "plans", Document: parsed.Document}
	pub, err := adapter.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	want, err := content.ContentHash(parsed.Document, content.CanonicalizationVer)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := adapter.Get(ctx, target, pub.RemoteID); err != nil || got.ContentHash != want {
		t.Errorf("stored hash %q, want %q, %v", got.ContentHash, want, err)
	}
	id := pub.RemoteID

	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_blog`)
		return err
	}
	public, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(public.Close)
	for _, sql := range []string{`SELECT rest FROM owned_blog_members`, `SELECT hash FROM reader_sessions`, `SELECT email FROM reader_sign_ins`,
		`SELECT value FROM reader_answers`, `SELECT token_hash FROM gift_links`, `SELECT reader_enter(1,'x')`, `SELECT reader_keys(1)`, `SELECT comment_take_back(1)`} {
		if _, err := public.Exec(ctx, sql); err == nil {
			t.Errorf("public role allowed: %s", sql)
		}
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := blog.PostgresStore{Pool: public, WorkspaceID: ws}
	h, err := blog.NewHandler(blog.Site{BaseURL: "https://blog.test", Title: "T", Author: "Me", Subscriptions: store}, store, quiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	mailbox := &box{}
	sender := &newsletter.Sender{Pool: db.Runtime.Pool, Mail: mailbox, BlogBaseURL: "https://blog.test", Title: "T", Log: quiet}
	run := func() {
		t.Helper()
		if err := sender.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	visitor := &browser{h: h}

	// Nothing a visitor can open holds more than the public part.
	for _, path := range []string{"/", "/posts/plans", "/posts/plans.md", "/feed.xml", "/search?q=HIDDENPART", "/search?q=MEMBERPART", "/llms.txt", "/archive", "/sitemap.xml"} {
		_, page, _ := visitor.do("GET", path, nil)
		if strings.Contains(path, "search") && strings.Contains(page, `href="/posts/plans"`) || !strings.Contains(path, "search") && regexp.MustCompile("MEMBERPART|GOLDPART|NESTEDPART|HIDDENPART").MatchString(page) {
			t.Errorf("%s leaks: %s", path, sees(page))
		}
	}
	var stored string
	if err := public.QueryRow(ctx, `SELECT html || document::text FROM owned_blog_posts`).Scan(&stored); err != nil || sees(stored) != "OPEN VISITOR" && sees(stored) != "OPEN" {
		t.Errorf("public row holds %s, %v", sees(stored), err)
	}

	// Accounts are off until the owner turns them on.
	if code, _, _ := visitor.do("GET", "/sign-in", nil); code != 404 {
		t.Errorf("sign-in while off: %d", code)
	}
	exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'accounts','on')`, ws)
	_, page, hdr := visitor.do("GET", "/posts/plans", nil)
	if sees(page) != "OPEN VISITOR" || !strings.Contains(page, "The rest is for members") || !strings.HasPrefix(hdr.Get("Cache-Control"), "public") {
		t.Errorf("visitor sees %s, %s", sees(page), hdr.Get("Cache-Control"))
	}

	ask := func(b *browser, email string) string {
		t.Helper()
		code, page, _ := b.do("POST", "/sign-in", url.Values{"email": {email}, "back": {"/posts/plans"}})
		m := regexp.MustCompile(`name="ask" value="([A-Z0-9]+)"`).FindStringSubmatch(page)
		if code != 200 || m == nil {
			t.Fatalf("ask: %d %s", code, page)
		}
		return m[1]
	}
	last := func(re string) string {
		t.Helper()
		run()
		m := regexp.MustCompile(re).FindStringSubmatch(mailbox.got[len(mailbox.got)-1].Text)
		if m == nil {
			t.Fatalf("mail: %s", mailbox.got[len(mailbox.got)-1].Text)
		}
		return m[1]
	}

	// By code. A wrong one, or the right one in another page, opens nothing.
	ada := &browser{h: h}
	secret := ask(ada, "ada@example.com")
	other := ask(&browser{h: h}, "eve@example.com")
	run()
	var codeAda string
	for _, m := range mailbox.got {
		if m.To == "ada@example.com" {
			codeAda = regexp.MustCompile(`is (\d{8})`).FindStringSubmatch(m.Text)[1]
		}
	}
	if code, _, _ := ada.do("POST", "/sign-in/code", url.Values{"ask": {other}, "code": {codeAda}}); code != 400 || ada.cookie != nil {
		t.Errorf("another page's code: %d", code)
	}
	if code, _, _ := (&browser{h: h, origin: "https://evil.test"}).do("POST", "/sign-in/code", url.Values{"ask": {secret}, "code": {codeAda}}); code != 403 {
		t.Errorf("another site's form: %d", code)
	}
	code, _, hdr := ada.do("POST", "/sign-in/code", url.Values{"ask": {secret}, "code": {codeAda[:4] + " " + codeAda[4:]}})
	if code != 303 || ada.cookie == nil || !ada.cookie.HttpOnly || !ada.cookie.Secure || ada.cookie.Name != "__Host-reader" || !strings.HasPrefix(hdr.Get("Location"), "/account?") {
		t.Fatalf("sign in: %d %s %v", code, hdr.Get("Location"), ada.cookie)
	}
	if code, _, _ := (&browser{h: h}).do("POST", "/sign-in/code", url.Values{"ask": {secret}, "code": {codeAda}}); code != 400 {
		t.Errorf("code used twice: %d", code)
	}
	if n := number(`SELECT count(*) FROM newsletter_subscribers WHERE email='ada@example.com' AND status='unsubscribed' AND account_at IS NOT NULL`); n != 1 {
		t.Error("an account must not be a subscription")
	}
	// Five wrong codes end a request.
	guess := &browser{h: h}
	for range 5 {
		guess.do("POST", "/sign-in/code", url.Values{"ask": {other}, "code": {"1"}})
	}
	if _, page, _ := guess.do("POST", "/sign-in/code", url.Values{"ask": {other}, "code": {"1"}}); !strings.Contains(page, "no longer works") {
		t.Error("guessing goes on")
	}

	_, page, hdr = ada.do("GET", "/posts/plans", nil)
	if sees(page) != "OPEN MEMBER NESTED HIDDEN" || hdr.Get("Cache-Control") != "private, no-store" {
		t.Errorf("member sees %s, %s", sees(page), hdr.Get("Cache-Control"))
	}
	// A label opens its part, also after it is renamed.
	exec(`INSERT INTO newsletter_labelled (label_id, subscriber_id) SELECT b.id, s.id FROM newsletter_labels b, newsletter_subscribers s WHERE s.email='ada@example.com'`)
	exec(`UPDATE newsletter_labels SET name='Platinum'`)
	if _, page, _ = ada.do("GET", "/posts/plans", nil); sees(page) != "OPEN MEMBER GOLD NESTED HIDDEN" {
		t.Errorf("with the label: %s", sees(page))
	}
	exec(`INSERT INTO newsletter_labels (workspace_id, name) VALUES ($1,'gold')`, ws)
	if _, page, _ = ada.do("GET", "/posts/plans", nil); strings.Contains(page, "GOLDPART") {
		t.Error("a name another label took still opens the part")
	}
	exec(`DELETE FROM newsletter_labels WHERE name='gold'`)

	// By link. Opening it changes nothing.
	bob := &browser{h: h}
	ask(bob, "bob@example.com")
	link := last(`token=([A-Z0-9]+)`)
	if _, page, _ := bob.do("GET", "/sign-in/link?token="+link, nil); !strings.Contains(page, "bob@example.com") || bob.cookie != nil {
		t.Error("link page")
	}
	if code, _, _ := bob.do("POST", "/sign-in/link", url.Values{"token": {link}}); code != 303 || bob.cookie == nil {
		t.Fatalf("link: %d", code)
	}

	// The account page: a name, a newsletter, an answer.
	exec(`INSERT INTO reader_fields (workspace_id, name) VALUES ($1,'Company')`, ws)
	exec(`INSERT INTO reader_fields (workspace_id, name, asked) VALUES ($1,'Notes',false)`, ws)
	if _, page, _ := ada.do("GET", "/account", nil); !strings.Contains(page, "Company") || strings.Contains(page, "Notes") {
		t.Error("fields on the account page")
	}
	main := regexp.MustCompile(`name="letter" value="(\d+)"`)
	_, page, _ = ada.do("GET", "/account", nil)
	letter := main.FindStringSubmatch(page)
	field := regexp.MustCompile(`name="(field-\d+)"`).FindStringSubmatch(page)
	if letter == nil || field == nil {
		t.Fatalf("account page: %s", page)
	}
	if code, _, _ := ada.do("POST", "/account", url.Values{"name": {"Ada"}, "letter": {letter[1]}, field[1]: {"Engines Ltd"}, "replies": {"1"}}); code != 303 {
		t.Fatalf("save: %d", code)
	}
	if number(`SELECT count(*) FROM reader_answers WHERE value='Engines Ltd'`) != 1 || number(`SELECT count(*) FROM newsletter_subscribers WHERE email='ada@example.com' AND status='active' AND name='Ada'`) != 1 {
		t.Error("account not saved")
	}

	// Comments: members only, replies, likes, edits, reports.
	if code, _, _ := visitor.do("POST", "/posts/plans/comments", url.Values{"name": {"X"}, "comment": {"Let me in."}}); code != 403 {
		t.Errorf("visitor comments: %d", code)
	}
	if code, _, _ := ada.do("POST", "/posts/plans/comments", url.Values{"comment": {"First words."}}); code != 303 {
		t.Fatalf("comment: %d", code)
	}
	if _, page, _ := ada.do("GET", "/posts/plans", nil); !strings.Contains(page, "First words.") || !strings.Contains(page, "waiting for the author") {
		t.Error("own waiting comment not shown")
	}
	if _, page, _ := bob.do("GET", "/posts/plans", nil); strings.Contains(page, "First words.") {
		t.Error("waiting comment shown to others")
	}
	exec(`UPDATE comments SET approved=true`)
	first := number(`SELECT id FROM comments`)
	at := "/posts/plans/comments/" + itoa(first)
	if code, _, _ := bob.do("POST", "/posts/plans/comments", url.Values{"name": {"Bob"}, "comment": {"An answer."}, "above": {itoa(first)}}); code != 303 {
		t.Fatalf("reply: %d", code)
	}
	before := len(mailbox.got)
	run()
	if len(mailbox.got) != before {
		t.Error("told about a reply nobody approved")
	}
	exec(`UPDATE comments SET approved=true`)
	run()
	if m := mailbox.got[len(mailbox.got)-1]; len(mailbox.got) != before+1 || m.To != "ada@example.com" || !strings.Contains(m.Text, "An answer.") || !strings.Contains(m.Unsubscribe, "letter=replies") {
		t.Errorf("reply email: %+v", m)
	}
	stop, _ := url.Parse(mailbox.got[len(mailbox.got)-1].Unsubscribe)
	if code, _, _ := visitor.do("POST", stop.RequestURI(), nil); code != 200 || number(`SELECT count(*) FROM newsletter_subscribers WHERE NOT tell_replies`) != 1 {
		t.Errorf("stop reply emails: %d", code)
	}
	for range 2 {
		bob.do("POST", at, url.Values{"do": {"like"}})
		bob.do("POST", at, url.Values{"do": {"report"}})
	}
	if number(`SELECT count(*) FROM comment_likes`) != 1 || number(`SELECT count(*) FROM comment_reports`) != 1 {
		t.Error("likes and reports")
	}
	for _, act := range []string{"edit", "delete"} {
		if code, _, _ := bob.do("POST", at, url.Values{"do": {act}, "comment": {"Not mine."}}); code != 403 {
			t.Errorf("%s another's comment: %d", act, code)
		}
	}
	ada.do("POST", at, url.Values{"do": {"edit"}, "comment": {"Better words."}})
	if number(`SELECT count(*) FROM comments WHERE body='Better words.' AND NOT approved`) != 1 {
		t.Error("an edit must wait again")
	}

	// A gift link opens it for anyone, until it is taken back.
	exec(`INSERT INTO gift_links (workspace_id, post_id, token_hash) VALUES ($1,$2,$3)`, ws, id, blog.HashSecret("GIFT"))
	_, page, hdr = visitor.do("GET", "/gift/GIFT", nil)
	if sees(page) != "OPEN MEMBER NESTED HIDDEN" || hdr.Get("Cache-Control") != "no-store" || hdr.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(page, "noindex") || strings.Contains(page, `id="comments"`) {
		t.Errorf("gift: %s %v", sees(page), hdr)
	}
	if code, _, _ := visitor.do("GET", "/gift/other", nil); code != 404 {
		t.Errorf("no gift: %d", code)
	}

	// The email holds what each reader may see: Ada has the label, Cy does not.
	exec(`INSERT INTO newsletter_subscribers (workspace_id, email, status, token, confirmed_at, confirm_due) VALUES ($1,'cy@example.com','active','cy',now(),false)`, ws)
	exec(`UPDATE newsletters SET design='{"whole":true}' WHERE workspace_id=$1`, ws)
	list := newsletter.List{Pool: db.Runtime.Pool}
	if n, err := list.Queue(ctx, ws, newsletter.Mailing{Post: id, By: "owner"}); err != nil || n != 2 {
		t.Fatalf("queue: %d %v", n, err)
	}
	before = len(mailbox.got)
	run()
	for _, m := range mailbox.got[before:] {
		want := "OPEN MEMBER NESTED HIDDEN"
		if m.To == "ada@example.com" {
			want = "OPEN MEMBER GOLD NESTED HIDDEN"
		}
		if sees(m.HTML) != want || sees(m.Text) != want || strings.Contains(m.HTML, "<!--") {
			t.Errorf("%s got %s", m.To, sees(m.HTML))
		}
	}

	// Looking as a reader changes nothing in their name.
	exec(`INSERT INTO reader_sign_ins (workspace_id, email, link_hash, viewer, sent_at) VALUES ($1,'ada@example.com',$2,true,now())`, ws, blog.HashSecret("LOOK"))
	owner := &browser{h: h}
	owner.do("POST", "/sign-in/link", url.Values{"token": {"LOOK"}})
	if _, page, _ := owner.do("GET", "/posts/plans", nil); sees(page) != "OPEN MEMBER GOLD NESTED HIDDEN" || !strings.Contains(page, "You see the blog as ada@example.com") {
		t.Errorf("owner looking: %s", sees(page))
	}
	if code, _, _ := owner.do("POST", "/account", url.Values{"name": {"Mallory"}}); code != 403 {
		t.Errorf("owner saves: %d", code)
	}
	if code, _, _ := owner.do("POST", "/posts/plans/comments", url.Values{"comment": {"As Ada."}}); code != 403 {
		t.Errorf("owner comments: %d", code)
	}
	if code, _, _ := owner.do("POST", at, url.Values{"do": {"delete"}}); code != 403 {
		t.Errorf("owner deletes: %d", code)
	}

	// Deleting the account takes everything but the place others answered.
	ada.do("POST", "/account/delete", url.Values{})
	if ada.cookie == nil {
		t.Fatal("deleted without the tick")
	}
	copied := *ada.cookie
	ada.do("POST", "/account/delete", url.Values{"sure": {"1"}})
	if number(`SELECT count(*) FROM newsletter_subscribers WHERE email='ada@example.com'`) != 0 || number(`SELECT count(*) FROM comments WHERE gone AND body='' AND subscriber_id IS NULL`) != 1 ||
		number(`SELECT count(*) FROM comments`) != 2 || number(`SELECT count(*) FROM reader_answers`) != 0 {
		t.Error("account not deleted")
	}
	if _, page, _ := (&browser{h: h, cookie: &copied}).do("GET", "/posts/plans", nil); sees(page) != "OPEN VISITOR" {
		t.Errorf("deleted reader sees %s", sees(page))
	}

	// Accounts off again: nobody is signed in.
	exec(`UPDATE site_keys SET value='off' WHERE name='accounts'`)
	if _, page, _ := bob.do("GET", "/posts/plans", nil); sees(page) != "OPEN VISITOR" {
		t.Errorf("accounts off: %s", sees(page))
	}
	exec(`UPDATE site_keys SET value='on' WHERE name='accounts'`)

	// Made public, it is the same for everybody again, and a gift link leads there.
	parsed.Document.Metadata.Access = nil
	req.RemoteID, req.Document, req.OperationRef = id, parsed.Document, "op2"
	if _, err := adapter.Update(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, page, _ := visitor.do("GET", "/posts/plans", nil); sees(page) != "OPEN VISITOR HIDDEN" || strings.Contains(page, "<!--") {
		t.Errorf("public again: %s", sees(page))
	}
	if code, _, hdr := visitor.do("GET", "/gift/GIFT", nil); code != 303 || hdr.Get("Location") != "/posts/plans" {
		t.Errorf("gift of a public post: %d", code)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
