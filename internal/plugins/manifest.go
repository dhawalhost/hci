// Package plugins lets the owner add integrations that run as separate web
// services. HCI never loads foreign code: it reads a manifest, asks the owner to
// approve the scopes, then talks to the service over HTTPS.
package plugins

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// SchemaVersion is the only manifest schema this build understands.
const SchemaVersion = 1

// What a plugin can provide.
const (
	ProvidesDestination = "destination"
	ProvidesEvents      = "events"
)

// Scopes a plugin may ask for. They are the agent scopes of internal/auth;
// they are repeated here so this package does not depend on authentication.
var knownScopes = []string{"read", "draft", "request_publish"}

// Events a plugin may subscribe to. Payloads carry identifiers and hashes only.
// subscriber.confirmed is planned but not offered: confirmation happens in the
// public blog, which has no way to queue a delivery yet.
var knownEvents = []string{
	"revision.created",
	"publication.requested",
	"publication.published",
	"publication.failed",
}

// reservedKinds are destinations built into HCI; a plugin may not shadow them.
// internal/app tests that every built-in kind constant is listed.
var reservedKinds = []string{"owned_blog", "ownedblog", "devto", "wordpress", "ghost", "hashnode"}

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}[a-z0-9]$`)
	// A destination kind is stored as publishing.Destination.Kind, which allows
	// underscores and no dashes.
	kindRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{2,31}$`)
	fieldRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$`)
)

// Limits keep one manifest from becoming a place to store data.
const (
	MaxManifestBytes = 16 << 10
	maxDescription   = 280
	maxLabel         = 80
	maxFields        = 16
)

// Manifest is what a plugin publishes at /.well-known/hci-plugin.json.
type Manifest struct {
	Schema      int          `json:"schema"`
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Description string       `json:"description"`
	Provides    []string     `json:"provides"`
	Events      []string     `json:"events,omitempty"`
	Scopes      []string     `json:"scopes,omitempty"`
	Destination *Destination `json:"destination,omitempty"`
}

// Destination describes the publishing target a plugin offers.
type Destination struct {
	Kind         string  `json:"kind"`
	ConfigFields []Field `json:"config_fields,omitempty"`
}

// Field is one setting the owner fills in when adding the destination.
type Field struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// ErrManifest wraps every reason a manifest is refused, so callers can show it.
var ErrManifest = errors.New("plugin manifest is not valid")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrManifest, fmt.Sprintf(format, a...))
}

// ParseManifest reads and checks a manifest. Unknown fields are refused: a
// plugin that asks for something this build does not know must not be half
// understood.
func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	if len(b) > MaxManifestBytes {
		return m, bad("larger than %d bytes", MaxManifestBytes)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, bad("%v", err)
	}
	if dec.More() {
		return Manifest{}, bad("trailing data after the manifest")
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Validate checks every field and normalises nothing: what was read is what is stored.
func (m Manifest) Validate() error {
	if m.Schema != SchemaVersion {
		return bad("schema %d is not supported, expected %d", m.Schema, SchemaVersion)
	}
	if !nameRe.MatchString(m.Name) {
		return bad("name must be 3 to 32 lowercase letters, digits or dashes")
	}
	if !versionRe.MatchString(m.Version) {
		return bad("version must look like 1.2.3")
	}
	if len(m.Description) > maxDescription {
		return bad("description is longer than %d characters", maxDescription)
	}
	if len(m.Provides) == 0 {
		return bad("provides is empty")
	}
	if err := distinctOf("provides", m.Provides, []string{ProvidesDestination, ProvidesEvents}); err != nil {
		return err
	}
	if err := distinctOf("scopes", m.Scopes, knownScopes); err != nil {
		return err
	}
	if err := distinctOf("events", m.Events, knownEvents); err != nil {
		return err
	}
	if slices.Contains(m.Provides, ProvidesEvents) != (len(m.Events) > 0) {
		return bad("events must be listed exactly when the plugin provides %q", ProvidesEvents)
	}
	if slices.Contains(m.Provides, ProvidesDestination) != (m.Destination != nil) {
		return bad("destination must be given exactly when the plugin provides %q", ProvidesDestination)
	}
	if m.Destination != nil {
		return m.Destination.validate()
	}
	return nil
}

func (d Destination) validate() error {
	if !kindRe.MatchString(d.Kind) {
		return bad("destination kind must be 3 to 32 lowercase letters, digits or underscores")
	}
	if slices.Contains(reservedKinds, d.Kind) {
		return bad("destination kind %q is built into HCI", d.Kind)
	}
	if len(d.ConfigFields) > maxFields {
		return bad("more than %d config fields", maxFields)
	}
	seen := map[string]bool{}
	for _, f := range d.ConfigFields {
		if !fieldRe.MatchString(f.Name) {
			return bad("config field name %q is not valid", f.Name)
		}
		if seen[f.Name] {
			return bad("config field %q is listed twice", f.Name)
		}
		seen[f.Name] = true
		if f.Label == "" || len(f.Label) > maxLabel {
			return bad("config field %q needs a label of up to %d characters", f.Name, maxLabel)
		}
	}
	return nil
}

func distinctOf(what string, got, allowed []string) error {
	seen := map[string]bool{}
	for _, g := range got {
		if !slices.Contains(allowed, g) {
			return bad("%s %q is not one of %s", what, g, strings.Join(allowed, ", "))
		}
		if seen[g] {
			return bad("%s %q is listed twice", what, g)
		}
		seen[g] = true
	}
	return nil
}

// Added returns the scopes in want that are not in have.
func Added(have, want []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			out = append(out, w)
		}
	}
	return out
}
