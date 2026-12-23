package blog

import (
	"context"
	"net/http"
	"slices"
	"strings"
)

// Theme is one look for the whole blog: its own home page and type, over the
// same posts and addresses.
type Theme struct{ Key, Name, About string }

// Themes are the looks the owner can choose between. The first is the default.
var Themes = []Theme{
	{"studio", "Studio", "A large lead story over a grid. For posts with pictures."},
	{"journal", "Journal", "A quiet contents page, grouped by year. For essays."},
	{"notebook", "Notebook", "Dates, topics and series at a glance. For technical notes."},
	{"dispatch", "Dispatch", "Sign-up first, then each post as a letter. For newsletters."},
}

// ThemeSetting is the site_keys name the owner's choice is published under.
const ThemeSetting = "theme"

// ValidTheme reports whether key names a theme.
func ValidTheme(key string) bool {
	return slices.ContainsFunc(Themes, func(t Theme) bool { return t.Key == key })
}

// theme is the look for this request. ?theme= previews one without choosing it.
func (s *server) theme(r *http.Request) (key string, preview bool) {
	if q := r.URL.Query().Get("theme"); ValidTheme(q) {
		return q, true
	}
	if k, ok := s.store.(interface {
		SiteKey(context.Context, string) (string, bool, error)
	}); ok {
		v, found, err := k.SiteKey(r.Context(), ThemeSetting)
		if err != nil {
			// A blog in the wrong clothes is better than no blog.
			s.log.WarnContext(r.Context(), "theme unavailable", "err", err)
		} else if found && ValidTheme(v) {
			return v, false
		}
	}
	return Themes[0].Key, false
}

// appearance is how one reader likes to read. It lives only in their browser.
type appearance struct{ Mode, Size string }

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
	mode, size, _ := strings.Cut(c.Value, ".")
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
	http.SetCookie(w, &http.Cookie{Name: appearanceCookie, Value: a.Mode + "." + a.Size, Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.site.BaseURL, "https://")})
	// Only a path on this site: never somewhere the form names.
	back := r.PostFormValue("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\\\r\n") {
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
