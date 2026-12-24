package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func parse(t *testing.T, s string) ParsedMarkdown {
	t.Helper()
	p, err := ParseMarkdown([]byte(s), DefaultLimits())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return p
}

func types(p ParsedMarkdown) string {
	var out []string
	for _, b := range p.Document.Blocks {
		out = append(out, b.Type)
	}
	return strings.Join(out, ",")
}

const sample = "---\ntitle: Hello World\ndescription: Short\nslug: hello-world\ntags: [go, \"db\"]\nauthor: {name: Ana, id: 7}\ndraft: false\ndate: 2026-01-02\n---\n" +
	"# Hello\n\nA paragraph\nover two lines.\n\n## List\n\n- one\n- two\n  continued\n\n1. first\n2. second\n\n```go\nfmt.Println(\"x\")\n```\n\n> quoted\n> text\n\n---\n"

func TestParseSupportedSubset(t *testing.T) {
	p := parse(t, sample)
	if got := types(p); got != "heading,paragraph,heading,list,list,code,blockquote,thematic_break" {
		t.Fatalf("types: %s", got)
	}
	m := p.Document.Metadata
	if m.Title != "Hello World" || m.Description != "Short" || m.Slug != "hello-world" || len(m.Tags) != 2 || m.Tags[1] != "db" {
		t.Fatalf("metadata: %+v", m)
	}
	b := p.Document.Blocks
	if b[1].Text != "A paragraph\nover two lines." || string(b[0].Attributes) != `{"level":1}` {
		t.Fatalf("blocks: %+v", b[:2])
	}
	if b[3].Children[1].Text != "two\ncontinued" || string(b[3].Attributes) != `{"ordered":false}` || b[4].Attributes == nil {
		t.Fatalf("lists: %+v %+v", b[3], b[4])
	}
	if b[5].Text != `fmt.Println("x")` || string(b[5].Attributes) != `{"language":"go"}` || b[6].Text != "quoted\ntext" {
		t.Fatalf("code/quote: %+v %+v", b[5], b[6])
	}
	// Full frontmatter (incl. keys the schema does not model) is preserved as JSON.
	var fm map[string]any
	if err := json.Unmarshal(p.Frontmatter, &fm); err != nil || fm["draft"] != false || fm["date"] == nil || fm["author"].(map[string]any)["name"] != "Ana" {
		t.Fatalf("frontmatter: %s %v", p.Frontmatter, err)
	}
	if len(p.Warnings) != 0 {
		t.Fatalf("warnings: %+v", p.Warnings)
	}
	ids := map[string]bool{}
	for _, blk := range b {
		if ids[blk.ID] {
			t.Fatal("dup id")
		}
		ids[blk.ID] = true
	}
}

func TestParseIsDeterministicAndLineEndingInsensitive(t *testing.T) {
	a := parse(t, sample)
	crlf := parse(t, strings.ReplaceAll(sample, "\n", "\r\n"))
	bom := parse(t, "\xef\xbb\xbf"+sample)
	ha, _ := ContentHash(a.Document, CanonicalizationVer)
	for name, p := range map[string]ParsedMarkdown{"crlf": crlf, "bom": bom, "again": parse(t, sample)} {
		if h, _ := ContentHash(p.Document, CanonicalizationVer); h != ha {
			t.Errorf("%s changes content hash", name)
		}
		if !bytes.Equal(p.Frontmatter, a.Frontmatter) {
			t.Errorf("%s changes frontmatter", name)
		}
	}
}

// Acceptance C: unsupported structures are preserved verbatim and flagged.
func TestParseUnsupportedBlocksArePreservedAndFlagged(t *testing.T) {
	src := "# T\n\n<div class=\"x\">\n  <b>raw</b>\n</div>\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n{% embed https://example.com %}\n\n<!-- note\nmultiline -->\n\nafter\n"
	p := parse(t, src)
	if got := types(p); got != "heading,unsupported,unsupported,unsupported,unsupported,paragraph" {
		t.Fatalf("types: %s", got)
	}
	want := []struct{ kind, text string }{
		{"html_block", "<div class=\"x\">\n  <b>raw</b>\n</div>"},
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |"},
		{"embed", "{% embed https://example.com %}"},
		{"html_block", "<!-- note\nmultiline -->"},
	}
	for i, w := range want {
		b := p.Document.Blocks[i+1]
		if b.Text != w.text || string(b.Attributes) != `{"kind":"`+w.kind+`"}` {
			t.Errorf("block %d: %+v", i, b)
		}
		if p.Warnings[i].Kind != w.kind || p.Warnings[i].BlockID != b.ID {
			t.Errorf("warning %d: %+v", i, p.Warnings[i])
		}
	}
	if p.Document.Blocks[5].Text != "after" {
		t.Fatalf("content after unsupported block lost: %+v", p.Document.Blocks[5])
	}
}

func TestParseNestedListIsFlaggedNotDropped(t *testing.T) {
	p := parse(t, "- a\n  - nested\n- b\n")
	if p.Document.Blocks[0].Children[0].Text != "a\n- nested" || len(p.Warnings) != 1 || p.Warnings[0].Kind != "nested_list" {
		t.Fatalf("%+v %+v", p.Document.Blocks[0], p.Warnings)
	}
}

