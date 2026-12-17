package blog

import (
	"html"
	"net/http"
	"strings"
	"unicode/utf8"
)

const maxQuery = 100

// matches reports whether every word of the query is somewhere in the post.
func matches(p Post, words []string) bool {
	text := strings.ToLower(p.Title + " " + p.Description + " " + strings.Join(p.Tags, " ") + " " +
		html.UnescapeString(tagRe.ReplaceAllString(p.HTML, " ")))
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(q) > maxQuery {
		q = string([]rune(q)[:maxQuery])
	}
	var found []Post
	if words := strings.Fields(strings.ToLower(q)); len(words) > 0 {
		all, err := s.store.List(r.Context(), listLimit)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, p := range all {
			if matches(p, words) {
				found = append(found, p)
			}
		}
	}
	s.render(w, r, http.StatusOK, "search", page{Title: "Search · " + s.site.Title, Query: q, Posts: found})
}
