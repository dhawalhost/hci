package blog

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/content"
)

// Two tags change how a post is shown rather than what it is about:
// "series: Name" makes it a part of a series, and "featured" leads the home page.
const (
	seriesPrefix = "series:"
	featuredTag  = "featured"
)

func seriesName(p Post) string {
	for _, t := range p.Tags {
		if name, ok := strings.CutPrefix(t, seriesPrefix); ok {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

// Labels are the tags readers see as topics.
func Labels(tags []string) []string { return labels(tags) }

// labels leaves out the tags that only steer the blog.
func labels(tags []string) []string {
	var out []string
	for _, t := range tags {
		if t != featuredTag && !strings.HasPrefix(t, seriesPrefix) && !content.HiddenTag(t) {
			out = append(out, t)
		}
	}
	return out
}

// about reports whether p is on a topic, a hidden one too.
func about(p Post, topic string) bool {
	return slices.Contains(labels(p.Tags), topic) || slices.Contains(p.Hidden, topic)
}

// Series is a run of posts meant to be read in order, oldest first.
type Series struct {
	Name  string
	Posts []Post
	Part  int // which one is being read, from 1; 0 outside a post
}

// seriesList gathers every series. posts must be newest first.
func seriesList(posts []Post) []Series {
	var out []Series
	for i := len(posts) - 1; i >= 0; i-- {
		name := seriesName(posts[i])
		if name == "" {
			continue
		}
		at := slices.IndexFunc(out, func(s Series) bool { return s.Name == name })
		if at < 0 {
			at, out = len(out), append(out, Series{Name: name})
		}
		out[at].Posts = append(out[at].Posts, posts[i])
	}
	return out
}

// inSeries is the series p belongs to, if it has company there.
func inSeries(p Post, posts []Post) *Series {
	for _, s := range seriesList(posts) {
		if s.Name != seriesName(p) || len(s.Posts) < 2 {
			continue
		}
		s.Part = slices.IndexFunc(s.Posts, func(o Post) bool { return o.Slug == p.Slug }) + 1
		return &s
	}
	return nil
}

// lead moves the newest featured post to the front.
func lead(posts []Post) []Post {
	i := slices.IndexFunc(posts, func(p Post) bool { return slices.Contains(p.Tags, featuredTag) })
	if i <= 0 {
		return posts
	}
	out := append([]Post{posts[i]}, posts[:i]...)
	return append(out, posts[i+1:]...)
}

// Year groups posts for the archive and the journal's contents page.
type Year struct {
	Year  int
	Posts []Post
}

func byYear(posts []Post) []Year {
	var out []Year
	for _, p := range posts {
		y := p.Published.UTC().Year()
		if len(out) == 0 || out[len(out)-1].Year != y {
			out = append(out, Year{Year: y})
		}
		out[len(out)-1].Posts = append(out[len(out)-1].Posts, p)
	}
	return out
}

// neighbours are the posts written just before and after p.
func neighbours(p Post, posts []Post) (older, newer *Post) {
	i := slices.IndexFunc(posts, func(o Post) bool { return o.Slug == p.Slug })
	if i < 0 {
		return nil, nil
	}
	if i+1 < len(posts) {
		older = &posts[i+1]
	}
	if i > 0 {
		newer = &posts[i-1]
	}
	return older, newer
}

func (s *server) archive(w http.ResponseWriter, r *http.Request) {
	posts, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "archive", page{Title: "Archive · " + s.site.Title, Description: s.tell(r.Context(), "Every post"),
		Canonical: s.site.BaseURL + "/archive", Posts: posts, Years: byYear(posts), Series: seriesList(posts), Topics: topics(posts)})
}

func (s *server) series(w http.ResponseWriter, r *http.Request) {
	posts, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := r.PathValue("name")
	for _, one := range seriesList(posts) {
		if one.Name == name {
			s.render(w, r, http.StatusOK, "series", page{Title: name + " · " + s.site.Title, Description: s.tell(r.Context(), "The series %s", name),
				Canonical: s.site.BaseURL + "/series/" + url.PathEscape(name), Posts: one.Posts})
			return
		}
	}
	s.missing(w, r, http.StatusNotFound)
}

// markdownStore can give a post back as the Markdown it was written in.
type markdownStore interface {
	Markdown(ctx context.Context, slug string) (string, error)
}

func (s *server) markdown(w http.ResponseWriter, r *http.Request, slug string) {
	store, ok := s.store.(markdownStore)
	if !ok {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	p, err := s.store.Get(r.Context(), slug)
	body := ""
	if err == nil {
		body, err = store.Markdown(r.Context(), slug)
	}
	if err != nil {
		s.gone(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	// The page is the one search engines should list.
	w.Header().Set("Link", "<"+s.at(p)+`>; rel="canonical"`)
	_, _ = w.Write([]byte("# " + p.Title + "\n\n" + names(s.writtenBy(p, s.authors(r.Context())), "and") + ", " + p.Published.UTC().Format(time.DateOnly) +
		"\n" + s.at(p) + "\n\n" + body))
}

// llms lists the posts in plain text, for reading tools.
func (s *server) llms(w http.ResponseWriter, r *http.Request) {
	posts, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var b strings.Builder
	b.WriteString("# " + s.site.Title + "\n\n" + s.site.Tagline + "\n\n## Posts\n\n")
	_, md := s.store.(markdownStore)
	for _, p := range posts {
		at := s.at(p)
		if md {
			at += ".md"
		}
		b.WriteString("- [" + strings.NewReplacer("[", "(", "]", ")", "\n", " ").Replace(p.Title) + "](" + at + ")\n")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(b.String()))
}
