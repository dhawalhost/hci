package content

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// MarkdownParserVersion is recorded with every observation so parser upgrades
// are visible and are never mistaken for author edits (spec §3.3).
const MarkdownParserVersion = 1

// maxFrontmatterLines bounds YAML parse cost for untrusted input.
const maxFrontmatterLines = 1000

// BlockUnsupported carries a source construct the canonical schema does not
// model. Its text is the verbatim source, so nothing is silently dropped.
const BlockUnsupported = "unsupported"

// ParseError means a snapshot cannot be turned into a canonical document.
// Callers keep the raw snapshot as an observation and mark it unmergeable.
type ParseError struct{ Reason string }

func (e *ParseError) Error() string { return "markdown: " + e.Reason }

// ParseWarning flags a lossy or unsupported conversion.
type ParseWarning struct {
	BlockID string `json:"block_id,omitempty"`
	Kind    string `json:"kind"`
	Detail  string `json:"detail,omitempty"`
}

// ParsedMarkdown is the deterministic result of ParseMarkdown.
type ParsedMarkdown struct {
	Document    CanonicalDocument
	Frontmatter json.RawMessage // full parsed frontmatter as JSON, or nil
	Warnings    []ParseWarning
}

var (
	atxRe      = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
	atxEmptyRe = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]*$`)
	fenceRe    = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[ \t]*([^`]*)$")
	bulletRe   = regexp.MustCompile(`^( {0,3})([-*+])[ \t]+(.*)$`)
	orderedRe  = regexp.MustCompile(`^( {0,3})(\d{1,9})([.)])[ \t]+(.*)$`)
	htmlRe     = regexp.MustCompile(`^ {0,3}<(?:/?[A-Za-z][A-Za-z0-9-]*(?:[\s/>]|$)|!--|\?|![A-Z])`)
	tableSepRe = regexp.MustCompile(`^\s*\|?\s*:?-{1,}:?\s*(\|\s*:?-{1,}:?\s*)+\|?\s*$`)
	embedRe    = regexp.MustCompile(`^\s*(\{%|\{\{|:::|\[\[)`)
)

// ParseMarkdown converts Markdown with optional YAML frontmatter into the
// canonical document. It supports a conservative CommonMark subset: ATX
// headings, paragraphs, fenced code, flat lists, blockquotes and thematic
// breaks. Inline markup is kept verbatim in block text. Anything else (HTML,
// tables, template embeds) becomes an "unsupported" block holding the verbatim
// source plus a warning. It is a pure function of its input.
func ParseMarkdown(raw []byte, lim Limits) (ParsedMarkdown, error) {
	var out ParsedMarkdown
	if !utf8.Valid(raw) {
		return out, &ParseError{"invalid UTF-8"}
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return out, &ParseError{"contains NUL byte"}
	}
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")

	fm, body, err := splitFrontmatter(text, lim)
	if err != nil {
		return out, err
	}
	out.Document = CanonicalDocument{SchemaVersion: SchemaVersion, Blocks: []Block{}}
	if fm != nil {
		out.Frontmatter = fm.json
		out.Document.Metadata = fm.meta
		out.Warnings = append(out.Warnings, fm.warnings...)
	}
	blocks, warns, err := parseBlocks(body)
	if err != nil {
		return out, err
	}
	out.Document.Blocks = blocks
	out.Warnings = append(out.Warnings, warns...)
	if out.Document.Metadata.Title == "" {
		for _, b := range blocks {
			if b.Type == "heading" && strings.HasPrefix(string(b.Attributes), `{"level":1`) {
				out.Document.Metadata.Title = b.Text
				break
			}
		}
	}
	if err := ValidateDocument(out.Document, lim); err != nil {
		return ParsedMarkdown{}, &ParseError{err.Error()}
	}
	return out, nil
}

type frontmatter struct {
	json     json.RawMessage
	meta     DocumentMetadata
	warnings []ParseWarning
}

