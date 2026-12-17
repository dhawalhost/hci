package config

import (
	"errors"
	"net/url"
	"strings"

	"github.com/dhawalhost/hci/internal/identity"
)

// Blog configures the public web process (cmd/blog).
type Blog struct {
	HTTPAddr      string
	DatabaseURL   string // a login in role hci_blog: read-only
	WorkspaceID   string
	DestinationID string // empty: every blog destination in the workspace
	BaseURL       string
	Title         string
	Tagline       string
	Author        string
	About         string // Markdown
	Newsletter    bool   // offer email sign-up; the worker needs SMTP settings
	LogLevel      string
	LogFormat     string
}

// LoadBlog reads HCI_BLOG_* environment variables.
func LoadBlog(getenv func(string) string) (Blog, error) {
	c := Blog{
		HTTPAddr:      def(getenv("HCI_BLOG_HTTP_ADDR"), ":8080"),
		DatabaseURL:   getenv("HCI_BLOG_DATABASE_URL"),
		WorkspaceID:   getenv("HCI_BLOG_WORKSPACE_ID"),
		DestinationID: getenv("HCI_BLOG_DESTINATION_ID"),
		BaseURL:       strings.TrimRight(getenv("HCI_BLOG_BASE_URL"), "/"),
		Title:         def(getenv("HCI_BLOG_TITLE"), "Blog"),
		Tagline:       getenv("HCI_BLOG_TAGLINE"),
		Author:        getenv("HCI_BLOG_AUTHOR"),
		About:         getenv("HCI_BLOG_ABOUT"),
		Newsletter:    getenv("HCI_BLOG_NEWSLETTER") == "1",
		LogLevel:      strings.ToLower(def(getenv("HCI_LOG_LEVEL"), "info")),
		LogFormat:     def(getenv("HCI_LOG_FORMAT"), "json"),
	}
	if c.DatabaseURL == "" {
		return c, errors.New("HCI_BLOG_DATABASE_URL is required")
	}
	if _, err := identity.Parse(c.WorkspaceID); err != nil {
		return c, errors.New("HCI_BLOG_WORKSPACE_ID: must be a ULID")
	}
	if c.DestinationID != "" {
		if _, err := identity.Parse(c.DestinationID); err != nil {
			return c, errors.New("HCI_BLOG_DESTINATION_ID: must be a ULID or empty")
		}
	}
	if u, err := url.Parse(c.BaseURL); err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return c, errors.New("HCI_BLOG_BASE_URL: must be an http or https URL")
	}
	if c.Author == "" {
		c.Author = c.Title
	}
	return c, nil
}
