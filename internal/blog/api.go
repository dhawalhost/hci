package blog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
)

// The read API gives what anybody can read on the blog as JSON, without a key.
// It never looks at who is asking: a post for members gives its open beginning
// and nothing more, so an answer may be cached and handed to anybody.

const (
	apiPage    = 15 // posts at a time, unless asked otherwise
	apiPageMax = 100
)

type apiAuthor struct {
	Slug    string `json:"slug"` // empty: the blog's own author
	Name    string `json:"name"`
	Bio     string `json:"bio,omitempty"`
	Picture string `json:"picture,omitempty"`
	Website string `json:"website,omitempty"`
	URL     string `json:"url"`
}

type apiPost struct {
	ID          string      `json:"id"`
	Slug        string      `json:"slug"`
	URL         string      `json:"url"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Topics      []string    `json:"topics"`
	Authors     []apiAuthor `json:"authors,omitempty"`
	Cover       string      `json:"cover,omitempty"`
	Original    string      `json:"original,omitempty"` // where it first appeared, if not here
	PublishedAt time.Time   `json:"published_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
	Minutes     int         `json:"minutes"` // to read
	// Access says who can read all of it: "everybody", or "some" when what is here
	// is only the open beginning.
	Access string  `json:"access"`
	HTML   *string `json:"html,omitempty"`
}

func (s *server) apiRoutes(mux *http.ServeMux) error {
	client, err := files.ReadFile("static/client.js")
	if err != nil {
		return err
	}
	mux.HandleFunc("GET /api/client.js", func(w http.ResponseWriter, r *http.Request) {
		s.open(w, r, "text/javascript; charset=utf-8", client)
	})
	mux.HandleFunc("GET /api/v1/site", s.apiSite)
	mux.HandleFunc("GET /api/v1/posts", s.apiPosts)
	mux.HandleFunc("GET /api/v1/posts/{slug}", s.apiOne(false))
	mux.HandleFunc("GET /api/v1/pages", s.apiPages)
	mux.HandleFunc("GET /api/v1/pages/{slug}", s.apiOne(true))
	mux.HandleFunc("GET /api/v1/topics", s.apiTopics)
	mux.HandleFunc("GET /api/v1/authors", s.apiAuthors)
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, _ *http.Request) {
		apiRefuse(w, http.StatusNotFound, "There is nothing at this address.")
	})
	return nil
}

// open answers with something any site's scripts may read and any cache may keep.
func (s *server) open(w http.ResponseWriter, r *http.Request, kind string, body []byte) {
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:12]) + `"`
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Cache-Control", "public, max-age=60")
	h.Set("ETag", tag)
	if slices.Contains(strings.Split(strings.ReplaceAll(strings.ReplaceAll(r.Header.Get("If-None-Match"), "W/", ""), " ", ""), ","), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", kind)
	_, _ = w.Write(body)
}

func (s *server) apiSay(w http.ResponseWriter, r *http.Request, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		s.apiFail(w, r, err)
		return
	}
	s.open(w, r, "application/json", b)
}

func apiRefuse(w http.ResponseWriter, status int, why string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": why})
}

func (s *server) apiFail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "blog api failed", "path", r.URL.Path, "err", err)
	apiRefuse(w, http.StatusInternalServerError, "Something went wrong.")
}

func (s *server) apiAuthor(a Author) apiAuthor {
	return apiAuthor{Slug: a.Slug, Name: a.Name, Bio: a.Bio, Picture: s.absolute(a.Picture), Website: a.Website, URL: s.site.BaseURL + a.Path()}
}

func (s *server) apiPost(p Post, known map[string]Author, body bool) apiPost {
	out := apiPost{ID: p.ID, Slug: p.Slug, URL: s.at(p), Title: p.Title, Description: p.Description, Topics: p.Tags, Cover: s.absolute(p.Cover),
		Original: p.Original, PublishedAt: p.Published.UTC(), UpdatedAt: p.Updated.UTC(), Minutes: minutes(p.HTML), Access: "everybody"}
	if out.Topics == nil {
		out.Topics = []string{}
	}
	if len(p.Access) > 0 {
		out.Access = "some"
	}
	if !p.Page {
		for _, a := range s.writtenBy(p, known) {
			out.Authors = append(out.Authors, s.apiAuthor(a))
		}
	}
	if body {
		html := ownedblog.Whole(ownedblog.Portable(p.HTML), s.site.BaseURL)
		out.HTML = &html
	}
	return out
}

