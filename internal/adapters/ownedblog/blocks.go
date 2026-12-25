package ownedblog

import (
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/dhawalhost/hci/internal/content"
)

// The blocks a writer can add beyond plain Markdown. Each is written so that a
// place which does not know it still shows something sensible:
//
//	> [!NOTE] Title            a quote            callout (note, tip, important, warning, caution)
//	> [!TOGGLE] Question       a quote            opens and closes
//	> [!PRODUCT] Name ★★★★☆    a quote            a thing with its picture, rating and button
//	> [!HEADER] Title          a quote            a large opening, over its picture if it has one
//	> [!EMAIL]                 nothing            only in the emailed copy; {name} is the reader's
//	> [!MEMBERS]               nothing            only for readers who are signed in
//	> [!VISITORS]              nothing            only for readers who are not
//	> [!LABEL] Name, Name      nothing            only for readers with one of the labels
//	> [!PREVIEWEND]            nothing            where the part everybody can read ends
//	[Text](url "button")       a link             button
//	[Text](/subscribe "signup") nothing           sign-up form; ?label=x gives that label
//	[Title](url "bookmark: …") a link             link preview
//	[Title](url "embed")       a link             player from a known site
//	[Title](url "audio")       a link             player for our own sound; also "video"
//	[Title](url "file: PDF…")  a link             download, with its type and size
//	![alt](src "caption")      a picture          picture with a caption
//	![alt](src#wide)           a picture          picture wider than the text
//	several pictures together  the pictures       gallery

var markerRe = regexp.MustCompile(`^\[!([A-Za-z]+)\][ \t]*(.*?)[ \t]*$`)

var calloutNames = map[string]string{"note": "Note", "tip": "Tip", "important": "Important", "warning": "Warning", "caution": "Caution"}

var (
	kindAside  = ast.NewNodeKind("Aside")
	kindCard   = ast.NewNodeKind("LinkCard")
	kindFigure = ast.NewNodeKind("Figure")
)

// aside is a callout, or what its kind says: a toggle, a product, a header.
type aside struct {
	ast.BaseBlock
	kind, title string
	stars       int      // a product's rating out of five; 0: not rated
	picture     *picture // of a product or header
}

func (*aside) Kind() ast.NodeKind           { return kindAside }
func (n *aside) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// linkCard is a button, bookmark, embed or file made from a link on its own line.
type linkCard struct {
	ast.BaseBlock
	kind, href, label, about string
}

func (*linkCard) Kind() ast.NodeKind           { return kindCard }
func (n *linkCard) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

type picture struct{ src, alt, caption string }

// figure is one picture with a caption or extra width, or a gallery of several.
type figure struct {
	ast.BaseBlock
	pictures []picture
	wide     bool
}

func (*figure) Kind() ast.NodeKind           { return kindFigure }
func (n *figure) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// blocks turns the Markdown forms above into nodes. It runs after safeURLs.
type blocks struct{}

func (blocks) Transform(doc *ast.Document, r text.Reader, _ parser.Context) {
	src := r.Source()
	type swap struct{ old, new ast.Node }
	var swaps []swap
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch x := n.(type) {
		case *ast.Blockquote:
			if a := asideOf(x, src); a != nil {
				swaps = append(swaps, swap{x, a})
			}
		case *ast.Paragraph:
			if c := cardOf(x, src); c != nil {
				swaps = append(swaps, swap{x, c})
			} else if f := figureOf(x, src); f != nil {
				swaps = append(swaps, swap{x, f})
			}
		}
		return ast.WalkContinue, nil
	})
	for _, s := range swaps {
		if a, ok := s.new.(*aside); ok {
			for c := s.old.FirstChild(); c != nil; {
				next := c.NextSibling()
				a.AppendChild(a, c)
				c = next
			}
		}
		s.old.Parent().ReplaceChild(s.old.Parent(), s.old, s.new)
	}
}

