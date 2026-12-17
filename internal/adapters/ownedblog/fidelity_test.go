package ownedblog

import (
	"regexp"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/content"
)

func render(t *testing.T, src string) string {
	t.Helper()
	p, err := content.ParseMarkdown([]byte(src+"\n"), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return Render(p.Document)
}

func TestRenderFidelity(t *testing.T) {
	for src, want := range map[string]string{
		"![alt](https://example.test/i.png)":      `<img src="https://example.test/i.png" alt="alt">`,
		"[abs](https://example.test/p)":           `<a href="https://example.test/p">abs</a>`,
		"see https://example.test/q now":          `<a href="https://example.test/q">`,
		"**b** and *i* and `c<d`":                 `<strong>b</strong> and <em>i</em> and <code>c&lt;d</code>`,
		"| a | b |\n|:--|---|\n| 1 | 2 |":         `<td align="left">1</td>`,
		"```go\nfunc f() {}\n```":                 `<code class="language-go"><span`,
		"```\na < b\n```":                         `<code>a &lt; b</code>`,
		"````\n```\nx\n```\n````":                 "```\nx\n```",
		"[r][1]\n\n[1]: https://example.test/ref": `<a href="https://example.test/ref">r</a>`,
		"a note[^1]\n\n[^1]: the note":            `class="footnote-ref"`,
		"- one\n  - nested\n- two":                "<ul>\n<li>nested</li>",
		"3. c\n4. d":                              `<ol start="3">`,
		"- [x] done":                              `type="checkbox"`,
		"> quoted **q**":                          "<blockquote>\n<p>quoted <strong>q</strong></p>",
		"{% embed https://example.test %}":        `<pre class="unsupported" data-kind="embed">`,
		"# T\n\nbody":                             "<p>body</p>",
	} {
		if got := render(t, src); !strings.Contains(got, want) {
			t.Errorf("%q rendered %q, want it to contain %q", src, got, want)
		}
	}
	// The title heading is left to the page template.
	if got := render(t, "# T\n\nbody"); strings.Contains(got, "<h1") {
		t.Errorf("title repeated: %q", got)
	}
}

func TestRenderIsSafe(t *testing.T) {
	// Tags, event handlers or script URLs that would be live in a browser.
	live := regexp.MustCompile(`(?i)<(script|iframe|style|object|embed|svg|form|base|meta)\b|<[a-z][^>]*\son[a-z]+=|(href|src)="\s*(javascript|data|vbscript|file):`)
	for _, src := range []string{
		"<script>alert(1)</script>",
		"text <img src=x onerror=alert(1)> text",
		"para\n<iframe src=x></iframe>",
		"[x](javascript:alert(1))",
		"[x](JaVaScRiPt:alert(1))",
		"[x](&#106;avascript:alert(1))",
		"[x](java&#x09;script:alert(1))",
		"![x](data:image/svg+xml;base64,AAAA)",
		"<javascript:alert(1)>",
		"[x][r]\n\n[r]: javascript:alert(1)",
		`[x](https://a.test/"onmouseover="alert(1))`,
		`![a"onerror="alert(1)](https://a.test/i.png)`,
		"```\"><script>\ncode\n```",
		"```go\n</code></pre><script>alert(1)</script>\n```",
		"| <script>x</script> |\n|---|\n| [y](javascript:z) |",
		"- <script>alert(1)</script>",
		"# <script>alert(1)</script>",
		"{% <script>alert(1)</script> %}",
	} {
		if got := render(t, src); live.MatchString(got) {
			t.Errorf("unsafe output for %q: %q", src, got)
		}
	}
	// Raw HTML stays visible as text; one block cannot swallow the next.
	got := render(t, "a\n<pre>\n\nafter **bold**")
	if !strings.Contains(got, "&lt;pre&gt;") || !strings.Contains(got, "<strong>bold</strong>") {
		t.Errorf("raw html: %q", got)
	}
}
