package content

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Who may read all of a document is a list of keys: AccessMembers is anyone
// signed in, AccessLabel plus a name is whoever the owner gave that label. One
// that fits is enough. An empty list is everybody.
const (
	AccessMembers = "members"
	AccessLabel   = "label:"
)

const maxAccess = 20

// accessKeys tidies a list of keys. ok is false if one makes no sense: guessing
// could show a post to people it is not for.
func accessKeys(in []string) (out []string, ok bool) {
	for _, k := range in {
		k = strings.Join(strings.Fields(k), " ")
		if strings.EqualFold(k, AccessMembers) {
			return []string{AccessMembers}, true // whoever has a label is a member too
		}
		if len(k) <= len(AccessLabel) || !strings.EqualFold(k[:len(AccessLabel)], AccessLabel) {
			return nil, false
		}
		name := strings.TrimSpace(k[len(AccessLabel):])
		if name == "" || utf8.RuneCountInString(name) > 60 || strings.ContainsAny(name, ",\x00") {
			return nil, false
		}
		if k = AccessLabel + name; !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, k) }) {
			out = append(out, k)
		}
	}
	return out, len(out) <= maxAccess
}

func validAccess(keys []string) error {
	tidy, ok := accessKeys(keys)
	if !ok || !slices.Equal(tidy, keys) {
		return fmt.Errorf("must hold %q, or %q with a name", AccessMembers, AccessLabel)
	}
	return nil
}

// readAccess reads the frontmatter's access: a word, or a list of them.
func readAccess(v any) ([]string, bool) {
	switch t := v.(type) {
	case nil:
		return nil, true
	case string:
		if s := strings.TrimSpace(t); s == "" || strings.EqualFold(s, "public") {
			return nil, true
		}
		return accessKeys([]string{t})
	case []any:
		var keys []string
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, false
			}
			keys = append(keys, s)
		}
		return accessKeys(keys)
	}
	return nil, false
}

// Marks that begin a quote and say who it is for. MarkPreviewEnd stands alone:
// when a document is not for everybody, everybody sees what comes before it.
const (
	MarkMembers    = "members"
	MarkVisitors   = "visitors"
	MarkLabel      = "label"
	MarkPreviewEnd = "previewend"
)

var (
	markRe = regexp.MustCompile(`(?i)^\[!(members|visitors|label|previewend)\]`)
	// innerMarkRe finds one inside another block, such as a list or a quote.
	innerMarkRe = regexp.MustCompile(`(?im)^[>\s\d.)*+-]*>\s*\[!(members|visitors|label|previewend)\]`)
)

