package newsletter

import (
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
)

// ClipAt is about where Gmail stops showing an email and offers a link instead.
const ClipAt = 102 << 10

// Site is the blog an email comes from.
type Site struct {
	Base  string // address without a slash at the end
	Title string
}

func (s Site) at(path string, kv ...string) string {
	q := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return strings.TrimRight(s.Base, "/") + path
}

// Letter is what one email says, before it is addressed to anyone.
type Letter struct {
	Subject, Title, Description string
	Cover                       string   // picture address
	HTML                        string   // from ownedblog.RenderMail
	URL                         string   // the post on the blog; empty: only in the email
	Issue                       string   // whose feedback links to show; empty: none
	Access                      []string // who gets all of it, as in the post; empty: everybody
}

// Draft is a letter in a newsletter's design, ready to be addressed. Making it
// is the costly part, so it is done once for everybody.
type Draft struct {
	site   Site
	news   Newsletter
	letter Letter
	body   string // styled
	lede   string // the summary, when only the opening is sent
	more   string // the button that leads to the rest; empty: all of it is here
}

// Compose puts a letter in a newsletter's design. A post that is on the blog is
// cut to its opening, so that it is read there, unless the newsletter says
// otherwise. One that is only an email is always whole.
func Compose(site Site, n Newsletter, l Letter) Draft {
	d := Draft{site: site, news: n, letter: l}
	if l.URL != "" && !n.Design.Whole {
		start, cut := opening(l.HTML)
		l.HTML = start
		if about := oneLine(l.Description); about != "" && !strings.HasPrefix(oneLine(plainText(start)), about) {
			d.lede = `<p style="margin:0 0 18px;color:#444444;font-size:19px;line-height:1.5">` + html.EscapeString(about) + `</p>`
		}
		words := "Continue reading"
		if !cut {
			words = "Read it on the blog"
		}
		d.more = styled(`<p><a class="button" href="`+html.EscapeString(l.URL)+`">`+words+`</a></p>`, site, n.Design)
	}
	d.body = styled(l.HTML, site, n.Design)
	return d
}

var (
	mailPart = regexp.MustCompile(`(?s)` + ownedblog.MailStart + `(.*?)` + ownedblog.MailEnd)
	nameHere = regexp.MustCompile(`\{name(?:,\s*(?:"|&quot;|&#34;|“|”)([^"{}&<>“”]{0,60})(?:"|&quot;|&#34;|“|”))?\s*\}`)
)

// named fills in the reader's name, or the words given for when it is not known.
func named(s, name string) string {
	return nameHere.ReplaceAllStringFunc(s, func(m string) string {
		if name != "" {
			return name
		}
		if other := nameHere.FindStringSubmatch(m)[1]; other != "" {
			return other
		}
		return "there"
	})
}

func personal(body, name string) string {
	return mailPart.ReplaceAllStringFunc(body, func(part string) string {
		return named(mailPart.FindStringSubmatch(part)[1], html.EscapeString(name))
	})
}

// Sample addresses the letter to the owner, as a member who may read all of it.
func (d Draft) Sample(to, name, token string) Message {
	return d.For(to, name, token, append([]string{content.AccessMembers}, d.letter.Access...))
}

