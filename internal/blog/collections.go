package blog

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxCollections = 20

// Collection is a page of its own that lists some posts, with its own feed. The
// posts keep their addresses.
type Collection struct {
	Path   string   `json:"path"` // without a slash
	Title  string   `json:"title"`
	About  string   `json:"about,omitempty"`
	Topics []string `json:"topics,omitempty"` // posts with any of these; none: every post
	Oldest bool     `json:"oldest,omitempty"` // oldest first
	Apart  bool     `json:"apart,omitempty"`  // its posts are not on the home page
}

func (c Collection) holds(p Post) bool {
	return len(c.Topics) == 0 || slices.ContainsFunc(labels(p.Tags), func(t string) bool { return slices.Contains(c.Topics, t) })
}

func (c Collection) check() error {
	if c.Title == "" || utf8.RuneCountInString(c.Title) > 80 || utf8.RuneCountInString(c.About) > 500 {
		return errors.New("each collection needs a title of up to 80 characters, and a text of up to 500")
	}
	if len(c.Path) > 80 || !themeSlugRe.MatchString(c.Path) {
		return fmt.Errorf("the address of “%s” can have small letters, numbers and dashes, such as /short-notes", c.Title)
	}
	if Taken(c.Path) || c.Path == "about" || c.Path == "notes" { // its feed would be a note of the social web
		return fmt.Errorf("the blog itself uses /%s. Choose another address for “%s”", c.Path, c.Title)
	}
	if c.Apart && len(c.Topics) == 0 {
		return fmt.Errorf("“%s” holds every post, so it cannot keep them off the home page", c.Title)
	}
	return nil
}

func (s Settings) collection(path string) (Collection, bool) {
	i := slices.IndexFunc(s.Collections, func(c Collection) bool { return c.Path == path })
	if i < 0 {
		return Collection{}, false
	}
	return s.Collections[i], true
}

// atHome is what the home page lists.
func (s Settings) atHome(posts []Post) []Post {
	return slices.DeleteFunc(slices.Clone(posts), func(p Post) bool {
		return slices.ContainsFunc(s.Collections, func(c Collection) bool { return c.Apart && c.holds(p) })
	})
}

// Writing is where the posts are listed: the home page, unless a page is there.
func (s Settings) Writing() string {
	if s.Home == "" {
		return "/"
	}
	for _, c := range s.Collections {
		if len(c.Topics) == 0 {
			return "/" + c.Path
		}
	}
	return "/archive"
}

func (s *server) collected(w http.ResponseWriter, r *http.Request, c Collection) (in, all []Post, ok bool) {
	all, err := s.store.List(r.Context(), listLimit)
	if err != nil {
		s.fail(w, r, err)
		return nil, nil, false
	}
	for _, p := range all {
		if c.holds(p) {
			in = append(in, p)
		}
	}
	return in, all, true
}

func (s *server) showCollection(w http.ResponseWriter, r *http.Request, c Collection) {
	posts, all, ok := s.collected(w, r, c)
	if !ok {
		return
	}
	years := byYear(posts)
	if c.Oldest {
		slices.Reverse(posts)
		years = byYear(posts)
	}
	at := "/" + c.Path
	s.render(w, r, http.StatusOK, "home", page{Title: c.Title + " · " + s.site.Title, Description: c.About, Heading: c.Title, About: TopicInfo{About: c.About},
		Canonical: s.site.BaseURL + at, Feed: at + "/feed.xml", Posts: posts, Years: years, Series: seriesList(all), Topics: topics(all)})
}

// otherwise answers for what no other address matches: a collection's feed, or nothing.
func (s *server) otherwise(w http.ResponseWriter, r *http.Request) {
	name, isFeed := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/feed.xml")
	if c, ok := s.settings(r.Context()).collection(name); isFeed && ok && r.Method == http.MethodGet {
		if posts, _, ok := s.collected(w, r, c); ok {
			at := s.site.BaseURL + "/" + c.Path
			s.writeFeed(w, r, c.Title+" · "+s.site.Title, at, at+"/feed.xml", posts[:min(feedLimit, len(posts))])
		}
		return
	}
	s.missing(w, r, http.StatusNotFound)
}

// frontPage shows a page as the home page. It is false if there is none to show.
func (s *server) frontPage(w http.ResponseWriter, r *http.Request, slug string) bool {
	if slug == "" {
		return false
	}
	p, err := s.store.Get(r.Context(), slug)
	if err != nil || !p.Page {
		return false // taken down: the posts are a better home page than an error
	}
	s.showPage(w, r, p)
	return true
}