// Mark says which of the marks above a block begins with, if any.
func (b Block) Mark() string {
	if b.Type != "blockquote" {
		return ""
	}
	if m := markRe.FindStringSubmatch(strings.TrimSpace(b.Text)); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

func (b Block) hides() bool {
	if b.Type == "code" {
		return false
	}
	if innerMarkRe.MatchString(b.Text) || b.Type == "blockquote" && markRe.MatchString(strings.TrimSpace(b.Text)) {
		return true
	}
	return slices.ContainsFunc(b.Children, Block.hides)
}

// ForSome reports whether some readers get less, or other words, than others.
func (d CanonicalDocument) ForSome() bool {
	return len(d.Metadata.Access) > 0 || slices.ContainsFunc(d.Blocks, Block.hides)
}

// Public is the document without anything that is only for some readers. A block
// with such a part somewhere inside is left out whole. If the document is not
// for everybody, a MarkPreviewEnd stays where the public part ends, so what
// comes out can safely go in again.
func (d CanonicalDocument) Public() CanonicalDocument {
	if !d.ForSome() {
		return d
	}
	kept := make([]Block, 0, len(d.Blocks))
	limited := len(d.Metadata.Access) > 0
	end := Block{ID: "preview-end", Type: "blockquote", Text: "[!PREVIEWEND]"}
	found := false
	for _, b := range d.Blocks {
		if b.Mark() == MarkPreviewEnd {
			if limited {
				found, end = true, b
				break
			}
			continue
		}
		if !b.hides() {
			kept = append(kept, b)
		}
	}
	if limited {
		if !found { // nobody said where it ends: then none of it is public
			kept = kept[:0]
		}
		kept = append(kept, Block{ID: end.ID, Type: end.Type, Text: "[!PREVIEWEND]"})
	}
	d.Blocks, d.Extensions = OwnNotes(kept, d.Blocks), nil
	return d
}

var (
	noteRe    = regexp.MustCompile(`^\[\^([^\]\n]+)\]:`)
	mentionRe = regexp.MustCompile(`\[\^([^\]\n]+)\]`)
)

// OwnNotes makes the footnotes of what was kept from a document fit it. They
// stand apart from the text they belong to, so one that only a part left out
// mentions would still be there to read, and a mention can lose its footnote.
func OwnNotes(kept, all []Block) []Block {
	before, after := noteUse{}, noteUse{}
	before.look(all)
	after.look(kept)
	mentioned := after.reached()
	return cleanNotes(kept,
		func(id string) bool { return before.anywhere(id) && !mentioned[id] },
		func(id string) bool { return before.written(id) && (!after.written(id) || !mentioned[id]) })
}

// noteUse has what each footnote mentions, and under "" what the text does.
type noteUse map[string][]string

func (u noteUse) look(blocks []Block) {
	for _, b := range blocks {
		if b.Type == "code" {
			continue
		}
		eachNoteLine(b.Text, func(line, id string, first bool) {
			if first {
				u[id] = append(u[id], "") // so that it is there, even with no mentions
				line = strings.TrimPrefix(line, noteRe.FindString(line))
			}
			for _, m := range mentionRe.FindAllStringSubmatch(line, -1) {
				u[id] = append(u[id], m[1])
			}
		})
		u.look(b.Children)
	}
}

func (u noteUse) written(id string) bool { _, ok := u[id]; return ok && id != "" }

func (u noteUse) anywhere(id string) bool {
	for _, ids := range u {
		if slices.Contains(ids, id) {
			return true
		}
	}
	return false
}

// reached lists the footnotes the text leads to, also by way of another.
func (u noteUse) reached() map[string]bool {
	seen := map[string]bool{"": true}
	for next := []string{""}; len(next) > 0; {
		id := next[0]
		next = next[1:]
		for _, to := range u[id] {
			if !seen[to] {
				seen[to] = true
				next = append(next, to)
			}
		}
	}
	return seen
}

func cleanNotes(blocks []Block, dropNote, dropMention func(id string) bool) []Block {
	out := make([]Block, 0, len(blocks))
	for _, b := range blocks {
		if b.Type != "code" && strings.Contains(b.Text, "[^") {
			var lines []string
			eachNoteLine(b.Text, func(line, id string, first bool) {
				if id != "" && dropNote(id) {
					return
				}
				start := ""
				if first {
					start = noteRe.FindString(line)
				}
				lines = append(lines, start+mentionRe.ReplaceAllStringFunc(line[len(start):], func(m string) string {
					if dropMention(m[2 : len(m)-1]) {
						return ""
					}
					return m
				}))
			})
			if len(lines) == 0 {
				continue
			}
			b.Text = strings.Join(lines, "\n")
		}
		if len(b.Children) > 0 {
			b.Children = cleanNotes(b.Children, dropNote, dropMention)
		}
		out = append(out, b)
	}
	return out
}

// eachNoteLine goes through a block's lines, with the footnote each belongs to.
func eachNoteLine(text string, do func(line, id string, first bool)) {
	id := ""
	for _, line := range strings.Split(text, "\n") {
		m := noteRe.FindStringSubmatch(line)
		if m != nil {
			id = m[1]
		} else if strings.TrimSpace(line) == "" {
			id = ""
		}
		do(line, id, m != nil)
	}
}

// Copy is Public for a place outside the blog: words in place of the mark, and
// nobody it is not for.
func (d CanonicalDocument) Copy() CanonicalDocument {
	d = d.Public()
	if len(d.Metadata.Access) == 0 {
		return d
	}
	blocks := make([]Block, len(d.Blocks))
	for i, b := range d.Blocks {
		if b.Mark() == MarkPreviewEnd {
			b = Block{ID: b.ID, Type: "paragraph", Text: RestNote(d.Metadata.Access)}
		}
		blocks[i] = b
	}
	d.Blocks, d.Metadata.Access = blocks, nil
	return d
}

// RestNote says that there is more, for the places that cannot show it.
func RestNote(access []string) string {
	if slices.Contains(access, AccessMembers) {
		return "The rest of this post is for members."
	}
	return "The rest of this post is for some members."
}

// HiddenTag reports whether a tag is for the writer only: readers, copies on other
// sites and the public API never get it.
func HiddenTag(t string) bool { return strings.HasPrefix(t, "#") }

// WithoutHidden is the document without such tags.
func (d CanonicalDocument) WithoutHidden() CanonicalDocument {
	d = d.Copy()
	d.Metadata.Tags = slices.DeleteFunc(d.Metadata.Tags, HiddenTag)
	return d
}
