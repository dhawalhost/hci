package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type seen struct {
	Method, Path, Query, Auth, Idem, Type string
	Body                                  string
}

// recorder answers every request with status and remembers what it was sent.
type recorder struct {
	mu     sync.Mutex
	status int
	reply  string
	got    []seen
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	b, _ := io.ReadAll(q.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, seen{q.Method, q.URL.Path, q.URL.RawQuery, q.Header.Get("Authorization"), q.Header.Get("Idempotency-Key"), q.Header.Get("Content-Type"), string(b)})
	if r.status != 0 {
		w.WriteHeader(r.status)
	}
	_, _ = w.Write([]byte(r.reply))
}

func (r *recorder) last(t *testing.T) seen {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) == 0 {
		t.Fatal("nothing was sent")
	}
	return r.got[len(r.got)-1]
}

func testClient() *Client { return NewClient(WithAllowPrivate(), WithAllowHTTP()) }

func exec(cfg map[string]string, typ string, p *Post) Exec {
	x := Exec{Cfg: cfg, HTTP: testClient(), Key: "K1", Env: Envelope{ID: "e1", Type: typ, AggregateID: "A1",
		OccurredAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Data: map[string]any{"revision_id": "R1"}}}
	if p != nil {
		x.Post, x.HavePost = *p, true
	}
	return x
}

func send(t *testing.T, name string, x Exec) (bool, error) {
	t.Helper()
	b, ok := LookupBuiltin(name)
	if !ok {
		t.Fatal("no bundled plugin", name)
	}
	return b.run(context.Background(), x)
}

var blogPost = Post{Title: "Hello world", URL: "https://blog.test/posts/hello", Kind: "owned_blog"}

func TestBuiltinCatalogIsValid(t *testing.T) {
	seenNames := map[string]bool{}
	for _, b := range Builtins() {
		if seenNames[b.Name] {
			t.Errorf("%s listed twice", b.Name)
		}
		seenNames[b.Name] = true
		raw, _ := json.Marshal(b.Manifest())
		if _, err := ParseManifest(raw); err != nil {
			t.Errorf("%s: %v", b.Name, err)
		}
		if b.Title == "" || b.Summary == "" || b.Detail == "" || len(b.Events) == 0 || b.Send == nil {
			t.Errorf("%s: incomplete catalog entry", b.Name)
		}
		if b.PublicKey != "" {
			found := false
			for _, s := range b.Settings {
				found = found || (s.Name == b.PublicKey && s.Generated)
			}
			if !found {
				t.Errorf("%s: PublicKey must name a generated setting", b.Name)
			}
		}
		for _, s := range b.Asked() {
			if s.Label == "" || s.Type == "" {
				t.Errorf("%s/%s: setting needs a label and a type", b.Name, s.Name)
			}
		}
	}
	for _, want := range []string{"chat-notice", "email-me", "telegram-notice", "indexnow", "cache-purge", "mastodon-post", "bluesky-post", "webhook"} {
		if !seenNames[want] {
			t.Errorf("missing bundled plugin %s", want)
		}
	}
}

func TestCheckSettings(t *testing.T) {
	b, _ := LookupBuiltin("mastodon-post")
	chk := testClient().CheckURL
	cfg, err := b.Check(map[string]string{"instance": " https://mastodon.example/ ", "token": "t0k"}, chk)
	if err != nil || cfg["instance"] != "https://mastodon.example" || cfg["token"] != "t0k" {
		t.Fatalf("%v %v", cfg, err)
	}
	if _, err := b.Check(map[string]string{"instance": "https://mastodon.example"}, chk); !errors.Is(err, ErrSettings) {
		t.Fatalf("a missing token: %v", err)
	}
	if _, err := b.Check(map[string]string{"instance": "http://user:pw@x.test", "token": "t"}, NewClient().CheckURL); !errors.Is(err, ErrBaseURLInvalid) {
		t.Fatalf("a bad address: %v", err)
	}
	em, _ := LookupBuiltin("email-me")
	if _, err := em.Check(map[string]string{"to": "a@b.c, d@e.f"}, chk); !errors.Is(err, ErrSettings) {
		t.Fatalf("two addresses: %v", err)
	}
	ix, _ := LookupBuiltin("indexnow")
	a, _ := ix.Check(nil, chk)
	c, _ := ix.Check(nil, chk)
	if len(a["key"]) != 32 || a["key"] == c["key"] {
		t.Fatalf("the generated key is not random: %q %q", a["key"], c["key"])
	}
}

