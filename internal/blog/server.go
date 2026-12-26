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
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/social"
)

//go:embed templates/*.html static/style.css static/themes.css static/line.css static/options.css static/bricolage-1.ttf static/OFL.txt static/client.js static/effects/*.css static/effects/*.js static/effects/*.svg
var files embed.FS

const (
	listLimit = 500
	feedLimit = 20
)

type server struct {
	site  Site
	store Store
	log   *slog.Logger
	funcs template.FuncMap // those that do not depend on the language
	css   []byte
	// cssVersion changes with the stylesheet, so a deploy is never styled by a cached one.
	cssVersion   string
	about        template.HTML
	limit        limiter
	commentLimit limiter
	signInLimit  limiter
	count        counter
	shapes       shapes
	speech       speech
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
	Authors     []Author // who wrote the post
	Body        template.HTML
	Topics      []string
	Topic       string
	Contents    []Heading
	Related     []Post
	Query       string
	Notice      notice
	Theme       string
	Preview     bool // a theme being tried, not the chosen one
	Reading     appearance
	Path        string // where the reader is, to come back to
	Years       []Year
	Series      []Series
	Parts       *Series
	Older       *Post
	Newer       *Post
	Talk        *talk

	Look       look
	Class      string            // the theme's choices, as classes
	Sets       map[string]string // the same, by option
	ThemeStyle string            // address of the owner's stylesheet
	Lang, Dir  string
	Heading    string // what a list of only some posts is called
	Desk       string // address of the editor, for somebody from the team
	Hidden     bool   // not for search engines or caches: a draft behind a private link, an account
	Gift       bool   // opened with a gift link

	Accounts bool    // readers can sign in
	Reader   *Reader // who is
	Gate     *gate   // there is more, which this reader cannot read
	SignIn   *signIn
	Account  *accountPage
	Data     any // schema.org description, for search engines
	Shares   []Link
	About    TopicInfo
	Feed     string // a feed of just these posts

	Effect      *Effect     // nil: none
	Social      *socialView // nil: not on the social web
	Note        *Note
	ActivityURL string // the same thing, for other servers
}

