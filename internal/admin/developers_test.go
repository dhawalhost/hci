package admin_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dhawalhost/hci/internal/plugins"
)

var shown = regexp.MustCompile(`data-secret>([^<]+)<`)

// key makes one through the Developers page.
func (d *desk) key(name, use string, scopes ...string) string {
	d.t.Helper()
	form := []string{"name", name, "for", use}
	for _, s := range scopes {
		form = append(form, "scope", s)
	}
	code, page, _ := d.post("/developers/keys", form...)
	m := shown.FindStringSubmatch(page)
	if code != 200 || m == nil || !strings.HasPrefix(m[1], "hci_") {
		d.t.Fatalf("key %s: %d %s", name, code, page)
	}
	return m[1]
}

// api calls the editor's API with a key.
func (d *desk) api(key, method, path string, body any, kv ...string) (int, map[string]any) {
	d.t.Helper()
	var in io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		in = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(d.t.Context(), method, d.srv+"/api/v1"+path, in)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		req.Header.Set(kv[i], kv[i+1])
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer r.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&out)
	return r.StatusCode, out
}

func (d *desk) ok(want int, key, method, path string, body any, kv ...string) map[string]any {
	d.t.Helper()
	code, out := d.api(key, method, path, body, kv...)
	if code != want {
		d.t.Fatalf("%s %s: %d, not %d: %v", method, path, code, want, out)
	}
	return out
}

func in(v any, path ...string) any {
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	return v
}

type obj = map[string]any

func TestKeysOpenOnlyWhatTheyWereGiven(t *testing.T) {
	d := newDesk(t)
	code, page, _ := d.post("/developers/keys", "name", "Nothing", "for", "program")
	if code != 422 || !strings.Contains(page, "at least one thing") {
		t.Errorf("a key for nothing: %d", code)
	}
	if code, page, _ = d.post("/developers/keys", "name", "Bot", "for", "assistant", "scope", "read", "scope", "publish"); code != 422 || shown.MatchString(page) {
		t.Errorf("an assistant that publishes: %d", code)
	}
	reader, all := d.key("Reader", "program", "read"), d.key("Everything", "program", "read", "write", "publish", "readers", "settings", "webhooks")
	if code, _, _ = d.post("/developers/keys", "name", "reader", "for", "program", "scope", "read"); code != 422 {
		t.Errorf("the same name twice: %d", code)
	}
	page = d.get("/developers")
	has(t, "developers", page, "Reader", "ends in "+reader[len(reader)-4:], "Not used yet")
	hasNot(t, "developers", page, reader, all)
	var stored int
	if err := d.db.Owner.QueryRow(t.Context(), `SELECT count(*) FROM api_keys k WHERE k::text LIKE '%' || $1 || '%'`, reader).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("the key itself is in the database: %d %v", stored, err)
	}

	me := d.ok(200, reader, "GET", "/me", nil)
	if in(me, "actor", "id") != "key Reader" || fmt.Sprint(me["permissions"]) != "[read]" {
		t.Errorf("me: %v", me)
	}
	// Every other address is closed to it, including those keys never open.
	for _, c := range [][2]string{{"POST", "/posts"}, {"POST", "/assets"}, {"GET", "/subscribers"}, {"GET", "/comments"}, {"GET", "/settings"}, {"PATCH", "/settings"},
		{"GET", "/webhooks"}, {"POST", "/webhooks"}, {"POST", "/posts/x/publish"}, {"POST", "/destinations"}, {"POST", "/imports"}} {
		if code, out := d.api(reader, c[0], c[1], obj{}); code != 403 || in(out, "error", "code") != "not_allowed_for_key" {
			t.Errorf("%s %s with a key to read: %d %v", c[0], c[1], code, out)
		}
	}
	for _, c := range [][2]string{{"POST", "/destinations"}, {"POST", "/imports"}, {"POST", "/conflicts/x/resolutions"}, {"POST", "/publications/x/operations"}} {
		if code, _ := d.api(all, c[0], c[1], obj{}); code != 403 {
			t.Errorf("%s %s with every permission: %d", c[0], c[1], code)
		}
	}
	d.ok(200, reader, "GET", "/assets", nil)
	for _, bad := range []string{"", "hci_wrong", strings.ToLower(reader)} {
		d.ok(401, bad, "GET", "/me", nil)
	}
	// Being signed in to the editor opens nothing: that would let another site use it.
	if code, _, _ := d.me.do("GET", "/api/v1/settings", nil, ""); code != 401 {
		t.Errorf("the API with a browser session: %d", code)
	}

	has(t, "used", d.get("/developers"), "Last used")
	id := regexp.MustCompile(`/developers/keys/([0-9A-Z]{26})/stop`).FindAllStringSubmatch(page, -1)
	d.post("/developers/keys/" + id[1][1] + "/stop") // the older one: Reader
	d.ok(401, reader, "GET", "/me", nil)
	d.ok(200, all, "GET", "/me", nil)
	has(t, "log", d.get("/log"), "made the API key", "stopped the API key")
}

