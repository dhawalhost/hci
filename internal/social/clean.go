package social

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
)

// maxHTML bounds what is kept of one item. A long article is read at its own address.
const maxHTML = 20000

var plainTags = map[string]string{"p": "p", "br": "br", "strong": "strong", "b": "strong", "em": "em", "i": "em", "code": "code", "pre": "pre", "blockquote": "blockquote",
	"ul": "ul", "ol": "ol", "li": "li", "h1": "h3", "h2": "h3", "h3": "h3", "h4": "h3", "h5": "h3", "h6": "h3", "del": "del", "s": "del"}

var hiddenTags = map[string]bool{"script": true, "style": true, "template": true, "iframe": true, "object": true, "svg": true, "math": true, "noscript": true, "textarea": true, "select": true, "title": true, "head": true}

// clean keeps the words and plain structure of somebody else's HTML. It writes new
// HTML from a short list, so nothing that is not on the list can get through.
func clean(in string) string {
	doc, err := xhtml.Parse(strings.NewReader(in))
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(*xhtml.Node, int)
	walk = func(n *xhtml.Node, depth int) {
		if b.Len() > maxHTML || depth > 60 {
			return
		}
		switch n.Type {
		case xhtml.TextNode:
			b.WriteString(html.EscapeString(n.Data))
			return
		case xhtml.ElementNode:
			if hiddenTags[n.Data] && n.Data != "head" {
				return
			}
		}
		open, shut := "", ""
		if n.Type == xhtml.ElementNode {
			if t := plainTags[n.Data]; t == "br" {
				open = "<br>"
			} else if t != "" {
				open, shut = "<"+t+">", "</"+t+">"
			} else if n.Data == "a" {
				for _, a := range n.Attr {
					if a.Key == "href" && a.Namespace == "" && webAddress(a.Val) {
						open, shut = `<a href="`+html.EscapeString(a.Val)+`" rel="nofollow noopener noreferrer" target="_blank">`, "</a>"
					}
				}
			}
		}
		b.WriteString(open)
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
		b.WriteString(shut)
	}
	walk(doc, 0)
	return strings.TrimSpace(b.String())
}

// words is HTML as one line of text.
func words(in string, max int) string {
	z := xhtml.NewTokenizer(strings.NewReader(in))
	var b strings.Builder
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return cut(strings.Join(strings.Fields(b.String()), " "), max)
		case xhtml.TextToken:
			b.Write(z.Text())
		default:
			b.WriteByte(' ')
		}
	}
}

func cut(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u202e' || r == '\u202d' { // could turn the line around
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}

func webAddress(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && len(s) <= 2000
}

var linkRe = regexp.MustCompile(`https?://[^\s<>"]+|@[A-Za-z0-9_.-]+@[A-Za-z0-9.:-]+[A-Za-z0-9]|#[\p{L}\p{N}_]+`)

// paragraphs turns typed text into HTML. Addresses become links, and so do the
// handles in people (handle to profile address).
func paragraphs(text string, people map[string]string) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if text == "" {
		return ""
	}
	var b strings.Builder
	for _, p := range regexp.MustCompile(`\n{2,}`).Split(text, -1) {
		b.WriteString("<p>")
		last := 0
		for _, m := range linkRe.FindAllStringIndex(p, -1) {
			word, to := p[m[0]:m[1]], ""
			switch word[0] {
			case '@':
				to = people[strings.ToLower(word[1:])]
			case 'h':
				word = strings.TrimRight(word, ".,;:!?)'")
				m[1] = m[0] + len(word)
				to = word
			}
			if to == "" || !webAddress(to) {
				continue
			}
			b.WriteString(lines(p[last:m[0]]) + `<a href="` + html.EscapeString(to) + `" rel="nofollow noopener">` + html.EscapeString(word) + "</a>")
			last = m[1]
		}
		b.WriteString(lines(p[last:]) + "</p>")
	}
	return b.String()
}

func lines(s string) string { return strings.ReplaceAll(html.EscapeString(s), "\n", "<br>") }
