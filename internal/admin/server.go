// Package admin is the owner's web editor: sign in, write, preview, publish.
// It is a separate program from the public blog, which stays read-only.
package admin

import (
	"cmp"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/social"
	"github.com/dhawalhost/hci/internal/staff"
)

//go:embed templates/*.html static/admin.css static/editor.js static/palette.js
var bundled embed.FS

// maxForm bounds a request: the largest Markdown body plus form fields, once encoded.
const maxForm = 7 << 20

// Config is what the admin needs to run.
type Config struct {
	BaseURL       string // where the admin is served, e.g. https://write.example.com
	Issuer        string
	ClientID      string
	ClientSecret  string
	AllowedEmails []string
	SessionKey    string
	WorkspaceID   identity.ID
}

// Entry is one row of the post list.
type Entry struct {
	ID      identity.ID
	Title   string
	Slug    string
	Cover   string
	Updated time.Time
	States  []State
	Emailed bool // sent to subscribers
	Page    bool
	At      *time.Time // when it goes out by itself
	For     []string   // the destinations it goes to then
	Mailed  bool       // and by email
	Version int64      // number of the latest saved revision
	Head    string     // id of that revision
	Authors []string   // slugs of who wrote it
	Tags    []string
	Access  []string // who may read all of it; empty: everybody
}

// State is how one post stands at one destination.
type State struct {
	ID          string // destination id
	URL         string // the copy there, if it has an address
	Draft       bool   // held there, but not public
	Destination string
	Status      publishing.PublicationStatus
	Behind      bool  // published, but not the latest saved version
	Live        int64 // revision number readers have there
}

// Lister reads the post list.
type Lister interface {
	Entries(ctx context.Context, workspaceID identity.ID) ([]Entry, error)
}

// Services are the same ones the API uses.
type Services struct {
	Content    *content.Service
	Publishing *publishing.Service
	Posts      Lister
	Media      *media.Store // uploaded pictures
	Files      *files.Store // sound, video and downloads
	Ping       func(context.Context) error

	Keys  *secrets.Store // nil: no HCI_SECRETS_KEY, so keys cannot be entered here
	DevTo KeyChecker
	Sites []Site  // publishing sites the owner can connect
	Data  Queries // workspace-wide lists for the management pages

	BlogURL   string // the public blog, for the "View blog" link
	BlogTitle string // shown as the editor's name

	Newsletter *newsletter.List // nil: email sign-up is off

	Plugins *plugins.Service // nil: the Plugins page is off

	Social *social.Service // nil: no blog address, or no HCI_SECRETS_KEY

	Fetch *plugins.Client // reads link previews; nil: links are added without one
	Wake  func()          // tells the worker a time was set; may be nil
}

// KeyChecker asks a destination whose key this is.
type KeyChecker interface {
	CheckKey(ctx context.Context, key string) (string, error)
}

type server struct {
	auth *authenticator
	svc  Services
	ws   identity.ID
	base *url.URL
	tmpl map[string]*template.Template
	log  *slog.Logger
}