func TestPostsThroughTheAPI(t *testing.T) {
	d := newDesk(t)
	key := d.key("Script", "program", "read", "write", "publish")
	made := d.ok(201, key, "POST", "/posts", obj{"title": "From a script", "markdown": "Hello **there**.", "tags": []string{"go"}}, "Idempotency-Key", "first-post-1")
	again := d.ok(201, key, "POST", "/posts", obj{"title": "From a script", "markdown": "Hello **there**.", "tags": []string{"go"}}, "Idempotency-Key", "first-post-1")
	id, rev := in(made, "post", "id").(string), in(made, "post", "revision_id").(string)
	if in(again, "post", "id") != id || in(made, "post", "slug") != "from-a-script" {
		t.Fatalf("made %v, again %v", made, again)
	}
	if code, _ := d.read("/posts/from-a-script"); code != 404 {
		t.Errorf("a draft is public: %d", code)
	}
	got := d.ok(200, key, "GET", "/posts/"+id, nil)
	if in(got, "post", "markdown") != "Hello **there**." {
		t.Errorf("read: %v", got)
	}

	// A change keeps what it does not name, and needs the version it was made to.
	d.ok(428, key, "PATCH", "/posts/"+id, obj{"title": "x"})
	changed := d.ok(200, key, "PATCH", "/posts/"+id, obj{"revision_id": rev, "description": "Sent by a script"})
	got = d.ok(200, key, "GET", "/posts/"+id, nil)
	if in(got, "post", "markdown") != "Hello **there**." || in(got, "post", "frontmatter", "description") != "Sent by a script" || in(got, "post", "frontmatter", "title") != "From a script" {
		t.Errorf("changed: %v", got)
	}
	if _, out := d.api(key, "PATCH", "/posts/"+id, obj{"revision_id": rev, "title": "Late"}); in(out, "error", "code") != "revision_base_stale" {
		t.Errorf("a change to an old version: %v", out)
	}
	d.ok(409, key, "POST", "/posts/"+id+"/publish", obj{"revision_id": rev}) // not the latest
	out := d.ok(202, key, "POST", "/posts/"+id+"/publish", nil)
	if len(out["operations"].([]any)) != 1 || in(changed, "post", "revision_id") != in(out, "post", "revision_id") {
		t.Errorf("publish: %v", out)
	}
	d.eventually("published", func() bool {
		code, page := d.read("/posts/from-a-script?v=1")
		return code == 200 && strings.Contains(page, "<strong>there</strong>")
	})
	d.eventually("taken down", func() bool { code, _ := d.api(key, "POST", "/posts/"+id+"/unpublish", nil); return code == 202 })
	d.eventually("gone", func() bool { code, _ := d.read("/posts/from-a-script?v=2"); return code == 404 || code == 410 })
	d.ok(422, key, "POST", "/posts", obj{"title": "x", "markdown": "---\nkind: page\n---\nx"})
	d.ok(400, key, "POST", "/posts", obj{"title": "x", "markdown": "x", "kind": "page"})

	// An assistant writes, and a person decides.
	bot := d.key("Assistant", "assistant", "read", "write")
	post := d.ok(201, bot, "POST", "/posts", obj{"title": "By a bot", "markdown": "Beep."})
	path := "/posts/" + in(post, "post", "id").(string)
	d.ok(403, bot, "POST", path+"/publish", nil)
	d.ok(201, bot, "POST", "/publication-requests", obj{"asset_id": in(post, "post", "id"), "revision_id": in(post, "post", "revision_id"), "destination_id": d.dest})
	has(t, "approvals", d.get("/approvals"), "By a bot")
	d.ok(403, d.key("Drafts", "program", "write"), "POST", path+"/publish", nil)
}

