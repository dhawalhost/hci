package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Snippet is a piece of text the writer keeps to use again.
type Snippet struct {
	Name string `json:"name"`
	Body string `json:"body"`
}

type snippetsPage struct{ Items []Snippet }

func (s *server) savedSnippets(ctx context.Context) ([]Snippet, error) {
	rows, err := s.svc.Data.Pool.Query(ctx, `SELECT name, body FROM snippets WHERE workspace_id=$1 ORDER BY lower(name), name LIMIT 200`, s.ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Snippet])
}

func (s *server) snippets(w http.ResponseWriter, r *http.Request, sess session) {
	items, err := s.savedSnippets(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	p := page{Title: "Snippets", Email: sess.Email, CSRF: sess.CSRF, Section: "snippets", Snippets: &snippetsPage{Items: items}}
	switch r.URL.Query().Get("ok") {
	case "saved":
		p.Message = "Saved. Type / on an empty line in a post to use it."
	case "deleted":
		p.Message = "Deleted. Posts that used it keep their text."
	}
	s.render(w, http.StatusOK, "snippets", p)
}

func (s *server) snippetList(w http.ResponseWriter, r *http.Request, _ session) {
	items, err := s.savedSnippets(r.Context())
	if err != nil {
		s.log.Error("snippets not read", "err", err.Error())
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	if items == nil {
		items = []Snippet{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(items)
}

func (s *server) saveSnippet(w http.ResponseWriter, r *http.Request, sess session) {
	name := strings.Join(strings.Fields(r.PostForm.Get("name")), " ")
	body := strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get("body"), "\r\n", "\n"))
	if r.PostForm.Get("do") == "delete" {
		if _, err := s.svc.Data.Pool.Exec(r.Context(), `DELETE FROM snippets WHERE workspace_id=$1 AND name=$2`, s.ws.String(), name); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		http.Redirect(w, r, "/snippets?ok=deleted", http.StatusSeeOther)
		return
	}
	if name == "" || utf8.RuneCountInString(name) > 60 || body == "" || utf8.RuneCountInString(body) > 20000 {
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Not saved", "A snippet needs a name of up to 60 characters and up to 20,000 characters of text.", body)
		return
	}
	if _, err := s.svc.Data.Pool.Exec(r.Context(), `INSERT INTO snippets (workspace_id, name, body) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET body=EXCLUDED.body, updated_at=now()`, s.ws.String(), name, body); err != nil {
		s.fail(w, r, sess, err, body)
		return
	}
	http.Redirect(w, r, "/snippets?ok=saved", http.StatusSeeOther)
}

// unfurl reads the title and summary of a page the writer links to. The page is
// fetched here, not by the browser, and only from the public internet.
func (s *server) unfurl(w http.ResponseWriter, r *http.Request, _ session) {
	title, about, err := s.lookUp(r.Context(), r.PostForm.Get("url"))
	if err != nil {
		s.log.Info("no link preview", "err", err.Error())
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"title": title, "about": about})
}

func (s *server) lookUp(ctx context.Context, address string) (title, about string, err error) {
	if s.svc.Fetch == nil {
		return "", "", errors.New("off")
	}
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Host == "" || u.User != nil {
		return "", "", errors.New("not an address")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for range 4 { // each step is checked like the first
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", "", err
		}
		req.Header.Set("Accept", "text/html")
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; link-preview)")
		res, err := s.svc.Fetch.Do(req)
		if err != nil {
			return "", "", err
		}
		if next := res.Header.Get("Location"); res.StatusCode >= 300 && res.StatusCode < 400 && next != "" {
			_ = res.Body.Close()
			if u, err = u.Parse(next); err != nil {
				return "", "", err
			}
			continue
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Type"), "html") {
			return "", "", errors.New("no page there")
		}
		title, about = headOf(io.LimitReader(res.Body, 1<<20))
		return title, about, nil
	}
	return "", "", errors.New("too many redirects")
}

func headOf(r io.Reader) (title, about string) {
	short := func(s string, n int) string {
		s = strings.Join(strings.Fields(s), " ")
		if utf8.RuneCountInString(s) > n {
			s = string([]rune(s)[:n]) + "…"
		}
		return s
	}
	z := html.NewTokenizer(r)
	var plain, og, plainAbout, ogAbout string
	for {
		switch z.Next() {
		case html.ErrorToken:
			if og != "" {
				plain = og
			}
			if ogAbout != "" {
				plainAbout = ogAbout
			}
			return short(plain, 200), short(plainAbout, 300)
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			switch t.DataAtom {
			case atom.Title:
				if plain == "" && z.Next() == html.TextToken {
					plain = z.Token().Data
				}
			case atom.Meta:
				kv := map[string]string{}
				for _, a := range t.Attr {
					kv[a.Key] = a.Val
				}
				switch strings.ToLower(kv["property"] + kv["name"]) {
				case "og:title":
					og = kv["content"]
				case "og:description":
					ogAbout = kv["content"]
				case "description":
					plainAbout = kv["content"]
				}
			}
		}
	}
}
