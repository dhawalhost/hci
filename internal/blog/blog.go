// Package blog serves the public, read-only pages of an owned blog.
package blog

import (
	"context"
	"errors"
	"net/http"
	"time"
)

var (
	ErrNotFound = errors.New("blog: no such post")
	ErrRemoved  = errors.New("blog: post was removed")
)

// Post is a published post. HTML was produced by ownedblog.Render and is trusted.
type Post struct {
	Slug        string
	Title       string
	Description string
	Tags        []string
	HTML        string
	Cover       string // the writer's picture; empty: generated art
	Published   time.Time
	Updated     time.Time
}

// Store reads published posts.
type Store interface {
	// List returns live posts, newest first.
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
}
