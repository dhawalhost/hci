package ownedblog

import (
	"bytes"
	"encoding/json"
	"html"
	"strconv"
	"strings"

	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/dhawalhost/hci/internal/content"
)

// maxHighlightBytes bounds highlighting cost; larger code blocks stay plain.
const maxHighlightBytes = 64 << 10

// unsupportedInfo marks a fenced block that stands for source we do not interpret.
const unsupportedInfo = "hci-unsupported:"

// Render turns a canonical document into HTML, all of it: a part for some
// readers is shown with a note of who gets it. See RenderAs for one reader's view.
// Raw HTML is never passed through: the parser does not recognise it, so it
// appears as text. Links and images are limited to http, https, mailto and
// relative URLs.
func Render(doc content.CanonicalDocument) string {
	return showAll(Marked(doc), len(doc.Metadata.Access) > 0)
}

// RenderMail is Marked for an email: it also has the parts meant only for that,
// each between MailStart and MailEnd.
func RenderMail(doc content.CanonicalDocument) string {
	return Portable(convert(mailMarkdown, toMarkdown(doc)))
}

// RenderMailMarkdown is RenderMail for standalone Markdown.
func RenderMailMarkdown(src string) string { return Portable(convert(mailMarkdown, src)) }

func convert(md goldmark.Markdown, src string) string {
	var out bytes.Buffer
	if err := md.Convert([]byte(src), &out); err != nil {
		// Writing to a buffer does not fail. If it did, showing nothing is safe.
		return ""
	}
	return out.String()
}

// RenderMarkdown applies the same safety rules to standalone Markdown.
func RenderMarkdown(src string) string {
	var out bytes.Buffer
	if err := markdown.Convert([]byte(src), &out); err != nil {
		return "<p>" + html.EscapeString(src) + "</p>\n"
	}
	return out.String()
}

var markdown, mailMarkdown = newMarkdown(false), newMarkdown(true)

func newMarkdown(mail bool) goldmark.Markdown {
	return goldmark.New(
		// The default parsers minus HTML blocks and inline raw HTML.
		goldmark.WithParser(parser.NewParser(
			parser.WithBlockParsers(
				util.Prioritized(parser.NewSetextHeadingParser(), 100),
				util.Prioritized(parser.NewThematicBreakParser(), 200),
				util.Prioritized(parser.NewListParser(), 300),
				util.Prioritized(parser.NewListItemParser(), 400),
				util.Prioritized(parser.NewCodeBlockParser(), 500),
				util.Prioritized(parser.NewATXHeadingParser(), 600),
				util.Prioritized(parser.NewFencedCodeBlockParser(), 700),
				util.Prioritized(parser.NewBlockquoteParser(), 800),
				util.Prioritized(parser.NewParagraphParser(), 1000),
			),
			parser.WithInlineParsers(
				util.Prioritized(parser.NewCodeSpanParser(), 100),
				util.Prioritized(parser.NewLinkParser(), 200),
				util.Prioritized(parser.NewAutoLinkParser(), 300),
				util.Prioritized(parser.NewEmphasisParser(), 500),
			),
			parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
			parser.WithASTTransformers(util.Prioritized(safeURLs{}, 1000), util.Prioritized(blocks{}, 1100), util.Prioritized(partNotes{mail}, 1200)),
			parser.WithAutoHeadingID(),
		)),
		goldmark.WithExtensions(
			extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
			extension.Strikethrough, extension.TaskList, extension.Linkify, extension.Footnote,
		),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(codeRenderer{}, 100), util.Prioritized(blockRenderer{mail}, 100))),
	)
}

// toMarkdown rebuilds Markdown from the blocks, so that constructs spanning
// blocks (reference links, footnotes) resolve.
func toMarkdown(doc content.CanonicalDocument) string {
	blocks := doc.Blocks
	// The page shows the title itself.
	if len(blocks) > 0 && blocks[0].Type == "heading" && attrInt(blocks[0].Attributes, "level", 0) == 1 &&
		blocks[0].Text == doc.Metadata.Title {
		blocks = blocks[1:]
	}
	var b strings.Builder
	for _, bl := range blocks {
		writeBlock(&b, bl)
	}
	return b.String()
}