// NewHandler discovers the sign-in provider and builds the admin.
func NewHandler(ctx context.Context, c Config, svc Services, log *slog.Logger, clock func() time.Time) (http.Handler, error) {
	base, err := url.Parse(c.BaseURL)
	if err != nil || base.Host == "" {
		return nil, errors.New("admin: invalid base URL")
	}
	a, err := newAuthenticator(ctx, c, clock)
	if err != nil {
		return nil, err
	}
	s := &server{auth: a, svc: svc, ws: c.WorkspaceID, base: base, log: log, tmpl: map[string]*template.Template{}}
	labels := map[publishing.PublicationStatus]string{publishing.StatusNotPublished: "not published",
		publishing.StatusOutOfSync: "changed at destination", publishing.StatusUnknown: "needs checking", publishing.StatusDraft: "draft there"}
	funcs := template.FuncMap{
		// dict hands a nested template more than one value.
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}
			return m
		}, "num": thousands, "day": func(v any) string {
			t, _ := v.(time.Time)
			if p, ok := v.(*time.Time); ok {
				t = *p
			}
			return t.UTC().Format("2 January")
		},
		"job": func(v any) string {
			switch fmt.Sprint(v) {
			case "create":
				return "First published"
			case "update":
				return "Updated"
			case "delete", "unpublish", "takedown":
				return "Taken down"
			}
			return strings.ReplaceAll(fmt.Sprint(v), "_", " ")
		},
		"place": func(kind string) string {
			if kind == ownedblog.Kind || kind == "Blog" {
				return "your blog"
			}
			if n := destinationNames[kind]; n != "" {
				return n
			}
			return kind
		},
		"has":   func(ids []int64, id int64) bool { return slices.Contains(ids, id) },
		"local": func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"words": func(v any) string { return strings.ReplaceAll(fmt.Sprint(v), "_", " ") }, "label": func(st publishing.PublicationStatus) string {
			if l := labels[st]; l != "" {
				return l
			}
			return string(st)
		}, "date": func(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04") + " UTC" }}
	for _, name := range []string{"signin", "home", "editor", "message", "connections", "activity", "conflicts", "conflict", "sources", "source", "approvals", "approval", "subscribers", "plugins", "plugin", "appearance", "comments", "snippets", "files", "pictures", "transfer", "readers", "person", "newsletters", "newsletter", "automations", "automation", "email", "accounts", "team", "member", "log", "social", "sites", "theme", "collections", "podcast", "language", "developers", "assistants", "erase"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(bundled, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		s.tmpl[name] = t
	}
	css, err := bundled.ReadFile("static/admin.css")
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if svc.Ping != nil && svc.Ping(r.Context()) != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	// The blog's stylesheet and font, so the preview looks like the post will.
	assets := blog.Assets()
	mux.Handle("GET /style.css", assets)
	mux.Handle("GET /fonts/", assets)
	mux.Handle("GET /effects/", assets)
	mux.HandleFunc("GET /admin.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(css)
	})
	script, err := bundled.ReadFile("static/editor.js")
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /editor.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(script)
	})
	palette, err := bundled.ReadFile("static/palette.js")
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /palette.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(palette)
	})
	mux.HandleFunc("GET /go.json", s.signedIn(s.jumps))
	if svc.Media != nil {
		mux.HandleFunc("POST /media", s.upload)
		// Pictures of unpublished posts are only for the signed-in writer here.
		mux.HandleFunc("GET /media/{name}", s.signedIn(func(w http.ResponseWriter, r *http.Request, _ session) {
			svc.Media.ServeHTTP(w, r)
		}))
		s.pictureRoutes(mux)
	}
	if svc.Files != nil {
		s.fileRoutes(mux)
	}
	mux.HandleFunc("POST /unfurl", s.signedIn(s.unfurl))
	mux.HandleFunc("GET /login", a.start)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("GET /{$}", s.signedIn(s.list))
	mux.HandleFunc("GET /posts", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/?"+r.URL.RawQuery, http.StatusSeeOther)
	})
	mux.HandleFunc("GET /new", s.signedIn(s.newPost))
	mux.HandleFunc("POST /new", s.signedIn(s.createPost))
	mux.HandleFunc("GET /posts/{id}", s.signedIn(s.editPost))
	mux.HandleFunc("POST /posts/{id}", s.signedIn(s.savePost))
	mux.HandleFunc("POST /posts/{id}/publish", s.signedIn(s.publish))
	mux.HandleFunc("POST /posts/{id}/takedown", s.signedIn(s.takedown))
	mux.HandleFunc("GET /subscribers", s.signedIn(s.subscribers))
	mux.HandleFunc("POST /subscribers/{id}/remove", s.signedIn(s.removeSubscriber))
	mux.HandleFunc("GET /approvals", s.signedIn(s.approvals))
	mux.HandleFunc("GET /approvals/{id}", s.signedIn(s.approval))
	mux.HandleFunc("POST /approvals/{id}", s.signedIn(s.decide))
	mux.HandleFunc("GET /connections", s.signedIn(s.connections))
	mux.HandleFunc("POST /connections/devto", s.signedIn(s.connectDevto))
	mux.HandleFunc("POST /connect-site/{kind}", s.signedIn(s.connectSite))
	mux.HandleFunc("POST /connections/{id}/forget", s.signedIn(s.forgetKey))
	if svc.Plugins != nil {
		s.pluginRoutes(mux)
	}
	if svc.Data.Pool != nil && svc.Newsletter != nil {
		s.mailRoutes(mux)
		s.memberRoutes(mux)
	}
	if svc.Data.Pool != nil {
		s.teamRoutes(mux)
		s.socialRoutes(mux)
		s.themeRoutes(mux)
		s.ownSiteRoutes(mux)
		s.barRoutes(mux)
		s.developerRoutes(mux)
		s.assistantRoutes(mux)
		s.eraseRoutes(mux)
		mux.HandleFunc("POST /posts/bulk", s.signedIn(s.bulk))
		mux.HandleFunc("GET /comments", s.signedIn(s.comments))
		mux.HandleFunc("POST /comments", s.signedIn(s.openComments))
		mux.HandleFunc("POST /comments/{id}", s.signedIn(s.decideComment))
		mux.HandleFunc("GET /appearance", s.signedIn(s.appearance))
		mux.HandleFunc("POST /appearance", s.signedIn(s.chooseTheme))
		mux.HandleFunc("POST /appearance/site", s.signedIn(s.saveSite))
		mux.HandleFunc("POST /posts/{id}/schedule", s.signedIn(s.setTime))
		mux.HandleFunc("POST /posts/{id}/unschedule", s.signedIn(s.cancelTime))
		mux.HandleFunc("POST /posts/{id}/share", s.signedIn(s.shareDraft))
		mux.HandleFunc("POST /posts/{id}/unshare", s.signedIn(s.unshareDraft))
		mux.HandleFunc("GET /readers", s.signedIn(s.readers))
		mux.HandleFunc("POST /readers/counting", s.signedIn(s.setCounting))
		mux.HandleFunc("GET /snippets", s.signedIn(s.snippets))
		mux.HandleFunc("GET /snippets.json", s.signedIn(s.snippetList))
		mux.HandleFunc("POST /snippets", s.signedIn(s.saveSnippet))
		mux.HandleFunc("GET /transfer", s.signedIn(s.transfer))
		mux.HandleFunc("GET /export.zip", s.signedIn(s.export))
		mux.HandleFunc("POST /import", s.signedIn(s.importBlog))
	}
	mux.HandleFunc("GET /activity", s.signedIn(s.activity))
	mux.HandleFunc("POST /activity/{id}", s.signedIn(s.act))
	mux.HandleFunc("GET /conflicts", s.signedIn(s.conflicts))
	mux.HandleFunc("GET /conflicts/{id}", s.signedIn(s.conflict))
	mux.HandleFunc("POST /conflicts/{id}", s.signedIn(s.resolve))
	mux.HandleFunc("GET /sources", s.signedIn(s.sources))
	mux.HandleFunc("POST /sources/import", s.signedIn(s.importFile))
	mux.HandleFunc("POST /sources", s.signedIn(s.registerSource))
	mux.HandleFunc("GET /sources/{id}", s.signedIn(s.source))
	mux.HandleFunc("POST /sources/{id}", s.signedIn(s.updateSource))
	mux.HandleFunc("POST /sources/{id}/file", s.signedIn(s.ingestFile))
	mux.HandleFunc("POST /logout", s.signedIn(func(w http.ResponseWriter, r *http.Request, _ session) {
		a.clearCookie(w, "session")
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}))
	return s.secure(mux), nil
}

