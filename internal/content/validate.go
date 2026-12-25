package content

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	slugRe        = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	contentTypeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

func validSlug(s string) bool { return len(s) <= 200 && slugRe.MatchString(s) }

func validDate(s string) bool {
	t, err := time.Parse(time.RFC3339, s)
	return err == nil && t.UTC().Format(time.RFC3339) == s
}

func validCanonical(s string) bool {
	u, err := url.Parse(s)
	return err == nil && len(s) <= 2000 && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

// ParseDate reads a day or a time and returns it as documents store it.
func ParseDate(s string) (string, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly, "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t.UTC().Truncate(time.Second).Format(time.RFC3339), true
		}
	}
	return "", false
}

// ValidateDocument checks schema support, shape and size limits.
func ValidateDocument(doc CanonicalDocument, lim Limits) error {
	if doc.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: schema_version %d", ErrSchemaUnsupported, doc.SchemaVersion)
	}
	m := doc.Metadata
	if utf8.RuneCountInString(m.Title) > lim.MaxTitleRunes {
		return invalid("document.metadata.title", "too long")
	}
	if utf8.RuneCountInString(m.Description) > 2000 {
		return invalid("document.metadata.description", "too long")
	}
	if m.Slug != "" && !validSlug(m.Slug) {
		return invalid("document.metadata.slug", "must be lowercase letters, digits and hyphens")
	}
	if m.Cover != "" && !validCover(m.Cover) {
		return invalid("metadata.cover", "must be /media/... or an https address")
	}
	if m.SocialImage != "" && !validCover(m.SocialImage) {
		return invalid("metadata.social_image", "must be /media/... or an https address")
	}
	if m.Kind != "" && m.Kind != KindPage {
		return invalid("metadata.kind", "must be page or empty")
	}
	if m.Layout != "" && !validLayout(m.Layout) {
		return invalid("metadata.layout", "must be wide, bare or empty")
	}
	if m.Date != "" && !validDate(m.Date) {
		return invalid("metadata.date", "must be an RFC 3339 time in UTC")
	}
	if m.CanonicalURL != "" && !validCanonical(m.CanonicalURL) {
		return invalid("metadata.canonical_url", "must be an https address")
	}
	if err := validAccess(m.Access); err != nil {
		return invalid("metadata.access", err.Error())
	}
	if !validAuthors(m.Authors) {
		return invalid("metadata.authors", "must be at most 10 different slugs")
	}
	if utf8.RuneCountInString(m.SearchTitle) > lim.MaxTitleRunes {
		return invalid("metadata.search_title", "too long")
	}
	if utf8.RuneCountInString(m.SearchDescription) > 2000 {
		return invalid("metadata.search_description", "too long")
	}
	if len(m.Locale) > 35 {
		return invalid("document.metadata.locale", "too long")
	}
	if len(m.Tags) > lim.MaxTags {
		return invalid("document.metadata.tags", "too many tags")
	}
	for i, t := range m.Tags {
		if t == "" || utf8.RuneCountInString(t) > 64 {
			return invalid(fmt.Sprintf("document.metadata.tags[%d]", i), "must be 1-64 characters")
		}
	}
	seen := map[string]struct{}{}
	count := 0
	var walk func(bs []Block, depth int, path string) error
	walk = func(bs []Block, depth int, path string) error {
		if depth > lim.MaxDepth {
			return invalid(path, fmt.Sprintf("nesting deeper than %d", lim.MaxDepth))
		}
		for i := range bs {
			b := &bs[i]
			p := fmt.Sprintf("%s[%d]", path, i)
			count++
			if count > lim.MaxBlocks {
				return invalid("document.blocks", fmt.Sprintf("more than %d blocks", lim.MaxBlocks))
			}
			if b.ID == "" || len(b.ID) > 128 {
				return invalid(p+".id", "required, at most 128 bytes")
			}
			if _, dup := seen[b.ID]; dup {
				return invalid(p+".id", fmt.Sprintf("duplicate block id %q", b.ID))
			}
			seen[b.ID] = struct{}{}
			if b.Type == "" || len(b.Type) > 64 {
				return invalid(p+".type", "required, at most 64 bytes")
			}
			if len(b.Text) > lim.MaxBlockTextBytes {
				return invalid(p+".text", "too large")
			}
			if err := validJSONObjectOrNull(b.Attributes, lim.MaxAttributeBytes); err != nil {
				return invalid(p+".attributes", err.Error())
			}
			if err := walk(b.Children, depth+1, p+".children"); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(doc.Blocks, 1, "document.blocks"); err != nil {
		return err
	}
	if len(doc.Extensions) > lim.MaxExtensions {
		return invalid("document.extensions", "too many extensions")
	}
	for i, e := range doc.Extensions {
		p := fmt.Sprintf("document.extensions[%d]", i)
		if e.Namespace == "" || len(e.Namespace) > 128 {
			return invalid(p+".namespace", "required, at most 128 bytes")
		}
		if len(e.Payload) > lim.MaxExtensionBytes {
			return invalid(p+".payload", "too large")
		}
		if len(bytes.TrimSpace(e.Payload)) == 0 || !json.Valid(e.Payload) {
			return invalid(p+".payload", "must be valid JSON")
		}
	}
	// Canonicalisation also rejects malformed attribute/payload JSON.
	if _, err := CanonicalJSON(doc, CanonicalizationVer); err != nil {
		return invalid("document", err.Error())
	}
	return nil
}

func validJSONObjectOrNull(raw json.RawMessage, max int) error {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil
	}
	if len(t) > max {
		return fmt.Errorf("larger than %d bytes", max)
	}
	if t[0] != '{' || !json.Valid(t) {
		return fmt.Errorf("must be a JSON object")
	}
	return nil
}

