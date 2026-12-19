package hashnode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

// api is a small Hashnode: it stores posts and answers the four operations used.
type api struct {
	posts map[string]map[string]any
	token string
	errs  string // an "errors" message to return
}

func (s *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != s.token {
		w.WriteHeader(401)
		return
	}
	var in struct {
		Query     string
		Variables map[string]any
	}
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &in)
	if s.errs != "" {
		_, _ = w.Write([]byte(`{"errors":[{"message":"` + s.errs + `"}],"data":null}`))
		return
	}
	shape := func(p map[string]any) map[string]any {
		return map[string]any{"id": p["id"], "url": "https://me.hashnode.dev/" + p["id"].(string), "slug": "s", "title": p["title"],
			"content": map[string]any{"markdown": p["contentMarkdown"]}}
	}
	reply := func(key string, v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{key: v}}) }
	input, _ := in.Variables["input"].(map[string]any)
	switch {
	case strings.Contains(in.Query, "publishPost"):
		p := input
		p["id"] = "post-id-0001"
		s.posts["post-id-0001"] = p
		reply("publishPost", map[string]any{"post": shape(p)})
	case strings.Contains(in.Query, "updatePost"):
		p, ok := s.posts[input["id"].(string)]
		if !ok {
			_, _ = w.Write([]byte(`{"errors":[{"message":"Post not found"}]}`))
			return
		}
		p["title"], p["contentMarkdown"] = input["title"], input["contentMarkdown"]
		reply("updatePost", map[string]any{"post": shape(p)})
	case strings.Contains(in.Query, "publications"):
		reply("me", map[string]any{"publications": map[string]any{"edges": []any{map[string]any{"node": map[string]any{"id": "pub1", "title": "Mine", "url": "https://me.hashnode.dev"}}}}})
	case strings.Contains(in.Query, "post(id"):
		p, ok := s.posts[in.Variables["id"].(string)]
		if !ok {
			reply("post", nil)
			return
		}
		reply("post", shape(p))
	}
}

func request(text string) publishing.PublishRequest {
	return publishing.PublishRequest{Title: "Hello", Slug: "hello", Target: publishing.Target{ConfigRef: "db:X"},
		Document: content.CanonicalDocument{SchemaVersion: 1, Blocks: []content.Block{{ID: "1", Type: "paragraph", Text: text}}}}
}

func TestPublishAndUpdate(t *testing.T) {
	s := &api{posts: map[string]map[string]any{}, token: "tok"}
	srv := httptest.NewServer(s)
	defer srv.Close()
	a := New(http.DefaultClient, account{cms.Account{"token": "tok", "publication": "pub1"}})
	a.Endpoint = srv.URL
	ctx := context.Background()

	if pubs, err := a.Publications(ctx, "tok"); err != nil || len(pubs) != 1 || pubs[0].ID != "pub1" {
		t.Fatalf("publications: %+v %v", pubs, err)
	}
	if _, err := a.Publications(ctx, "wrong"); !isClass(err, publishing.ClassAuth) {
		t.Fatalf("a wrong token: %v", err)
	}
	req := request("First draft")
	rem, err := a.Create(ctx, req)
	if err != nil || rem.RemoteID != "post-id-0001" {
		t.Fatalf("create: %+v %v", rem, err)
	}
	if s.posts["post-id-0001"]["publicationId"] != "pub1" {
		t.Fatalf("the post went to publication %v", s.posts["post-id-0001"]["publicationId"])
	}
	got, err := a.Get(ctx, req.Target, rem.RemoteID)
	if want, _ := a.Fingerprint(req); err != nil || got.ContentHash != want {
		t.Fatalf("verify: %v", err)
	}
	req.RemoteID, req.Document.Blocks[0].Text, req.ExpectedVersionToken = rem.RemoteID, "Second draft", "stale"
	if _, err := a.Update(ctx, req); !isClass(err, publishing.ClassRemoteChanged) {
		t.Fatalf("stale: %v", err)
	}
	req.ExpectedVersionToken = got.VersionToken
	if _, err := a.Update(ctx, req); err != nil {
		t.Fatal(err)
	}
	got, _ = a.Get(ctx, req.Target, rem.RemoteID)
	if want, _ := a.Fingerprint(req); got.ContentHash != want {
		t.Fatal("updated content does not verify")
	}
	if _, err := a.Get(ctx, req.Target, "missing-post-id"); !cms.NotFound(err) {
		t.Fatalf("a missing post: %v", err)
	}
	// Removal is irreversible on Hashnode, so it is refused, not done.
	if caps, _ := a.Capabilities(ctx); caps.Delete {
		t.Fatal("delete must not be offered")
	}
	if err := a.Delete(ctx, publishing.DeleteRequest{RemoteID: rem.RemoteID}); !isClass(err, publishing.ClassUnsupported) {
		t.Fatalf("delete: %v", err)
	}
	// An error inside a 200 is a refusal and never a success.
	s.errs = "Title is too long"
	if _, err := a.Create(ctx, request("x")); !isClass(err, publishing.ClassTerminal) {
		t.Fatalf("graphql error: %v", err)
	}
	s.errs = "UNAUTHENTICATED"
	if _, err := a.Create(ctx, request("x")); !isClass(err, publishing.ClassAuth) {
		t.Fatalf("graphql auth: %v", err)
	}
}

func isClass(err error, c publishing.Class) bool {
	ae, ok := err.(*publishing.AdapterError)
	return ok && ae.Class == c
}