func asideOf(q *ast.Blockquote, src []byte) *aside {
	p, ok := q.FirstChild().(*ast.Paragraph)
	if !ok || p.Lines().Len() == 0 {
		return nil
	}
	line := p.Lines().At(0)
	m := markerRe.FindStringSubmatch(strings.TrimRight(string(line.Value(src)), "\n"))
	if m == nil {
		return nil
	}
	a := &aside{kind: strings.ToLower(m[1]), title: m[2]}
	switch a.kind {
	case "toggle", "product", "header", "email", content.MarkMembers, content.MarkVisitors, content.MarkLabel:
	case content.MarkPreviewEnd:
		if q.Parent() == nil || q.Parent().Kind() != ast.KindDocument {
			return nil
		}
	default:
		if calloutNames[a.kind] == "" {
			return nil
		}
	}
	// The marker's line is the title: drop it from the text.
	for c := p.FirstChild(); c != nil; {
		next := c.NextSibling()
		t, isText := c.(*ast.Text)
		p.RemoveChild(p, c)
		if isText && (t.SoftLineBreak() || t.HardLineBreak()) {
			break
		}
		c = next
	}
	if p.ChildCount() == 0 {
		q.RemoveChild(q, p)
	}
	if a.kind == "product" || a.kind == "header" {
		a.picture = takePicture(q, src)
	}
	if m := starsRe.FindStringSubmatch(a.title); a.kind == "product" && m != nil && utf8.RuneCountInString(m[2]) <= 5 {
		a.title, a.stars = m[1], strings.Count(m[2], "★")
	}
	return a
}

var starsRe = regexp.MustCompile(`^(.*?)[ \t]*(★+☆*)$`)

// takePicture removes the first picture that stands alone in q, and returns it.
func takePicture(q ast.Node, src []byte) *picture {
	for c := q.FirstChild(); c != nil; c = c.NextSibling() {
		p, ok := c.(*ast.Paragraph)
		if !ok {
			continue
		}
		if i, ok := p.FirstChild().(*ast.Image); ok && i.NextSibling() == nil {
			q.RemoveChild(q, p)
			return &picture{src: strings.TrimSuffix(string(i.Destination), "#wide"), alt: words(i, src)}
		}
	}
	return nil
}

func cardOf(p *ast.Paragraph, src []byte) *linkCard {
	l, ok := p.FirstChild().(*ast.Link)
	if !ok || l.NextSibling() != nil {
		return nil
	}
	kind, about, _ := strings.Cut(string(l.Title), ":")
	switch kind {
	case "button", "embed", "signup", "audio", "video":
		if about != "" {
			return nil
		}
	case "bookmark", "file":
	default:
		return nil
	}
	return &linkCard{kind: kind, href: string(l.Destination), label: strings.TrimSpace(words(l, src)), about: strings.TrimSpace(about)}
}

func figureOf(p *ast.Paragraph, src []byte) *figure {
	f := &figure{}
	for c := p.FirstChild(); c != nil; c = c.NextSibling() {
		switch x := c.(type) {
		case *ast.Image:
			at, wide := strings.CutSuffix(string(x.Destination), "#wide")
			f.wide = f.wide || wide
			f.pictures = append(f.pictures, picture{src: at, alt: words(x, src), caption: string(x.Title)})
		case *ast.Text:
			if strings.TrimSpace(string(x.Segment.Value(src))) != "" {
				return nil
			}
		default:
			return nil
		}
	}
	if len(f.pictures) == 0 || len(f.pictures) == 1 && f.pictures[0].caption == "" && !f.wide {
		return nil // an ordinary picture
	}
	return f
}

