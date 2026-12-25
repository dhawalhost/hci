package blog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// An owner's theme is a stylesheet over one of the blog's own layouts. It cannot
// bring its own HTML: the pages hold sign-in forms and comments, which have to
// stay as they are. The top of the stylesheet says what it is:
//
//	/*
//	Name: Ink
//	About: Black on white, for long reads.
//	Layout: journal
//	Option: columns | Columns | one: One | two: Two
//	*/
//
// An option puts a class on the page, here set-columns-one or set-columns-two.

// OwnPrefix is before the slug of an owner's theme wherever a theme is named.
const OwnPrefix = "own-"

// MaxTheme is the largest stylesheet, in bytes.
const MaxTheme = 200 << 10

const maxOptions = 12

// Option is something the owner can set about a theme. The first choice is the usual one.
type Option struct {
	Key, Name string
	Choices   []Choice
}

type Choice struct{ Key, Name string }

var (
	themeSlugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	optionRe    = regexp.MustCompile(`^[a-z][a-z0-9]{0,19}$`)
	urlRe       = regexp.MustCompile(`(?i)url\(\s*("[^"]*"|'[^']*'|[^)]*)\)`)
	importRe    = regexp.MustCompile(`(?i)@(import|charset|namespace)\b`)
	colourRe    = regexp.MustCompile(`(--[a-z]+)\s*:\s*(?:light-dark\(\s*)?(#[0-9a-fA-F]{6})\b(?:\s*,\s*(#[0-9a-fA-F]{6})\b)?`)
	focusRe     = regexp.MustCompile(`(?i)outline\s*:\s*(none|0)\b`)
)

// ValidThemeSlug reports whether an owner's theme can have this address.
func ValidThemeSlug(s string) bool { return len(s) <= 40 && themeSlugRe.MatchString(s) }

// ReadTheme reads a stylesheet. An error says why it cannot be used, and
// warnings what readers may trip over. The theme is good for its name even then.
func ReadTheme(slug, css string) (t Theme, warnings []string, err error) {
	t = Theme{Key: OwnPrefix + slug, Name: slug, CSS: css}
	if len(css) > MaxTheme {
		return t, nil, errors.New("a stylesheet can be 200 KB")
	}
	if !utf8.ValidString(css) || strings.ContainsRune(css, 0) {
		return t, nil, errors.New("this is not a text file")
	}
	head, _, closed := strings.Cut(css, "*/")
	head, ok := strings.CutPrefix(strings.TrimSpace(head), "/*")
	if !ok || !closed {
		return t, nil, errors.New("start the stylesheet with a comment that gives its Name and Layout")
	}
	if err := t.readHead(head); err != nil {
		return t, nil, err
	}
	rules, err := plainCSS(css)
	if err != nil {
		return t, nil, err
	}
	return t, t.look(rules), nil
}

func (t *Theme) readHead(head string) error {
	for _, line := range strings.Split(head, "\n") {
		key, value, _ := strings.Cut(strings.Trim(line, " \t\r*"), ":")
		value = strings.TrimSpace(value)
		switch strings.ToLower(key) {
		case "name":
			t.Name = cut(value, 40)
		case "about":
			t.About = cut(value, 200)
		case "layout":
			t.Layout = strings.ToLower(value)
		case "option":
			o, err := readOption(value)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(t.Options, func(p Option) bool { return p.Key == o.Key }) || len(t.Options) == maxOptions {
				return fmt.Errorf("the option %s is there twice, or there are more than %d", o.Key, maxOptions)
			}
			t.Options = append(t.Options, o)
		}
	}
	if !builtIn(t.Layout) {
		names := make([]string, len(Themes))
		for i, b := range Themes {
			names[i] = b.Key
		}
		return errors.New("the line “Layout:” must name one of " + strings.Join(names, ", "))
	}
	if t.Name == "" {
		return errors.New("the line “Name:” is empty")
	}
	return nil
}

