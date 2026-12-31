package blog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/content"
)

// SettingsKey is the site_keys name the owner's settings are published under.
const SettingsKey = "settings"

// RedirectsKey is kept apart, because the list can be long and only a missing page needs it.
const RedirectsKey = "redirects"

// Settings are the owner's choices about the site, beyond its theme. The zero
// value is a site nobody has touched.
type Settings struct {
	Accent       string `json:"accent,omitempty"`    // #rrggbb
	Logo         string `json:"logo,omitempty"`      // picture addresses
	LogoDark     string `json:"logo_dark,omitempty"` // shown instead of Logo on dark colours
	Icon         string `json:"icon,omitempty"`
	SocialImage  string `json:"social_image,omitempty"`
	HeadFont     string `json:"head_font,omitempty"` // a key of Fonts
	BodyFont     string `json:"body_font,omitempty"`
	Menu         []Link `json:"menu,omitempty"`
	Announcement Link   `json:"announcement,omitzero"`
	// AnnouncementFor is who sees it; see AudienceVisitors.
	AnnouncementFor string               `json:"announcement_for,omitempty"`
	Share           bool                 `json:"share,omitempty"`
	Topics          map[string]TopicInfo `json:"topics,omitempty"`
	Sites           []Recommended        `json:"sites,omitempty"` // recommended
	Redirects       []Redirect           `json:"-"`               // stored under RedirectsKey

	Options     map[string]map[string]string `json:"options,omitempty"` // by theme, then option
	Collections []Collection                 `json:"collections,omitempty"`
	Home        string                       `json:"home,omitempty"` // the page shown as the home page; empty: the posts
	Podcast     Podcast                      `json:"podcast,omitzero"`
	Effect      EffectChoice                 `json:"effect,omitzero"`
}

// Link is words with an address. The address may be empty for an announcement.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url,omitempty"`
}

// Recommended is another site the owner recommends.
type Recommended struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Why  string `json:"why,omitempty"`
}

// TopicInfo is what a topic's own page says about it.
type TopicInfo struct {
	About string `json:"about,omitempty"`
	Cover string `json:"cover,omitempty"`
}

// Redirect sends an old address to its new one.
type Redirect struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Temporary bool   `json:"temporary,omitempty"`
}

// Font is a typeface the reader's device already has.
type Font struct{ Key, Name, Stack string }

// Fonts are the choices. No key means the theme's own.
var Fonts = []Font{
	{"sans", "Sans", `ui-sans-serif, system-ui, -apple-system, "Segoe UI", Roboto, sans-serif`},
	{"serif", "Serif", `"Charter", "Iowan Old Style", "Source Serif Pro", Georgia, serif`},
	{"rounded", "Rounded", `ui-rounded, "SF Pro Rounded", "Hiragino Maru Gothic ProN", Quicksand, Nunito, sans-serif`},
	{"mono", "Mono", `ui-monospace, "SF Mono", "JetBrains Mono", Menlo, Consolas, monospace`},
}

func stack(key string) string {
	for _, f := range Fonts {
		if f.Key == key {
			return f.Stack
		}
	}
	return ""
}

var (
	accentRe  = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	pictureRe = regexp.MustCompile(`^/media/[0-9a-f]{64}\.(jpg|png|gif|webp)$`)
)

const (
	maxMenu      = 10
	maxRedirects = 2000
	maxSites     = 30
)

