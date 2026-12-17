package devto

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/dhawalhost/hci/internal/content"
)

// DEV (Forem) limits.
const (
	maxTitle = 128
	maxBody  = 800 * 1024
	maxTags  = 4
)

type blockAttrs struct {
	Level    int    `json:"level"`
	Language string `json:"language"`
	Ordered  bool   `json:"ordered"`
	Start    *int   `json:"start"`
}

var langRe = regexp.MustCompile(`^[A-Za-z0-9_+.#-]{1,32}$`)

// renderMarkdown turns a canonical document into the body_markdown sent to DEV.
// Block text is Markdown already, so it is emitted as is. A leading H1 equal to
// the title is dropped because DEV shows the title itself.
func renderMarkdown(doc content.CanonicalDocument, title string) string {
	var parts []string
	for i, b := range doc.Blocks {
		if i == 0 && b.Type == "heading" && normalizeTitle(b.Text) == title {
			var a blockAttrs
			_ = json.Unmarshal(b.Attributes, &a)
			if a.Level <= 1 {
				continue
			}
		}
		if s := renderBlock(b); s != "" {
			parts = append(parts, s)
		}
	}
	out := strings.Join(parts, "\n\n")
	// A body starting with "---" is read by DEV as front matter, which would
	// override title, tags and published state.
	if strings.HasPrefix(out, "---") {
		out = "<!-- -->\n\n" + out
	}
	return out
}

func renderBlock(b content.Block) string {
	var a blockAttrs
	_ = json.Unmarshal(b.Attributes, &a)
	switch b.Type {
	case "heading":
		l := a.Level
		if l < 1 || l > 6 {
			l = 2
		}
		return strings.Repeat("#", l) + " " + b.Text
	case "code":
		fence := "```"
		for strings.Contains(b.Text, fence) {
			fence += "`"
		}
		lang := a.Language
		if !langRe.MatchString(lang) {
			lang = ""
		}
		return fence + lang + "\n" + strings.TrimSuffix(b.Text, "\n") + "\n" + fence
	case "blockquote":
		return "> " + strings.ReplaceAll(b.Text, "\n", "\n> ")
	case "thematic_break":
		return "***"
	case "list":
		n := 1
		if a.Start != nil {
			n = *a.Start
		}
		var lines []string
		for _, it := range b.Children {
			marker := "- "
			if a.Ordered {
				marker = fmt.Sprintf("%d. ", n)
				n++
			}
			lines = append(lines, marker+strings.ReplaceAll(it.Text, "\n", "\n"+strings.Repeat(" ", len(marker))))
		}
		return strings.Join(lines, "\n")
	default: // paragraph, unsupported (verbatim source) and unknown types
		s := b.Text
		for _, c := range b.Children {
			s += "\n\n" + renderBlock(c)
		}
		return s
	}
}

var bidi = strings.NewReplacer("\u202a", "", "\u202b", "", "\u202c", "", "\u202d", "", "\u202e", "", "\u2066", "", "\u2067", "", "\u2068", "", "\u2069", "")

// normalizeTitle mirrors the whitespace and bidi clean-up DEV applies on save.
func normalizeTitle(t string) string { return strings.Join(strings.Fields(bidi.Replace(t)), " ") }

// devTags maps tags to DEV's form: lowercase alphanumerics, at most four.
func devTags(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range in {
		t = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(t))
		if t == "" || len(t) > 30 || seen[t] {
			continue
		}
		seen[t] = true
		if out = append(out, t); len(out) == maxTags {
			break
		}
	}
	return out
}

var markerRe = regexp.MustCompile(`\n*<!-- hci:op=[0-9A-Z]{26} -->\s*$`)

func marker(ref string) string { return "<!-- hci:op=" + ref + " -->" }

func withMarker(body, ref string) string { return body + "\n\n" + marker(ref) + "\n" }

// stripMarker returns the content part of a stored body, normalising line endings.
func stripMarker(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	return strings.TrimRight(markerRe.ReplaceAllString(body, ""), "\n")
}