func TestReadersThroughTheAPI(t *testing.T) {
	d := newDesk(t)
	key := d.key("CRM", "program", "readers")
	d.ok(422, key, "POST", "/subscribers", obj{"email": "ada@example.com"}) // how did they agree?
	d.ok(422, key, "POST", "/subscribers", obj{"email": "nonsense", "consent": "yes"})
	made := d.ok(201, key, "POST", "/subscribers", obj{"email": "Ada@Example.com", "name": "Ada", "labels": []string{"Shop"}, "consent": "ticked the box at checkout"})
	if in(made, "subscriber", "email") != "ada@example.com" || fmt.Sprint(in(made, "subscriber", "labels")) != "[Shop]" || in(made, "subscriber", "status") != "active" {
		t.Fatalf("made: %v", made)
	}
	path := fmt.Sprintf("/subscribers/%.0f", in(made, "subscriber", "id"))
	d.ok(200, key, "POST", "/subscribers", obj{"email": "ada@example.com", "consent": "again"})
	got := d.ok(200, key, "PATCH", path, obj{"name": "Ada L", "labels": []string{"shop", "VIP"}})
	if in(got, "subscriber", "name") != "Ada L" || fmt.Sprint(in(got, "subscriber", "labels")) != "[Shop VIP]" {
		t.Errorf("changed: %v", got)
	}
	if list := d.ok(200, key, "GET", "/subscribers?label=vip&status=active", nil); list["total"] != 1.0 {
		t.Errorf("list: %v", list)
	}
	d.ok(400, key, "GET", "/subscribers?status=happy", nil)
	if l := d.ok(200, key, "GET", "/labels", nil); len(l["items"].([]any)) != 2 {
		t.Errorf("labels: %v", l)
	}
	if l := d.ok(200, key, "GET", "/newsletters", nil); len(l["items"].([]any)) != 1 {
		t.Errorf("newsletters: %v", l)
	}
	d.ok(422, key, "PATCH", path, obj{"status": "active"})
	if got = d.ok(200, key, "PATCH", path, obj{"status": "unsubscribed"}); in(got, "subscriber", "status") != "unsubscribed" {
		t.Errorf("left: %v", got)
	}
	if _, out := d.api(key, "POST", "/subscribers", obj{"email": "ada@example.com", "consent": "sure"}); in(out, "error", "code") != "unsubscribed" {
		t.Errorf("somebody who left was brought back: %v", out)
	}
	d.ok(204, key, "DELETE", path, nil)
	d.ok(404, key, "GET", path, nil)

	at, base := d.write("title", "Talk", "slug", "talk", "body", "b")
	d.publish(at, base)
	d.exec(`INSERT INTO comments (workspace_id, post_id, name, body) SELECT workspace_id, id, 'Lin', 'Nice.' FROM owned_blog_posts`)
	list := d.ok(200, key, "GET", "/comments?approved=false", nil)["items"].([]any)
	if len(list) != 1 || in(list[0], "body") != "Nice." {
		t.Fatalf("comments: %v", list)
	}
	path = fmt.Sprintf("/comments/%.0f", in(list[0], "id"))
	d.ok(422, key, "PATCH", path, obj{"approved": false})
	d.ok(200, key, "PATCH", path, obj{"reply": "Thanks!"})
	d.ok(204, key, "DELETE", path, nil)
	d.ok(404, key, "PATCH", path, obj{"approved": true})
	has(t, "log", d.get("/log"), "key CRM", "answered or moderated a comment", "deleted a subscriber")
}

