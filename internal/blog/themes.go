package blog

import (
	"net/http"
	"slices"
	"strings"

	"github.com/dhawalhost/hci/internal/content"
)

// Theme is one look for the whole blog: its own home page and type, over the
// same posts and addresses.
type Theme struct {
	Key, Name, About string
	Options          []Option
	Layout, CSS      string // of an owner's theme: the built-in one it dresses, and its stylesheet
}

// Own reports whether the owner made it.
func (t Theme) Own() bool { return t.Layout != "" }

var (
	covers = Option{"covers", "Pictures in lists", []Choice{{"on", "Show"}, {"off", "Hide"}}}
	width  = Option{"width", "Width of the text", []Choice{{"normal", "Normal"}, {"narrow", "Narrow"}, {"wide", "Wide"}}}
)

// Themes are the looks that come with the blog. The first is the default.
var Themes = []Theme{
	{Key: "line", Name: "Line", About: "Posts as stops on one flowing line, with a strand for each topic. For engineers.",
		Options: []Option{{"strands", "Strands for topics", []Choice{{"on", "Show"}, {"off", "Only the main line"}}}, covers, width}},
	{Key: "studio", Name: "Studio", About: "A large lead story over a grid. For posts with pictures.",
		Options: []Option{{"lead", "Newest post", []Choice{{"large", "Large"}, {"same", "Like the others"}}}, covers, width}},
	{Key: "journal", Name: "Journal", About: "A quiet contents page, grouped by year. For essays.",
		Options: []Option{{"summaries", "Summaries on the home page", []Choice{{"on", "Show"}, {"off", "Hide"}}}, width}},
	{Key: "notebook", Name: "Notebook", About: "Dates, topics and series at a glance. For technical notes.",
		Options: []Option{{"rail", "Side with topics and series", []Choice{{"left", "Left"}, {"right", "Right"}}}, width}},
	{Key: "dispatch", Name: "Dispatch", About: "Sign-up first, then each post as a letter. For newsletters.",
		Options: []Option{{"band", "Top of the home page", []Choice{{"colour", "In colour"}, {"plain", "Plain"}}}, covers, width}},
}

// ThemeSetting is the site_keys name the owner's choice is published under.
const ThemeSetting = "theme"

func builtIn(key string) bool {
	return slices.ContainsFunc(Themes, func(t Theme) bool { return t.Key == key })
}

// ValidTheme reports whether key names a theme that comes with the blog.
func ValidTheme(key string) bool { return builtIn(key) }

// ThemeNamed finds a theme that comes with the blog.
func ThemeNamed(key string) (Theme, bool) {
	i := slices.IndexFunc(Themes, func(t Theme) bool { return t.Key == key })
	if i < 0 {
		return Theme{}, false
	}
	return Themes[i], true
}

// Set gives the choice for each option: the owner's, or the usual one.
func (t Theme) Set(chosen map[string]string) map[string]string {
	out := map[string]string{}
	for _, o := range t.Options {
		out[o.Key] = o.Choices[0].Key
		if v := chosen[o.Key]; slices.ContainsFunc(o.Choices, func(c Choice) bool { return c.Key == v }) {
			out[o.Key] = v
		}
	}
	return out
}

// theme is the look for this request. ?theme= previews one without choosing it,
// and &draft= one the owner is still working on.
func (s *server) theme(r *http.Request) (t Theme, preview bool) {
	find := func(key, draft string) (Theme, bool) {
		if t, ok := ThemeNamed(key); ok {
			return t, true
		}
		return s.own(r.Context(), key, draft)
	}
	q := r.URL.Query()
	if v := q.Get("theme"); v != "" {
		if t, ok := find(v, q.Get("draft")); ok {
			return t, true
		}
	}
	if k, ok := s.store.(keyStore); ok {
		v, found, err := k.SiteKey(r.Context(), ThemeSetting)
		if err != nil {
			// A blog in the wrong clothes is better than no blog.
			s.log.WarnContext(r.Context(), "theme unavailable", "err", err)
		} else if found {
			if t, ok := find(v, ""); ok {
				return t, false
			}
		}
	}
	return Themes[0], false
}

// dress puts the theme on a page.
func (p *page) dress(t Theme) {
	p.Theme, p.Sets = t.Key, t.Set(p.Look.Options[t.Key])
	class := []string{}
	if t.Own() {
		p.Theme = t.Layout
		class = append(class, t.Key)
		p.ThemeStyle = "/theme/" + strings.TrimPrefix(t.Key, OwnPrefix) + ".css?v=" + StyleHash(t.CSS)
	}
	for _, o := range t.Options {
		if v := p.Sets[o.Key]; t.Own() || v != o.Choices[0].Key { // ours need no rule for the usual choice
			class = append(class, "set-"+o.Key+"-"+v)
		}
	}
	if p.Sets["covers"] == "off" {
		p.Posts = bare(p.Posts)
		years := slices.Clone(p.Years)
		for i := range years {
			years[i].Posts = bare(years[i].Posts)
		}
		p.Years = years
	}
	if p.Post.Layout == content.LayoutWide || p.Post.Layout == content.LayoutBare {
		class = append(class, "layout-"+p.Post.Layout)
	}
	p.Class = strings.Join(class, " ")
}

// bare is the posts without their pictures.
func bare(posts []Post) []Post {
	posts = slices.Clone(posts)
	for i := range posts {
		posts[i].Cover = ""
	}
	return posts
}

// appearance is how one reader likes to read. It lives only in their browser.
type appearance struct {
	Mode, Size string
	Still      bool // no effects, please
}

const appearanceCookie = "reading"

var (
	modes = []string{"auto", "light", "dark"}
	sizes = []string{"normal", "large"}
)

func readAppearance(r *http.Request) appearance {
	a := appearance{Mode: modes[0], Size: sizes[0]}
	c, err := r.Cookie(appearanceCookie)
	if err != nil {
		return a
	}
	mode, rest, _ := strings.Cut(c.Value, ".")
	size, still, _ := strings.Cut(rest, ".")
	a.Still = still == "still"
	if slices.Contains(modes, mode) {
		a.Mode = mode
	}
	if slices.Contains(sizes, size) {
		a.Size = size
	}
	return a
}

// setAppearance remembers the reader's choice and returns them where they were.
func (s *server) setAppearance(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	a := readAppearance(r)
	if v := r.PostFormValue("mode"); slices.Contains(modes, v) {
		a.Mode = v
	}
	if v := r.PostFormValue("size"); slices.Contains(sizes, v) {
		a.Size = v
	}
	if v := r.PostFormValue("effects"); v != "" {
		a.Still = v == "off"
	}
	value := a.Mode + "." + a.Size
	if a.Still {
		value += ".still"
	}
	http.SetCookie(w, &http.Cookie{Name: appearanceCookie, Value: value, Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.site.BaseURL, "https://")})
	// Only a path on this site: never somewhere the form names.
	http.Redirect(w, r, localPath(r.PostFormValue("back")), http.StatusSeeOther)
}
