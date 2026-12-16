package content

import (
	"encoding/json"
	"strings"
	"testing"
)

func sampleDoc() CanonicalDocument {
	return CanonicalDocument{
		SchemaVersion: 1,
		Metadata:      DocumentMetadata{Title: "Understanding Go Concurrency", Locale: "en-IN", Tags: []string{"golang"}},
		Blocks: []Block{
			{ID: "b1", Type: "heading", Text: "Intro", Attributes: json.RawMessage(`{"level":1,"anchor":"intro"}`)},
			{ID: "b2", Type: "list", Children: []Block{{ID: "b3", Type: "item", Text: "x < y & <z>"}}},
		},
		Extensions: []OpaqueExtension{{Namespace: "ghost.card", MediaType: "application/json", Payload: json.RawMessage(`{"kind":"bookmark","url":"https://e.x"}`)}},
	}
}

func mustHash(t *testing.T, d CanonicalDocument) string {
	t.Helper()
	h, err := ContentHash(d, 1)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestCanonicalJSONGolden(t *testing.T) {
	got, err := CanonicalJSON(sampleDoc(), 1)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"blocks":[{"attributes":{"anchor":"intro","level":1},"id":"b1","text":"Intro","type":"heading"},` +
		`{"children":[{"id":"b3","text":"x < y & <z>","type":"item"}],"id":"b2","text":"","type":"list"}],` +
		`"extensions":[{"media_type":"application/json","namespace":"ghost.card","payload":{"kind":"bookmark","url":"https://e.x"}}],` +
		`"metadata":{"description":"","locale":"en-IN","slug":"","tags":["golang"],"title":"Understanding Go Concurrency"},"schema_version":1}`
	if string(got) != want {
		t.Fatalf("canonical JSON drifted:\n got %s\nwant %s", got, want)
	}
}

// A pinned hash guards against accidental canonicalisation changes: if this
// fails, a new canonicalization version is required (spec section 5).
func TestContentHashGolden(t *testing.T) {
	// Independently computed: sha256("content-canonical:v1" LF + golden canonical JSON above).
	const want = "5c91defba05b29af14d8fe5c6663208c0148c3d83eea8502e377dceaf5cb5ba1"
	if got := mustHash(t, sampleDoc()); got != want {
		t.Fatalf("hash = %s", got)
	}
}

func TestHashDeterministicAcrossKeyOrderAndWhitespace(t *testing.T) {
	a := sampleDoc()
	b := sampleDoc()
	b.Blocks[0].Attributes = json.RawMessage(" {\n \"anchor\" : \"intro\", \"level\": 1.0 } ")
	b.Extensions[0].Payload = json.RawMessage(`{"url":"https://e.x","kind":"bookmark"}`)
	if mustHash(t, a) != mustHash(t, b) {
		t.Fatal("key order / whitespace / 1 vs 1.0 must not change the hash")
	}
}

func TestHashChangesOnSemanticChange(t *testing.T) {
	base := mustHash(t, sampleDoc())
	mut := map[string]func(*CanonicalDocument){
		"title":      func(d *CanonicalDocument) { d.Metadata.Title += "!" },
		"tag order":  func(d *CanonicalDocument) { d.Metadata.Tags = []string{"x", "golang"} },
		"block text": func(d *CanonicalDocument) { d.Blocks[0].Text = "Intro2" },
		"block order": func(d *CanonicalDocument) {
			d.Blocks[0], d.Blocks[1] = d.Blocks[1], d.Blocks[0]
		},
		"attribute":  func(d *CanonicalDocument) { d.Blocks[0].Attributes = json.RawMessage(`{"level":2,"anchor":"intro"}`) },
		"extension":  func(d *CanonicalDocument) { d.Extensions[0].Payload = json.RawMessage(`{"kind":"bookmark"}`) },
		"no ext":     func(d *CanonicalDocument) { d.Extensions = nil },
		"child text": func(d *CanonicalDocument) { d.Blocks[1].Children[0].Text = "y" },
	}
	for name, f := range mut {
		d := sampleDoc()
		f(&d)
		if mustHash(t, d) == base {
			t.Errorf("%s: hash did not change", name)
		}
	}
}

func TestEquivalentEmptyForms(t *testing.T) {
	a, b := sampleDoc(), sampleDoc()
	a.Blocks[0].Attributes = nil
	b.Blocks[0].Attributes = json.RawMessage(`null`)
	a.Blocks[0].Children = nil
	b.Blocks[0].Children = []Block{}
	a.Metadata.Tags = nil
	b.Metadata.Tags = []string{}
	a.Extensions, b.Extensions = nil, []OpaqueExtension{}
	if mustHash(t, a) != mustHash(t, b) {
		t.Fatal("nil/null/empty forms must hash equal")
	}
}

func TestVolatileFieldsDoNotExist(t *testing.T) {
	cj, _ := CanonicalJSON(sampleDoc(), 1)
	for _, banned := range []string{"created_at", "actor", "revision_id", "path", "remote"} {
		if strings.Contains(string(cj), banned) {
			t.Errorf("canonical JSON contains volatile field %q", banned)
		}
	}
}

func TestVersionDomainSeparation(t *testing.T) {
	if _, err := ContentHash(sampleDoc(), 2); err == nil {
		t.Fatal("unknown canonicalization version must be rejected")
	}
	// The version tag is part of the hash preimage.
	cj, _ := CanonicalJSON(sampleDoc(), 1)
	if SourceHash(cj) == mustHash(t, sampleDoc()) {
		t.Fatal("content hash must not equal the bare hash of canonical JSON")
	}
}

func TestSourceHashTracksRawBytes(t *testing.T) {
	a, b := SourceHash([]byte("# Hi\n")), SourceHash([]byte("# Hi\r\n"))
	if a == b || len(a) != 64 {
		t.Fatal("source hash must change with any raw byte change")
	}
	if SourceHash([]byte("# Hi\n")) != a {
		t.Fatal("source hash not deterministic")
	}
}

func TestNumberNormalisation(t *testing.T) {
	for in, want := range map[string]string{"1": "1", "1.0": "1", "1e0": "1", "-0": "0", "0.5": "0.5", "100": "100", "1e2": "100", "1e21": "1e+21"} {
		d := sampleDoc()
		d.Blocks[0].Attributes = json.RawMessage(`{"n":` + in + `}`)
		cj, err := CanonicalJSON(d, 1)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if !strings.Contains(string(cj), `"n":`+want+`}`) {
			t.Errorf("%s -> want %s in %s", in, want, cj)
		}
	}
}

func TestUnknownExtensionsSurviveJSONRoundTrip(t *testing.T) {
	d := sampleDoc()
	b, _ := json.Marshal(d)
	var back CanonicalDocument
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if mustHash(t, back) != mustHash(t, d) || len(back.Extensions) != 1 || back.Extensions[0].Namespace != "ghost.card" {
		t.Fatal("extension lost in round trip")
	}
}

func TestMalformedAttributesRejected(t *testing.T) {
	d := sampleDoc()
	d.Blocks[0].Attributes = json.RawMessage(`{"a":`)
	if _, err := CanonicalJSON(d, 1); err == nil {
		t.Fatal("malformed attributes must error")
	}
}
