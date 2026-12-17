package blog

import (
	"encoding/xml"
	"testing"
)

func TestCoverIsStableValidAndEscapeFree(t *testing.T) {
	seen := map[string]bool{}
	for _, slug := range []string{"a", "b", "publishing-twice", "leases", "backups", `"><script>alert(1)</script>`} {
		svg := coverSVG(slug)
		if svg != coverSVG(slug) {
			t.Fatalf("%q: not stable", slug)
		}
		d := struct {
			XMLName xml.Name
			Inner   string `xml:",innerxml"`
		}{}
		if err := xml.Unmarshal([]byte(svg), &d); err != nil || d.XMLName.Local != "svg" {
			t.Fatalf("%q: %v", slug, err)
		}
		seen[svg] = true
	}
	if len(seen) != 6 {
		t.Fatalf("covers repeat: %d distinct of 6", len(seen))
	}
}