func (s *server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; font-src 'self' https://cdn.fontshare.com; img-src 'self' https: blob:; media-src 'self' https:; frame-src 'self' "+ownedblog.FrameSources+"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if s.auth.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

type handler func(http.ResponseWriter, *http.Request, session)

// upload stores one picture. It answers the editor's script, so errors are JSON.
func (s *server) upload(w http.ResponseWriter, r *http.Request) {
	answer := func(status int, key, value string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{key: value})
	}
	if status, problem := s.fromScript(r); problem != "" {
		answer(status, "error", problem)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, media.MaxBytes+64<<10)
	file, _, err := r.FormFile("file")
	if err != nil {
		answer(http.StatusRequestEntityTooLarge, "error", "Choose one picture of at most 5 MB.")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		answer(http.StatusBadRequest, "error", "The upload was interrupted.")
		return
	}
	address, err := s.svc.Media.Save(r.Context(), data)
	switch {
	case errors.Is(err, media.ErrType) || errors.Is(err, media.ErrTooLarge):
		answer(http.StatusUnsupportedMediaType, "error", strings.ToUpper(err.Error()[:1])+err.Error()[1:]+".")
	case err != nil:
		s.log.Error("picture not stored", "err", err.Error())
		answer(http.StatusInternalServerError, "error", "The picture could not be saved.")
	default:
		answer(http.StatusOK, "url", address)
	}
}