func TestParseTitleFallbacks(t *testing.T) {
	if got := parse(t, "# From heading\n\nbody").Document.Metadata.Title; got != "From heading" {
		t.Errorf("heading title: %q", got)
	}
	if got := parse(t, "no heading").Document.Metadata.Title; got != "" {
		t.Errorf("no title expected: %q", got)
	}
	p := parse(t, "---\ntitle: 5\nslug: Bad Slug\ntags: [1]\n---\ntext")
	if p.Document.Metadata.Title != "" || p.Document.Metadata.Slug != "" || len(p.Warnings) != 3 {
		t.Fatalf("bad metadata types must be flagged, not guessed: %+v %+v", p.Document.Metadata, p.Warnings)
	}
	if !strings.Contains(string(p.Frontmatter), `"title":5`) {
		t.Fatal("original frontmatter must keep the raw value")
	}
}

func TestParseRejectsUnparseableSnapshots(t *testing.T) {
	big := "---\n" + strings.Repeat("k: v\n", 20000) + "---\n"
	huge := "---\ntitle: " + strings.Repeat("x", 300<<10) + "\n---\n"
	cases := map[string]string{
		"invalid utf8":         "# ok\n\xff\xfe",
		"nul byte":             "a\x00b",
		"unclosed frontmatter": "---\ntitle: x\n# body",
		"invalid yaml":         "---\ntitle: [unclosed\n---\nbody",
		"frontmatter list":     "---\n- a\n- b\n---\nbody",
		"non-string key":       "---\n1: a\n---\nbody",
		"frontmatter too many lines (quadratic yaml dup-key cost)": big,
		"frontmatter too big": huge,
		"too many blocks":     strings.Repeat("a\n\n", 6000),
	}
	for name, src := range cases {
		_, err := ParseMarkdown([]byte(src), DefaultLimits())
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Errorf("%s: want ParseError, got %v", name, err)
		}
	}
}

func TestParseEdgeCases(t *testing.T) {
	if p := parse(t, ""); len(p.Document.Blocks) != 0 {
		t.Errorf("empty: %+v", p.Document.Blocks)
	}
	if p := parse(t, "---\n---\n"); len(p.Document.Blocks) != 0 || p.Frontmatter != nil {
		t.Errorf("empty frontmatter: %+v %s", p.Document.Blocks, p.Frontmatter)
	}
	if p := parse(t, "```\nunclosed fence\nstill code"); p.Document.Blocks[0].Type != "code" || p.Document.Blocks[0].Text != "unclosed fence\nstill code" {
		t.Errorf("unclosed fence: %+v", p.Document.Blocks)
	}
	if got := types(parse(t, "text\n- not a break\n* * *\n___\n")); got != "paragraph,list,thematic_break,thematic_break" {
		t.Errorf("hr/list interplay: %s", got)
	}
	if p := parse(t, "#\n"); p.Document.Blocks[0].Type != "heading" || p.Document.Blocks[0].Text != "" {
		t.Errorf("empty heading: %+v", p.Document.Blocks)
	}
}

func FuzzParseMarkdownNeverPanicsAndIsDeterministic(f *testing.F) {
	for _, s := range []string{sample, "- a\n  - b", "---\na: 1\n---", "<x>\n\n|a|\n|-|", "```", "# #", "\xff"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		a, errA := ParseMarkdown(in, DefaultLimits())
		b, errB := ParseMarkdown(in, DefaultLimits())
		if (errA == nil) != (errB == nil) {
			t.Fatal("non-deterministic error")
		}
		if errA != nil {
			var pe *ParseError
			if !errors.As(errA, &pe) {
				t.Fatalf("unexpected error type: %v", errA)
			}
			return
		}
		ha, e1 := ContentHash(a.Document, CanonicalizationVer)
		hb, e2 := ContentHash(b.Document, CanonicalizationVer)
		if e1 != nil || e2 != nil || ha != hb {
			t.Fatalf("hash mismatch %v %v", e1, e2)
		}
	})
}

func TestPageAndSearchFields(t *testing.T) {
	p, err := ParseMarkdown([]byte("---\ntitle: Now\ntype: page\ndate: 2026-01-05\nsearch_title: Now, really\nsearch_description: What I do\ncanonical_url: https://a.example/now\nsocial_image: /media/x.png\n---\nHi"), DefaultLimits())
	if err != nil || len(p.Warnings) > 0 {
		t.Fatal(err, p.Warnings)
	}
	m := p.Document.Metadata
	if m.Kind != KindPage || m.Date != "2026-01-05T00:00:00Z" || m.SearchTitle != "Now, really" || m.CanonicalURL != "https://a.example/now" || m.SocialImage == "" {
		t.Errorf("%+v", m)
	}
	with, err := ContentHash(p.Document, CanonicalizationVer)
	if err != nil {
		t.Fatal(err)
	}
	p.Document.Metadata.Date = ""
	without, _ := ContentHash(p.Document, CanonicalizationVer)
	if with == without {
		t.Error("the date is not part of the hash")
	}
	b, err := CanonicalJSON(p.Document, CanonicalizationVer)
	if err != nil || !json.Valid(b) {
		t.Errorf("%v %s", err, b)
	}
	// Other tools use the same keys for other things.
	p, err = ParseMarkdown([]byte("---\ntype: post\ndate: next week\ncanonical_url: ftp://x\n---\nHi"), DefaultLimits())
	if err != nil || len(p.Warnings) != 2 || p.Document.Metadata.Kind != "" || p.Document.Metadata.Date != "" || p.Document.Metadata.CanonicalURL != "" {
		t.Errorf("%v %v %+v", err, p.Warnings, p.Document.Metadata)
	}
}