func TestSettingsThroughTheAPI(t *testing.T) {
	d := newDesk(t)
	key := d.key("Setup", "program", "settings")
	d.ok(200, key, "PATCH", "/settings", obj{"accent": "#112233", "topics": obj{"go": obj{"about": "All about Go"}, "ai": obj{"about": "AI"}},
		"menu": []obj{{"label": "A", "url": "/a"}, {"label": "B", "url": "/b"}}, "redirects": []obj{{"from": "/old", "to": "/new", "temporary": true}}})
	// What is sent replaces the old value whole; what is not sent stays.
	got := d.ok(200, key, "PATCH", "/settings", obj{"topics": obj{"go": obj{"about": "Go"}}, "redirects": []obj{{"from": "/old", "to": "/newer"}}})
	if in(got, "settings", "accent") != "#112233" || len(in(got, "settings", "topics").(obj)) != 1 || len(in(got, "settings", "menu").([]any)) != 2 ||
		fmt.Sprint(in(got, "settings", "redirects")) != "[map[from:/old to:/newer]]" {
		t.Errorf("settings: %v", got)
	}
	for _, bad := range []obj{{"accent": "red"}, {"colour": "#112233"}, {"menu": "x"}, {"home": "nowhere"}} {
		if code, out := d.api(key, "PATCH", "/settings", bad); code != 422 {
			t.Errorf("%v: %d %v", bad, code, out)
		}
	}
	if now := d.ok(200, key, "GET", "/settings", nil); in(now, "settings", "accent") != "#112233" {
		t.Errorf("after refusals: %v", now)
	}
}

// receiver keeps the messages a webhook sends.
type receiver struct {
	*httptest.Server
	mu   sync.Mutex
	got  []obj
	body []byte
	head http.Header
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		var m obj
		_ = json.Unmarshal(b, &m)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.got, r.body, r.head = append(r.got, m), b, q.Header.Clone()
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, m := range r.got {
		out = append(out, fmt.Sprint(m["type"]))
	}
	return out
}

