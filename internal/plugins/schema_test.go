package plugins

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The published schema is what authors validate against, so it must say what
// the code says. This compares every list and pattern the code uses.
func TestSchemaMatchesTheCode(t *testing.T) {
	raw, err := os.ReadFile("../../docs/hci-plugin.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]struct {
			Pattern   string `json:"pattern"`
			MaxLength int    `json:"maxLength"`
			Const     int    `json:"const"`
			Items     struct {
				Enum []string `json:"enum"`
			} `json:"items"`
			Properties map[string]struct {
				Pattern string `json:"pattern"`
				Not     struct {
					Enum []string `json:"enum"`
				} `json:"not"`
				Items struct {
					Properties map[string]struct {
						Pattern   string `json:"pattern"`
						MaxLength int    `json:"maxLength"`
					} `json:"properties"`
				} `json:"items"`
				MaxItems int `json:"maxItems"`
			} `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	same := func(what string, schema, code []string) {
		a, b := slices.Clone(schema), slices.Clone(code)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			t.Errorf("%s: schema %v, code %v", what, a, b)
		}
	}
	p := s.Properties
	if p["schema"].Const != SchemaVersion {
		t.Errorf("schema version %d, code %d", p["schema"].Const, SchemaVersion)
	}
	if p["name"].Pattern != nameRe.String() || p["version"].Pattern != versionRe.String() {
		t.Errorf("name or version pattern differs: %q %q", p["name"].Pattern, p["version"].Pattern)
	}
	if p["description"].MaxLength != maxDescription {
		t.Errorf("description length %d, code %d", p["description"].MaxLength, maxDescription)
	}
	same("provides", p["provides"].Items.Enum, []string{ProvidesDestination, ProvidesEvents})
	same("events", p["events"].Items.Enum, knownEvents)
	same("scopes", p["scopes"].Items.Enum, knownScopes)
	d := p["destination"].Properties
	if d["kind"].Pattern != kindRe.String() {
		t.Errorf("kind pattern %q, code %q", d["kind"].Pattern, kindRe.String())
	}
	same("reserved kinds", d["kind"].Not.Enum, reservedKinds)
	if d["config_fields"].MaxItems != maxFields {
		t.Errorf("max fields %d, code %d", d["config_fields"].MaxItems, maxFields)
	}
	f := d["config_fields"].Items.Properties
	if f["name"].Pattern != fieldRe.String() || f["label"].MaxLength != maxLabel {
		t.Errorf("field name or label differs: %q %d", f["name"].Pattern, f["label"].MaxLength)
	}
}