func TestParseConfigReadsEarlyFormat(t *testing.T) {
	if ParseConfig("https://x.test/h")["url"] != "https://x.test/h" || ParseConfig(`{"to":"a@b.c"}`)["to"] != "a@b.c" {
		t.Fatal("config forms")
	}
}

func TestChatNoticeAndWebhook(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	if _, err := send(t, "chat-notice", exec(map[string]string{"url": srv.URL + "/T0KEN"}, "publication.published", &blogPost)); err != nil {
		t.Fatal(err)
	}
	g := rec.last(t)
	if !strings.Contains(g.Body, `"text":"New post: Hello world\nhttps://blog.test/posts/hello"`) || !strings.Contains(g.Body, `"content":`) {
		t.Fatalf("message: %s", g.Body)
	}
	// Without the post it still says something useful, and a failure says so.
	_, _ = send(t, "chat-notice", exec(map[string]string{"url": srv.URL}, "publication.failed", nil))
	if !strings.Contains(rec.last(t).Body, "Publishing a post failed") {
		t.Fatalf("failure: %s", rec.last(t).Body)
	}
	if _, err := send(t, "chat-notice", exec(map[string]string{"url": srv.URL}, "revision.created", nil)); err == nil {
		t.Fatal("chat notice accepted an event it does not handle")
	}
	// The webhook sends the envelope itself, with the idempotency key.
	if _, err := send(t, "webhook", exec(map[string]string{"url": srv.URL}, "revision.created", nil)); err != nil {
		t.Fatal(err)
	}
	g = rec.last(t)
	if g.Idem != "K1" || !strings.Contains(g.Body, `"type":"revision.created"`) || strings.Contains(g.Body, "Hello") {
		t.Fatalf("webhook: %+v", g)
	}
}

func TestOnlyOwnBlogPostsAreAnnounced(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	cfg := map[string]string{"instance": srv.URL, "token": "tok"}
	devto := Post{Title: "Elsewhere", URL: "https://dev.to/x", Kind: "devto"}
	skipped, err := send(t, "mastodon-post", exec(cfg, "publication.published", &devto))
	if err != nil || !skipped || len(rec.got) != 0 {
		t.Fatalf("a DEV.to copy was announced: %v %v %d", skipped, err, len(rec.got))
	}
	if _, err := send(t, "mastodon-post", exec(cfg, "publication.published", nil)); err == nil {
		t.Fatal("announced a post that could not be found")
	}
	if skipped, err = send(t, "mastodon-post", exec(cfg, "publication.published", &blogPost)); err != nil || skipped {
		t.Fatal(skipped, err)
	}
	g := rec.last(t)
	form, _ := url.ParseQuery(g.Body)
	if g.Path != "/api/v1/statuses" || g.Auth != "Bearer tok" || g.Idem != "K1" || form.Get("status") != "Hello world\nhttps://blog.test/posts/hello" || form.Get("visibility") != "public" {
		t.Fatalf("mastodon: %+v", g)
	}
}

func TestTelegramAndCloudflareAndIndexNow(t *testing.T) {
	rec := &recorder{reply: `{"ok":true}`}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	oldT, oldC, oldI := telegramAPI, cloudflareAPI, indexNowAPI
	telegramAPI, cloudflareAPI, indexNowAPI = srv.URL, srv.URL+"/client/v4", srv.URL+"/IndexNow"
	defer func() { telegramAPI, cloudflareAPI, indexNowAPI = oldT, oldC, oldI }()

	if _, err := send(t, "telegram-notice", exec(map[string]string{"token": "1:ABC", "chat": "42"}, "publication.published", &blogPost)); err != nil {
		t.Fatal(err)
	}
	if g := rec.last(t); g.Path != "/bot1:ABC/sendMessage" || !strings.Contains(g.Body, `"chat_id":"42"`) || !strings.Contains(g.Body, "Hello world") {
		t.Fatalf("telegram: %+v", g)
	}
	if _, err := send(t, "cache-purge", exec(map[string]string{"token": "cf", "zone": "Z1"}, "publication.published", &blogPost)); err != nil {
		t.Fatal(err)
	}
	g := rec.last(t)
	if g.Path != "/client/v4/zones/Z1/purge_cache" || g.Auth != "Bearer cf" ||
		!strings.Contains(g.Body, `"https://blog.test/posts/hello","https://blog.test/","https://blog.test/feed.xml"`) {
		t.Fatalf("purge: %+v", g)
	}
	if _, err := send(t, "indexnow", exec(map[string]string{"key": "abc123"}, "publication.published", &blogPost)); err != nil {
		t.Fatal(err)
	}
	g = rec.last(t)
	if g.Path != "/IndexNow" || !strings.Contains(g.Body, `"host":"blog.test"`) || !strings.Contains(g.Body, `"keyLocation":"https://blog.test/indexnow/abc123.txt"`) ||
		!strings.Contains(g.Body, `"urlList":["https://blog.test/posts/hello"]`) {
		t.Fatalf("indexnow: %+v", g)
	}
}