// NewHandler serves the site. ping may be nil; otherwise it backs /readyz.
func NewHandler(site Site, store Store, log *slog.Logger, ping func(context.Context) error) (http.Handler, error) {
	css, err := files.ReadFile("static/style.css")
	if err != nil {
		return nil, err
	}
	themed, err := files.ReadFile("static/themes.css")
	if err != nil {
		return nil, err
	}
	css = append(css, themed...)
	line, err := files.ReadFile("static/line.css")
	if err != nil {
		return nil, err
	}
	options, err := files.ReadFile("static/options.css")
	if err != nil {
		return nil, err
	}
	css = append(append(css, line...), options...)
	s := &server{count: counter{busy: make(chan struct{}, visitWriters)}, site: site, store: store, log: log, css: css,
		about: template.HTML(ownedblog.RenderMarkdown(site.About))} // #nosec G203 -- renderer escapes raw HTML
	sum := sha256.Sum256(css)
	s.cssVersion = hex.EncodeToString(sum[:6])
	s.funcs = template.FuncMap{
		"minutes": minutes,
		"said":    func(p page, c Comment) commentView { return commentView{c, p} },
		"iso10":   func(t time.Time) string { return t.UTC().Format(time.DateOnly) },
		"initial": func(name string) string {
			for _, r := range name {
				return strings.ToUpper(string(r))
			}
			return ""
		},
		"topicPath":  topicPath,
		"seriesPath": func(t string) string { return "/series/" + url.PathEscape(t) },
		"labels":     labels,
		"bare":       func(u string) string { return strings.TrimSuffix(strings.TrimPrefix(u, "https://"), "/") },
		"seriesOf":   seriesName,
		"sized":      sized,
		"stops":      stops,
		"arrive":     arrive,
		"firstStops": firstStops,
		"turn":       turn,
		"here":       func(at, path string) bool { p, _, _ := strings.Cut(at, "?"); return p == path },
		"inc":        func(i int) int { return i + 1 },
		"iso":        func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"day": func(a, b time.Time) bool {
			return a.UTC().Format(time.DateOnly) == b.UTC().Format(time.DateOnly)
		},
	}
	if s.speech.last, err = s.compile(Words{}); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	if site.Files != nil {
		mux.Handle("GET /files/{id}/{name}", site.Files)
	}
	if site.Media != nil {
		mux.Handle("GET /media/{name}", site.Media)
	}
	mux.HandleFunc("GET /posts/{slug}", s.post)
	mux.HandleFunc("POST /posts/{slug}/comments", s.comment)
	mux.HandleFunc("POST /posts/{slug}/comments/{id}", s.commentAct)
	mux.HandleFunc("GET /gift/{token}", s.gift)
	mux.HandleFunc("GET /topics/{topic}", s.topic)
	mux.HandleFunc("GET /topics/{topic}/feed.xml", s.topicFeed)
	mux.HandleFunc("GET /preview/{token}", s.draft)
	mux.HandleFunc("GET /{page}", s.page)
	mux.HandleFunc("GET /l/{code}", s.follow)
	mux.HandleFunc("GET /site.css", s.siteStyle)
	mux.HandleFunc("GET /theme/{name}", s.themeStyle)
	mux.HandleFunc("GET /podcast.xml", s.podcast)
	mux.HandleFunc("GET /podcast/{key}", s.ownPodcast)
	mux.HandleFunc("GET /staff/{token}", s.deskEnter)
	mux.HandleFunc("POST /staff/leave", s.deskLeave)
	mux.HandleFunc("GET /covers/{name}", s.cover)
	mux.HandleFunc("GET /about", s.aboutPage)
	mux.HandleFunc("GET /authors/{slug}", s.author)
	mux.HandleFunc("GET /search", s.search)
	s.socialRoutes(mux)
	mux.HandleFunc("GET /archive", s.archive)
	mux.HandleFunc("GET /series/{name}", s.series)
	mux.HandleFunc("GET /llms.txt", s.llms)
	mux.HandleFunc("POST /appearance", s.setAppearance)
	if site.Subscriptions != nil {
		mux.HandleFunc("GET /subscribe", s.subscribePage)
		mux.HandleFunc("POST /subscribe", s.subscribe)
		mux.HandleFunc("GET /confirm", s.confirmPage)
		mux.HandleFunc("POST /confirm", s.confirm)
		mux.HandleFunc("GET /unsubscribe", s.unsubscribePage)
		mux.HandleFunc("POST /unsubscribe", s.unsubscribe)
		mux.HandleFunc("GET /email", s.choices)
		mux.HandleFunc("POST /email", s.choose)
		mux.HandleFunc("GET /sign-in", s.signInPage)
		mux.HandleFunc("POST /sign-in", s.signInAsk)
		mux.HandleFunc("POST /sign-in/code", s.signInCode)
		mux.HandleFunc("GET /sign-in/link", s.signInLinkPage)
		mux.HandleFunc("POST /sign-in/link", s.signInLink)
		mux.HandleFunc("POST /sign-out", s.signOut)
		mux.HandleFunc("GET /account", s.accountPage)
		mux.HandleFunc("POST /account", s.saveAccount)
		mux.HandleFunc("POST /account/delete", s.deleteAccount)
		mux.HandleFunc("POST /account/podcast", s.makePodcast)
		mux.HandleFunc("GET /feedback", s.feedbackPage)
		mux.HandleFunc("POST /feedback", s.feedback)
	}
	mux.HandleFunc("GET /feed.xml", s.feed)
	mux.HandleFunc("GET /sitemap.xml", s.sitemap)
	mux.HandleFunc("GET /robots.txt", s.robots)
	mux.HandleFunc("GET /indexnow/{file}", s.indexNowKey)
	mux.HandleFunc("GET /style.css", s.style)
	mux.HandleFunc("GET /effect", s.currentEffect)
	mux.HandleFunc("GET /effect/script", s.currentEffectScript)
	effectRoutes(mux)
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
	if err := s.apiRoutes(mux); err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /", s.otherwise)
	return secure(remember(s.withReader(mux))), nil
}

