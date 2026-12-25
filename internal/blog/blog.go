// Package blog serves the public, read-only pages of an owned blog.
package blog

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"
)

var (
	ErrNotFound = errors.New("blog: no such post")
	ErrRemoved  = errors.New("blog: post was removed")
)

// Post is a published post. HTML was produced by ownedblog and is trusted;
// a store gives what everybody may read.
type Post struct {
	ID          string
	Slug        string
	Title       string
	Description string
	Tags        []string // without the hidden ones, so that no page can show them
	Hidden      []string // begin with "#": they only choose posts, for a collection or the podcast
	HTML        string
	Cover       string // the writer's picture; empty: generated art
	Published   time.Time
	Updated     time.Time

	Page              bool   // stands on its own, outside the list of posts
	Original          string // where the original lives, if not here
	SearchTitle       string
	SearchDescription string
	SocialImage       string
	Access            []string // who may read all of it (see content.AccessMembers); empty: everybody
	Layout            string   // see content.LayoutWide
	Authors           []string // slugs of who wrote it; empty: the blog's own author
}

// Path is where the post or page is on the blog.
func (p Post) Path() string {
	if p.Page {
		return "/" + url.PathEscape(p.Slug)
	}
	return "/posts/" + url.PathEscape(p.Slug)
}

// Store reads published posts.
type Store interface {
	// List returns live posts, newest first, without pages.
	List(ctx context.Context, limit int) ([]Post, error)
	Get(ctx context.Context, slug string) (Post, error)
}

// Site is the blog's own identity.
type Site struct {
	BaseURL string // no trailing slash
	Title   string
	Tagline string
	Author  string
	About   string // Markdown
	// Subscriptions enables email sign-up. Nil: no sign-up is offered.
	Subscriptions Subscriptions
	// OnSubscribe, if set, runs after a sign-up is stored (wakes the mailer).
	OnSubscribe func()
	// Media serves uploaded pictures at /media/{name}, if set.
	Media http.Handler
	// Files serves sound, video and downloads at /files/{id}/{name}, if set.
	Files http.Handler
}

// taken are first words of addresses the blog itself uses.
var taken = []string{"account", "api", "archive", "authors", "comments", "confirm", "covers", "email", "podcast", "staff", "theme", "favicon", "feed", "fonts", "healthz", "indexnow", "media", "recommendations",
	"feedback", "gift", "l", "posts", "preview", "readyz", "robots", "search", "series", "sign-in", "sign-out", "sitemap", "subscribe", "topics", "unsubscribe"}

// Taken says a page cannot live at this address, because the blog's own is there.
func Taken(slug string) bool { return slices.Contains(taken, slug) }
