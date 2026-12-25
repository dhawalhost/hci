package ownedblog

import (
	"encoding/hex"
	"html"
	"regexp"
	"slices"
	"strings"

	"github.com/dhawalhost/hci/internal/content"
)

// A post can hold parts for some readers only (see content.MarkMembers and the
// others). The renderer puts marks around them that a writer cannot type, since
// raw HTML is always escaped, and Resolve keeps what one reader may see.
const (
	partEnd    = "<!--/for-->"
	previewEnd = "<!--end of preview-->"
)

var partRe = regexp.MustCompile(`<!--for ([a-z0-9:, ]+)-->\n?|<!--/for-->\n?`)

// partStart opens a part. The names of labels are written as hex, so nothing in
// one can end the mark early.
func partStart(kind, names string) string {
	if kind != content.MarkLabel {
		return "<!--for " + kind + "-->"
	}
	var keys []string
	for _, n := range strings.Split(names, ",") {
		if n = strings.ToLower(strings.Join(strings.Fields(n), " ")); n != "" {
			keys = append(keys, content.AccessLabel+hex.EncodeToString([]byte(n)))
		}
	}
	if len(keys) == 0 {
		keys = []string{"nobody"} // a label was meant, but which is not said
	}
	return "<!--for " + strings.Join(keys, ",") + "-->"
}

// Opens reports whether a reader's keys fit a document's access list, or one
// part's. No keys: not signed in.
func Opens(access, keys []string) bool {
	if len(access) == 0 {
		return true
	}
	return slices.ContainsFunc(access, func(a string) bool {
		return slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(a, k) })
	})
}

func shows(mark string, keys []string) bool {
	mark = strings.TrimPrefix(mark, noteMark)
	if mark == content.MarkVisitors {
		return len(keys) == 0
	}
	var wanted []string
	for _, k := range strings.Split(mark, ",") {
		if name, ok := strings.CutPrefix(k, content.AccessLabel); ok {
			b, err := hex.DecodeString(name)
			if err != nil {
				continue
			}
			k = content.AccessLabel + string(b)
		}
		wanted = append(wanted, k)
	}
	return len(wanted) > 0 && Opens(wanted, keys)
}

// Resolve leaves only what a reader with these keys may see.
func Resolve(post string, keys []string) string {
	post = walkParts(post, func(mark string) (string, string, bool) { return "", "", shows(mark, keys) })
	return strings.ReplaceAll(post, noNotes, "")
}

// walkParts replaces each mark, and drops the parts that open says to.
func walkParts(post string, open func(mark string) (before, after string, show bool)) string {
	var b strings.Builder
	type part struct {
		after string
		show  bool
	}
	stack := []part{{show: true}}
	at := 0
	for _, m := range partRe.FindAllStringSubmatchIndex(post, -1) {
		now := stack[len(stack)-1]
		if now.show {
			b.WriteString(post[at:m[0]])
		}
		at = m[1]
		if m[2] < 0 { // an end
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
				if now.show {
					b.WriteString(now.after)
				}
			}
			continue
		}
		before, after, show := open(post[m[2]:m[3]])
		p := part{after, show && now.show}
		if p.show {
			b.WriteString(before)
		}
		stack = append(stack, p)
	}
	if stack[len(stack)-1].show {
		b.WriteString(post[at:])
	}
	return strings.ReplaceAll(b.String(), previewEnd+"\n", "")
}

// Split cuts a marked post where its public part ends. Without such a place, a
// post that is not for everybody has no public part.
func Split(post string, access []string) (lead, rest string) {
	if len(access) == 0 {
		return strings.ReplaceAll(post, previewEnd+"\n", ""), ""
	}
	lead, rest, found := strings.Cut(post, previewEnd+"\n")
	if !found {
		return "", post
	}
	return lead, strings.ReplaceAll(rest, previewEnd+"\n", "")
}

// Marked renders a post with the marks still in it, for Split and Resolve.
func Marked(doc content.CanonicalDocument) string { return convert(markdown, toMarkdown(doc)) }

// RenderAs is the post as a reader with these keys gets it.
func RenderAs(doc content.CanonicalDocument, keys []string) string {
	lead, rest := Split(Marked(doc), doc.Metadata.Access)
	if !Opens(doc.Metadata.Access, keys) {
		rest = ""
	}
	return Resolve(lead, keys) + Resolve(rest, keys)
}

// showAll is the writer's view: every part, with a note of who gets it.
func showAll(post string, limited bool) string {
	note := func(words string) string { return `<p class="onlyfor">` + html.EscapeString(words) + "</p>\n" }
	if limited {
		post = strings.Replace(post, previewEnd+"\n", `<p class="onlyfor cut">Everybody can read up to here</p>`+"\n", 1)
	}
	return walkParts(post, func(mark string) (string, string, bool) {
		if strings.HasPrefix(mark, noteMark) {
			return "", "", true // the text that mentions it has the words
		}
		words := "Only for people who are not signed in"
		if mark == content.MarkMembers {
			words = "Only for members"
		} else if mark != content.MarkVisitors {
			var names []string
			for _, k := range strings.Split(mark, ",") {
				if b, err := hex.DecodeString(strings.TrimPrefix(k, content.AccessLabel)); err == nil {
					names = append(names, string(b))
				}
			}
			if words = "Only for members with the label " + strings.Join(names, " or "); len(names) == 0 {
				words = "For nobody: write the name of a label after [!LABEL]"
			}
		}
		return `<div class="only">` + "\n" + note(words), "</div>\n", true
	})
}