func splitFrontmatter(text string, lim Limits) (*frontmatter, string, error) {
	if text == "---" {
		return nil, "", &ParseError{"frontmatter is not closed"}
	}
	if !strings.HasPrefix(text, "---\n") {
		return nil, text, nil
	}
	rest := text[4:]
	end, after := -1, 0
	for pos := 0; pos <= len(rest); {
		nl := strings.IndexByte(rest[pos:], '\n')
		line := rest[pos:]
		next := len(rest) + 1
		if nl >= 0 {
			line, next = rest[pos:pos+nl], pos+nl+1
		}
		if strings.TrimRight(line, " \t") == "---" {
			end, after = pos, next
			break
		}
		if nl < 0 {
			break
		}
		pos = next
	}
	if end < 0 {
		return nil, "", &ParseError{"frontmatter is not closed"}
	}
	src := rest[:end]
	body := ""
	if after <= len(rest) {
		body = rest[after:]
	}
	if len(src) > lim.MaxFrontmatterSize {
		return nil, "", &ParseError{"frontmatter too large"}
	}
	// yaml.v3 reports duplicate keys in quadratic time, so untrusted frontmatter
	// is bounded by line count as well as size (1000 lines parse in ~0.1 s).
	if strings.Count(src, "\n") >= maxFrontmatterLines {
		return nil, "", &ParseError{fmt.Sprintf("frontmatter has more than %d lines", maxFrontmatterLines)}
	}
	fm := &frontmatter{}
	if strings.TrimSpace(src) == "" {
		return fm, body, nil
	}
	var node any
	if err := yaml.Unmarshal([]byte(src), &node); err != nil {
		return nil, "", &ParseError{"frontmatter is not valid YAML: " + firstLine(err.Error())}
	}
	m, ok := node.(map[string]any)
	if !ok {
		return nil, "", &ParseError{"frontmatter must be a mapping"}
	}
	norm, err := jsonable(m, 0)
	if err != nil {
		return nil, "", &ParseError{"frontmatter " + err.Error()}
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return nil, "", &ParseError{"frontmatter " + err.Error()}
	}
	fm.json = b
	obj := norm.(map[string]any)
	str := func(key string, dst *string) {
		v, present := obj[key]
		if !present {
			return
		}
		if s, ok := v.(string); ok {
			*dst = strings.TrimSpace(s)
			return
		}
		fm.warnings = append(fm.warnings, ParseWarning{Kind: "frontmatter_type", Detail: key + " must be a string; kept only in original frontmatter"})
	}
	str("title", &fm.meta.Title)
	str("description", &fm.meta.Description)
	str("slug", &fm.meta.Slug)
	str("locale", &fm.meta.Locale)
	str("cover", &fm.meta.Cover)
	if fm.meta.Cover != "" && !validCover(fm.meta.Cover) {
		fm.warnings = append(fm.warnings, ParseWarning{Kind: "invalid_cover", Detail: "cover must be /media/... or an https address"})
		fm.meta.Cover = ""
	}
	str("search_title", &fm.meta.SearchTitle)
	str("search_description", &fm.meta.SearchDescription)
	str("canonical_url", &fm.meta.CanonicalURL)
	str("social_image", &fm.meta.SocialImage)
	drop := func(ok bool, key string, dst *string, want string) {
		if *dst != "" && !ok {
			fm.warnings = append(fm.warnings, ParseWarning{Kind: "frontmatter_value", Detail: key + " " + want + "; kept only in original frontmatter"})
			*dst = ""
		}
	}
	drop(validCanonical(fm.meta.CanonicalURL), "canonical_url", &fm.meta.CanonicalURL, "must be an https address")
	drop(validCover(fm.meta.SocialImage), "social_image", &fm.meta.SocialImage, "must be /media/... or an https address")
	// Dropping a value nobody understood would make the post public.
	access, ok := readAccess(obj["access"])
	if !ok {
		return nil, "", &ParseError{`access must be "members", or "label:" with a name`}
	}
	fm.meta.Access = access
	if v, present := obj["authors"]; present {
		// Other tools write names here, which are not ours to match.
		if a, ok := readAuthors(v); ok {
			fm.meta.Authors = a
		} else {
			fm.warnings = append(fm.warnings, ParseWarning{Kind: "frontmatter_value", Detail: "authors must be a list of slugs; kept only in original frontmatter"})
		}
	}
	// Other tools use "type" for their own kinds, so only "page" means anything here.
	if v, _ := obj["type"].(string); v == KindPage {
		fm.meta.Kind = KindPage
	}
	// Other site builders use "layout" for theirs, which means nothing here.
	if v, _ := obj["layout"].(string); validLayout(v) {
		fm.meta.Layout = v
	}
	if v, ok := obj["date"].(string); ok {
		if d, ok := ParseDate(v); ok {
			fm.meta.Date = d
		} else {
			fm.warnings = append(fm.warnings, ParseWarning{Kind: "frontmatter_value", Detail: "date was not understood; kept only in original frontmatter"})
		}
	}
	if fm.meta.Slug != "" && !validSlug(fm.meta.Slug) {
		fm.warnings = append(fm.warnings, ParseWarning{Kind: "frontmatter_value", Detail: "slug is not a valid slug; kept only in original frontmatter"})
		fm.meta.Slug = ""
	}
	if v, present := obj["tags"]; present {
		var tags []string
		okTags := true
		switch t := v.(type) {
		case []any:
			for _, e := range t {
				s, isStr := e.(string)
				if !isStr || strings.TrimSpace(s) == "" {
					okTags = false
					break
				}
				tags = append(tags, strings.TrimSpace(s))
			}
		case string:
			for _, s := range strings.Split(t, ",") {
				if s = strings.TrimSpace(s); s != "" {
					tags = append(tags, s)
				}
			}
		default:
			okTags = false
		}
		if okTags {
			fm.meta.Tags = tags
		} else {
			fm.warnings = append(fm.warnings, ParseWarning{Kind: "frontmatter_type", Detail: "tags must be a list of strings; kept only in original frontmatter"})
		}
	}
	return fm, body, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// jsonable converts decoded YAML to values encoding/json can represent
// deterministically (string keys only, no NaN/Inf, timestamps as strings).
func jsonable(v any, depth int) (any, error) {
	if depth > 16 {
		return nil, fmt.Errorf("nested deeper than 16 levels")
	}
	switch t := v.(type) {
	case nil, bool, string, int, int64, uint64:
		return t, nil
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return nil, fmt.Errorf("contains NaN or Inf")
		}
		return t, nil
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano), nil
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			x, err := jsonable(e, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = x
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			x, err := jsonable(e, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = x
		}
		return out, nil
	default:
		return nil, fmt.Errorf("contains unsupported value of type %T (keys must be strings)", v)
	}
}

