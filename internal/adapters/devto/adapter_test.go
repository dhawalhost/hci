package devto

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

func TestRenderMarkdownAndFrontMatterGuard(t *testing.T) {
	doc := content.CanonicalDocument{SchemaVersion: 1, Blocks: []content.Block{
		{ID: "1", Type: "heading", Text: "My  Title", Attributes: []byte(`{"level":1}`)},
		{ID: "2", Type: "paragraph", Text: "Hello *world*"},
		{ID: "3", Type: "code", Text: "a\n```\nb", Attributes: []byte(`{"language":"go"}`)},
		{ID: "4", Type: "list", Attributes: []byte(`{"ordered":true,"start":3}`), Children: []content.Block{{Text: "x"}, {Text: "y\nz"}}},
		{ID: "5", Type: "blockquote", Text: "q1\nq2"},
		{ID: "6", Type: content.BlockUnsupported, Text: "<iframe></iframe>"},
	}}
	want := "Hello *world*\n\n````go\na\n```\nb\n````\n\n3. x\n4. y\n   z\n\n> q1\n> q2\n\n<iframe></iframe>"
	if got := renderMarkdown(doc, "My Title"); got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
	fm := content.CanonicalDocument{Blocks: []content.Block{{Type: "paragraph", Text: "---\ntitle: evil\npublished: false\n---"}}}
	if got := renderMarkdown(fm, "t"); strings.HasPrefix(got, "---") {
		t.Fatalf("front matter not guarded: %q", got)
	}
}

func TestHiddenTagsStayHome(t *testing.T) {
	p, err := build(publishing.PublishRequest{Title: "T", Document: content.CanonicalDocument{SchemaVersion: 1,
		Metadata: content.DocumentMetadata{Tags: []string{"#later", "go"}}, Blocks: []content.Block{{Type: "paragraph", Text: "Hi"}}}})
	if err != nil || !reflect.DeepEqual(p.tags, []string{"go"}) {
		t.Errorf("%v %v", p.tags, err)
	}
}

func TestTagsAndMarker(t *testing.T) {
	if got := devTags([]string{"Go Lang", "go-lang", "C++", "", "a", "b", "z"}); !reflect.DeepEqual(got, []string{"golang", "c", "a", "b"}) {
		t.Fatal(got)
	}
	ref := "01J00000000000000000000A01"
	body := withMarker("text <!-- keep -->", ref)
	if stripMarker(strings.ReplaceAll(body, "\n", "\r\n")) != "text <!-- keep -->" {
		t.Fatalf("%q", stripMarker(body))
	}
}

// The api-key header must not travel to a redirect target.
func TestRedirectsAreNotFollowed(t *testing.T) {
	leaked := false
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked = r.Header.Get("api-key") != "" }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	a := New(srv.URL, secrets.Env{Getenv: func(string) string { return "k" }})
	_, err := a.Get(context.Background(), publishing.Target{WorkspaceID: identity.MustParse("01J00000000000000000000A01"), ConfigRef: "env:X"}, "1")
	if err == nil || leaked {
		t.Fatalf("err=%v leaked=%v", err, leaked)
	}
}
