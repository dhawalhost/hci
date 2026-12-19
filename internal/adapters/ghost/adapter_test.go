package ghost

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/cms"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

const adminKey = "abc123:00112233445566778899aabbccddeeff"

type account struct{ acct cms.Account }

func (account) Validate(string) error                         { return nil }
func (a account) Resolve(identity.ID, string) (string, error) { return a.acct.Encode(), nil }

// verifies checks a Ghost admin token the way Ghost does.
func verifies(t *testing.T, header string, now time.Time) bool {
	t.Helper()
	tok := strings.TrimPrefix(header, "Ghost ")
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	secret, _ := hex.DecodeString(strings.SplitN(adminKey, ":", 2)[1])
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != parts[2] {
		return false
	}
	var head struct{ Alg, Kid string }
	var claims struct {
		Exp, Iat int64
		Aud      string
	}
	h, _ := base64.RawURLEncoding.DecodeString(parts[0])
	c, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(h, &head)
	_ = json.Unmarshal(c, &claims)
	return head.Alg == "HS256" && head.Kid == "abc123" && claims.Aud == "/admin/" && claims.Exp-claims.Iat == 300 && claims.Iat == now.Unix()
}

type site struct {
	t     *testing.T
	now   time.Time
	posts map[string]map[string]string
	n     int
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !verifies(s.t, r.Header.Get("Authorization"), s.now) {
		w.WriteHeader(401)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/ghost/api/admin/")
	var in struct{ Posts []map[string]string }
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &in)
	out := func(id string) {
		p := s.posts[id]
		// Ghost rebuilds the HTML: attributes appear, the words stay.
		html := strings.ReplaceAll(p["html"], "<p>", `<p class="kg-card">`)
		_ = json.NewEncoder(w).Encode(map[string]any{"posts": []any{map[string]any{"id": id, "title": p["title"], "html": html,
			"url": "https://ghost.test/" + id + "/", "slug": p["slug"], "status": p["status"], "updated_at": p["updated_at"]}}})
	}
	switch {
	case path == "site/":
		_, _ = w.Write([]byte(`{"site":{"title":"Mine"}}`))
	case path == "posts/" && r.Method == http.MethodPost:
		s.n++
		id := "post000" + strconv.Itoa(s.n) + "abcd"
		p := in.Posts[0]
		p["updated_at"] = "2026-01-01T00:00:00.000Z"
		s.posts[id] = p
		out(id)
	case strings.HasPrefix(path, "posts/"):
		id := strings.Trim(strings.TrimPrefix(path, "posts/"), "/")
		p, ok := s.posts[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPut {
			if in.Posts[0]["updated_at"] != p["updated_at"] {
				w.WriteHeader(409) // Ghost refuses a stale version
				return
			}
			for k, v := range in.Posts[0] {
				p[k] = v
			}
			p["updated_at"] = "2026-01-02T00:00:00.000Z"
		}
		out(id)
	default:
		http.NotFound(w, r)
	}
}

func request(text string) publishing.PublishRequest {
	return publishing.PublishRequest{Title: "Hello", Slug: "hello", Target: publishing.Target{ConfigRef: "db:X"},
		Document: content.CanonicalDocument{SchemaVersion: 1, Blocks: []content.Block{{ID: "1", Type: "paragraph", Text: text}}}}
}

func TestPublishUpdateUnpublish(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := &site{t: t, now: now, posts: map[string]map[string]string{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	a := New(http.DefaultClient, account{cms.Account{"site": srv.URL, "key": adminKey}})
	a.Now = func() time.Time { return now }
	ctx := context.Background()

	req := request("First draft")
	rem, err := a.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(ctx, req.Target, rem.RemoteID)
	want, _ := a.Fingerprint(req)
	if err != nil || got.ContentHash != want {
		t.Fatalf("what Ghost stores must verify as what was sent: %v", err)
	}
	// With no version given, the update overwrites; with a stale one Ghost refuses.
	req.RemoteID, req.Document.Blocks[0].Text = rem.RemoteID, "Second draft"
	req.ExpectedVersionToken = "2020-01-01T00:00:00.000Z"
	if _, err := a.Update(ctx, req); !isClass(err, publishing.ClassRemoteChanged) {
		t.Fatalf("stale update: %v", err)
	}
	req.ExpectedVersionToken = got.VersionToken
	if _, err := a.Update(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.ExpectedVersionToken, req.Document.Blocks[0].Text = "", "Third draft"
	if _, err := a.Update(ctx, req); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if err := a.Delete(ctx, publishing.DeleteRequest{Target: req.Target, RemoteID: rem.RemoteID}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get(ctx, req.Target, rem.RemoteID); !cms.NotFound(err) {
		t.Fatalf("an unpublished post is still live: %v", err)
	}
	if user, err := a.CheckAccount(ctx, cms.Account{"site": srv.URL, "key": adminKey}); err != nil || user == "" {
		t.Fatalf("check: %q %v", user, err)
	}
}

func TestBadKeyAndFailures(t *testing.T) {
	s := &site{t: t, now: time.Now(), posts: map[string]map[string]string{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	bad := New(http.DefaultClient, account{cms.Account{"site": srv.URL, "key": "not-a-key"}})
	if _, err := bad.Create(context.Background(), request("x")); !isClass(err, publishing.ClassAuth) {
		t.Fatalf("a malformed key: %v", err)
	}
	wrong := New(http.DefaultClient, account{cms.Account{"site": srv.URL, "key": "abc123:ffff"}})
	if _, err := wrong.Create(context.Background(), request("x")); !isClass(err, publishing.ClassAuth) {
		t.Fatalf("a wrong key: %v", err)
	}
	if _, err := wrong.Get(context.Background(), publishing.Target{ConfigRef: "db:X"}, "a/b"); !isClass(err, publishing.ClassTerminal) {
		t.Fatalf("a bad id: %v", err)
	}
}

func isClass(err error, c publishing.Class) bool {
	ae, ok := err.(*publishing.AdapterError)
	return ok && ae.Class == c
}
