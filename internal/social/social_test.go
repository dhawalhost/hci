package social_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/social"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// site is a whole blog on the social web: the public pages, run as their own
// database role as in production, and the account behind them.
type site struct {
	t *testing.T
	*social.Service
	db   *pgtest.DB
	ws   string
	dest string
}

func newSite(t *testing.T, db *pgtest.DB, ws, dest, handle string) site {
	t.Helper()
	ctx := context.Background()
	db.Workspace(t, ws, handle)
	if _, err := db.Owner.Exec(ctx, `INSERT INTO destinations (id, workspace_id, kind, account_id, created_at) VALUES ($1,$2,'owned_blog','main',now())`, dest, ws); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_blog`)
		return err
	}
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + l.Addr().String()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := blog.NewHandler(blog.Site{BaseURL: base, Title: "Blog of " + handle, Author: handle}, blog.PostgresStore{Pool: reader, WorkspaceID: ws}, quiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: h, ReadHeaderTimeout: time.Second}}
	srv.Start()
	t.Cleanup(srv.Close)
	keys, err := secrets.NewStore(db.Runtime.Pool, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	posts := blog.PostgresStore{Pool: db.Runtime.Pool, WorkspaceID: ws}
	s := site{t: t, db: db, ws: ws, dest: dest, Service: &social.Service{Pool: db.Runtime.Pool, Workspace: identity.MustParse(ws), Base: base, Keys: secrets.Combined{Stored: keys},
		HTTP: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP()), Log: quiet, Clock: time.Now, PlainHTTP: true,
		Article: func(ctx context.Context, id string) (social.Article, bool, error) {
			return posts.SocialArticle(ctx, base, id)
		}}}
	if _, err := s.Save(ctx, handle, "About "+handle, true); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s site) exec(sql string, args ...any) {
	s.t.Helper()
	if _, err := s.db.Owner.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s site) post(id, slug, access string, at time.Time) {
	s.t.Helper()
	s.exec(`INSERT INTO owned_blog_posts (id, workspace_id, destination_id, slug, title, html, html_sha256, document, version, created_at, updated_at)
		VALUES ($1,$2,$3,$4,'On ' || $4,'<p>Open words</p><img src="/media/a.png">','x',jsonb_build_object('metadata', jsonb_build_object('description','In short','tags',ARRAY['go'],'access',$5::jsonb)),1,$6,$6)`,
		id, s.ws, s.dest, slug, access, at)
}

func (s site) count(sql string, args ...any) (n int) {
	s.t.Helper()
	if err := s.db.Owner.QueryRow(context.Background(), sql, append([]any{s.ws}, args...)...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s site) get(path, accept string) (*http.Response, string) {
	s.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, s.Base+path, nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, string(b)
}

// settle lets both sides read and answer until there is nothing left to say.
func settle(t *testing.T, all ...site) {
	t.Helper()
	for range 4 {
		for _, s := range all {
			if err := s.Work(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := all[0].count(`SELECT (SELECT count(*) FROM social_inbox) + (SELECT count(*) FROM social_deliveries) + 0*length($1)`); n != 0 {
		t.Fatalf("%d messages are left over", n)
	}
}

const (
	oldPost, newPost, gated = "01J0000000000000000000PST1", "01J0000000000000000000PST2", "01J0000000000000000000PST3"
)

func two(t *testing.T) (a, b site) {
	db := pgtest.New(t)
	a = newSite(t, db, "01J00000000000000000000WS1", "01J00000000000000000000DS1", "ada")
	b = newSite(t, db, "01J00000000000000000000WS2", "01J00000000000000000000DS2", "bob")
	return a, b
}

func TestTwoBlogs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, b := two(t)
	host := strings.TrimPrefix(a.Base, "http://")
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Bob finds Ada by name and follows; Ada says yes by herself.
	ada, err := b.Find(ctx, "@ada@"+host)
	ok(err)
	if ada.Handle != "ada@"+host || ada.Name != "Blog of ada" {
		t.Fatalf("%+v", ada)
	}
	ok(b.Follow(ctx, ada.ID))
	settle(t, b, a)
	if n := a.count(`SELECT count(*) FROM social_people WHERE workspace_id=$1 AND follower_since IS NOT NULL`); n != 1 {
		t.Fatal("Ada has no follower")
	}
	if n := b.count(`SELECT count(*) FROM social_people WHERE workspace_id=$1 AND followed='yes'`); n != 1 {
		t.Fatal("Bob does not follow")
	}

	// New posts reach him, an old one does not, and what is for members stays home.
	a.post(oldPost, "old", "[]", time.Now().Add(-30*24*time.Hour))
	a.post(newPost, "new", "[]", time.Now().Add(-time.Minute))
	a.post(gated, "gated", `["members"]`, time.Now())
	settle(t, a, b)
	feed, err := b.Feed(ctx, time.Time{})
	ok(err)
	if len(feed) != 2 || feed[1].Title != "On new" || feed[1].HTML != "<p>Open words</p>" || feed[1].URL != a.Base+"/posts/new" {
		t.Fatalf("%+v", feed)
	}
	if !strings.Contains(feed[0].HTML, "members") {
		t.Errorf("no word about the rest: %s", feed[0].HTML)
	}
	post := feed[1]

	// He likes, shares and answers it. Doing it twice changes nothing.
	ok(b.Like(ctx, post.ID, true))
	ok(b.Like(ctx, post.ID, true))
	ok(b.Boost(ctx, post.ID, true))
	ok(b.Write(ctx, "Well said", post.ID))
	settle(t, b, a)
	got, err := a.Notices(ctx, 0)
	ok(err)
	kinds := map[string]social.Notice{}
	for _, n := range got {
		kinds[n.Kind] = n
	}
	if len(got) != 4 || kinds["like"].Post != "new" || kinds["boost"].Post != "new" || kinds["reply"].About == nil || !strings.Contains(kinds["reply"].About.HTML, "Well said") {
		t.Fatalf("%+v", got)
	}
	if _, page := a.get("/posts/new", ""); !strings.Contains(page, "1 like and 1 share") {
		t.Error("the post does not show its likes")
	}
	if n, err := a.Unseen(ctx); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	ok(a.Seen(ctx, got[0].ID))

	// Ada answers him; the answer to her note is his notice.
	ok(a.Write(ctx, "Thank you #kind", kinds["reply"].Item))
	settle(t, a, b)
	his, err := b.Notices(ctx, 0)
	ok(err)
	if len(his) != 1 || his[0].Kind != "reply" || !strings.Contains(his[0].About.HTML, "Thank you") {
		t.Fatalf("%+v", his)
	}

	// He takes the like back, she changes one post and removes the other.
	ok(b.Like(ctx, post.ID, false))
	a.exec(`UPDATE owned_blog_posts SET title='Better', version=2, updated_at=now() WHERE id=$1`, newPost)
	a.exec(`UPDATE owned_blog_posts SET removed_at=now(), version=2 WHERE id=$1`, gated)
	settle(t, b, a)
	if feed, _ = b.Feed(ctx, time.Time{}); len(feed) != 1 || feed[0].Title != "Better" {
		t.Fatalf("%+v", feed)
	}
	if n := a.count(`SELECT count(*) FROM social_notices WHERE workspace_id=$1 AND kind='like'`); n != 0 {
		t.Error("the like is still there")
	}

	// A note, and its deletion.
	ok(a.Write(ctx, "Hello all", 0))
	settle(t, a, b)
	notes, _ := a.Notes(ctx, time.Time{})
	if feed, _ = b.Feed(ctx, time.Time{}); len(feed) != 2 || feed[0].HTML != "<p>Hello all</p>" {
		t.Fatalf("%+v", feed)
	}
	at := strings.TrimPrefix(notes[0].URL, a.Base)
	if r, page := a.get(at, ""); r.StatusCode != 200 || !strings.Contains(page, "Hello all") {
		t.Error("the note has no page")
	}
	ok(a.RemoveNote(ctx, notes[0].ID))
	settle(t, a, b)
	if feed, _ = b.Feed(ctx, time.Time{}); len(feed) != 1 {
		t.Error("the note is still with Bob")
	}
	if r, _ := a.get(at, ""); r.StatusCode != 404 {
		t.Error("the note still has a page")
	}

	// Blocked, he hears nothing more and is not heard.
	bob, err := a.Find(ctx, b.Base+"/ap/actor")
	ok(err)
	ok(a.Block(ctx, bob.ID))
	settle(t, a, b)
	ok(b.Write(ctx, "Are you there? @ada@"+host, 0))
	ok(a.Write(ctx, "Quiet now", 0))
	before := a.count(`SELECT count(*) FROM social_items WHERE workspace_id=$1 AND person_id IS NOT NULL`)
	settle(t, b, a)
	if n := a.count(`SELECT count(*) FROM social_items WHERE workspace_id=$1 AND person_id IS NOT NULL`); n != before {
		t.Error("a blocked account got through")
	}
	if feed, _ = b.Feed(ctx, time.Time{}); len(feed) != 1 {
		t.Error("a blocked account still gets notes")
	}
	if n := b.count(`SELECT count(*) FROM social_people WHERE workspace_id=$1 AND followed<>''`); n != 0 {
		t.Error("Bob still thinks he follows")
	}
}

// Nobody can speak for somebody else, and what is not signed is not kept.
func TestForgery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, b := two(t)
	send := func(body string, sign bool) int {
		req, _ := http.NewRequest(http.MethodPost, a.Base+"/ap/inbox", bytes.NewReader([]byte(body)))
		if sign {
			req.Header.Set("Signature", `keyId="`+b.Base+`/ap/actor#main-key",headers="(request-target) host date digest",signature="AAAA"`)
			req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	follow := `{"type":"Follow","id":"x","actor":"` + b.Base + `/ap/actor","object":"` + a.Base + `/ap/actor"}`
	if n := send(follow, false); n != http.StatusUnauthorized {
		t.Errorf("unsigned: %d", n)
	}
	if n := send(follow, true); n != http.StatusAccepted {
		t.Errorf("badly signed: %d", n)
	}
	if n := send(`{"type":"Delete","actor":"https://nobody.example/u"}`, true); n != http.StatusAccepted {
		t.Errorf("deleted stranger: %d", n)
	}
	if n := a.count(`SELECT count(*) FROM social_inbox WHERE workspace_id=$1`); n != 1 {
		t.Errorf("%d messages kept, want only the follow", n)
	}
	settle(t, a, b)
	if n := a.count(`SELECT count(*) FROM social_people WHERE workspace_id=$1 AND follower_since IS NOT NULL`); n != 0 {
		t.Fatal("a forged follow counted")
	}
	// A blocked server is not even looked at.
	if err := a.BlockServer(ctx, strings.TrimPrefix(b.Base, "http://"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Find(ctx, b.Base+"/ap/actor"); err == nil {
		t.Fatal("found somebody on a blocked server")
	}
}

func TestDocuments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _ := two(t)
	a.post(newPost, "new", "[]", time.Now().Add(-time.Minute))
	host := strings.TrimPrefix(a.Base, "http://")
	r, body := a.get("/.well-known/webfinger?resource=acct:ada@"+host, "")
	if r.StatusCode != 200 || !strings.Contains(body, a.Base+"/ap/actor") || r.Header.Get("Content-Type") != "application/jrd+json" {
		t.Fatal(r.StatusCode, body)
	}
	if r, _ := a.get("/.well-known/webfinger?resource=acct:eve@"+host, ""); r.StatusCode != 404 {
		t.Error(r.StatusCode)
	}
	for from, to := range map[string]string{"/": "/ap/actor", "/posts/new": "/ap/posts/" + newPost} {
		if r, _ := a.get(from, social.MediaType); r.StatusCode != 303 || r.Header.Get("Location") != a.Base+to {
			t.Error(from, r.StatusCode, r.Header.Get("Location"))
		}
		if r, _ := a.get(from, "text/html"); r.StatusCode != 200 {
			t.Error(from, r.StatusCode)
		}
	}
	var o map[string]any
	_, body = a.get("/ap/posts/"+newPost, "")
	if err := json.Unmarshal([]byte(body), &o); err != nil {
		t.Fatal(err)
	}
	// A summary would be shown as a warning in front of the post.
	if o["summary"] != nil || o["type"] != "Article" || !strings.Contains(o["content"].(string), a.Base+"/media/a.png") {
		t.Errorf("%v", o)
	}
	for _, p := range []string{"/ap/outbox", "/ap/followers", "/ap/following", "/ap/actor"} {
		if r, body := a.get(p, ""); r.StatusCode != 200 || strings.Contains(body, "PRIVATE") || r.Header.Get("Content-Type") != social.MediaType {
			t.Error(p, r.StatusCode, body)
		}
	}
	if _, body := a.get("/ap/outbox", ""); !strings.Contains(body, "On new") {
		t.Error("the outbox is empty")
	}
	// Turned off, the account is gone and the pages are as before.
	if _, err := a.Save(ctx, "", "", false); err != nil {
		t.Fatal(err)
	}
	if err := a.Write(ctx, "Hi", 0); !errors.Is(err, social.ErrOff) {
		t.Error(err)
	}
}