func readOption(line string) (Option, error) {
	part := strings.Split(line, "|")
	bad := fmt.Errorf("“Option: %s” must look like “Option: columns | Columns | one: One | two: Two”", line)
	if len(part) < 4 || len(part) > 10 {
		return Option{}, bad
	}
	o := Option{Key: strings.TrimSpace(part[0]), Name: cut(strings.TrimSpace(part[1]), 60)}
	for _, p := range part[2:] {
		key, name, _ := strings.Cut(p, ":")
		c := Choice{strings.TrimSpace(key), cut(strings.TrimSpace(name), 60)}
		if !optionRe.MatchString(c.Key) || c.Name == "" || slices.ContainsFunc(o.Choices, func(x Choice) bool { return x.Key == c.Key }) {
			return Option{}, bad
		}
		o.Choices = append(o.Choices, c)
	}
	if !optionRe.MatchString(o.Key) || o.Name == "" {
		return Option{}, bad
	}
	return o, nil
}

// plainCSS gives the stylesheet without its comments, or says what is wrong. A
// theme may come from anywhere, so it may not fetch from another site, which
// would tell that site who reads the blog. Escapes could hide an address, so
// they are allowed only inside quotes that hold no address.
func plainCSS(css string) (string, error) {
	var b strings.Builder
	line, depth := 1, 0
	wrong := func(what string) (string, error) { return "", fmt.Errorf("line %d: %s", line, what) }
	for i := 0; i < len(css); i++ {
		c := css[i]
		switch {
		case c == '\n':
			line++
		case c == '/' && strings.HasPrefix(css[i:], "/*"):
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				return wrong("a comment is not closed")
			}
			line += strings.Count(css[i:i+2+end], "\n")
			i += end + 3
			b.WriteByte(' ')
			continue
		case c == '"' || c == '\'':
			j := i + 1
			for ; j < len(css) && css[j] != c && css[j] != '\n'; j++ {
				if css[j] == '\\' {
					j++
				}
			}
			if j >= len(css) || css[j] != c {
				return wrong("a quote is not closed")
			}
			in := css[i : j+1]
			before := strings.TrimRight(b.String(), " \t\n")
			if strings.Contains(in, `\`) && !strings.HasSuffix(before, "content:") && !strings.HasSuffix(before, "quotes:") {
				return wrong(`a \ is allowed only in quotes after “content:”`)
			}
			b.WriteString(in)
			i = j
			continue
		case c == '\\':
			return wrong(`a \ is allowed only in quotes after “content:”`)
		case c == '{':
			depth++
		case c == '}':
			if depth--; depth < 0 {
				return wrong("there is a } too many")
			}
		}
		b.WriteByte(c)
	}
	if depth > 0 {
		return wrong("a { is not closed")
	}
	out := b.String()
	if m := importRe.FindString(out); m != "" {
		return "", fmt.Errorf("%s is not allowed. Put everything in this one file", m)
	}
	if strings.Contains(out, "//") {
		return "", errors.New("a theme cannot fetch from other sites. Upload the picture or font under Files and use its /files/ address")
	}
	for _, m := range urlRe.FindAllStringSubmatch(out, -1) {
		at := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		if !slices.ContainsFunc([]string{"/media/", "/files/", "/covers/", "/fonts/", "#"}, func(p string) bool { return strings.HasPrefix(at, p) }) {
			return "", fmt.Errorf("url(%s) must start with /files/ or /media/", at)
		}
	}
	return out, nil
}

// contrast is how far apart two colours are, from 1 to 21, as WCAG 2 defines it.
func contrast(a, b string) float64 {
	x, y := luminance(a), luminance(b)
	return (math.Max(x, y) + .05) / (math.Min(x, y) + .05)
}

// look finds what would work but be hard to read or use.
func (t Theme) look(rules string) (out []string) {
	if focusRe.MatchString(rules) {
		out = append(out, "It takes away an outline. People who use a keyboard need to see where they are, so give :focus-visible something else.")
	}
	light, dark := map[string]string{}, map[string]string{}
	for _, m := range colourRe.FindAllStringSubmatch(rules, -1) {
		if light[m[1]] = m[2]; m[3] != "" {
			dark[m[1]] = m[3]
		}
	}
	if light["--bg"] != "" && dark["--bg"] == "" {
		out = append(out, "It has no dark colours. Write --bg: light-dark(#ffffff, #111114) to give both.")
	}
	for where, set := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, name := range []string{"--accent", "--ink", "--soft"} {
			if set["--bg"] != "" && set[name] != "" && contrast(set["--bg"], set[name]) < 4.5 {
				out = append(out, fmt.Sprintf("In the %s colours, %s is hard to read on --bg.", where, name))
			}
		}
	}
	for _, o := range t.Options {
		if !strings.Contains(rules, ".set-"+o.Key+"-") {
			out = append(out, fmt.Sprintf("The option “%s” does nothing yet. Use the class .set-%s-%s.", o.Name, o.Key, o.Choices[len(o.Choices)-1].Key))
		}
	}
	slices.Sort(out)
	return out
}

// StarterTheme is what a new theme starts from.
func StarterTheme(name, layout string) string {
	return "/*\nName: " + strings.NewReplacer("*", "", "\n", " ").Replace(name) + "\nAbout: \nLayout: " + layout + `
Option: lines | Lines between posts | on: Show | off: Hide
*/

/* The first colour is for light, the second for dark. */
body[class] {
  --bg: light-dark(#ffffff, #111114);
  --ink: light-dark(#1a1a1e, #ececef);
  --soft: light-dark(#62626c, #9d9da8);
  --line: light-dark(#e7e7ea, #2a2a30);
  --panel: light-dark(#f6f6f7, #1a1a1f);
  --accent: light-dark(#2433d0, #9fabff);
}

/* Titles in lists, then the text of a post. */
.feed h2 { letter-spacing: -.01em; }
.prose { line-height: 1.7; }

.set-lines-off .feed li { border-bottom: 0; }
`
}

// StyleHash names one state of a stylesheet, for its address.
func StyleHash(css string) string {
	sum := sha256.Sum256([]byte(css))
	return hex.EncodeToString(sum[:6])
}

type ownThemes interface {
	// OwnTheme gives what readers get and what the owner is working on.
	OwnTheme(ctx context.Context, slug string) (css, draft string, err error)
}

func (s PostgresStore) OwnTheme(ctx context.Context, slug string) (css, draft string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT css, draft FROM own_themes WHERE workspace_id=$1 AND slug=$2`, s.WorkspaceID, slug).Scan(&css, &draft)
	return css, draft, notThere(err)
}

// own finds an owner's theme by its key. hash asks for the draft it names; only
// somebody who has seen the draft knows it.
func (s *server) own(ctx context.Context, key, hash string) (Theme, bool) {
	slug, ok := strings.CutPrefix(key, OwnPrefix)
	store, can := s.store.(ownThemes)
	if !ok || !can || !ValidThemeSlug(slug) {
		return Theme{}, false
	}
	css, draft, err := store.OwnTheme(ctx, slug)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			s.log.WarnContext(ctx, "theme unavailable", "err", err)
		}
		return Theme{}, false
	}
	if hash != "" && StyleHash(draft) == hash {
		css = draft
	}
	t, _, err := ReadTheme(slug, css)
	return t, err == nil
}

func (s *server) themeStyle(w http.ResponseWriter, r *http.Request) {
	slug, _ := strings.CutSuffix(r.PathValue("name"), ".css")
	hash := r.URL.Query().Get("v")
	t, ok := s.own(r.Context(), OwnPrefix+slug, hash)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if StyleHash(t.CSS) == hash {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=60")
	}
	_, _ = w.Write([]byte(t.CSS))
}
