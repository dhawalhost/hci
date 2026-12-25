package blog

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const ink = "/*\nName: Ink\nAbout: Black on white.\nLayout: journal\nOption: columns | Columns | one: One | two: Two\n*/\n"

func TestReadTheme(t *testing.T) {
	th, warnings, err := ReadTheme("ink", ink+`body[class] { --bg: light-dark(#ffffff, #000000); --soft: light-dark(#eeeeee, #ffffff); }
.set-columns-two .feed::before { content: "\201C /* not a comment } "; background: url(/files/x/y.png), url("/media/z.jpg"); }
/* https://example.com is fine in a comment */ a { outline: none }`)
	if err != nil {
		t.Fatal(err)
	}
	if th.Key != "own-ink" || th.Name != "Ink" || th.Layout != "journal" || !th.Own() || len(th.Options) != 1 || th.Options[0].Choices[1] != (Choice{"two", "Two"}) {
		t.Errorf("theme: %+v", th)
	}
	if got := strings.Join(warnings, "\n"); !strings.Contains(got, "outline") || !strings.Contains(got, "--soft is hard to read") || strings.Contains(got, "does nothing") {
		t.Errorf("warnings: %s", got)
	}
	if got := th.Set(map[string]string{"columns": "nine"}); got["columns"] != "one" {
		t.Errorf("choice: %v", got)
	}
	for _, layout := range Themes {
		if _, warnings, err := ReadTheme("s", StarterTheme("My */ theme", layout.Key)); err != nil || len(warnings) > 0 {
			t.Errorf("the example for %s: %v %v", layout.Key, err, warnings)
		}
	}
	for name, css := range map[string]string{
		"no head":        "a { color: red }",
		"no layout":      "/*\nName: X\n*/",
		"bad layout":     "/*\nName: X\nLayout: nope\n*/",
		"bad option":     "/*\nName: X\nLayout: line\nOption: a | B\n*/",
		"import":         ink + `@import "/files/a.css";`,
		"import, caps":   ink + `@IMPORT "/files/a.css";`,
		"other site":     ink + `a { background: url(https://evil.test/x) }`,
		"no scheme":      ink + `a { background: url( "//evil.test/x" ) }`,
		"image-set":      ink + `a { background: image-set("https://evil.test/x" 1x) }`,
		"split address":  ink + `a { background: url(/x.png) }`,
		"data":           ink + `a { background: url(data:image/png;base64,AA) }`,
		"escaped url":    ink + `a { background: u\72l(https://evil.test) }`,
		"escaped string": ink + `a { background: url("\68ttps:\2f\2f evil.test") }`,
		"open brace":     ink + `a { color: red`,
		"closed twice":   ink + `a { color: red } }`,
		"open quote":     ink + "a::before { content: \"x\n }",
		"open comment":   ink + `/* a`,
		"too long":       ink + strings.Repeat(" ", MaxTheme),
		"not text":       ink + "\x00",
	} {
		if _, _, err := ReadTheme("x", css); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Every message that is written in the code must be in the list the owner can translate.
func TestPhrases(t *testing.T) {
	known := Phrases()
	fields := []string{"Heading", "Text", "Problem", "Button", "Said"}
	set := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	check := func(e ast.Expr) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		if v, _ := strconv.Unquote(lit.Value); v != "" && !slices.Contains(known, v) {
			t.Errorf("%s: %q cannot be translated", set.Position(lit.Pos()), v)
		}
	}
	n := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "themes.go") {
			continue
		}
		f, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.KeyValueExpr:
				if k, ok := x.Key.(*ast.Ident); ok && slices.Contains(fields, k.Name) {
					n++
					check(x.Value)
				}
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					if sel, ok := l.(*ast.SelectorExpr); ok && slices.Contains(fields, sel.Sel.Name) && len(x.Rhs) == len(x.Lhs) {
						n++
						check(x.Rhs[i])
					}
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "tell" || sel.Sel.Name == "Tell") {
					for _, a := range x.Args {
						check(a)
					}
				}
			}
			return true
		})
	}
	if n < 40 {
		t.Errorf("only %d messages found; has their shape changed?", n)
	}
	for lang, say := range bundled {
		if err := (Words{Lang: lang, Say: say}).Check(); err != nil {
			t.Errorf("%s: %v", lang, err)
		}
		for _, p := range known {
			if say[p] == "" {
				t.Errorf("%s: no words for %q", lang, p)
			}
		}
		for p := range say {
			if !slices.Contains(known, p) {
				t.Errorf("%s: %q is not used", lang, p)
			}
		}
	}
}

func TestWords(t *testing.T) {
	day := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	for lang, want := range map[string]string{"": "5 August 2026", "es": "5 de agosto de 2026", "fr-CA": "5 août 2026", "de": "5. August 2026", "xx": "5 August 2026"} {
		if got := (Words{Lang: lang}).date(day, "2 January 2006"); got != want {
			t.Errorf("%s: %q", lang, got)
		}
	}
	w := Words{Lang: "he", Say: map[string]string{"Written by %s": "מאת %s"}}
	if w.Dir() != "rtl" || w.Tell("Written by %s", "A%sB") != "מאת A%sB" || w.Tell("Search") != "Search" {
		t.Errorf("own words: %s %q", w.Dir(), w.Tell("Written by %s", "A%sB"))
	}
	if a, b := w.count(int64(1), "1 like", "%s likes"), w.count(2, "1 like", "%s likes"); a != "1 like" || b != "2 likes" {
		t.Errorf("counts: %q %q", a, b)
	}
	if (Words{Say: map[string]string{"Written by %s": "By me"}}).Check() == nil || (Words{Lang: `x"y`}).Check() == nil {
		t.Error("bad words accepted")
	}
}

func TestCollections(t *testing.T) {
	notes := Collection{Path: "short", Title: "Short", Topics: []string{"note"}, Apart: true}
	s := Settings{Collections: []Collection{notes, {Path: "all", Title: "All"}}}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	posts := []Post{{Slug: "a", Tags: []string{"note", "go"}}, {Slug: "b", Tags: []string{"go"}}}
	if got := s.atHome(posts); len(got) != 1 || got[0].Slug != "b" || len(posts) != 2 || posts[0].Slug != "a" {
		t.Errorf("home: %v", got)
	}
	if s.Writing() != "/" {
		t.Error("writing is at the front")
	}
	if s.Home = "hello"; s.Writing() != "/all" {
		t.Errorf("writing: %s", s.Writing())
	}
	for _, bad := range []Collection{{Path: "search", Title: "x"}, {Path: "notes", Title: "x"}, {Path: "about", Title: "x"}, {Path: "A b", Title: "x"}, {Path: "x"}, {Path: "x", Title: "x", Apart: true}, {Path: "all", Title: "x"}} {
		if (Settings{Collections: []Collection{{Path: "all", Title: "All"}, bad}}).Check() == nil {
			t.Errorf("accepted: %+v", bad)
		}
	}
}
