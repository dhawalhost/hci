// Command blogpreview renders Markdown files as the blog would show them, with
// no database. It is for reviewing the design and drafts; it listens on
// localhost only.
//
//	go run ./cmd/blogpreview [-dir posts] [-addr 127.0.0.1:8090]
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
)

// dirStore reads the files on every request, so edits show on reload.
type dirStore struct{ dir string }

func (s dirStore) load(path string) (blog.Post, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- operator's own preview directory
	if err != nil {
		return blog.Post{}, err
	}
	p, err := content.ParseMarkdown(raw, content.DefaultLimits())
	if err != nil {
		return blog.Post{}, fmt.Errorf("%s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return blog.Post{}, err
	}
	name := strings.TrimSuffix(filepath.Base(path), ".md")
	m := p.Document.Metadata
	if m.Title == "" {
		m.Title = name
	}
	if m.Slug == "" {
		m.Slug = name
	}
	return blog.Post{Slug: m.Slug, Title: m.Title, Description: m.Description, Tags: m.Tags,
		HTML: ownedblog.Render(p.Document), Published: info.ModTime(), Updated: info.ModTime()}, nil
}

func (s dirStore) List(context.Context, int) ([]blog.Post, error) {
	paths, err := filepath.Glob(filepath.Join(s.dir, "*.md"))
	if err != nil {
		return nil, err
	}
	var out []blog.Post
	for _, path := range paths {
		p, err := s.load(path)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Published.After(out[j].Published) })
	return out, nil
}

func (s dirStore) Get(ctx context.Context, slug string) (blog.Post, error) {
	posts, err := s.List(ctx, 0)
	if err != nil {
		return blog.Post{}, err
	}
	for _, p := range posts {
		if p.Slug == slug {
			return p, nil
		}
	}
	return blog.Post{}, blog.ErrNotFound
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	dir := flag.String("dir", "cmd/blogpreview/posts", "directory of Markdown posts")
	addr := flag.String("addr", "127.0.0.1:8090", "listen address")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	h, err := blog.NewHandler(blog.Site{
		BaseURL: "http://" + *addr,
		Title:   env("HCI_BLOG_TITLE", "Dhawal Host"),
		Tagline: env("HCI_BLOG_TAGLINE", "Notes on building and running software."),
		Author:  env("HCI_BLOG_AUTHOR", "Dhawal"),
		About:   env("HCI_BLOG_ABOUT", "Placeholder about text. Say who you are and what you write about."),
	}, dirStore{*dir}, log, nil)
	if err == nil {
		log.Info("preview", "url", "http://"+*addr)
		err = (&http.Server{Addr: *addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe()
	}
	fmt.Fprintln(os.Stderr, "fatal:", err)
	os.Exit(1)
}
