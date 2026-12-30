package newsletter

import (
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
)

// openingWords is how much of a post an email shows before it leads to the blog.
const openingWords = 80

// opening is the start of a post from ownedblog.RenderMail, and whether anything
// was left out. It holds only running text: headings and pictures before the
// first words are passed over, and it ends at the first thing after them that is
// not text. What the writer meant only for emails stays, wherever it is. So do
// the marks around parts for some readers; words in those are not counted,
// because not everybody gets them.
func opening(post string) (string, bool) {
	nodes, err := xhtml.ParseFragment(strings.NewReader(post), &xhtml.Node{Type: xhtml.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return post, false // reading from memory does not fail
	}
	var b strings.Builder
	left, parts, inMail, cut := openingWords, 0, false, false
	for _, n := range nodes {
		if n.Type == xhtml.CommentNode {
			switch mark := "<!--" + n.Data + "-->"; {
			case mark == ownedblog.MailStart:
				inMail = true
			case mark == ownedblog.MailEnd:
				inMail = false
			case strings.HasPrefix(n.Data, "for "):
				parts++
			case n.Data == "/for":
				parts--
			}
		} else if n.Type == xhtml.ElementNode && !inMail {
			prose := n.DataAtom == atom.P || n.DataAtom == atom.Ul || n.DataAtom == atom.Ol || n.DataAtom == atom.Blockquote
			if left <= 0 || !prose {
				if cut = true; left < openingWords {
					left = 0
				}
				continue
			}
			withoutNotes(n)
			if parts == 0 && trim(n, &left) {
				cut = true
			}
		}
		_ = xhtml.Render(&b, n)
	}
	return b.String(), cut
}

// trim ends n after the words that are left, and reports whether it had more.
func trim(n *xhtml.Node, left *int) (cut bool) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch words := strings.Fields(c.Data); {
		case c.Type == xhtml.TextNode && len(words) == 0:
		case *left <= 0:
			n.RemoveChild(c)
			cut = true
		case c.Type != xhtml.TextNode:
			cut = trim(c, left) || cut
		case len(words) > *left:
			lead := c.Data[:len(c.Data)-len(strings.TrimLeft(c.Data, " \t\n"))]
			c.Data, cut = lead+strings.TrimRight(strings.Join(words[:*left], " "), ".,;:")+"…", true
			*left = 0
		default:
			*left -= len(words)
		}
		c = next
	}
	return cut
}

// withoutNotes drops the numbers of footnotes, which are not in the opening.
func withoutNotes(n *xhtml.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		note := false
		for _, a := range c.Attr {
			note = note || c.DataAtom == atom.Sup && a.Key == "id" && strings.HasPrefix(a.Val, "fnref")
		}
		if note {
			n.RemoveChild(c)
		} else {
			withoutNotes(c)
		}
		c = next
	}
}