// words is the plain text inside n.
func words(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch x := c.(type) {
		case *ast.Text:
			b.Write(util.UnescapePunctuations(x.Segment.Value(src)))
			if x.SoftLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(x.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// FrameSources are the only sites a post may show a player from. The blog's and
// the editor's security policies name exactly these.
const FrameSources = "https://www.youtube-nocookie.com https://player.vimeo.com https://open.spotify.com https://w.soundcloud.com https://codepen.io"

var (
	videoID   = regexp.MustCompile(`^[A-Za-z0-9_-]{6,20}$`)
	vimeoID   = regexp.MustCompile(`^/([0-9]{5,12})/?$`)
	spotifyAt = regexp.MustCompile(`^/(?:intl-[a-z]+/)?(track|album|playlist|episode|show)/([A-Za-z0-9]{10,40})/?$`)
	codepenAt = regexp.MustCompile(`^/([A-Za-z0-9_-]{1,60})/(?:pen|full|embed)/([A-Za-z0-9]{4,40})/?$`)
	soundAt   = regexp.MustCompile(`^/[A-Za-z0-9_-]+/(?:sets/)?[A-Za-z0-9_-]+/?$`)
)

// Player returns the address of a player for a page on a known site, and its
// shape: "video", "audio" or "code".
func Player(address string) (src, shape string, ok bool) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "", "", false
	}
	youtube := func(id string) (string, string, bool) {
		return "https://www.youtube-nocookie.com/embed/" + id, "video", videoID.MatchString(id)
	}
	switch strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u.Host), "www."), "m.") {
	case "youtube.com":
		if u.Path == "/watch" {
			return youtube(u.Query().Get("v"))
		}
		if id, found := strings.CutPrefix(u.Path, "/shorts/"); found {
			return youtube(strings.Trim(id, "/"))
		}
	case "youtu.be":
		return youtube(strings.Trim(u.Path, "/"))
	case "vimeo.com":
		if m := vimeoID.FindStringSubmatch(u.Path); m != nil {
			return "https://player.vimeo.com/video/" + m[1] + "?dnt=1", "video", true
		}
	case "open.spotify.com":
		if m := spotifyAt.FindStringSubmatch(u.Path); m != nil {
			return "https://open.spotify.com/embed/" + m[1] + "/" + m[2], "audio", true
		}
	case "soundcloud.com":
		if soundAt.MatchString(u.Path) {
			return "https://w.soundcloud.com/player/?url=" + url.QueryEscape("https://soundcloud.com"+u.Path), "audio", true
		}
	case "codepen.io":
		if m := codepenAt.FindStringSubmatch(u.Path); m != nil {
			return "https://codepen.io/" + m[1] + "/embed/" + m[2] + "?default-tab=result", "code", true
		}
	}
	return "", "", false
}

// blockRenderer writes the blocks for the blog, or for an email.
type blockRenderer struct{ mail bool }

func (b blockRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindAside, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch a := n.(*aside); a.kind {
		case "email":
		case content.MarkMembers, content.MarkVisitors, content.MarkLabel:
			if entering {
				_, _ = w.WriteString(partStart(a.kind, a.title) + "\n")
			} else {
				_, _ = w.WriteString(partEnd + "\n")
			}
			return ast.WalkContinue, nil
		case content.MarkPreviewEnd:
			if entering {
				_, _ = w.WriteString(previewEnd + "\n")
			}
			return ast.WalkSkipChildren, nil
		default:
			return renderAside(w, src, n, entering)
		}
		switch {
		case !b.mail:
			return ast.WalkSkipChildren, nil
		case entering:
			put(w, MailStart+"\n")
		default:
			put(w, MailEnd+"\n")
		}
		return ast.WalkContinue, nil
	})
	reg.Register(kindCard, renderCard)
	reg.Register(kindFigure, renderFigure)
	reg.Register(kindPartNote, renderPartNote)
}

// put writes markup, escaping every value.
func put(w util.BufWriter, format string, values ...string) {
	parts := strings.Split(format, "§")
	for i, p := range parts {
		_, _ = w.WriteString(p)
		if i < len(values) {
			_, _ = w.WriteString(html.EscapeString(values[i]))
		}
	}
}