// secure sets headers that hold even if the renderer were to let markup through:
// no scripts at all (but see Effect.Inline), styles only from this origin. The Line theme's typeface may
// not be handed on, so it comes from its maker's own server.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'none'; style-src 'self'; font-src 'self' https://cdn.fontshare.com; img-src 'self' https:; media-src 'self' https:; frame-src "+ownedblog.FrameSources+"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	p.Site, p.CSSVersion = s.site, s.cssVersion
	theme, preview := s.theme(r)
	p.Preview, p.Look, p.Desk = preview, s.look(r.Context()), s.desk(r)
	p.dress(theme)
	words := s.words(r.Context())
	p.Lang, p.Dir = words.Tag(), words.Dir()
	if own, ok := strings.CutSuffix(p.Title, " · "+s.site.Title); ok && p.Post.ID == "" {
		p.Title = words.Tell(own) + " · " + s.site.Title
	}
	p.Reader = readerOf(r)
	if p.Social = s.social(r, p.Post); p.Social == nil {
		p.ActivityURL = ""
	}
	_, p.Accounts = s.accounts(r.Context())
	if !inAudience(p.Look.AnnouncementFor, p.Reader) {
		p.Look.Announcement = Link{}
	}
	if p.Image == "" {
		p.Image = s.absolute(p.Look.SocialImage)
	}
	p.Reading, p.Path = readAppearance(r), r.URL.RequestURI()
	var tried bool
	p.Effect, tried = effect(r, p.Look.Effect)
	p.Preview = p.Preview || tried
	if p.Effect != nil && !p.Reading.Still {
		w.Header().Set("Content-Security-Policy", p.Effect.allow(w.Header().Get("Content-Security-Policy")))
	}
	if p.Type == "" {
		p.Type = "website"
	}
	var buf bytes.Buffer
	if err := words.pages[name].Execute(&buf, p); err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A page dressed for one reader must not be handed to the next.
	w.Header().Set("Vary", "Cookie, Accept")
	if s.session(r) != "" || p.Desk != "" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else if status == http.StatusOK {
		if _, err := r.Cookie(appearanceCookie); p.Hidden {
			w.Header().Set("Cache-Control", "no-store")
		} else if err == nil || p.Preview {
			w.Header().Set("Cache-Control", "private, max-age=60")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=60")
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
	if status == http.StatusOK && !p.Hidden && !p.Preview && name != "subscribe" {
		s.seen(r)
	}
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "blog request failed", "path", r.URL.Path, "err", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}

func topicPath(topic string) string { return "/topics/" + url.PathEscape(topic) }

// at is the whole address of a post or page.
func (s *server) at(p Post) string { return s.site.BaseURL + p.Path() }

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	if s.elsewhere(w, r, social.Actor(s.site.BaseURL)) {
		return
	}
	s.ahead(r, true, false)
	chosen := s.settings(r.Context())
	if s.frontPage(w, r, chosen.Home) {
		return
	}
	posts, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	posts = chosen.atHome(posts)
	s.render(w, r, http.StatusOK, "home", page{Title: s.site.Title, Description: s.site.Tagline,
		Canonical: s.site.BaseURL + "/", ActivityURL: social.Actor(s.site.BaseURL), Posts: lead(posts), Years: byYear(posts), Series: seriesList(posts), Topics: topics(posts)})
}

// aboutTopic lists the posts on the topic in the address. ok is false once it has answered.
func (s *server) aboutTopic(w http.ResponseWriter, r *http.Request) (name string, posts, all []Post, ok bool) {
	s.ahead(r, true, false)
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name = r.PathValue("topic")
	for _, p := range all {
		if slices.Contains(labels(p.Tags), name) {
			posts = append(posts, p)
		}
	}
	if len(posts) == 0 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	return name, posts, all, true
}