// luminance is how light a colour looks, as WCAG 2 defines it.
func luminance(hex string) float64 {
	n, _ := strconv.ParseUint(hex[1:], 16, 32)
	part := func(shift uint) float64 {
		c := float64(n>>shift&0xff) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*part(16) + 0.7152*part(8) + 0.0722*part(0)
}

func validAddress(s string) bool {
	if s == "" || len(s) > 2000 || strings.ContainsAny(s, "\\\r\n\t\"<> ") {
		return false
	}
	if strings.HasPrefix(s, "/") {
		return !strings.HasPrefix(s, "//")
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil || err == nil && u.Scheme == "mailto"
}

// Check reports the first thing wrong with the settings, in words for the owner.
func (s Settings) Check() error {
	if s.Accent != "" {
		if !accentRe.MatchString(s.Accent) {
			return errors.New("the colour must look like #1d5c43")
		}
		if 1.05/(luminance(s.Accent)+0.05) < 4.5 {
			return errors.New("that colour is too pale to read as link text on white. Choose a darker one")
		}
	}
	for name, p := range map[string]string{"logo": s.Logo, "logo for dark colours": s.LogoDark, "icon": s.Icon, "social picture": s.SocialImage} {
		if p != "" && !pictureRe.MatchString(p) {
			return fmt.Errorf("upload the %s here instead of giving an address", name)
		}
	}
	for _, f := range []string{s.HeadFont, s.BodyFont} {
		if f != "" && stack(f) == "" {
			return errors.New("choose a font from the list")
		}
	}
	if len(s.Menu) > maxMenu {
		return fmt.Errorf("the menu can hold %d links", maxMenu)
	}
	for _, l := range s.Menu {
		if l.Label == "" || utf8.RuneCountInString(l.Label) > 40 {
			return errors.New("each menu link needs a name of up to 40 characters")
		}
		if !validAddress(l.URL) {
			return fmt.Errorf("the address of the menu link “%s” must start with / or https://", l.Label)
		}
	}
	if utf8.RuneCountInString(s.Announcement.Label) > 200 {
		return errors.New("the announcement can hold 200 characters")
	}
	if u := s.Announcement.URL; u != "" && !validAddress(u) {
		return errors.New("the announcement's address must start with / or https://")
	}
	if a := s.AnnouncementFor; a != "" && a != AudienceVisitors && a != content.AccessMembers && !strings.HasPrefix(a, content.AccessLabel) {
		return errors.New("choose who sees the announcement from the list")
	}
	for name, t := range s.Topics {
		if utf8.RuneCountInString(t.About) > 500 {
			return fmt.Errorf("the text about %s can hold 500 characters", name)
		}
		if t.Cover != "" && !pictureRe.MatchString(t.Cover) {
			return fmt.Errorf("upload the picture for %s here instead of giving an address", name)
		}
	}
	if len(s.Sites) > maxSites {
		return fmt.Errorf("you can recommend %d sites", maxSites)
	}
	for _, r := range s.Sites {
		if r.Name == "" || utf8.RuneCountInString(r.Name) > 80 || utf8.RuneCountInString(r.Why) > 300 {
			return errors.New("each site needs a name of up to 80 characters, and a reason of up to 300")
		}
		if !validAddress(r.URL) || !strings.HasPrefix(r.URL, "http") {
			return fmt.Errorf("the address of “%s” must start with https://", r.Name)
		}
	}
	if len(s.Collections) > maxCollections {
		return fmt.Errorf("at most %d collections", maxCollections)
	}
	for i, c := range s.Collections {
		if err := c.check(); err != nil {
			return err
		}
		if slices.ContainsFunc(s.Collections[:i], func(o Collection) bool { return o.Path == c.Path }) {
			return fmt.Errorf("two collections have the address /%s", c.Path)
		}
	}
	if err := s.Effect.check(); err != nil {
		return err
	}
	if err := s.Podcast.check(); err != nil {
		return err
	}
	if len(s.Redirects) > maxRedirects {
		return fmt.Errorf("at most %d redirects", maxRedirects)
	}
	for _, r := range s.Redirects {
		if !strings.HasPrefix(r.From, "/") || !validAddress(r.From) || strings.ContainsAny(r.From, "?#") || r.From == "/" {
			return fmt.Errorf("“%s” is not an old address on this site, such as /old-post", r.From)
		}
		if !validAddress(r.To) || strings.HasPrefix(r.To, "mailto:") {
			return fmt.Errorf("the new address for %s must start with / or https://", r.From)
		}
		if tidy(r.From) == tidy(r.To) {
			return fmt.Errorf("%s would lead back to itself", r.From)
		}
	}
	return nil
}

// tidy makes "/a/" and "/a" the same.
func tidy(p string) string {
	if p == "/" {
		return p
	}
	return strings.TrimRight(p, "/")
}

// ParseRedirects reads one redirect a line: "/old /new", with "302" at the end
// for one that is only for now. Blank lines and lines starting with # are skipped.
func ParseRedirects(text string) ([]Redirect, error) {
	var out []Redirect
	for i, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		r := Redirect{From: f[0]}
		if len(f) == 3 && (f[2] == "301" || f[2] == "302") {
			r.Temporary = f[2] == "302"
		} else if len(f) != 2 {
			return nil, fmt.Errorf("line %d of the redirects needs an old address and a new one", i+1)
		}
		r.To = f[1]
		if slices.ContainsFunc(out, func(o Redirect) bool { return tidy(o.From) == tidy(r.From) }) {
			return nil, fmt.Errorf("%s is listed twice in the redirects", r.From)
		}
		out = append(out, r)
	}
	return out, nil
}

// FormatRedirects is the inverse of ParseRedirects.
func FormatRedirects(list []Redirect) string {
	var b strings.Builder
	for _, r := range list {
		b.WriteString(r.From + " " + r.To)
		if r.Temporary {
			b.WriteString(" 302")
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// css is the stylesheet the settings add. Every value was checked or comes from
// this file, so nothing the owner typed can break out of it.
func (s Settings) css() string {
	var b strings.Builder
	if accentRe.MatchString(s.Accent) {
		b.WriteString("--accent: light-dark(" + s.Accent + ", color-mix(in oklab, " + s.Accent + " 40%, white)); ")
	}
	if f := stack(s.HeadFont); f != "" {
		b.WriteString("--head: " + f + "; ")
	}
	if f := stack(s.BodyFont); f != "" {
		b.WriteString("--serif: " + f + "; ")
	}
	if b.Len() == 0 {
		return ""
	}
	// The attribute makes this outrank a theme's own class.
	return "body[class] { " + b.String() + "}\n"
}

// look is what a page needs to know of the settings.
type look struct {
	Settings
	Style string // address of the settings' stylesheet, if they need one
}

func (s *server) settings(ctx context.Context) Settings {
	return published[Settings](ctx, s, SettingsKey)
}

// published reads what the owner set under one key. If that fails the blog goes
// on without it: a plain blog is better than no blog.
func published[T any](ctx context.Context, s *server, key string) T {
	var out, none T
	k, ok := s.store.(keyStore)
	if !ok {
		return none
	}
	v, found, err := k.SiteKey(ctx, key)
	if err == nil && found {
		err = json.Unmarshal([]byte(v), &out)
	}
	if err != nil {
		s.log.WarnContext(ctx, "site settings unavailable", "key", key, "err", err)
		return none
	}
	return out
}

type keyStore interface {
	SiteKey(context.Context, string) (string, bool, error)
}

func (s *server) look(ctx context.Context) look {
	l := look{Settings: s.settings(ctx)}
	if css := l.css(); css != "" {
		sum := sha256.Sum256([]byte(css))
		l.Style = "/site.css?v=" + hex.EncodeToString(sum[:6])
	}
	return l
}

func (s *server) siteStyle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(s.settings(r.Context()).css()))
}

// moved answers with a redirect if the address is an old one. It is asked only
// when nothing lives there, so a redirect can never hide a page.
func (s *server) moved(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	at := tidy(r.URL.Path)
	for _, d := range published[[]Redirect](r.Context(), s, RedirectsKey) {
		if tidy(d.From) == at {
			code := http.StatusMovedPermanently
			if d.Temporary {
				code = http.StatusFound
			}
			w.Header().Set("Cache-Control", "public, max-age=300")
			http.Redirect(w, r, d.To, code)
			return true
		}
	}
	return false
}
