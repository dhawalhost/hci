package wordpress

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/adapters/cms"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

type account struct{ acct cms.Account }

func (account) Validate(string) error                         { return nil }
func (a account) Resolve(identity.ID, string) (string, error) { return a.acct.Encode(), nil }

// site is a small WordPress: it stores what it is sent and answers like the REST API.
type site struct {
	posts map[int64]map[string]string
	next  int64
	auth  string
	fail  int
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.auth = r.Header.Get("Authorization")
	if s.fail != 0 {
		w.WriteHeader(s.fail)
		return
	}
	var in map[string]string
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &in)
	path := strings.TrimPrefix(r.URL.Path, "/wp-json/wp/v2/")
	reply := func(id int64) {
		p := s.posts[id]
		// WordPress reflows the markup it is given; the words stay.
		raw := strings.ReplaceAll(p["content"], "</p>\n", "</p>\n\n")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "link": "https://wp.test/?p=" + strconv.FormatInt(id, 10), "slug": p["slug"],
			"status": p["status"], "modified_gmt": p["mod"], "title": map[string]string{"raw": p["title"]}, "content": map[string]string{"raw": raw}})
	}
	switch {
	case path == "users/me":
		_, _ = w.Write([]byte(`{"name":"Me"}`))
	case path == "posts" && r.Method == http.MethodPost:
		s.next++
		in["mod"] = "t1"
		s.posts[s.next] = in
		reply(s.next)
	case strings.HasPrefix(path, "posts/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "posts/"), 10, 64)
		p, ok := s.posts[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			for k, v := range in {
				p[k] = v
			}
			p["mod"] += "x"
		}
		reply(id)
	default:
		http.NotFound(w, r)
	}
}

func request(title, text string) publishing.PublishRequest {
	return publishing.PublishRequest{Title: title, Slug: "hello", Target: publishing.Target{ConfigRef: "db:X"},
		Document: content.CanonicalDocument{SchemaVersion: 1, Blocks: []content.Block{{ID: "1", Type: "paragraph", Text: text}}}}
}

func TestPublishUpdateUnpublish(t *testing.T) {
	s := &site{posts: map[int64]map[string]string{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	a := New(http.DefaultClient, account{cms.Account{"site": srv.URL, "user": "me", "password": "app pw"}})
	ctx := context.Background()

	req := request("Hello  world", "First draft")
	rem, err := a.Create(ctx, req)
	if err != nil || rem.RemoteID != "1" {
		t.Fatalf("create: %+v %v", rem, err)
	}
	if want := "Basic bWU6YXBwIHB3"; s.auth != want {
		t.Fatalf("auth %q", s.auth)
	}
	got, err := a.Get(ctx, req.Target, rem.RemoteID)
	want, _ := a.Fingerprint(req)
	if err != nil || got.ContentHash != want {
		t.Fatalf("what the site stores must verify as what was sent: %v %q vs %q", err, got.ContentHash, want)
	}
	// An update with a stale version is refused; with the current one it lands.
	req.RemoteID, req.Document.Blocks[0].Text, req.ExpectedVersionToken = rem.RemoteID, "Second draft", "stale"
	if _, err := a.Update(ctx, req); !isClass(err, publishing.ClassRemoteChanged) {
		t.Fatalf("stale update: %v", err)
	}
	req.ExpectedVersionToken = got.VersionToken
	if _, err := a.Update(ctx, req); err != nil {
		t.Fatal(err)
	}
	got, _ = a.Get(ctx, req.Target, rem.RemoteID)
	if want, _ := a.Fingerprint(req); got.ContentHash != want {
		t.Fatal("updated content does not verify")
	}
	// Unpublishing makes it not found, and is safe to repeat.
	if err := a.Delete(ctx, publishing.DeleteRequest{Target: req.Target, RemoteID: rem.RemoteID}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get(ctx, req.Target, rem.RemoteID); !cms.NotFound(err) {
		t.Fatalf("an unpublished post is still live: %v", err)
	}
	if err := a.Delete(ctx, publishing.DeleteRequest{Target: req.Target, RemoteID: "999"}); err != nil {
		t.Fatalf("deleting what is gone: %v", err)
	}
	if user, err := a.CheckAccount(ctx, cms.Account{"site": srv.URL, "user": "me", "password": "x"}); err != nil || !strings.HasPrefix(user, "127.0.0.1") {
		t.Fatalf("check: %q %v", user, err)
	}
}

func TestFailuresAreSorted(t *testing.T) {
	s := &site{posts: map[int64]map[string]string{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	a := New(http.DefaultClient, account{cms.Account{"site": srv.URL, "user": "me", "password": "x"}})
	for status, class := range map[int]publishing.Class{401: publishing.ClassAuth, 429: publishing.ClassRateLimited, 400: publishing.ClassTerminal, 502: publishing.ClassAmbiguous} {
		s.fail = status
		if _, err := a.Create(context.Background(), request("T", "body")); !isClass(err, class) {
			t.Errorf("status %d: %v, want %s", status, err, class)
		}
	}
	if _, err := a.Create(context.Background(), request("  ", "body")); !isClass(err, publishing.ClassTerminal) {
		t.Fatalf("empty title: %v", err)
	}
	if _, err := a.Update(context.Background(), publishing.PublishRequest{RemoteID: "../x", Title: "T", Document: request("T", "b").Document}); !isClass(err, publishing.ClassTerminal) {
		t.Fatalf("a bad remote id: %v", err)
	}
}

func isClass(err error, c publishing.Class) bool {
	ae, ok := err.(*publishing.AdapterError)
	return ok && ae.Class == c
}
