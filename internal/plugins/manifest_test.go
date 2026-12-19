package plugins_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/plugins"
)

const goodManifest = `{"schema":1,"name":"lobsters","version":"0.1.0","description":"Publish to Lobsters",
"provides":["destination","events"],"events":["publication.published"],"scopes":["read"],
"destination":{"kind":"lobsters","config_fields":[{"name":"publication_id","label":"Publication"}]}}`

func TestParseManifestAccepts(t *testing.T) {
	m, err := plugins.ParseManifest([]byte(goodManifest))
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "lobsters" || m.Destination.Kind != "lobsters" || len(m.Events) != 1 {
		t.Fatalf("%+v", m)
	}
}

func TestParseManifestRefuses(t *testing.T) {
	rep := func(old, new string) string { return strings.Replace(goodManifest, old, new, 1) }
	cases := map[string]string{
		"empty":               ``,
		"not json":            `nope`,
		"trailing":            goodManifest + `{}`,
		"unknown field":       rep(`"name"`, `"colour":"red","name"`),
		"wrong schema":        rep(`"schema":1`, `"schema":2`),
		"bad name":            rep(`"name":"lobsters"`, `"name":"Hash Node"`),
		"short name":          rep(`"name":"lobsters"`, `"name":"ab"`),
		"bad version":         rep(`0.1.0`, `latest`),
		"unknown scope":       rep(`"scopes":["read"]`, `"scopes":["publish"]`),
		"duplicate scope":     rep(`"scopes":["read"]`, `"scopes":["read","read"]`),
		"unknown event":       rep(`publication.published`, `post.deleted`),
		"unknown provides":    rep(`"provides":["destination","events"]`, `"provides":["destination","events","admin"]`),
		"events not declared": rep(`"provides":["destination","events"]`, `"provides":["destination"]`),
		"no destination":      rep(`"provides":["destination","events"]`, `"provides":["events"]`),
		"reserved kind":       rep(`"kind":"lobsters"`, `"kind":"devto"`),
		"bad kind":            rep(`"kind":"lobsters"`, `"kind":"Hash_Node"`),
		"bad field name":      rep(`"publication_id"`, `"Publication ID"`),
		"empty label":         rep(`"label":"Publication"`, `"label":""`),
		"no provides":         rep(`"provides":["destination","events"]`, `"provides":[]`),
		"too large":           `{"schema":1,"name":"` + strings.Repeat("a", plugins.MaxManifestBytes) + `"}`,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := plugins.ParseManifest([]byte(in)); !errors.Is(err, plugins.ErrManifest) {
				t.Fatalf("want ErrManifest, got %v", err)
			}
		})
	}
}

func TestAdded(t *testing.T) {
	got := plugins.Added([]string{"read"}, []string{"read", "draft"})
	if len(got) != 1 || got[0] != "draft" {
		t.Fatal(got)
	}
	if len(plugins.Added([]string{"read", "draft"}, []string{"read"})) != 0 {
		t.Fatal("narrower request adds nothing")
	}
}
