package ownedblog

import (
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/dhawalhost/hci/internal/content"
)

// Footnotes are printed at the end of a post, away from the text that mentions
// them. One that is mentioned only in a part for some readers must be for those
// readers too, so it gets the same marks as that part.

// noteMark begins the mark around a footnote, noNotes is a list left empty.
const (
	noteMark = "note "
	noNotes  = "<div class=\"footnotes\" role=\"doc-endnotes\">\n<hr>\n<ol>\n</ol>\n</div>\n"
)

var kindPartNote = ast.NewNodeKind("PartNote")

// partNote is a footnote for some readers. Its parts go from the outside in.
type partNote struct {
	ast.BaseBlock
	parts []*aside
}

func (*partNote) Kind() ast.NodeKind           { return kindPartNote }
func (n *partNote) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// partNotes runs after blocks, which finds the parts.
type partNotes struct{ mail bool }

func (p partNotes) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	list, ok := doc.LastChild().(*extast.FootnoteList)
	if !ok {
		return
	}
	type mention struct {
		note, in int // in: the footnote that mentions it, or 0
		parts    []*aside
	}
	var mentions []mention
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		link, ok := n.(*extast.FootnoteLink)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}
		m := mention{note: link.Index}
		for up := n.Parent(); up != nil; up = up.Parent() {
			switch x := up.(type) {
			case *extast.Footnote:
				m.in = x.Index
			case *aside:
				switch x.kind {
				case "email", content.MarkMembers, content.MarkVisitors, content.MarkLabel:
					m.parts = append([]*aside{x}, m.parts...)
				case content.MarkPreviewEnd: // never printed
					return ast.WalkContinue, nil
				}
			}
		}
		mentions = append(mentions, m)
		return ast.WalkContinue, nil
	})
	// A mention that everybody sees makes the footnote for everybody.
	parts := map[int][]*aside{}
	for again := true; again; {
		again = false
		for _, m := range mentions {
			if m.in > 0 {
				of, known := parts[m.in]
				if !known {
					continue
				}
				m.parts = of
			}
			if now, known := parts[m.note]; !known || len(now) > 0 && len(m.parts) == 0 {
				parts[m.note], again = m.parts, true
			}
		}
	}
	some := false
	for n := list.FirstChild(); n != nil; {
		next := n.NextSibling()
		of, known := parts[n.(*extast.Footnote).Index]
		if !known || !p.mail && hasEmail(of) {
			list.RemoveChild(list, n)
			some = true
		} else if len(of) > 0 {
			w := &partNote{parts: of}
			list.ReplaceChild(list, n, w)
			w.AppendChild(w, n)
			some = true
		}
		n = next
	}
	if list.ChildCount() == 0 {
		doc.RemoveChild(doc, list)
		return
	}
	if !some {
		return
	}
	// With one left out, the others keep the number the text has.
	for n := list.FirstChild(); n != nil; n = n.NextSibling() {
		f := n
		if n.Kind() == kindPartNote {
			f = n.FirstChild()
		}
		f.SetAttributeString("value", []byte(strconv.Itoa(f.(*extast.Footnote).Index)))
	}
}

func hasEmail(parts []*aside) bool {
	for _, a := range parts {
		if a.kind == "email" {
			return true
		}
	}
	return false
}

func renderPartNote(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	parts := n.(*partNote).parts
	for i := range parts {
		if entering {
			if a := parts[i]; a.kind == "email" {
				put(w, MailStart+"\n")
			} else {
				put(w, strings.Replace(partStart(a.kind, a.title), "<!--for ", "<!--for "+noteMark, 1)+"\n")
			}
		} else if parts[len(parts)-1-i].kind == "email" {
			put(w, MailEnd+"\n")
		} else {
			put(w, partEnd+"\n")
		}
	}
	return ast.WalkContinue, nil
}

var _ renderer.NodeRendererFunc = renderPartNote
