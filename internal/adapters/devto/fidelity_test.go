package devto

import (
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/content"
)

// Constructs a developer article is likely to use. Each must reach DEV unchanged.
var fidelity = map[string]string{
	"headings":       "## Two\n\n### Three",
	"fenced code":    "```go\nfunc f() {\n\n\treturn // <a> & *b*\n}\n```",
	"nested fence":   "````md\n```go\nx\n```\n````",
	"table":          "| a | b |\n|---|--:|\n| 1 | `x|y` |",
	"image":          "![alt](https://example.test/i.png \"title\")",
	"links":          "See [abs](https://example.test/p) and [rel](../other.md#s).",
	"footnotes":      "Claim.[^1]\n\n[^1]: Source.",
	"nested list":    "- one\n  - two\n- three",
	"ordered list":   "3. c\n4. d",
	"quote":          "> a\n> b",
	"inline styles":  "*i* **b** `c` ~~d~~",
	"html":           "<details>\n<summary>s</summary>\nbody\n</details>",
	"task list":      "- [ ] todo\n- [x] done",
	"liquid literal": "{% embed https://example.test %}",
}

func TestMarkdownFidelity(t *testing.T) {
	for name, src := range fidelity {
		t.Run(name, func(t *testing.T) {
			p, err := content.ParseMarkdown([]byte(src+"\n"), content.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if got := renderMarkdown(p.Document, "Title"); strings.TrimSpace(got) != src {
				t.Errorf("source:\n%s\nrendered:\n%s", src, got)
			}
		})
	}
}