func TestWebhooksHearWhatHappens(t *testing.T) {
	d := newDesk(t)
	to := newReceiver(t)

	// Nobody listens yet, so nothing about readers is written down.
	d.exec(`INSERT INTO newsletter_subscribers (workspace_id, email, status, token) VALUES ($1, 'before@example.com', 'active', 'before')`, ws)
	var quiet int
	if err := d.db.Owner.QueryRow(t.Context(), `SELECT count(*) FROM outbox_events WHERE aggregate_type='site'`).Scan(&quiet); err != nil || quiet != 0 {
		t.Fatalf("written for nobody: %d %v", quiet, err)
	}

	if code, page, _ := d.post("/developers/webhooks", "name", "None", "url", to.URL); code != 422 || !strings.Contains(page, "at least one event") {
		t.Errorf("no events: %d", code)
	}
	form := []string{"name", "Everything", "url", to.URL}
	for _, e := range plugins.Events() {
		form = append(form, "event", e)
	}
	code, page, _ := d.post("/developers/webhooks", form...)
	m := shown.FindStringSubmatch(page)
	if code != 200 || m == nil || !slices.Equal(to.types(), []string{"hci.connected"}) {
		t.Fatalf("add: %d %v %s", code, to.types(), page)
	}
	has(t, "developers", d.get("/developers"), "Everything")
	hasNot(t, "plugins", d.get("/plugins"), "Everything")

	d.exec(`INSERT INTO newsletter_subscribers (workspace_id, email, status, token) VALUES ($1, 'ada@example.com', 'pending', 'ada')`, ws)
	d.exec(`UPDATE newsletter_subscribers SET status='active' WHERE email='ada@example.com'`)
	d.exec(`UPDATE newsletter_subscribers SET account_at=now() WHERE email='ada@example.com'`)
	d.exec(`INSERT INTO newsletter_labels (workspace_id, name) VALUES ($1, 'vip')`, ws)
	d.exec(`INSERT INTO newsletter_labelled (label_id, subscriber_id) SELECT l.id, s.id FROM newsletter_labels l, newsletter_subscribers s WHERE s.email='ada@example.com'`)
	d.exec(`DELETE FROM newsletter_labelled`)
	d.exec(`UPDATE newsletter_subscribers SET status='unsubscribed' WHERE email='ada@example.com'`)
	d.exec(`DELETE FROM newsletter_subscribers WHERE email='ada@example.com'`)
	at, base := d.write("title", "News", "slug", "news", "body", "b")
	d.publish(at, base)
	d.exec(`INSERT INTO comments (workspace_id, post_id, name, body) SELECT workspace_id, id, 'Lin', 'Secret words' FROM owned_blog_posts`)
	d.exec(`UPDATE comments SET approved=true`)
	d.exec(`DELETE FROM comments`)
	d.post(at+"/takedown", "base", base, "nonce", "down", "destination", d.dest)
	d.post("/appearance", "theme", "line")
	defer func() {
		if t.Failed() {
			t.Log("heard:", to.types())
			var left string
			_ = d.db.Owner.QueryRow(t.Context(), `SELECT (SELECT string_agg(o::text, E'\n') FROM (SELECT * FROM outbox_events ORDER BY created_at DESC LIMIT 3) o) || E'\n--\n' || (SELECT string_agg(event||' '||status||' '||attempts||' '||last_error||' '||next_attempt_at, E'\n') FROM (SELECT * FROM webhook_deliveries ORDER BY created_at DESC LIMIT 5) w)`).Scan(&left)
			t.Log(left)
		}
	}()
	d.eventually("every message", func() bool {
		have := to.types()
		for _, e := range []string{"subscriber.confirmed", "member.joined", "subscriber.labelled", "subscriber.unlabelled", "subscriber.left", "subscriber.deleted",
			"revision.created", "publication.published", "publication.unpublished", "comment.created", "comment.approved", "comment.deleted", "site.changed"} {
			if !slices.Contains(have, e) {
				return false
			}
		}
		return true
	})
	to.mu.Lock()
	all, _ := json.Marshal(to.got)
	body, head := to.body, to.head
	to.mu.Unlock()
	hasNot(t, "messages", string(all), "ada@example.com", "Secret words", "Lin", "News")
	if head.Get("X-Webhook-Signature") != plugins.Sign(body, head.Get("X-Webhook-Timestamp"), []byte(m[1])) {
		t.Error("the signature does not match the secret that was shown")
	}

	// An automation tool adds and removes one by itself, and gets no test message.
	tool, key := newReceiver(t), d.key("Zapier", "program", "webhooks")
	d.ok(422, key, "POST", "/webhooks", obj{"url": tool.URL, "events": []string{"post.exploded"}})
	made := d.ok(201, key, "POST", "/webhooks", obj{"url": tool.URL, "events": []string{"subscriber.confirmed"}})
	if len(tool.types()) != 0 || in(made, "webhook", "name") != "Zapier" || in(made, "webhook", "secret") == nil {
		t.Errorf("subscribe: %v %v", made, tool.types())
	}
	list := d.ok(200, key, "GET", "/webhooks", nil)
	if text := fmt.Sprint(list); len(list["items"].([]any)) != 2 || strings.Contains(text, tool.URL) || strings.Contains(text, "secret") {
		t.Errorf("list: %v", list)
	}
	d.exec(`INSERT INTO newsletter_subscribers (workspace_id, email, status, token) VALUES ($1, 'lin@example.com', 'active', 'lin')`, ws)
	d.eventually("told", func() bool { return slices.Equal(tool.types(), []string{"subscriber.confirmed"}) })
	id := in(made, "webhook", "id").(string)
	d.ok(204, key, "DELETE", "/webhooks/"+id, nil)
	d.ok(404, key, "DELETE", "/webhooks/"+id, nil)
}