// signedIn guards every page that reads or changes content. Writes also need the
// session's CSRF token and, if the browser says where it came from, this origin.
func (s *server) signedIn(next handler) http.HandlerFunc {
	return func(raw http.ResponseWriter, r *http.Request) {
		sess, ok := s.session(r)
		w := &desk{ResponseWriter: raw, who: sess.Who}
		if r.Method == http.MethodPost {
			limit := int64(maxForm)
			if r.URL.Path == "/import" && ok {
				limit = maxImport
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			parse := r.ParseForm
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				parse = func() error { return r.ParseMultipartForm(limit) }
			}
			if err := parse(); err != nil {
				s.message(w, r, http.StatusRequestEntityTooLarge, session{}, "Too large", "That is more text than one post can hold.", "")
				return
			}
			if !ok {
				// Hand the text back, so an expired session does not lose writing.
				s.message(w, r, http.StatusUnauthorized, session{}, "You are signed out",
					"Nothing was saved. Copy your text below, sign in again and paste it back.", r.PostForm.Get("body"))
				return
			}
			if o := r.Header.Get("Origin"); (o != "" && o != s.base.Scheme+"://"+s.base.Host) ||
				subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(sess.CSRF)) != 1 {
				s.message(w, r, http.StatusForbidden, sess, "Request refused", "Reload the page and try again.", r.PostForm.Get("body"))
				return
			}
		} else if !ok {
			p := page{Title: "Sign in", Next: "/login"}
			if r.URL.Path == allowPath {
				p.Next += "?" + url.Values{"next": {r.URL.RequestURI()}}.Encode()
			}
			s.render(w, http.StatusOK, "signin", p)
			return
		}
		if !s.may(w, r, sess) {
			return
		}
		next(w, r, sess)
		if w.status < http.StatusBadRequest {
			s.note(r, sess, w.detail)
			if r.Method == http.MethodPost {
				s.wake() // a plugin or webhook may be waiting to hear of it
			}
		}
	}
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	sess, err := s.auth.finish(w, r, func(sess *session) bool { return s.enter(r.Context(), sess) })
	if err != nil {
		s.log.Warn("sign-in refused", "reason", err.Error())
		s.message(w, r, http.StatusForbidden, session{}, "Not signed in", strings.ToUpper(err.Error()[:1])+err.Error()[1:]+".", "")
		return
	}
	s.note(r, sess, "")
	http.Redirect(w, r, cmp.Or(sess.next, "/"), http.StatusSeeOther)
}

