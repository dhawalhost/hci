package blog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
)

//go:embed templates/*.html static/style.css static/bricolage-1.ttf static/OFL.txt
var files embed.FS

const (
	listLimit = 500
	feedLimit = 20
)

type server struct {
	site  Site
	store Store
	log   *slog.Logger
	pages map[string]*template.Template
	css   []byte
	// cssVersion changes with the stylesheet, so a deploy is never styled by a cached one.
	cssVersion string
	about      template.HTML
	limit      limiter
}

type page struct {
	Image       string
	Site        Site
	CSSVersion  string
	Title       string // document title
	Description string
	Canonical   string
	Type        string // Open Graph type
	Posts       []Post
	Post        Post
	Body        template.HTML
	Topics      []string
	Topic       string
	Contents    []Heading
	Related     []Post
	Query       string
	Notice      notice
}

// NewHandler serves the site. ping may be nil; otherwise it backs /readyz.
func NewHandler(site Site, store Store, log *slog.Logger, ping func(context.Context) error) (http.Handler, error) {
	css, err := files.ReadFile("static/style.css")
	if err != nil {
		return nil, err
	}
	s := &server{site: site, store: store, log: log, css: css, pages: map[string]*template.Template{},
		about: template.HTML(ownedblog.RenderMarkdown(site.About))} // #nosec G203 -- renderer escapes raw HTML
	sum := sha256.Sum256(css)
	s.cssVersion = hex.EncodeToString(sum[:6])
	funcs := template.FuncMap{
		"date":    func(t time.Time) string { return t.UTC().Format("2 January 2006") },
		"minutes": minutes,
		"initial": func(name string) string {
			for _, r := range name {
				return strings.ToUpper(string(r))
			}
			return ""
		},
		"topicPath": func(t string) string { return "/topics/" + url.PathEscape(t) },
		"iso":       func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"day": func(a, b time.Time) bool {
			return a.UTC().Format(time.DateOnly) == b.UTC().Format(time.DateOnly)
		},
	}
	for _, name := range []string{"home", "post", "about", "missing", "search", "subscribe"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/cards.html", "templates/signup.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		s.pages[name] = t
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	if site.Media != nil {
		mux.Handle("GET /media/{name}", site.Media)
	}
	mux.HandleFunc("GET /posts/{slug}", s.post)
	mux.HandleFunc("GET /topics/{topic}", s.topic)
	mux.HandleFunc("GET /covers/{name}", s.cover)
	mux.HandleFunc("GET /about", s.aboutPage)
	mux.HandleFunc("GET /search", s.search)
	if site.Subscriptions != nil {
		mux.HandleFunc("GET /subscribe", s.subscribePage)
		mux.HandleFunc("POST /subscribe", s.subscribe)
		mux.HandleFunc("GET /confirm", s.confirmPage)
		mux.HandleFunc("POST /confirm", s.confirm)
		mux.HandleFunc("GET /unsubscribe", s.unsubscribePage)
		mux.HandleFunc("POST /unsubscribe", s.unsubscribe)
	}
	mux.HandleFunc("GET /feed.xml", s.feed)
	mux.HandleFunc("GET /sitemap.xml", s.sitemap)
	mux.HandleFunc("GET /robots.txt", s.robots)
	mux.HandleFunc("GET /indexnow/{file}", s.indexNowKey)
	mux.HandleFunc("GET /style.css", s.style)
	// The number in the name changes when the file does, so it can be cached for good.
	font, err := files.ReadFile("static/bricolage-1.ttf")
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /fonts/bricolage-1.ttf", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "font/ttf")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(font)
	})
	// The font's licence travels with the font.
	licence, err := files.ReadFile("static/OFL.txt")
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /fonts/OFL.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(licence)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if ping != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := ping(ctx); err != nil {
				log.WarnContext(r.Context(), "readiness failed", "err", err)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { s.missing(w, r, http.StatusNotFound) })
	return secure(mux), nil
}

// secure sets headers that hold even if the renderer were to let markup through:
// no scripts at all, styles only from this origin.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self' https:; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	p.Site, p.CSSVersion = s.site, s.cssVersion
	if p.Type == "" {
		p.Type = "website"
	}
	var buf bytes.Buffer
	if err := s.pages[name].Execute(&buf, p); err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status == http.StatusOK {
		w.Header().Set("Cache-Control", "public, max-age=60")
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "blog request failed", "path", r.URL.Path, "err", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}

func (s *server) postURL(slug string) string {
	return s.site.BaseURL + "/posts/" + url.PathEscape(slug)
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	posts, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", page{Title: s.site.Title, Description: s.site.Tagline,
		Canonical: s.site.BaseURL + "/", Posts: posts, Topics: topics(posts)})
}

func (s *server) topic(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := r.PathValue("topic")
	var posts []Post
	for _, p := range all {
		if slices.Contains(p.Tags, name) {
			posts = append(posts, p)
		}
	}
	if len(posts) == 0 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	s.render(w, r, http.StatusOK, "home", page{Title: name + " · " + s.site.Title, Description: "Posts about " + name,
		Canonical: s.site.BaseURL + "/topics/" + url.PathEscape(name), Posts: posts, Topics: topics(all), Topic: name})
}