func (s *server) topicFeed(w http.ResponseWriter, r *http.Request) {
	name, posts, _, ok := s.aboutTopic(w, r)
	if ok {
		at := s.site.BaseURL + topicPath(name)
		s.writeFeed(w, r, name+" · "+s.site.Title, at, at+"/feed.xml", posts[:min(feedLimit, len(posts))])
	}
}

func (s *server) topic(w http.ResponseWriter, r *http.Request) {
	name, posts, all, ok := s.aboutTopic(w, r)
	if !ok {
		return
	}
	info := s.settings(r.Context()).Topics[name]
	description := info.About
	if description == "" {
		description = s.tell(r.Context(), "Posts about %s", name)
	}
	s.render(w, r, http.StatusOK, "home", page{Title: name + " · " + s.site.Title, Description: description, About: info,
		Image: s.absolute(info.Cover), Feed: topicPath(name) + "/feed.xml",
		Heading:   s.tell(r.Context(), "Posts about %s", name),
		Canonical: s.site.BaseURL + topicPath(name), Posts: posts, Years: byYear(posts), Series: seriesList(all), Topics: topics(all), Topic: name})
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

// gone answers for a post that cannot be read.
func (s *server) gone(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		s.missing(w, r, http.StatusNotFound)
	case errors.Is(err, ErrRemoved):
		s.missing(w, r, http.StatusGone)
	default:
		s.fail(w, r, err)
	}
}

func (s *server) post(w http.ResponseWriter, r *http.Request) {
	// A slug holds no dots, so ".md" can only be asking for the Markdown.
	if slug, ok := strings.CutSuffix(r.PathValue("slug"), ".md"); ok {
		s.markdown(w, r, slug)
		return
	}
	s.showPost(w, r, http.StatusOK, r.PathValue("slug"), nil)
}

