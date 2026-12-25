package importer

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Markdown turns a post's HTML into the Markdown HCI keeps. What Markdown cannot
// say is left out or becomes a plain link; no raw HTML comes through.
func Markdown(src string) string {
	src = captionRe.ReplaceAllString(src, "<figure>$1</figure>")
	nodes, err := html.ParseFragment(strings.NewReader(src), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return ""
	}
	var c converter
	c.children(nodes)
	return strings.TrimSpace(strings.Join(c.out, "\n\n")) + "\n"
}

// WordPress writes captions as a shortcode around the picture.
var captionRe = regexp.MustCompile(`(?s)\[caption[^\]]*\](.*?)\[/caption\]`)

type converter struct {
	out  []string
	line strings.Builder // inline text not yet in a block
}

func (c *converter) flush() {
	text := tidyText(c.line.String())
	c.line.Reset()
	if text != "" {
		c.out = append(c.out, text)
	}
}

func (c *converter) block(s string) {
	c.flush()
	if s = strings.Trim(s, "\n"); strings.TrimSpace(s) != "" {
		c.out = append(c.out, s)
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

// find returns the first element below n that matches.
func find(n *html.Node, ok func(*html.Node) bool) *html.Node {
	for x := range n.Descendants() {
		if x.Type == html.ElementNode && ok(x) {
			return x
		}
	}
	return nil
}

func byClass(n *html.Node, class string) *html.Node {
	return find(n, func(x *html.Node) bool { return hasClass(x, class) })
}

func byTag(n *html.Node, tag atom.Atom) *html.Node {
	return find(n, func(x *html.Node) bool { return x.DataAtom == tag })
}

func plainText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	for x := range n.Descendants() {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func kids(n *html.Node) []*html.Node {
	var out []*html.Node
	for x := range n.ChildNodes() {
		out = append(out, x)
	}
	return out
}

func inner(n *html.Node) []string {
	var c converter
	c.children(kids(n))
	return c.out
}

func (c *converter) children(nodes []*html.Node) {
	for _, n := range nodes {
		c.node(n)
	}
	c.flush()
}

var blankLine = regexp.MustCompile(`\n[ \t]*\n`)

func (c *converter) node(n *html.Node) {
	if n.Type == html.TextNode {
		// Old WordPress posts mark paragraphs with an empty line.
		for i, part := range blankLine.Split(n.Data, -1) {
			if i > 0 {
				c.flush()
			}
			c.line.WriteString(escape(part))
		}
		return
	}
	if n.Type != html.ElementNode {
		return
	}
	if c.card(n) {
		return
	}
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Form, atom.Button, atom.Svg, atom.Head:
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		level := int(n.Data[1] - '0')
		if text := oneLine(inlineOf(n)); text != "" {
			c.block(strings.Repeat("#", max(level, 2)) + " " + text) // the title is the only first-level heading
		}
	case atom.P:
		c.flush()
		if pic := onlyPicture(n); pic != nil {
			c.block(picture(pic, ""))
			return
		}
		c.line.WriteString(inlineOf(n))
		c.flush()
	case atom.Ul, atom.Ol:
		c.block(list(n))
	case atom.Blockquote:
		c.block(quote(strings.Join(inner(n), "\n\n")))
	case atom.Pre:
		c.block(code(n))
	case atom.Hr:
		c.block("---")
	case atom.Img:
		c.block(picture(n, ""))
	case atom.Iframe:
		c.block(embed(attr(n, "src"), attr(n, "title")))
	case atom.Video, atom.Audio:
		src := attr(n, "src")
		if s := byTag(n, atom.Source); src == "" && s != nil {
			src = attr(s, "src")
		}
		c.block(link(src, src, ""))
	case atom.Figure:
		c.figure(n)
	case atom.Table:
		c.block(table(n))
	case atom.Details:
		c.block(aside("TOGGLE", plainText(byTag(n, atom.Summary)), withoutTag(n, atom.Summary)))
	case atom.Div, atom.Section, atom.Article, atom.Main, atom.Header, atom.Footer, atom.Center, atom.Aside, atom.Nav,
		atom.Dl, atom.Dt, atom.Dd, atom.Address:
		c.flush()
		c.children(kids(n))
	default:
		c.line.WriteString(inlineNode(n))
	}
}

// card handles the blocks Ghost and WordPress write in their own shapes.
func (c *converter) card(n *html.Node) bool {
	switch {
	case hasClass(n, "kg-callout-card"):
		c.block(aside("NOTE", "", func(x *converter) {
			if t := byClass(n, "kg-callout-text"); t != nil {
				x.children(kids(t))
			}
		}))
	case hasClass(n, "kg-toggle-card"):
		c.block(aside("TOGGLE", plainText(byClass(n, "kg-toggle-heading-text")), func(x *converter) {
			if t := byClass(n, "kg-toggle-content"); t != nil {
				x.children(kids(t))
			}
		}))
	case hasClass(n, "kg-product-card"):
		stars := 0
		for x := range n.Descendants() {
			if hasClass(x, "kg-product-card-rating-active") {
				stars++
			}
		}
		title := plainText(byClass(n, "kg-product-card-title"))
		if stars > 0 && stars <= 5 {
			title += " " + strings.Repeat("★", stars) + strings.Repeat("☆", 5-stars)
		}
		c.block(aside("PRODUCT", title, func(x *converter) {
			x.block(picture(byTag(n, atom.Img), ""))
			if t := byClass(n, "kg-product-card-description"); t != nil {
				x.children(kids(t))
			}
			x.button(byClass(n, "kg-product-card-button"))
		}))
	case hasClass(n, "kg-header-card"):
		first := func(names ...string) *html.Node {
			for _, name := range names {
				if x := byClass(n, name); x != nil {
					return x
				}
			}
			return nil
		}
		c.block(aside("HEADER", plainText(first("kg-header-card-heading", "kg-header-card-header")), func(x *converter) {
			x.block(picture(byTag(n, atom.Img), ""))
			x.block(escape(plainText(first("kg-header-card-subheading", "kg-header-card-subheader"))))
			x.button(byClass(n, "kg-header-card-button"))
		}))
	case hasClass(n, "kg-button-card"), hasClass(n, "wp-block-button"):
		if a := byTag(n, atom.A); a != nil {
			c.block(link(plainText(a), attr(a, "href"), "button"))
		}
	case hasClass(n, "kg-bookmark-card"):
		if a := byTag(n, atom.A); a != nil {
			about := plainText(byClass(n, "kg-bookmark-description"))
			c.block(link(plainText(byClass(n, "kg-bookmark-title")), attr(a, "href"), strings.TrimSuffix("bookmark: "+about, ": ")))
		}
	case hasClass(n, "kg-gallery-card"), hasClass(n, "wp-block-gallery"), hasClass(n, "gallery"):
		var pics []string
		for x := range n.Descendants() {
			if x.DataAtom == atom.Img {
				if p := picture(x, ""); p != "" {
					pics = append(pics, p)
				}
			}
		}
		c.block(strings.Join(pics, "\n"))
	default:
		return false
	}
	return true
}

// button adds a, if there is one, as a button.
func (c *converter) button(a *html.Node) {
	if a != nil {
		c.block(link(plainText(a), attr(a, "href"), "button"))
	}
}

func (c *converter) figure(n *html.Node) {
	caption := plainText(byTag(n, atom.Figcaption))
	if f := byTag(n, atom.Iframe); f != nil {
		c.block(embed(attr(f, "src"), caption))
		return
	}
	if p := byTag(n, atom.Pre); p != nil {
		c.block(code(p))
		return
	}
	if t := byTag(n, atom.Table); t != nil {
		c.block(table(t))
		return
	}
	img := byTag(n, atom.Img)
	if img == nil {
		c.children(kids(n))
		return
	}
	if caption == "" { // WordPress puts the caption beside the picture
		var rest []string
		for x := range n.ChildNodes() {
			if x.Type == html.TextNode {
				rest = append(rest, x.Data)
			}
		}
		caption = strings.Join(strings.Fields(strings.Join(rest, " ")), " ")
	}
	c.block(picture(img, caption))
}

func onlyPicture(p *html.Node) *html.Node {
	if plainText(p) != "" {
		return nil
	}
	return byTag(p, atom.Img)
}

func withoutTag(n *html.Node, tag atom.Atom) func(*converter) {
	return func(c *converter) {
		for x := range n.ChildNodes() {
			if x.DataAtom != tag {
				c.node(x)
			}
		}
		c.flush()
	}
}

func aside(kind, title string, fill func(*converter)) string {
	var c converter
	fill(&c)
	c.flush()
	body := strings.Join(c.out, "\n\n")
	if body == "" && title == "" {
		return ""
	}
	return strings.TrimRight(quote(strings.TrimSpace("[!"+kind+"] "+title)+"\n"+body), "> \n")
}

func quote(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	return strings.Join(lines, "\n")
}

// list writes one flat list: posts here have no lists inside lists.
func list(n *html.Node) string {
	var items []string
	var walk func(*html.Node)
	walk = func(l *html.Node) {
		for li := range l.ChildNodes() {
			if li.DataAtom != atom.Li {
				continue
			}
			var c converter
			var nested []*html.Node
			for x := range li.ChildNodes() {
				if x.DataAtom == atom.Ul || x.DataAtom == atom.Ol {
					nested = append(nested, x)
				} else {
					c.node(x)
				}
			}
			c.flush()
			if text := strings.Join(c.out, " "); text != "" {
				items = append(items, oneLine(text))
			}
			for _, x := range nested {
				walk(x)
			}
		}
	}
	walk(n)
	for i := range items {
		if n.DataAtom == atom.Ol {
			items[i] = strconv.Itoa(i+1) + ". " + items[i]
		} else {
			items[i] = "- " + items[i]
		}
	}
	return strings.Join(items, "\n")
}

var languageRe = regexp.MustCompile(`(?:language|lang)-([A-Za-z0-9+#._-]+)`)

func code(pre *html.Node) string {
	var b strings.Builder
	class := attr(pre, "class")
	for x := range pre.Descendants() {
		switch {
		case x.Type == html.TextNode:
			b.WriteString(x.Data)
		case x.DataAtom == atom.Br:
			b.WriteByte('\n')
		case x.DataAtom == atom.Code:
			class += " " + attr(x, "class")
		}
	}
	lang := ""
	if m := languageRe.FindStringSubmatch(class); m != nil {
		lang = m[1]
	}
	text := strings.Trim(b.String(), "\n")
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return fence + lang + "\n" + text + "\n" + fence
}

func table(n *html.Node) string {
	var rows []string
	width := 0
	for tr := range n.Descendants() {
		if tr.DataAtom != atom.Tr {
			continue
		}
		var cells []string
		for td := range tr.ChildNodes() {
			if td.DataAtom == atom.Td || td.DataAtom == atom.Th {
				cells = append(cells, strings.ReplaceAll(oneLine(inlineOf(td)), "|", `\|`))
			}
		}
		if len(cells) == 0 {
			continue
		}
		if width == 0 {
			width = len(cells)
		}
		for len(cells) < width {
			cells = append(cells, "")
		}
		rows = append(rows, "| "+strings.Join(cells[:width], " | ")+" |")
		if len(rows) == 1 {
			rows = append(rows, "|"+strings.Repeat(" --- |", width))
		}
	}
	return strings.Join(rows, "\n")
}

// webAddress keeps only addresses a reader can follow.
func webAddress(s string) string {
	if strings.HasPrefix(s, "//") {
		s = "https:" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https", "mailto":
	case "":
		if !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "#") {
			return ""
		}
	default:
		return ""
	}
	return strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29", "<", "%3C", ">", "%3E", "\n", "", "\t", "").Replace(s)
}

func quoted(title string) string {
	if title == "" {
		return ""
	}
	return ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(oneLine(title)) + `"`
}

func link(text, href, title string) string {
	if href = webAddress(href); href == "" {
		return escape(text)
	}
	if text = oneLine(text); text == "" {
		text = href
	}
	return "[" + escape(text) + "](" + href + quoted(title) + ")"
}

func picture(img *html.Node, caption string) string {
	src := webAddress(attr(img, "src"))
	if src == "" {
		return ""
	}
	// The blog loads pictures over https only.
	if rest, ok := strings.CutPrefix(src, "http://"); ok {
		src = "https://" + rest
	}
	return "![" + escape(oneLine(attr(img, "alt"))) + "](" + src + quoted(caption) + ")"
}

var (
	youtubeRe = regexp.MustCompile(`^https?://(?:www\.)?youtube(?:-nocookie)?\.com/embed/([A-Za-z0-9_-]+)`)
	vimeoRe   = regexp.MustCompile(`^https?://player\.vimeo\.com/video/(\d+)`)
	spotifyRe = regexp.MustCompile(`^https?://open\.spotify\.com/embed/([a-z]+/[A-Za-z0-9]+)`)
)

// embed names the page a player belongs to; the blog builds the player again.
func embed(src, title string) string {
	if strings.HasPrefix(src, "//") {
		src = "https:" + src
	}
	page := src
	if m := youtubeRe.FindStringSubmatch(src); m != nil {
		page = "https://www.youtube.com/watch?v=" + m[1]
	} else if m := vimeoRe.FindStringSubmatch(src); m != nil {
		page = "https://vimeo.com/" + m[1]
	} else if m := spotifyRe.FindStringSubmatch(src); m != nil {
		page = "https://open.spotify.com/" + m[1]
	} else {
		return link(title, src, "")
	}
	if title == "" {
		title = page
	}
	return link(title, page, "embed")
}

func inlineOf(n *html.Node) string {
	var b strings.Builder
	for x := range n.ChildNodes() {
		b.WriteString(inlineNode(x))
	}
	return b.String()
}

func inlineNode(n *html.Node) string {
	if n.Type == html.TextNode {
		return escape(n.Data)
	}
	if n.Type != html.ElementNode {
		return ""
	}
	wrap := func(mark string) string {
		text := inlineOf(n)
		core := strings.TrimSpace(text)
		if core == "" {
			return text
		}
		// Marks must touch the words, so spaces go outside them.
		lead, _, _ := strings.Cut(text, core)
		return lead + mark + core + mark + text[len(lead)+len(core):]
	}
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Svg:
		return ""
	case atom.Strong, atom.B:
		return wrap("**")
	case atom.Em, atom.I:
		return wrap("*")
	case atom.S, atom.Del, atom.Strike:
		return wrap("~~")
	case atom.Br:
		return "\\\n"
	case atom.Img:
		return picture(n, "")
	case atom.Iframe:
		return link(attr(n, "title"), attr(n, "src"), "")
	case atom.Code, atom.Kbd, atom.Tt:
		text := plainText(n)
		if text == "" {
			return ""
		}
		if strings.Contains(text, "`") {
			return "`` " + text + " ``"
		}
		return "`" + text + "`"
	case atom.A:
		href, text := webAddress(attr(n, "href")), oneLine(inlineOf(n))
		if href == "" || text == "" {
			return text
		}
		return "[" + text + "](" + href + quoted(attr(n, "title")) + ")"
	case atom.P, atom.Div, atom.Li:
		return " " + inlineOf(n) + " "
	}
	return inlineOf(n)
}