type mdParser struct {
	lines  []string
	i      int
	blocks []Block
	warns  []ParseWarning
}

func parseBlocks(body string) ([]Block, []ParseWarning, error) {
	p := &mdParser{lines: strings.Split(strings.TrimSuffix(body, "\n"), "\n"), blocks: []Block{}}
	if body == "" {
		p.lines = nil
	}
	for p.i < len(p.lines) {
		if strings.TrimSpace(p.lines[p.i]) == "" {
			p.i++
			continue
		}
		p.block()
	}
	return p.blocks, p.warns, nil
}

func (p *mdParser) add(b Block) {
	b.ID = "b" + strconv.Itoa(len(p.blocks)+1)
	for j := range b.Children {
		b.Children[j].ID = b.ID + "." + strconv.Itoa(j+1)
	}
	p.blocks = append(p.blocks, b)
}

func attrs(kv string) json.RawMessage { return json.RawMessage(kv) }

func (p *mdParser) unsupported(kind string, lines []string) {
	b := Block{Type: BlockUnsupported, Text: strings.Join(lines, "\n"), Attributes: attrs(fmt.Sprintf(`{"kind":%q}`, kind))}
	p.add(b)
	p.warns = append(p.warns, ParseWarning{BlockID: p.blocks[len(p.blocks)-1].ID, Kind: kind, Detail: "preserved verbatim as an unsupported block"})
}

func (p *mdParser) isBlank(i int) bool {
	return i >= len(p.lines) || strings.TrimSpace(p.lines[i]) == ""
}