func (s *server) apiSite(w http.ResponseWriter, r *http.Request) {
	v := s.settings(r.Context())
	menu := []Link{}
	for _, l := range v.Menu {
		menu = append(menu, Link{Label: l.Label, URL: s.absolute(l.URL)})
	}
	s.apiSay(w, r, map[string]any{"site": map[string]any{"title": s.site.Title, "tagline": s.site.Tagline, "author": s.site.Author, "url": s.site.BaseURL,
		"feed": s.site.BaseURL + "/feed.xml", "language": s.words(r.Context()).Tag(), "accent": v.Accent, "logo": s.absolute(v.Logo), "logo_dark": s.absolute(v.LogoDark), "icon": s.absolute(v.Icon), "menu": menu}})
}

// apiPosts: ?limit, ?page, ?topic, ?author, ?q, and ?include=html for the text.
func (s *server) apiPosts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	number := func(name string, usual, most int) (int, bool) {
		if q.Get(name) == "" {
			return usual, true
		}
		n, err := strconv.Atoi(q.Get(name))
		return n, err == nil && n >= 1 && n <= most
	}
	limit, ok1 := number("limit", apiPage, apiPageMax)
	at, ok2 := number("page", 1, listLimit)
	if !ok1 || !ok2 {
		apiRefuse(w, http.StatusBadRequest, "limit is a number from 1 to 100, and page is a number from 1.")
		return
	}
	if q.Get("include") != "" && q.Get("include") != "html" {
		apiRefuse(w, http.StatusBadRequest, "include can only be html.")
		return
	}
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.apiFail(w, r, err)
		return
	}
	topic, author, words := q.Get("topic"), q.Get("author"), strings.Fields(strings.ToLower(q.Get("q")))
	if len(q.Get("q")) > maxQuery {
		apiRefuse(w, http.StatusBadRequest, "q is too long.")
		return
	}
	var found []Post
	for _, p := range all {
		if (topic == "" || slices.ContainsFunc(p.Tags, func(t string) bool { return strings.EqualFold(t, topic) })) &&
			(author == "" || slices.Contains(p.Authors, author)) && matches(p, words) {
			found = append(found, p)
		}
	}
	known, items := s.authors(r.Context()), []apiPost{}
	from := min((at-1)*limit, len(found))
	to := min(from+limit, len(found))
	for _, p := range found[from:to] {
		items = append(items, s.apiPost(p, known, q.Get("include") == "html"))
	}
	var next *int
	if to < len(found) {
		n := at + 1
		next = &n
	}
	s.apiSay(w, r, map[string]any{"posts": items, "total": len(found), "page": at, "next_page": next})
}

func (s *server) apiOne(isPage bool) http.HandlerFunc {
	name := "post"
	if isPage {
		name = "page"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.store.Get(r.Context(), r.PathValue("slug"))
		if errors.Is(err, ErrRemoved) {
			apiRefuse(w, http.StatusGone, "The "+name+" was taken down.")
			return
		}
		if errors.Is(err, ErrNotFound) || err == nil && p.Page != isPage {
			apiRefuse(w, http.StatusNotFound, "There is no "+name+" at this address.")
			return
		}
		if err != nil {
			s.apiFail(w, r, err)
			return
		}
		s.apiSay(w, r, map[string]any{name: s.apiPost(p, s.authors(r.Context()), true)})
	}
}

func (s *server) apiPages(w http.ResponseWriter, r *http.Request) {
	items := []apiPost{}
	if store, ok := s.store.(interface {
		Pages(context.Context) ([]Post, error)
	}); ok {
		list, err := store.Pages(r.Context())
		if err != nil {
			s.apiFail(w, r, err)
			return
		}
		for _, p := range list {
			items = append(items, s.apiPost(p, nil, false))
		}
	}
	s.apiSay(w, r, map[string]any{"pages": items})
}

// apiTopics lists them by how many posts they have.
func (s *server) apiTopics(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.apiFail(w, r, err)
		return
	}
	type topic struct {
		Name  string `json:"name"`
		Posts int    `json:"posts"`
		URL   string `json:"url"`
	}
	list, at := []topic{}, map[string]int{}
	for _, p := range all {
		for _, t := range p.Tags {
			i, ok := at[t]
			if !ok {
				i = len(list)
				at[t], list = i, append(list, topic{Name: t, URL: s.site.BaseURL + topicPath(t)})
			}
			list[i].Posts++
		}
	}
	slices.SortStableFunc(list, func(a, b topic) int { return b.Posts - a.Posts })
	s.apiSay(w, r, map[string]any{"topics": list})
}

func (s *server) apiAuthors(w http.ResponseWriter, r *http.Request) {
	list := []apiAuthor{s.apiAuthor(Author{Name: s.site.Author})}
	for _, a := range s.authors(r.Context()) {
		list = append(list, s.apiAuthor(a))
	}
	slices.SortFunc(list, func(a, b apiAuthor) int { return strings.Compare(a.Slug, b.Slug) })
	s.apiSay(w, r, map[string]any{"authors": list})
}
