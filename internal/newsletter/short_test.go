package newsletter

import (
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
)

func TestShortEmail(t *testing.T) {
	site := Site{Base: "https://blog.test", Title: "Blog"}
	write := func(md string, access ...string) Letter {
		return Letter{Subject: "S", Title: "Leases", Description: "Why a lock is not enough.", URL: "https://blog.test/posts/leases?ref=newsletter",
			HTML: ownedblog.RenderMailMarkdown(md), Access: access}
	}
	long := strings.Repeat("word ", 78)
	post := "## Start here\n\n![A picture](/media/a.png)\n\n> [!EMAIL]\n> Hi {name}.\n\n" + long + "\n\nTwo [last ones](https://example.com/kept), and GONE1.[^1]\n\nGONE2 [link](https://example.com/gone)\n\n```go\nGONE3\n```\n\n> [!EMAIL]\n> See you Friday.\n\n[^1]: GONE4\n"
	for name, c := range map[string]struct {
		letter    Letter
		design    Design
		keys      []string
		want, not []string
	}{
		"opening": {letter: write(post), want: []string{"Why a lock is not enough.", "Hi Ada.", "word word", "Two", "last…", "kept", "See you Friday.", "Continue reading", "posts/leases"},
			not: []string{"GONE", "Start here", "ones", "example.com/gone", "<sup", "<!--"}},
		"whole by choice":      {letter: write(post), design: Design{Whole: true}, want: []string{"GONE1", "GONE2", "GONE3", "GONE4", "Read it on the blog: https://blog.test"}, not: []string{"Continue reading", "Why a lock"}},
		"only by email":        {letter: func() Letter { l := write(post); l.URL = ""; return l }(), want: []string{"GONE1", "GONE3"}, not: []string{"Continue reading"}},
		"short post":           {letter: write("All of it."), want: []string{"All of it.", "Read it on the blog"}, not: []string{"Continue reading", "…"}},
		"ends at code":         {letter: write("Look:\n\n```go\nGONE\n```\n\nGONE too."), want: []string{"Look:", "Continue reading"}, not: []string{"GONE"}},
		"no words":             {letter: write("```go\nGONE\n```\n"), want: []string{"Why a lock", "Continue reading"}, not: []string{"GONE"}},
		"summary is the start": {letter: write("Why a lock is not enough. More."), want: []string{"More."}, not: []string{"enough.</p>"}},
		"members, a member":    {letter: write("Open.\n\n> [!PREVIEWEND]\n\nHidden.", "members"), keys: []string{"members"}, want: []string{"Open.", "Hidden."}, not: []string{"The rest of this post"}},
		"members, another":     {letter: write("Open.\n\n> [!PREVIEWEND]\n\nHidden.", "label:gold"), keys: []string{"members"}, want: []string{"Open.", "for some members", "Read"}, not: []string{"Hidden"}},
		"a part for a label":   {letter: write("> [!LABEL] Gold\n> " + long + long + "\n\nFor all.\n\n> [!LABEL] Gold\n> Later."), keys: []string{"members"}, want: []string{"For all."}, not: []string{"word", "Later"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := Compose(site, Newsletter{Design: c.design}, c.letter).For("a@example.com", "Ada", "T", c.keys)
			for _, w := range c.want {
				if !strings.Contains(m.HTML+m.Text, w) {
					t.Errorf("no %q in %s", w, m.Text)
				}
			}
			for _, w := range c.not {
				if strings.Contains(m.HTML, w) || strings.Contains(m.Text, w) {
					t.Errorf("%q in %s\n%s", w, m.HTML, m.Text)
				}
			}
		})
	}
}