func writeBlock(b *strings.Builder, bl content.Block) {
	switch bl.Type {
	case "heading":
		l := attrInt(bl.Attributes, "level", 2)
		if l < 1 || l > 6 {
			l = 2
		}
		b.WriteString(strings.Repeat("#", l) + " " + strings.ReplaceAll(bl.Text, "\n", " "))
	case "code":
		writeFence(b, safeToken(attrStr(bl.Attributes, "language")), bl.Text)
	case "blockquote":
		b.WriteString("> " + strings.ReplaceAll(bl.Text, "\n", "\n> "))
	case "thematic_break":
		b.WriteString("***")
	case "list":
		n := attrInt(bl.Attributes, "start", 1)
		for i, it := range bl.Children {
			marker := "- "
			if attrBool(bl.Attributes, "ordered") {
				marker = strconv.Itoa(n+i) + ". "
			}
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(marker + strings.ReplaceAll(it.Text, "\n", "\n"+strings.Repeat(" ", len(marker))))
		}
	case content.BlockUnsupported:
		if kind := safeToken(attrStr(bl.Attributes, "kind")); kind != "table" {
			writeFence(b, unsupportedInfo+kind, bl.Text)
		} else {
			b.WriteString(bl.Text)
		}
	default:
		b.WriteString(bl.Text)
		for _, c := range bl.Children {
			b.WriteString("\n\n")
			writeBlock(b, c)
		}
	}
	b.WriteString("\n\n")
}

// writeFence writes a fenced block whose fence cannot be closed by its body.
func writeFence(b *strings.Builder, info, body string) {
	fence := "~~~"
	for strings.Contains(body, fence) {
		fence += "~"
	}
	b.WriteString(fence + info + "\n" + body + "\n" + fence)
}

func allowedURL(dest []byte, image bool) bool {
	// Check what will be emitted: entities and escapes are resolved first.
	u := string(util.URLEscape(dest, true))
	i := strings.IndexAny(u, ":/?#")
	if i < 0 || u[i] != ':' {
		return true // relative
	}
	switch strings.ToLower(u[:i]) {
	case "https":
		return true
	case "http", "mailto":
		return !image
	}
	return false
}

// safeURLs removes destinations with other schemes.
type safeURLs struct{}

func (safeURLs) Transform(doc *ast.Document, r text.Reader, _ parser.Context) {
	var badAuto []*ast.AutoLink
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch x := n.(type) {
		case *ast.Link:
			if !allowedURL(x.Destination, false) {
				x.Destination = []byte("#")
			}
		case *ast.Image:
			if !allowedURL(x.Destination, true) {
				x.Destination = []byte("#")
			}
		case *ast.AutoLink:
			if x.AutoLinkType == ast.AutoLinkURL && !allowedURL(x.URL(r.Source()), false) {
				badAuto = append(badAuto, x)
			}
		}
		return ast.WalkContinue, nil
	})
	for _, x := range badAuto {
		x.Parent().ReplaceChild(x.Parent(), x, ast.NewString(x.Label(r.Source())))
	}
}

// codeRenderer highlights fenced code with CSS classes (no inline styles, so a
// strict Content-Security-Policy holds).
type codeRenderer struct{}

func (codeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, renderCode)
}

func renderCode(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	cb := n.(*ast.FencedCodeBlock)
	var body strings.Builder
	for i := 0; i < cb.Lines().Len(); i++ {
		line := cb.Lines().At(i)
		body.Write(line.Value(source))
	}
	code := strings.TrimSuffix(body.String(), "\n")
	lang := string(cb.Language(source))
	if kind, ok := strings.CutPrefix(lang, unsupportedInfo); ok {
		_, _ = w.WriteString(`<pre class="unsupported" data-kind="` + safeToken(kind) + `">` + html.EscapeString(code) + "</pre>\n")
		return ast.WalkSkipChildren, nil
	}
	lang = safeToken(lang)
	class := ""
	if lang != "" {
		class = ` class="language-` + lang + `"`
	}
	_, _ = w.WriteString(`<pre class="chroma"><code` + class + `>`)
	_, _ = w.WriteString(highlight(lang, code))
	_, _ = w.WriteString("</code></pre>\n")
	return ast.WalkSkipChildren, nil
}

func highlight(lang, code string) string {
	lexer := lexers.Get(lang)
	if lang == "" || lexer == nil || len(code) > maxHighlightBytes {
		return html.EscapeString(code)
	}
	it, err := lexer.Tokenise(nil, code)
	if err != nil {
		return html.EscapeString(code)
	}
	var out strings.Builder
	f := chromahtml.New(chromahtml.WithClasses(true), chromahtml.PreventSurroundingPre(true))
	if err := f.Format(&out, styles.Fallback, it); err != nil {
		return html.EscapeString(code)
	}
	return out.String()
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
