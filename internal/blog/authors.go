package blog

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Author is somebody who writes here, as readers see them.
type Author struct{ Slug, Name, Bio, Picture, Website string }

// Path is the page with what they wrote. The blog's own author has the about page.
func (a Author) Path() string {
	if a.Slug == "" {
		return "/about"
	}
	return "/authors/" + url.PathEscape(a.Slug)
}

type authorStore interface {
	Authors(context.Context) ([]Author, error)
}

// authors gives everybody who can be named on a post, by slug. If that fails
// posts carry the blog's own name: that is better than no post.
func (s *server) authors(ctx context.Context) map[string]Author {
	store, ok := s.store.(authorStore)
	if !ok {
		return nil
	}
	list, err := store.Authors(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "authors unavailable", "err", err)
		return nil
	}
	out := make(map[string]Author, len(list))
	for _, a := range list {
		out[a.Slug] = a
	}
	return out
}

// writtenBy names who wrote a post. There is always somebody.
func (s *server) writtenBy(p Post, known map[string]Author) []Author {
	var out []Author
	for _, slug := range p.Authors {
		if a, ok := known[slug]; ok {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		out = []Author{{Name: s.site.Author}}
	}
	return out
}

// names writes authors as a sentence does: "Ada", "Ada and Lin", "Ada, Lin and Sam".
func names(list []Author, and string) string {
	var b strings.Builder
	for i, a := range list {
		switch {
		case i == 0:
		case i == len(list)-1:
			b.WriteString(" " + and + " ")
		default:
			b.WriteString(", ")
		}
		b.WriteString(a.Name)
	}
	return b.String()
}

// credit describes authors for search engines.
func (s *server) credit(list []Author) any {
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		m := map[string]any{"@type": "Person", "name": a.Name, "url": s.site.BaseURL + a.Path()}
		if a.Picture != "" {
			m["image"] = s.absolute(a.Picture)
		}
		if a.Website != "" {
			m["sameAs"] = a.Website
		}
		out = append(out, m)
	}
	if len(out) == 1 {
		return out[0]
	}
	return out
}

// author lists what one person wrote. Somebody without a live post has no page.
func (s *server) author(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	a, ok := s.authors(r.Context())[r.PathValue("slug")]
	posts := slices.DeleteFunc(all, func(p Post) bool { return !slices.Contains(p.Authors, a.Slug) })
	if !ok || len(posts) == 0 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	about := a.Bio
	if about == "" {
		about = s.tell(r.Context(), "Posts by %s", a.Name)
	}
	at := s.site.BaseURL + a.Path()
	s.render(w, r, http.StatusOK, "author", page{Title: a.Name + " · " + s.site.Title, Description: strings.Join(strings.Fields(about), " "),
		Canonical: at, Image: s.absolute(a.Picture), Type: "profile", Posts: posts, Authors: []Author{a},
		Data: map[string]any{"@context": "https://schema.org", "@type": "ProfilePage", "url": at, "mainEntity": s.credit([]Author{a})}})
}