// For addresses the letter to one reader. keys are what they can open (the
// reader_keys of the database); whoever gets a newsletter is a member.
func (d Draft) For(to, name, token string, keys []string) Message {
	esc := html.EscapeString
	n, l := d.news, d.letter
	name = oneLine(name)
	leave := d.site.at("/unsubscribe", "token", token, "letter", strconv.FormatInt(n.ID, 10))
	choose := d.site.at("/email", "token", token)
	link := func(to, text string) string {
		return `<a href="` + esc(to) + `" style="color:` + n.Design.accent() + `">` + esc(text) + `</a>`
	}
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><meta name="color-scheme" content="light"></head>` +
		`<body style="margin:0;background:#ffffff"><div style="max-width:600px;margin:0 auto;padding:24px 20px;color:#1c1c1c;font:17px/1.6 ` + n.Design.font() + `">`)
	if n.Design.Header != "" {
		b.WriteString(`<p style="margin:0 0 20px"><img src="` + esc(d.site.at(n.Design.Header)) + `" alt="` + esc(d.site.Title) + `" style="display:block;max-width:100%;height:auto"></p>`)
	}
	if !n.Design.HideName {
		b.WriteString(`<p style="margin:0 0 20px;color:#666666;font-size:14px">` + esc(d.site.Title))
		if !n.Main {
			b.WriteString(`: ` + esc(n.Name))
		}
		b.WriteString(`</p>`)
	}
	if l.Title != "" {
		title := esc(l.Title)
		if l.URL != "" {
			title = `<a href="` + esc(l.URL) + `" style="color:#1c1c1c;text-decoration:none">` + title + `</a>`
		}
		b.WriteString(`<h1 style="margin:0 0 12px;font-size:30px;line-height:1.2">` + title + `</h1>`)
	}
	if n.Design.Cover && l.Cover != "" {
		b.WriteString(`<p style="margin:0 0 20px"><img src="` + esc(absolute(l.Cover, d.site)) + `" alt="" style="display:block;width:100%;height:auto"></p>`)
	}
	body, rest := ownedblog.Split(d.body, l.Access)
	if ownedblog.Opens(l.Access, keys) {
		body += rest
	} else {
		body += `<p style="margin:0 0 18px"><strong>` + content.RestNote(l.Access) + `</strong></p>`
	}
	body = d.lede + personal(ownedblog.Resolve(body, keys), name) + d.more
	b.WriteString(body)
	b.WriteString(`<hr style="margin:32px 0 16px;border:0;border-top:1px solid #dddddd"><div style="color:#666666;font-size:14px">`)
	if l.Issue != "" && !n.Design.NoFeedback {
		b.WriteString(`<p style="margin:0 0 12px">` + link(d.site.at("/feedback", "token", token, "post", l.Issue, "more", "1"), "More like this") + ` &nbsp; ` +
			link(d.site.at("/feedback", "token", token, "post", l.Issue, "more", "0"), "Less like this") + `</p>`)
	}
	if n.Design.Footer != "" {
		b.WriteString(`<p style="margin:0 0 12px">` + strings.ReplaceAll(esc(strings.ReplaceAll(n.Design.Footer, "\r\n", "\n")), "\n", "<br>") + `</p>`)
	}
	b.WriteString(`<p style="margin:0">You get this because you subscribed to ` + esc(d.site.Title) + `. ` + link(choose, "Change what you get") + ` or ` +
		link(leave, "unsubscribe") + `.</p></div></div></body></html>`)

	var t strings.Builder
	if l.Title != "" {
		t.WriteString(l.Title + "\n\n")
	}
	if l.URL != "" && d.more == "" {
		t.WriteString("Read it on the blog: " + l.URL + "\n\n")
	}
	t.WriteString(plainText(body) + "\n")
	if n.Design.Footer != "" {
		t.WriteString("\n" + n.Design.Footer + "\n")
	}
	t.WriteString("\nChange what you get: " + choose + "\nUnsubscribe: " + leave + "\n")
	return Message{To: to, FromName: n.FromName, ReplyTo: n.ReplyTo, Subject: named(l.Subject, name), Text: t.String(), HTML: b.String(), Unsubscribe: leave}
}

func absolute(address string, s Site) string {
	if strings.HasPrefix(address, "/") && !strings.HasPrefix(address, "//") {
		return strings.TrimRight(s.Base, "/") + address
	}
	return address
}

// Mail programs drop stylesheets, so each element carries its own look.
var looks = map[atom.Atom]string{
	atom.P: "margin:0 0 18px", atom.H1: "margin:28px 0 10px;font-size:26px;line-height:1.25", atom.H2: "margin:28px 0 10px;font-size:23px;line-height:1.3",
	atom.H3: "margin:24px 0 8px;font-size:19px;line-height:1.35", atom.Ul: "margin:0 0 18px;padding-left:24px", atom.Ol: "margin:0 0 18px;padding-left:24px",
	atom.Li: "margin:0 0 6px", atom.Blockquote: "margin:0 0 18px;padding-left:16px;border-left:3px solid #cccccc;color:#444444",
	atom.Img: "max-width:100%;height:auto", atom.Figure: "margin:0 0 18px", atom.Figcaption: "margin-top:6px;color:#666666;font-size:14px",
	atom.Pre:  "margin:0 0 18px;padding:14px;background:#f4f4f4;font:14px/1.5 Menlo,Consolas,monospace;white-space:pre-wrap;word-wrap:break-word",
	atom.Hr:   "margin:28px 0;border:0;border-top:1px solid #dddddd",
	atom.Code: "font-family:Menlo,Consolas,monospace;font-size:.9em", atom.Table: "margin:0 0 18px;border-collapse:collapse",
	atom.Td: "padding:6px 10px;border:1px solid #dddddd", atom.Th: "padding:6px 10px;border:1px solid #dddddd;text-align:left",
}

func styled(body string, site Site, d Design) string {
	nodes, err := xhtml.ParseFragment(strings.NewReader(body), &xhtml.Node{Type: xhtml.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return body // reading from memory does not fail
	}
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			class, kept := "", n.Attr[:0]
			for _, a := range n.Attr {
				switch a.Key {
				case "class":
					class = " " + a.Val + " "
				case "href", "src":
					a.Val = absolute(a.Val, site)
					kept = append(kept, a)
				case "alt", "start", "value", "colspan", "rowspan", "checked", "type", "disabled":
					kept = append(kept, a)
				}
			}
			is := func(c string) bool { return strings.Contains(class, " "+c+" ") }
			look := looks[n.DataAtom]
			switch {
			case is("button"):
				look = "display:inline-block;padding:10px 20px;border-radius:6px;background:" + d.accent() + ";color:#ffffff;text-decoration:none"
			case is("bookmark"):
				look = "display:block;margin:0 0 18px;padding:14px 16px;border:1px solid #dddddd;border-radius:6px;color:#1c1c1c;text-decoration:none"
			case is("callout"):
				n.Data, n.DataAtom = "div", atom.Div
				look = "margin:0 0 18px;padding:14px 16px 1px;background:#f4f4f4;border-radius:6px"
			case is("product"):
				look = "margin:0 0 18px;padding:14px 16px 1px;border:1px solid #dddddd;border-radius:6px"
			case is("opener"):
				look = "margin:0 0 18px;padding:20px 16px 4px;background:#f4f4f4;border-radius:6px;text-align:center"
			case is("stars"):
				look = "margin:0 0 10px;letter-spacing:2px;color:" + d.accent()
			case is("label"):
				look = "margin:0 0 6px;font-weight:bold"
			case n.DataAtom == atom.Details: // many mail programs cannot open it, so it is open
				n.Data, n.DataAtom = "div", atom.Div
			case n.DataAtom == atom.Summary:
				n.Data, n.DataAtom, look = "p", atom.P, "margin:0 0 6px;font-weight:bold"
			case n.DataAtom == atom.Li && n.FirstChild != nil && (strings.HasPrefix(n.FirstChild.Data, "☐") || strings.HasPrefix(n.FirstChild.Data, "☑")):
				look = "margin:0 0 6px;list-style:none"
			case n.DataAtom == atom.A:
				look = "color:" + d.accent()
			case n.DataAtom == atom.Code && n.Parent != nil && n.Parent.DataAtom == atom.Pre:
				look = "font:inherit"
			case (n.DataAtom == atom.Strong || n.DataAtom == atom.Span || n.DataAtom == atom.Small) && n.Parent != nil && n.Parent.DataAtom == atom.A:
				look = "display:block"
			}
			if n.Attr = kept; look != "" {
				n.Attr = append(n.Attr, xhtml.Attribute{Key: "style", Val: look})
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	var b strings.Builder
	for _, n := range nodes {
		walk(n)
		_ = xhtml.Render(&b, n)
	}
	return b.String()
}

var gaps = regexp.MustCompile(`\n{3,}`)

// plainText is an email's text for programs that show no HTML.
func plainText(body string) string {
	nodes, err := xhtml.ParseFragment(strings.NewReader(body), &xhtml.Node{Type: xhtml.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(n *xhtml.Node, pre bool)
	walk = func(n *xhtml.Node, pre bool) {
		if n.Type == xhtml.TextNode {
			if pre {
				b.WriteString(n.Data)
			} else if s := strings.Join(strings.Fields(n.Data), " "); s != "" {
				if strings.TrimLeft(n.Data, " \n\t") != n.Data {
					b.WriteByte(' ')
				}
				b.WriteString(s)
				if strings.TrimRight(n.Data, " \n\t") != n.Data {
					b.WriteByte(' ')
				}
			}
			return
		}
		if n.DataAtom == atom.Li {
			b.WriteString("- ")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, pre || n.DataAtom == atom.Pre)
		}
		switch n.DataAtom {
		case atom.A:
			for _, a := range n.Attr {
				if a.Key == "href" {
					b.WriteString(" (" + a.Val + ")")
				}
			}
		case atom.Li, atom.Br, atom.Tr:
			b.WriteByte('\n')
		case atom.P, atom.H1, atom.H2, atom.H3, atom.H4, atom.Pre, atom.Ul, atom.Ol, atom.Div, atom.Figure, atom.Blockquote:
			b.WriteString("\n\n")
		}
	}
	for _, n := range nodes {
		walk(n, false)
	}
	lines := strings.Split(b.String(), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
		if !strings.HasPrefix(lines[i], "  ") { // two or more are a program's indent
			lines[i] = strings.TrimSpace(lines[i])
		}
	}
	return strings.TrimSpace(gaps.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// tooLight reports whether a colour on white falls below 4.5 to 1 (WCAG 2).
func tooLight(hex string) bool {
	n, _ := strconv.ParseUint(hex[1:], 16, 32)
	part := func(shift uint) float64 {
		c := float64(n>>shift&0xff) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 1.05/(0.2126*part(16)+0.7152*part(8)+0.0722*part(0)+0.05) < 4.5
}