func TestReadAPIGivesOnlyWhatIsPublic(t *testing.T) {
	d := newDesk(t)
	get := func(path string, kv ...string) (int, obj, http.Header) {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), "GET", d.site+"/api/v1"+path, nil)
		for i := 0; i+1 < len(kv); i += 2 {
			req.Header.Set(kv[i], kv[i+1])
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out := obj{}
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out, r.Header
	}
	key := d.key("Script", "program", "read", "write", "publish")
	inside := d.ok(201, key, "POST", "/posts", obj{"title": "Inside", "markdown": forMembers, "access": []string{"members"}})
	path := "/posts/" + in(inside, "post", "id").(string) + "/publish"
	d.ok(422, key, "POST", path, nil) // nobody could sign in to read it
	d.post("/accounts", "on", "1")
	d.ok(202, key, "POST", path, nil)
	d.eventually("published", func() bool { code, _, _ := get("/posts/inside"); return code == 200 })
	if _, out, _ := get("/posts/inside"); in(out, "post", "access") != "some" || !strings.Contains(fmt.Sprint(out), "Lead for all") || strings.Contains(fmt.Sprint(out), "For those inside") {
		t.Errorf("a post for members: %v", out)
	}
	if _, out, _ := get("/posts?q=those+inside&include=html"); out["total"] != 0.0 {
		t.Errorf("found by what only members may read: %v", out)
	}
	// The blog shows a post a moment before the publication is on record.
	d.eventually("ready to take down", func() bool {
		code, _ := d.api(key, "POST", strings.TrimSuffix(path, "publish")+"unpublish", nil)
		return code == 202
	})
	d.eventually("taken down", func() bool { code, _, _ := get("/posts/inside"); return code == 410 })
	for i, title := range []string{"One", "Two", "Three"} {
		at, base := d.write("title", title, "slug", strings.ToLower(title), "tags", "go", "body", "Open part.\n\nWords "+title, "date", fmt.Sprintf("2024-01-0%d", i+1))
		d.publish(at, base)
	}
	d.write("title", "Unready", "slug", "unready", "body", "Not yet.")
	at, base := d.write("title", "Contact", "slug", "contact", "page", "1", "body", "Write to me.")
	d.publish(at, base)

	code, out, h := get("/posts?limit=2")
	posts := out["posts"].([]any)
	if code != 200 || len(posts) != 2 || out["total"] != 3.0 || out["next_page"] != 2.0 || in(posts[0], "slug") != "three" || in(posts[0], "html") != nil {
		t.Errorf("posts: %d %v", code, out)
	}
	if h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Set-Cookie") != "" || !strings.HasPrefix(h.Get("Cache-Control"), "public") {
		t.Errorf("headers: %v", h)
	}
	if code, _, _ := get("/posts?limit=2", "If-None-Match", h.Get("ETag")); code != 304 {
		t.Errorf("unchanged: %d", code)
	}
	if _, out, _ = get("/posts?limit=2&page=2&include=html"); len(out["posts"].([]any)) != 1 || out["next_page"] != nil || !strings.Contains(fmt.Sprint(out), "Words One") {
		t.Errorf("page 2: %v", out)
	}
	if _, out, _ = get("/posts?q=two&topic=GO"); out["total"] != 1.0 {
		t.Errorf("search: %v", out)
	}
	for path, want := range map[string]int{"/posts/one": 200, "/posts/unready": 404, "/posts/contact": 404, "/pages/contact": 200, "/pages/one": 404, "/posts?limit=0": 400,
		"/posts?limit=101": 400, "/posts?include=drafts": 400, "/topics": 200, "/authors": 200, "/site": 200, "/subscribers": 404} {
		if code, out, h := get(path); code != want || h.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s: %d %v", path, code, out)
		}
	}
	if _, out, _ = get("/pages"); len(out["pages"].([]any)) != 1 {
		t.Errorf("pages: %v", out)
	}
	if code, js := d.read("/api/client.js"); code != 200 || !strings.Contains(js, "export class Blog") {
		t.Errorf("client: %d", code)
	}
}
