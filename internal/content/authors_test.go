package content

import (
	"reflect"
	"testing"
)

func TestAuthorsInFrontmatter(t *testing.T) {
	parse := func(fm string) CanonicalDocument {
		p, err := ParseMarkdown([]byte("---\ntitle: T\nslug: t\n"+fm+"---\nHi"), DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		return p.Document
	}
	hash := func(d CanonicalDocument) string { return mustHash(t, d) }
	two := parse("authors: [ada-lovelace, lin]\n")
	if !reflect.DeepEqual(two.Metadata.Authors, []string{"ada-lovelace", "lin"}) {
		t.Errorf("authors: %v", two.Metadata.Authors)
	}
	none := parse("")
	if hash(two) == hash(none) || hash(two) == hash(parse("authors: [lin, ada-lovelace]\n")) {
		t.Error("the hash does not notice who wrote it, or in which order")
	}
	if got := parse("authors: [\"Not a short name\"]\n").Metadata.Authors; len(got) != 0 {
		t.Errorf("bad author kept: %v", got)
	}
}