type page struct {
	Readers *readersPage
	Title   string
	Email   string
	CSRF    string
	Message string
	Text    string // the user's own text, handed back
	Entries []Entry
	Editor  *editorPage
	Query   string
	Show    string
	Tabs    []tab

	Next        string       // where signing in starts
	Effect      *blog.Effect // what moves behind the page; nil: nothing
	Assistants  *assistantsPage
	Section     string // which menu entry is current
	Connections *connectionsPage
	Activity    []ActivityRow
	Conflicts   []ConflictRow
	Conflict    *conflictPage
	Sources     *sourcesPage
	Source      *sourcePage
	Approvals   []approvalRow
	Approval    *approvalPage
	Subscribers *subscribersPage
	Letters     *newslettersPage
	PostMail    *postMail
	Part        string // which page of the section
	Home        *homePage
	Appearance  *appearancePage
	OwnSite     *ownSitePage
	Comments    *commentsPage
	Accounts    *accountsPage
	Plugins     *pluginsPage
	Snippets    *snippetsPage
	Files       *filesPage
	Pictures    *picturesPage
	Transfer    *transferPage
	Team        *teamPage
	Log         *logPage
	Social      *socialPage
	Open        string // the bundled plugin whose form was just submitted
	Plugin      *pluginPage
	Developers  *developersPage
	Erase       *erasePage

	CanShare    bool // drafts can be shown on the blog by a private link
	HasPlugins  bool // the menu shows Plugins
	HasFiles    bool
	HasPictures bool
	HasTeam     bool
	HasSocial   bool
	Me          staff.Person // who is looking

	Waiting, Asking, Clashing, Commented, News int // menu marks
	BlogURL, Blog                              string
}

type tab struct {
	Name, URL string
	Count     int
	Current   bool
}

// May reports whether the person looking has at least this role.
func (p page) May(role string) bool { return p.Me.Role >= staff.RoleOf(role) }

func (s *server) render(w http.ResponseWriter, status int, name string, p page) {
	if d, ok := w.(*desk); ok {
		p.Me = d.who
	}
	if p.Email != "" && p.Editor == nil {
		p.BlogURL, p.Blog = s.svc.BlogURL, s.svc.BlogTitle
		if p.Blog == "" {
			p.Blog = "Editor"
		}
		if p.May("editor") {
			s.badges(&p)
		}
		p.Effect = s.effect()
		p.HasTeam = s.svc.Data.Pool != nil
		p.HasPictures = s.svc.Media != nil
		p.HasPlugins, p.HasFiles, p.HasSocial = s.svc.Plugins != nil, s.svc.Files != nil, s.svc.Social != nil
	}
	p.CanShare = s.svc.Data.Pool != nil && s.svc.BlogURL != ""
	var b strings.Builder
	if err := s.tmpl[name].Execute(&b, p); err != nil {
		s.log.Error("template failed", "page", name, "err", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(b.String()))
}

// badges counts what waits, for the menu. A failure only hides the numbers.
// effect is the blog's, if the owner wants it here too. Never while writing.
func (s *server) effect() *blog.Effect {
	if s.svc.Data.Pool == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	v, err := s.svc.Data.SiteSettings(ctx, s.ws)
	if err != nil {
		s.log.Warn("effect unavailable", "err", err.Error())
		return nil
	}
	if !v.Effect.Desk {
		return nil
	}
	return v.Effect.Now(time.Now())
}

func (s *server) badges(p *page) {
	if s.svc.Data.Pool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.svc.Social != nil {
		if n, err := s.svc.Social.Unseen(ctx); err == nil {
			p.News = n
		}
	}
	todo, err := s.svc.Data.Todo(ctx, s.ws)
	if err != nil {
		s.log.Warn("menu counts unavailable", "err", err.Error())
		return
	}
	for _, t := range todo {
		switch t.Kind {
		case "approval":
			p.Asking++
			p.Waiting++
		case "comment":
			p.Commented++
			p.Waiting++
		case "conflict":
			p.Clashing++
			p.Waiting++
		}
	}
}

func (s *server) message(w http.ResponseWriter, _ *http.Request, status int, sess session, title, msg, text string) {
	s.render(w, status, "message", page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Message: msg, Text: text})
}
