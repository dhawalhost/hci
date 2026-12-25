package blog

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// VisitsSetting is the site key that says "off" when visits are not counted.
const VisitsSetting = "visits"

// Visit is one page view. Who is meaningless after the day it was made on.
type Visit struct {
	Who                           []byte
	Path, Source, Country, Device string
	Member                        bool // signed in; not who
}

// visitStore keeps the figures. A store without it counts nothing.
type visitStore interface {
	// VisitKey is today's random key, or nil if visits are not counted.
	VisitKey(ctx context.Context) ([]byte, error)
	Visit(ctx context.Context, v Visit) error
	// Click gives the address behind an email link, and counts it if who is set.
	Click(ctx context.Context, code string, who []byte) (string, error)
	Joined(ctx context.Context, email, path string, who []byte) error
}

// counter turns requests into figures. Pages are counted where they are served:
// it needs no script and no cookie, and the page arrives before the counting ends.
type counter struct {
	mu    sync.Mutex
	key   []byte
	until time.Time
	busy  chan struct{} // how many visits may be written at once
}

const visitWriters = 4

// robots also names link previews and feed readers: none of them is a reader.
var robots = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|preview|headless|lighthouse|monitor|facebookexternalhit|embedly|whatsapp|curl|wget|python|scrapy|feed|http-?client|go-http|java/|node|axios`)

// person says whether a request looks like somebody opening a page.
func person(r *http.Request) bool {
	h := r.Header
	if ua := h.Get("User-Agent"); !strings.HasPrefix(ua, "Mozilla/") || robots.MatchString(ua) {
		return false
	}
	if strings.Contains(h.Get("Sec-Purpose")+h.Get("Purpose")+h.Get("X-Moz"), "prefetch") {
		return false
	}
	dest := h.Get("Sec-Fetch-Dest") // older browsers do not send it
	return dest == "" || dest == "document"
}

// today returns the key of the day. It is asked for again each minute, so
// turning the counting off takes effect soon.
func (s *server) today(ctx context.Context, store visitStore) ([]byte, error) {
	s.count.mu.Lock()
	defer s.count.mu.Unlock()
	now := time.Now()
	if now.Before(s.count.until) {
		return s.count.key, nil
	}
	key, err := store.VisitKey(ctx)
	if err != nil {
		return nil, err
	}
	until := now.Add(time.Minute)
	if midnight := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour); until.After(midnight) {
		until = midnight
	}
	s.count.key, s.count.until = key, until
	return key, nil
}

// visitor is who is asking, for today only; nil if not a person or not counted.
func (s *server) visitor(ctx context.Context, store visitStore, r *http.Request) []byte {
	if !person(r) {
		return nil
	}
	key, err := s.today(ctx, store)
	if err != nil {
		s.log.WarnContext(ctx, "visits unavailable", "err", err)
	}
	if err != nil || len(key) == 0 {
		return nil
	}
	from := r.Header.Get("CF-Connecting-IP")
	if from == "" {
		from = client(r)
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(from + "\x00" + r.UserAgent()))
	return m.Sum(nil)[:16]
}

// seen counts a page view after the page is sent. When too many are being
// written already, it lets this one go: readers come before figures.
func (s *server) seen(r *http.Request) {
	store, ok := s.store.(visitStore)
	reader := readerOf(r)
	if !ok || r.Method != http.MethodGet || !person(r) || reader != nil && reader.Viewer || s.deskPass(r) != "" {
		return
	}
	select {
	case s.count.busy <- struct{}{}:
	default:
		return
	}
	v := Visit{Path: cut(r.URL.Path, 300), Source: s.source(r), Country: country(r), Device: device(r.UserAgent()), Member: reader != nil}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	go func() {
		defer func() { cancel(); <-s.count.busy }()
		if v.Who = s.visitor(ctx, store, r); v.Who == nil {
			return
		}
		if err := store.Visit(ctx, v); err != nil {
			s.log.WarnContext(ctx, "visit not counted", "err", err)
		}
	}()
}

func cut(s string, n int) string {
	if r := []rune(strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")); len(r) > n {
		return string(r[:n])
	} else {
		return string(r)
	}
}

var sourceName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,59}$`)

// sources gives one name to the many addresses of one place.
var sources = map[string]string{
	"t.co": "x.com", "twitter.com": "x.com", "lnkd.in": "linkedin.com", "com.linkedin.android": "linkedin.com", "youtu.be": "youtube.com",
	"news.ycombinator.com": "Hacker News", "out.reddit.com": "reddit.com", "old.reddit.com": "reddit.com", "com.reddit.frontpage": "reddit.com",
	"l.facebook.com": "facebook.com", "lm.facebook.com": "facebook.com", "m.facebook.com": "facebook.com", "l.instagram.com": "instagram.com",
	"go.bsky.app": "bsky.app", "com.google.android.gm": "mail.google.com", "com.google.android.googlequicksearchbox": "google",
}

var google = regexp.MustCompile(`^google\.[a-z.]{2,6}$`)

// source is where the reader came from: what the link says of itself, or the
// site it was on. Empty means nobody said.
func (s *server) source(r *http.Request) string {
	q := r.URL.Query()
	for _, k := range []string{"ref", "utm_source", "source"} {
		if v := strings.ToLower(strings.TrimSpace(q.Get(k))); sourceName.MatchString(v) {
			return known(v)
		}
	}
	u, err := url.Parse(r.Referer())
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if own, err := url.Parse(s.site.BaseURL); err == nil && host == own.Hostname() {
		return ""
	}
	if host = strings.TrimPrefix(host, "www."); !sourceName.MatchString(host) {
		return ""
	}
	return known(host)
}

func known(name string) string {
	if n, ok := sources[name]; ok {
		return n
	}
	if google.MatchString(name) {
		return "google"
	}
	return name
}

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

// country is what the network in front of us says; "XX" is its word for unknown.
func country(r *http.Request) string {
	if c := r.Header.Get("CF-IPCountry"); countryCode.MatchString(c) && c != "XX" {
		return c
	}
	return ""
}

func device(ua string) string {
	switch {
	case strings.Contains(ua, "iPad"), strings.Contains(ua, "Tablet"), strings.Contains(ua, "Android") && !strings.Contains(ua, "Mobile"):
		return "tablet"
	case strings.Contains(ua, "Mobi"):
		return "phone"
	}
	return "computer"
}

// follow sends the reader of an email on to where a link leads.
func (s *server) follow(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(visitStore)
	if !ok {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	to, err := store.Click(r.Context(), r.PathValue("code"), s.visitor(r.Context(), store, r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if to == "" {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	http.Redirect(w, r, to, http.StatusFound) // #nosec G710 -- only addresses stored from the owner's own emails
}

// joined notes which page a sign-up came from. A failure costs only the figure.
func (s *server) joined(r *http.Request, email string) {
	store, ok := s.store.(visitStore)
	if !ok {
		return
	}
	who := s.visitor(r.Context(), store, r)
	u, err := url.Parse(r.Referer())
	if who == nil || err != nil || u.Path == "" {
		return
	}
	if own, _ := url.Parse(s.site.BaseURL); own == nil || u.Host != own.Host && u.Host != r.Host {
		return // a form on another site: its path is not a page here
	}
	if err := store.Joined(r.Context(), email, cut(u.Path, 300), who); err != nil {
		s.log.WarnContext(r.Context(), "sign-up not credited", "err", err)
	}
}