func (s *server) cover(w http.ResponseWriter, r *http.Request) {
	slug, ok := strings.CutSuffix(r.PathValue("name"), ".svg")
	if !ok || len(slug) > 200 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(coverSVG(slug)))
}

func (s *server) post(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.Get(r.Context(), r.PathValue("slug"))
	switch {
	case errors.Is(err, ErrNotFound):
		s.missing(w, r, http.StatusNotFound)
	case errors.Is(err, ErrRemoved):
		s.missing(w, r, http.StatusGone)
	case err != nil:
		s.fail(w, r, err)
	default:
		all, err := s.store.List(r.Context(), listLimit)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.render(w, r, http.StatusOK, "post", page{Title: p.Title + " · " + s.site.Title, Description: p.Description,
			Canonical: s.postURL(p.Slug), Type: "article", Post: p, Image: s.absolute(p.Cover),
			Contents: contents(p.HTML), Related: related(p, all, 3),
			Body: template.HTML(p.HTML)}) // #nosec G203 -- produced by ownedblog.Render
	}
}

// absolute turns an uploaded picture's address into a whole one, for other sites.
func (s *server) absolute(u string) string {
	if strings.HasPrefix(u, "/") {
		return s.site.BaseURL + u
	}
	return u
}

func (s *server) aboutPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "about", page{Title: "About · " + s.site.Title, Description: s.site.Tagline,
		Canonical: s.site.BaseURL + "/about", Body: s.about})
}

func (s *server) missing(w http.ResponseWriter, r *http.Request, status int) {
	title := "Page not found"
	if status == http.StatusGone {
		title = "Post removed"
	}
	s.render(w, r, status, "missing", page{Title: title + " · " + s.site.Title, Post: Post{Title: title}})
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
}

type atomEntry struct {
	Title     string   `xml:"title"`
	ID        string   `xml:"id"`
	Link      atomLink `xml:"link"`
	Published string   `xml:"published"`
	Updated   string   `xml:"updated"`
	Summary   string   `xml:"summary,omitempty"`
	Content   struct {
		Type string `xml:"type,attr"`
		Body string `xml:",chardata"`
	} `xml:"content"`
}

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Author  string      `xml:"author>name"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

func (s *server) feed(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.List(r.Context(), feedLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := atomFeed{Title: s.site.Title, ID: s.site.BaseURL + "/", Author: s.site.Author,
		Links: []atomLink{{Href: s.site.BaseURL + "/"}, {Href: s.site.BaseURL + "/feed.xml", Rel: "self"}}}
	newest := time.Unix(0, 0)
	for _, p := range list {
		if p.Updated.After(newest) {
			newest = p.Updated
		}
		e := atomEntry{Title: p.Title, ID: s.postURL(p.Slug), Link: atomLink{Href: s.postURL(p.Slug)},
			Published: p.Published.UTC().Format(time.RFC3339), Updated: p.Updated.UTC().Format(time.RFC3339),
			Summary: p.Description}
		// Feed readers need whole addresses.
		e.Content.Type, e.Content.Body = "html", strings.ReplaceAll(p.HTML, `src="/media/`, `src="`+s.site.BaseURL+`/media/`)
		f.Entries = append(f.Entries, e)
	}
	f.Updated = newest.UTC().Format(time.RFC3339)
	writeXML(w, "application/atom+xml; charset=utf-8", f)
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

func (s *server) sitemap(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	set := struct {
		XMLName xml.Name     `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
		URLs    []sitemapURL `xml:"url"`
	}{URLs: []sitemapURL{{Loc: s.site.BaseURL + "/"}, {Loc: s.site.BaseURL + "/about"}}}
	for _, p := range list {
		set.URLs = append(set.URLs, sitemapURL{Loc: s.postURL(p.Slug), LastMod: p.Updated.UTC().Format(time.DateOnly)})
	}
	writeXML(w, "application/xml; charset=utf-8", set)
}

func writeXML(w http.ResponseWriter, contentType string, v any) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(v)
}

func (s *server) robots(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("User-agent: *\nAllow: /\nSitemap: " + s.site.BaseURL + "/sitemap.xml\n"))
}

// indexNowKey serves the key a search engine fetches to check that this site
// really asked for IndexNow pings. It exists only while the Search ping plugin is
// added, and answers 404 for any other name.
func (s *server) indexNowKey(w http.ResponseWriter, r *http.Request) {
	k, ok := s.store.(interface {
		SiteKey(context.Context, string) (string, bool, error)
	})
	if !ok {
		http.NotFound(w, r)
		return
	}
	key, found, err := k.SiteKey(r.Context(), "indexnow")
	if err != nil || !found || r.PathValue("file") != key+".txt" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(key))
}

func (s *server) style(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(s.css)
}