func renderAside(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	a := n.(*aside)
	switch {
	case a.kind == "toggle" && entering:
		title := a.title
		if title == "" {
			title = "More"
		}
		put(w, "<details class=\"toggle\"><summary>§</summary>\n", title)
	case a.kind == "toggle":
		put(w, "</details>\n")
	case a.kind == "product" && entering:
		put(w, "<section class=\"product\">")
		renderPicture(w, a.picture, "picture")
		if a.title != "" {
			put(w, "<h3>§</h3>\n", a.title)
		}
		if a.stars > 0 {
			put(w, "<p class=\"stars\"><span role=\"img\" aria-label=\"§/5\">§</span></p>\n", strconv.Itoa(a.stars), strings.Repeat("★", a.stars)+strings.Repeat("☆", 5-a.stars))
		}
	case a.kind == "header" && entering:
		class := "opener wide"
		if a.picture != nil {
			class += " pictured"
		}
		put(w, "<section class=\"§\">", class)
		renderPicture(w, a.picture, "picture wide")
		put(w, "<div>")
		if a.title != "" {
			put(w, "<h2>§</h2>\n", a.title)
		}
	case a.kind == "header":
		put(w, "</div></section>\n")
	case a.kind == "product":
		put(w, "</section>\n")
	case entering:
		title := a.title
		if title == "" {
			title = calloutNames[a.kind]
		}
		put(w, "<aside class=\"callout callout-§\"><p class=\"label\">§</p>\n", a.kind, title)
	default:
		put(w, "</aside>\n")
	}
	return ast.WalkContinue, nil
}

func renderPicture(w util.BufWriter, p *picture, class string) {
	if p != nil {
		put(w, "<figure class=\"§\"><img src=\"§\" alt=\"§\"></figure>", class, string(util.URLEscape([]byte(p.src), true)), p.alt)
	}
}

func renderCard(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	c := n.(*linkCard)
	href := string(util.URLEscape([]byte(c.href), true))
	host := ""
	if u, err := url.Parse(c.href); err == nil {
		host = strings.TrimPrefix(u.Host, "www.")
	}
	switch c.kind {
	case "button":
		put(w, "<p class=\"action\"><a class=\"button\" href=\"§\">§</a></p>\n", href, c.label)
	case "signup":
		put(w, "<form class=\"signup\" method=\"post\" action=\"/subscribe\"><input type=\"email\" name=\"email\" placeholder=\"Your email\" aria-label=\"Your email\" required maxlength=\"254\" autocomplete=\"email\">")
		put(w, "<p class=\"visually-hidden\" aria-hidden=\"true\"><label>Leave this empty <input name=\"website\" tabindex=\"-1\" autocomplete=\"off\"></label></p>")
		if u, err := url.Parse(c.href); err == nil && u.Query().Get("label") != "" {
			put(w, "<input type=\"hidden\" name=\"label\" value=\"§\">", u.Query().Get("label"))
		}
		put(w, "<button>§</button></form>\n", c.label)
	case "bookmark":
		put(w, "<a class=\"bookmark\" href=\"§\"><strong>§</strong>", href, c.label)
		if c.about != "" {
			put(w, "<span>§</span>", c.about)
		}
		put(w, "<small>§</small></a>\n", host)
	case "audio", "video":
		if !strings.HasPrefix(c.href, "/files/") && !strings.HasPrefix(c.href, "https://") {
			put(w, "<p><a href=\"§\">§</a></p>\n", href, c.label)
			break
		}
		// Nothing is fetched until the reader presses play, except a video's first moments.
		put(w, "<figure class=\"media media-§\"><§ controls preload=\"§\" src=\"§\" aria-label=\"§\"></§>", c.kind, c.kind,
			map[string]string{"audio": "none", "video": "metadata"}[c.kind], href, c.label, c.kind)
		put(w, "<figcaption><a href=\"§\">§</a></figcaption></figure>\n", href, c.label)
	case "file":
		put(w, "<a class=\"bookmark download\" href=\"§\"><strong>§</strong>", href, c.label)
		if c.about != "" {
			put(w, "<small>§</small>", c.about)
		}
		put(w, "</a>\n")
	case "embed":
		src, shape, ok := Player(c.href)
		if !ok { // not a site we show players from: a link still works
			put(w, "<p><a href=\"§\">§</a></p>\n", href, c.label)
			break
		}
		put(w, "<figure class=\"embed embed-§\"><iframe src=\"§\" title=\"§\" loading=\"lazy\" allowfullscreen referrerpolicy=\"strict-origin-when-cross-origin\" sandbox=\"allow-scripts allow-same-origin allow-popups allow-presentation\"></iframe>", shape, src, c.label)
		put(w, "<figcaption><a href=\"§\">§</a></figcaption></figure>\n", href, c.label)
	}
	return ast.WalkSkipChildren, nil
}