func (p *mdParser) block() {
	line := p.lines[p.i]
	switch {
	case fenceRe.MatchString(line):
		m := fenceRe.FindStringSubmatch(line)
		fence, info := m[1], strings.TrimSpace(m[2])
		var code []string
		p.i++
		for p.i < len(p.lines) {
			t := strings.TrimSpace(p.lines[p.i])
			if strings.HasPrefix(t, fence) && strings.Trim(t, string(fence[0])) == "" {
				p.i++
				break
			}
			code = append(code, p.lines[p.i])
			p.i++
		}
		b := Block{Type: "code", Text: strings.Join(code, "\n")}
		if info != "" {
			lang, _ := json.Marshal(strings.Fields(info)[0])
			b.Attributes = attrs(`{"language":` + string(lang) + `}`)
		}
		p.add(b)
	case atxRe.MatchString(line) || atxEmptyRe.MatchString(line):
		var level int
		var txt string
		if m := atxRe.FindStringSubmatch(line); m != nil {
			level, txt = len(m[1]), m[2]
		} else {
			level = len(atxEmptyRe.FindStringSubmatch(line)[1])
		}
		p.add(Block{Type: "heading", Text: strings.TrimSpace(txt), Attributes: attrs(fmt.Sprintf(`{"level":%d}`, level))})
		p.i++
	case isHR(line):
		p.add(Block{Type: "thematic_break"})
		p.i++
	case strings.HasPrefix(strings.TrimLeft(line, " "), ">"):
		var q []string
		for p.i < len(p.lines) && strings.HasPrefix(strings.TrimLeft(p.lines[p.i], " "), ">") {
			t := strings.TrimLeft(p.lines[p.i], " ")[1:]
			q = append(q, strings.TrimPrefix(t, " "))
			p.i++
		}
		p.add(Block{Type: "blockquote", Text: strings.Join(q, "\n")})
	case htmlRe.MatchString(line):
		start := p.i
		comment := strings.Contains(line, "<!--") && !strings.Contains(line, "-->")
		for p.i < len(p.lines) && (!p.isBlank(p.i) || comment) {
			if comment && strings.Contains(p.lines[p.i], "-->") {
				p.i++
				break
			}
			p.i++
		}
		p.unsupported("html_block", p.lines[start:p.i])
	case embedRe.MatchString(line):
		start := p.i
		for p.i < len(p.lines) && !p.isBlank(p.i) {
			p.i++
		}
		p.unsupported("embed", p.lines[start:p.i])
	case strings.Contains(line, "|") && p.i+1 < len(p.lines) && tableSepRe.MatchString(p.lines[p.i+1]):
		start := p.i
		for p.i < len(p.lines) && !p.isBlank(p.i) {
			p.i++
		}
		p.unsupported("table", p.lines[start:p.i])
	case bulletRe.MatchString(line) || orderedRe.MatchString(line):
		p.list()
	default:
		start := p.i
		p.i++
		for p.i < len(p.lines) && !p.isBlank(p.i) && !p.startsBlock(p.lines[p.i]) {
			p.i++
		}
		p.add(Block{Type: "paragraph", Text: strings.TrimSpace(strings.Join(trimLines(p.lines[start:p.i]), "\n"))})
	}
}

func trimLines(ls []string) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = strings.TrimSpace(l)
	}
	return out
}

func (p *mdParser) startsBlock(l string) bool {
	return fenceRe.MatchString(l) || atxRe.MatchString(l) || atxEmptyRe.MatchString(l) || isHR(l) ||
		strings.HasPrefix(strings.TrimLeft(l, " "), ">") || bulletRe.MatchString(l) || orderedRe.MatchString(l)
}

// list parses a flat list. Indented continuation and nested markers stay in the
// item's text verbatim (nesting is not modelled in schema v1).
func (p *mdParser) list() {
	first := p.lines[p.i]
	ordered := orderedRe.MatchString(first)
	attr := `{"ordered":false}`
	if ordered {
		attr = fmt.Sprintf(`{"ordered":true,"start":%s}`, orderedRe.FindStringSubmatch(first)[2])
	}
	var items []Block
	nested := false
	for p.i < len(p.lines) {
		l := p.lines[p.i]
		var txt string
		if isHR(l) {
			break
		}
		if m := bulletRe.FindStringSubmatch(l); m != nil && !ordered {
			txt = m[3]
		} else if m := orderedRe.FindStringSubmatch(l); m != nil && ordered {
			txt = m[4]
		} else {
			break
		}
		p.i++
		for p.i < len(p.lines) && !p.isBlank(p.i) && strings.HasPrefix(p.lines[p.i], "  ") {
			if bulletRe.MatchString(strings.TrimLeft(p.lines[p.i], " ")) || orderedRe.MatchString(strings.TrimLeft(p.lines[p.i], " ")) {
				nested = true
			}
			txt += "\n" + strings.TrimSpace(p.lines[p.i])
			p.i++
		}
		items = append(items, Block{Type: "list_item", Text: strings.TrimSpace(txt)})
		if p.isBlank(p.i) { // blank line ends a tight list in this subset
			break
		}
	}
	p.add(Block{Type: "list", Attributes: attrs(attr), Children: items})
	if nested {
		p.warns = append(p.warns, ParseWarning{BlockID: p.blocks[len(p.blocks)-1].ID, Kind: "nested_list",
			Detail: "nested list kept as verbatim item text"})
	}
}

// isHR reports a thematic break: three or more of one of - * _ separated only by blanks.
func isHR(line string) bool {
	if len(line)-len(strings.TrimLeft(line, " ")) > 3 {
		return false
	}
	t := strings.NewReplacer(" ", "", "\t", "").Replace(line)
	if len(t) < 3 || (t[0] != '-' && t[0] != '*' && t[0] != '_') {
		return false
	}
	return strings.Trim(t, string(t[0])) == ""
}