var (
	spaces  = regexp.MustCompile(`[ \t\r\f\v\x{00a0}]*\n[ \t\r\f\v\x{00a0}]*|[ \t\r\f\v\x{00a0}]+`)
	special = regexp.MustCompile("[\\\\`*_\\[\\]<~]|&(?:[a-zA-Z]+|#[0-9]+|#x[0-9a-fA-F]+);")
	// What would start a heading, list, quote or rule at the start of a line.
	leading = regexp.MustCompile(`^(#{1,6}(?:\s|$)|[-+](?:\s|$)|>|={2,}\s*$|-{2,}\s*$)`)
	number  = regexp.MustCompile(`^(\d{1,9})([.)])(\s|$)`)
)

func escape(s string) string {
	return special.ReplaceAllStringFunc(s, func(m string) string { return `\` + m })
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\\\n", " ")), " ")
}

// tidyText joins the source's own line breaks and keeps the ones that were asked for.
func tidyText(s string) string {
	var lines []string
	for _, l := range strings.Split(s, "\\\n") {
		l = strings.TrimSpace(spaces.ReplaceAllString(l, " "))
		if leading.MatchString(l) {
			l = `\` + l
		} else if m := number.FindStringSubmatch(l); m != nil {
			l = m[1] + `\` + l[len(m[1]):]
		}
		lines = append(lines, l)
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	return strings.Join(lines, "\\\n")
}