func renderFigure(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	f := n.(*figure)
	class := "picture"
	if len(f.pictures) > 1 {
		class = "gallery"
	}
	if f.wide {
		class += " wide"
	}
	put(w, "<figure class=\"§\">", class)
	var captions []string
	for _, p := range f.pictures {
		put(w, "<img src=\"§\" alt=\"§\">", string(util.URLEscape([]byte(p.src), true)), p.alt)
		if p.caption != "" {
			captions = append(captions, p.caption)
		}
	}
	if len(captions) > 0 {
		put(w, "<figcaption>§</figcaption>", strings.Join(captions, " "))
	}
	put(w, "</figure>\n")
	return ast.WalkSkipChildren, nil
}

// MailStart and MailEnd surround text that only the emailed copy has. Writers
// cannot type them: raw HTML is always escaped.
const (
	MailStart = "<!--mail-->"
	MailEnd   = "<!--/mail-->"
)

var blogOnlyRe = regexp.MustCompile(`(?s)<iframe [^>]*></iframe>|<(?:audio|video) controls [^>]*></(?:audio|video)>|<form class="signup".*?</form>\n?`)

// Portable is a post's HTML for places that show no players and no forms, such
// as email and feed readers. The link beneath each player stays.
func Portable(post string) string { return Boxes(blogOnlyRe.ReplaceAllString(post, "")) }

// boxRe finds only what the renderer wrote: raw HTML in a post is always escaped.
var boxRe = regexp.MustCompile(`<input (?:checked="" )?disabled="" type="checkbox"[ /]*>`)

// Boxes draws the boxes of task lists as characters, for places that drop form fields.
func Boxes(post string) string {
	return boxRe.ReplaceAllStringFunc(post, func(tag string) string {
		if strings.Contains(tag, "checked") {
			return "☑"
		}
		return "☐"
	})
}

// Whole makes the addresses of uploaded pictures and files in HTML or Markdown
// complete, for places other than the blog.
func Whole(text, base string) string {
	if base = strings.TrimRight(base, "/"); base == "" {
		return text
	}
	return strings.NewReplacer("](/media/", "]("+base+"/media/", "](/files/", "]("+base+"/files/", `="/media/`, `="`+base+`/media/`, `="/files/`, `="`+base+`/files/`).Replace(text)
}

var (
	signupRe = regexp.MustCompile(`^\[[^\]]*\]\([^)]*"signup"\)$`)
	// innerSignupRe finds one inside a quote, such as a header.
	innerSignupRe = regexp.MustCompile(`(?m)^\[[^\]\n]*\]\([^)\n]*"signup"\)[ \t]*$\n?`)
	// showyRe is the first line of a block whose marker would look odd as text.
	showyRe = regexp.MustCompile(`(?i)^\[!(?:product|header)\][ \t]*(.*?)[ \t]*(★*☆*)[ \t]*(\n|$)`)
)

// Elsewhere is a document without what only the blog or its emails can use, or
// only some readers may see. It is what copies on other sites, and readers of the
// plain Markdown, get.
func Elsewhere(doc content.CanonicalDocument) content.CanonicalDocument {
	doc = doc.Copy()
	kept := make([]content.Block, 0, len(doc.Blocks))
	for _, b := range doc.Blocks {
		text := strings.TrimSpace(b.Text)
		if b.Type == "blockquote" && strings.HasPrefix(strings.ToUpper(text), "[!EMAIL]") || b.Type == "paragraph" && signupRe.MatchString(text) {
			continue
		}
		if b.Type == "blockquote" && showyRe.MatchString(text) {
			b.Text = showyRe.ReplaceAllStringFunc(innerSignupRe.ReplaceAllString(text, ""), func(line string) string {
				m := showyRe.FindStringSubmatch(line)
				if m[1] != "" {
					m[1] = "**" + m[1] + "**"
				}
				return strings.TrimSpace(m[1]+" "+m[2]) + m[3]
			})
			if b.Text = strings.TrimSpace(b.Text); b.Text == "" {
				continue
			}
		}
		kept = append(kept, b)
	}
	doc.Blocks = content.OwnNotes(kept, doc.Blocks)
	return doc
}
