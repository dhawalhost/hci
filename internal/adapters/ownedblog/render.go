package ownedblog

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"

	"hci/internal/content"
)

// Render turns a canonical document into HTML. It is deliberately conservative:
// all text is escaped (no raw HTML ever reaches the page), inline Markdown is not
// interpreted, and unsupported blocks are shown escaped inside <pre> so content is
// preserved rather than dropped or trusted.
func Render(doc content.CanonicalDocument) string {
	var b strings.Builder
	for _, bl := range doc.Blocks {
		renderBlock(&b, bl)
	}
	return b.String()
}

func attrInt(raw json.RawMessage, key string, def int) int {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return def
	}
	if f, ok := m[key].(float64); ok {
		return int(f)
	}
	return def
}

func attrStr(raw json.RawMessage, key string) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func attrBool(raw json.RawMessage, key string) bool {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func safeToken(s string) string {
	var out strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '+' || r == '.' {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func renderBlock(b *strings.Builder, bl content.Block) {
	esc := html.EscapeString(bl.Text)
	switch bl.Type {
	case "heading":
		l := attrInt(bl.Attributes, "level", 2)
		if l < 1 || l > 6 {
			l = 2
		}
		fmt.Fprintf(b, "<h%d>%s</h%d>\n", l, esc, l)
	case "paragraph":
		fmt.Fprintf(b, "<p>%s</p>\n", esc)
	case "code":
		if lang := safeToken(attrStr(bl.Attributes, "language")); lang != "" {
			fmt.Fprintf(b, "<pre><code class=\"language-%s\">%s</code></pre>\n", lang, esc)
		} else {
			fmt.Fprintf(b, "<pre><code>%s</code></pre>\n", esc)
		}
	case "blockquote":
		fmt.Fprintf(b, "<blockquote>%s</blockquote>\n", esc)
	case "thematic_break":
		b.WriteString("<hr>\n")
	case "list":
		tag := "ul"
		open := "<ul>"
		if attrBool(bl.Attributes, "ordered") {
			tag = "ol"
			open = "<ol>"
			if st := attrInt(bl.Attributes, "start", 1); st != 1 {
				open = fmt.Sprintf("<ol start=\"%d\">", st)
			}
		}
		b.WriteString(open + "\n")
		for _, it := range bl.Children {
			fmt.Fprintf(b, "<li>%s</li>\n", html.EscapeString(it.Text))
		}
		fmt.Fprintf(b, "</%s>\n", tag)
	case content.BlockUnsupported:
		fmt.Fprintf(b, "<pre class=\"unsupported\" data-kind=\"%s\">%s</pre>\n", safeToken(attrStr(bl.Attributes, "kind")), esc)
	default:
		fmt.Fprintf(b, "<div data-block-type=\"%s\">%s", safeToken(bl.Type), esc)
		for _, c := range bl.Children {
			renderBlock(b, c)
		}
		b.WriteString("</div>\n")
	}
}