func validateOriginal(o OriginalRepresentation, lim Limits) error {
	switch o.Format {
	case FormatNative, FormatMarkdown:
	default:
		return invalid("initial_source.format", "unsupported format")
	}
	if len(o.RawBytes) > lim.MaxRawBytes {
		return invalid("initial_source.raw", "too large")
	}
	for name, raw := range map[string]json.RawMessage{"frontmatter": o.Frontmatter, "source_metadata": o.SourceMetadata} {
		t := bytes.TrimSpace(raw)
		if len(t) == 0 || string(t) == "null" {
			continue
		}
		if len(t) > lim.MaxFrontmatterSize || !json.Valid(t) || t[0] != '{' {
			return invalid("initial_source."+name, "must be a JSON object within size limit")
		}
	}
	return nil
}

// ValidateParents enforces revision-graph shape rules:
// initial revision has no parents, normal exactly one, merge two or more;
// parents are distinct.
func ValidateParents(kind RevisionKind, parents []string) error {
	seen := map[string]struct{}{}
	for _, p := range parents {
		if _, dup := seen[p]; dup {
			return fmt.Errorf("%w: duplicate parent %s", ErrParentInvalid, p)
		}
		seen[p] = struct{}{}
	}
	n := len(parents)
	switch kind {
	case KindInitial:
		if n != 0 {
			return fmt.Errorf("%w: initial revision must have no parents", ErrParentInvalid)
		}
	case KindNormal:
		if n != 1 {
			return fmt.Errorf("%w: normal revision must have exactly one parent", ErrParentInvalid)
		}
	case KindMerge:
		if n < 2 {
			return fmt.Errorf("%w: merge revision needs at least two parents", ErrParentInvalid)
		}
	}
	return nil
}

// validCover accepts an uploaded picture or an https address.
func validCover(c string) bool {
	if len(c) > 1000 || strings.ContainsAny(c, "\x00\r\n\t \"<>\\") {
		return false
	}
	return strings.HasPrefix(c, "https://") || (strings.HasPrefix(c, "/media/") && !strings.Contains(c, ".."))
}

func validLayout(s string) bool { return s == LayoutWide || s == LayoutBare }

const maxAuthors = 10

func validAuthors(slugs []string) bool {
	for i, a := range slugs {
		if !validSlug(a) || slices.Contains(slugs[:i], a) {
			return false
		}
	}
	return len(slugs) <= maxAuthors
}

// readAuthors reads the frontmatter's authors: a slug, or a list of them.
func readAuthors(v any) ([]string, bool) {
	var out []string
	switch t := v.(type) {
	case string:
		out = []string{t}
	case []any:
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
	}
	return out, validAuthors(out)
}