// showPost draws a post. draft is a comment being handed back to its writer.
func (s *server) showPost(w http.ResponseWriter, r *http.Request, status int, slug string, draft *talk) {
	s.ahead(r, true, true)
	p, err := s.store.Get(r.Context(), slug)
	if err != nil {
		s.gone(w, r, err)
		return
	}
	if p.Page {
		http.Redirect(w, r, p.Path(), http.StatusMovedPermanently)
		return
	}
	if s.elsewhere(w, r, social.PostURI(s.site.BaseURL, p.ID)) {
		return
	}
	gate, err := s.forReader(r, &p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var section *talk
	if gate == nil {
		section = s.section(r, p, draft)
	}
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	older, newer := neighbours(p, all)
	v := s.article(r.Context(), p)
	v.Contents, v.Related, v.Parts, v.Older, v.Newer, v.Talk = contents(p.HTML), related(p, all, 3), inSeries(p, all), older, newer, section
	v.Shares, v.Gate, v.ActivityURL = shares(p.Title, s.at(p)), gate, social.PostURI(s.site.BaseURL, p.ID)
	s.render(w, r, status, "post", v)
}

// article is the head of a post's or page's document.
func (s *server) article(ctx context.Context, p Post) page {
	first := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	title := first(p.SearchTitle, p.Title+" · "+s.site.Title)
	v := page{Title: title, Description: first(p.SearchDescription, p.Description), Canonical: first(p.Original, s.at(p)),
		Type: "article", Post: p, Authors: s.writtenBy(p, s.authors(ctx)), Image: s.absolute(first(p.SocialImage, p.Cover)),
		Body: template.HTML(s.fitted(ctx, p.HTML))} // #nosec G203 -- produced by ownedblog.Render
	kind := "BlogPosting"
	if p.Page {
		v.Type, kind = "website", "WebPage"
	}
	data := map[string]any{"@context": "https://schema.org", "@type": kind, "headline": p.Title, "name": p.Title, "url": v.Canonical,
		"datePublished": p.Published.UTC().Format(time.RFC3339), "dateModified": p.Updated.UTC().Format(time.RFC3339),
		"author":    s.credit(v.Authors),
		"publisher": map[string]any{"@type": "Organization", "name": s.site.Title, "url": s.site.BaseURL + "/"}}
	if v.Description != "" {
		data["description"] = v.Description
	}
	if len(p.Access) > 0 {
		data["isAccessibleForFree"] = false
	}
	if v.Image != "" {
		data["image"] = v.Image
	}
	if t := labels(p.Tags); len(t) > 0 {
		data["keywords"] = strings.Join(t, ", ")
	}
	v.Data = data
	return v
}

// shares are plain links: the sites learn of the reader only if they are followed.
func shares(title, at string) []Link {
	q := func(base string, kv ...string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return base + "?" + strings.ReplaceAll(v.Encode(), "+", "%20")
	}
	return []Link{
		{"LinkedIn", q("https://www.linkedin.com/sharing/share-offsite/", "url", at)},
		{"X", q("https://x.com/intent/post", "text", title, "url", at)},
		{"Bluesky", q("https://bsky.app/intent/compose", "text", title+" "+at)},
		{"WhatsApp", q("https://wa.me/", "text", title+" "+at)},
		{"Email", q("mailto:", "subject", title, "body", at)},
	}
}

// page serves a page at /its-name. A post asked for that way, as other blogs
// address them, is sent to where it lives.
func (s *server) page(w http.ResponseWriter, r *http.Request) {
	s.ahead(r, false, true)
	chosen := s.settings(r.Context())
	if c, ok := chosen.collection(r.PathValue("page")); ok {
		s.showCollection(w, r, c)
		return
	}
	p, err := s.store.Get(r.Context(), r.PathValue("page"))
	switch {
	case err != nil:
		s.gone(w, r, err)
	case !p.Page:
		http.Redirect(w, r, p.Path(), http.StatusMovedPermanently)
	case p.Slug == chosen.Home: // it lives at the front
		http.Redirect(w, r, "/", http.StatusFound)
	default:
		s.showPage(w, r, p)
	}
}

func (s *server) showPage(w http.ResponseWriter, r *http.Request, p Post) {
	gate, err := s.forReader(r, &p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := s.article(r.Context(), p)
	v.Gate = gate
	if r.URL.Path == "/" && p.Original == "" {
		v.Canonical = s.site.BaseURL + "/"
	}
	s.render(w, r, http.StatusOK, "about", v)
}

// draft shows an unpublished post to someone holding its private link.
func (s *server) draft(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(interface {
		Draft(context.Context, string) (Post, error)
	})
	if !ok || len(r.PathValue("token")) > 100 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	p, err := store.Draft(r.Context(), r.PathValue("token"))
	if err != nil {
		s.gone(w, r, err)
		return
	}
	// The address is a secret: do not hand it to the places the draft links to.
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, r, http.StatusOK, "post", page{Title: p.Title + " · draft", Type: "article", Hidden: true, Post: p, Authors: s.writtenBy(p, nil),
		Body: template.HTML(s.fitted(r.Context(), p.HTML))}) // #nosec G203 -- produced by ownedblog.Render
}

// absolute turns an uploaded picture's address into a whole one, for other sites.
func (s *server) absolute(u string) string {
	if strings.HasPrefix(u, "/") {
		return s.site.BaseURL + u
	}
	return u
}

func (s *server) aboutPage(w http.ResponseWriter, r *http.Request) {
	// A page the owner published as "about" replaces the text from the settings file.
	if p, err := s.store.Get(r.Context(), "about"); err == nil && p.Page {
		s.showPage(w, r, p)
		return
	}
	s.render(w, r, http.StatusOK, "about", page{Title: "About · " + s.site.Title, Description: s.site.Tagline,
		Canonical: s.site.BaseURL + "/about", Body: s.about})
}

func (s *server) missing(w http.ResponseWriter, r *http.Request, status int) {
	if s.moved(w, r) {
		return
	}
	// Other blogs end their addresses with a slash.
	if at := tidy(r.URL.Path); r.Method == http.MethodGet && at != r.URL.Path && strings.HasPrefix(at, "/") && !strings.HasPrefix(at, "//") {
		http.Redirect(w, r, (&url.URL{Path: at, RawQuery: r.URL.RawQuery}).RequestURI(), http.StatusMovedPermanently)
		return
	}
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
	Title     string       `xml:"title"`
	ID        string       `xml:"id"`
	Link      atomLink     `xml:"link"`
	Published string       `xml:"published"`
	Updated   string       `xml:"updated"`
	Summary   string       `xml:"summary,omitempty"`
	Authors   []atomPerson `xml:"author"` // none: the feed's own
	Content   struct {
		Type string `xml:"type,attr"`
		Body string `xml:",chardata"`
	} `xml:"content"`
}

type atomPerson struct {
	Name string `xml:"name"`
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
	s.writeFeed(w, r, s.site.Title, s.site.BaseURL+"/", s.site.BaseURL+"/feed.xml", list)
}

func (s *server) writeFeed(w http.ResponseWriter, r *http.Request, title, home, self string, list []Post) {
	f := atomFeed{Title: title, ID: home, Author: s.site.Author, Links: []atomLink{{Href: home}, {Href: self, Rel: "self"}}}
	newest, known := time.Unix(0, 0), s.authors(r.Context())
	for _, p := range list {
		if p.Updated.After(newest) {
			newest = p.Updated
		}
		e := atomEntry{Title: p.Title, ID: s.at(p), Link: atomLink{Href: s.at(p)},
			Published: p.Published.UTC().Format(time.RFC3339), Updated: p.Updated.UTC().Format(time.RFC3339),
			Summary: p.Description}
		if len(p.Authors) > 0 {
			for _, a := range s.writtenBy(p, known) {
				e.Authors = append(e.Authors, atomPerson{a.Name})
			}
		}
		// Feed readers need whole addresses.
		e.Content.Type, e.Content.Body = "html", ownedblog.Whole(ownedblog.Portable(p.HTML), s.site.BaseURL)
		if len(p.Access) > 0 {
			e.Content.Body += "<p>" + content.RestNote(p.Access) + "</p>\n"
		}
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
	home := s.settings(r.Context()).Home
	list, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	set := struct {
		XMLName xml.Name     `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
		URLs    []sitemapURL `xml:"url"`
	}{URLs: []sitemapURL{{Loc: s.site.BaseURL + "/"}, {Loc: s.site.BaseURL + "/about"}, {Loc: s.site.BaseURL + "/archive"}}}
	if pages, ok := s.store.(interface {
		Pages(context.Context) ([]Post, error)
	}); ok {
		more, err := pages.Pages(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, p := range more {
			if p.Slug != "about" && p.Slug != home { // listed already
				list = append(list, p)
			}
		}
	}
	wrote := map[string]bool{}
	for _, p := range list {
		for _, a := range p.Authors {
			wrote[a] = wrote[a] || !p.Page
		}
	}
	for slug, a := range s.authors(r.Context()) {
		if wrote[slug] {
			set.URLs = append(set.URLs, sitemapURL{Loc: s.site.BaseURL + a.Path()})
		}
	}
	for _, c := range s.settings(r.Context()).Collections {
		set.URLs = append(set.URLs, sitemapURL{Loc: s.site.BaseURL + "/" + c.Path})
	}
	slices.SortFunc(set.URLs[3:], func(a, b sitemapURL) int { return strings.Compare(a.Loc, b.Loc) })
	for _, p := range list {
		if p.Original != "" {
			continue // search engines should list the original
		}
		set.URLs = append(set.URLs, sitemapURL{Loc: s.at(p), LastMod: p.Updated.UTC().Format(time.DateOnly)})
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