func TestIndexNowTestChecksTheBlogServesTheKey(t *testing.T) {
	ix, _ := LookupBuiltin("indexnow")
	serving := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/indexnow/abc.txt" {
			_, _ = w.Write([]byte("abc"))
			return
		}
		http.NotFound(w, r)
	}))
	defer serving.Close()
	x := exec(map[string]string{"key": "abc"}, "", nil)
	x.BlogURL = serving.URL
	if err := ix.Test(context.Background(), x); err != nil {
		t.Fatal(err)
	}
	x.Cfg = map[string]string{"key": "other"}
	if err := ix.Test(context.Background(), x); !errors.Is(err, ErrBuiltinRefused) {
		t.Fatalf("a blog that does not serve the key passed: %v", err)
	}
}

func TestBlueskyMakesALinkAndEmailNeedsMail(t *testing.T) {
	rec := &recorder{reply: `{"did":"did:plc:me","accessJwt":"jwt"}`}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	old := bskyHost
	bskyHost = srv.URL
	defer func() { bskyHost = old }()
	if _, err := send(t, "bluesky-post", exec(map[string]string{"handle": "me.test", "password": "app"}, "publication.published", &blogPost)); err != nil {
		t.Fatal(err)
	}
	g := rec.last(t)
	var body struct {
		Repo   string
		Record struct {
			Text   string
			Facets []struct {
				Index struct{ ByteStart, ByteEnd int }
			}
		}
	}
	if err := json.Unmarshal([]byte(g.Body), &body); err != nil || g.Auth != "Bearer jwt" || body.Repo != "did:plc:me" {
		t.Fatalf("bluesky: %+v %v", g, err)
	}
	f := body.Record.Facets[0].Index
	if body.Record.Text[f.ByteStart:f.ByteEnd] != blogPost.URL {
		t.Fatalf("the link facet covers %q", body.Record.Text[f.ByteStart:f.ByteEnd])
	}

	var mails []string
	x := exec(map[string]string{"to": "me@example.com"}, "publication.failed", &blogPost)
	if _, err := send(t, "email-me", x); !errors.Is(err, ErrBuiltinRefused) {
		t.Fatalf("no mail account: %v", err)
	}
	x.Mail = mailFunc(func(to, subject, text string) error { mails = append(mails, to+"|"+subject+"|"+text); return nil })
	if _, err := send(t, "email-me", x); err != nil || len(mails) != 1 || !strings.HasPrefix(mails[0], "me@example.com|HCI: Publishing failed: Hello world|") {
		t.Fatalf("email: %v %v", mails, err)
	}
}

type mailFunc func(to, subject, text string) error

func (f mailFunc) Send(_ context.Context, to, subject, text string) error {
	return f(to, subject, text)
}

func TestServiceFailuresAreSortedAndScrubbed(t *testing.T) {
	// A refusal is final, a 5xx and 429 are retried, and an address with a token
	// never shows up in the error that gets stored.
	for status, retry := range map[int]bool{400: false, 404: false, 429: true, 500: true, 503: true} {
		rec := &recorder{status: status}
		srv := httptest.NewServer(rec)
		_, err := send(t, "webhook", exec(map[string]string{"url": srv.URL + "/SECRET-TOKEN"}, "revision.created", nil))
		srv.Close()
		var r *errRetry
		if errors.As(err, &r) != retry {
			t.Errorf("status %d: retry=%v err=%v", status, errors.As(err, &r), err)
		}
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	addr := gone.URL
	gone.Close()
	_, err := send(t, "webhook", exec(map[string]string{"url": addr + "/SECRET-TOKEN"}, "revision.created", nil))
	var r *errRetry
	if !errors.As(err, &r) || strings.Contains(err.Error(), "SECRET-TOKEN") {
		t.Fatalf("a network error leaks the address or is not retried: %v", err)
	}
}
