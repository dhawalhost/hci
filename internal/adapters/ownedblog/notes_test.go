package ownedblog

import (
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/content"
)

// A footnote is printed far from the text that mentions it, so it must not say
// to everybody what that text says to some.
func TestFootnotesOfParts(t *testing.T) {
	src := "All[^a] and all[^b].\n\n> [!MEMBERS]\n>\n> Secret[^m] and shared[^b].\n\n> [!LABEL] Gold\n>\n> Rich[^g].\n\n> [!EMAIL]\n>\n> Mail[^e].\n\nLast[^z].\n\n" +
		"[^a]: open note\n[^b]: shared note\n\n[^m]: member note, see[^n]\n\n[^n]: deep note\n\n[^g]: gold note\n\n[^e]: mail note\n\n[^z]: last note\n"
	p, err := content.ParseMarkdown([]byte(src), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, got string, want, lack []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in\n%s", name, w, got)
			}
		}
		for _, l := range lack {
			if strings.Contains(got, l) {
				t.Errorf("%s: %q in\n%s", name, l, got)
			}
		}
	}
	open := []string{"open note", "shared note", "last note"}
	check("anybody", RenderAs(p.Document, nil), append(open, `<li id="fn:1" value="1">`), []string{"member note", "deep note", "gold note", "mail note", "<!--"})
	check("member", RenderAs(p.Document, []string{"members"}), append(open, "member note", "deep note"), []string{"gold note", "mail note"})
	check("gold member", RenderAs(p.Document, []string{"members", "label:gold"}), append(open, "member note", "gold note"), []string{"mail note"})
	check("writer", Render(p.Document), append(open, "member note", "gold note"), []string{"mail note", "<ol>\n<div"})
	check("email", RenderMail(p.Document), []string{MailStart + "\n<li", "mail note"}, nil)
	check("copy", Markdown(Elsewhere(p.Document)), []string{"open note", "shared note", "last note", "Last[^z]"}, []string{"member note", "deep note", "gold note", "mail note", "Secret"})

	p, _ = content.ParseMarkdown([]byte("Hi.\n\n> [!MEMBERS]\n>\n> Secret[^m].\n\n[^m]: member note\n"), content.DefaultLimits())
	check("nothing left", RenderAs(p.Document, nil), []string{"Hi."}, []string{"footnotes", "note"})
}

func TestFootnotesAfterThePublicPart(t *testing.T) {
	src := "---\naccess: members\n---\n\nLead[^1], and `[^a-z]`.\n\n> [!PREVIEWEND]\n\nRest.\n\n[^1]: for members\n"
	p, err := content.ParseMarkdown([]byte(src), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	got := Markdown(Elsewhere(p.Document))
	if !strings.Contains(got, "Lead, and `[^a-z]`.") || strings.Contains(got, "for members\n\n[") || strings.Contains(got, "[^1]") {
		t.Errorf("copy:\n%s", got)
	}
}

func TestBoxes(t *testing.T) {
	p, err := content.ParseMarkdown([]byte("- [ ] todo <input type=\"checkbox\">\n- [x] done\n"), content.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if got := RenderMail(p.Document); !strings.Contains(got, "<li>☐ todo &lt;input") || !strings.Contains(got, "<li>☑ done") || strings.Contains(got, "<input") {
		t.Errorf("mail:\n%s", got)
	}
	if got := Render(p.Document); !strings.Contains(got, `type="checkbox"`) {
		t.Errorf("blog:\n%s", got)
	}
}
