// Package config loads process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr        string
	DatabaseURL     string // runtime role connection
	LogLevel        string
	LogFormat       string // json | text
	MaxBodyBytes    int64
	ShutdownTimeout time.Duration
	// StaticTokens is a dev-only authenticator definition:
	// "token=WORKSPACE_ULID:actor_id[:actor_type],..."
	StaticTokens string
	// BlogBaseURL is the public base URL of the owned blog (used to build post URLs).
	BlogBaseURL string
	// DevToBaseURL is the DEV.to API origin; operator-controlled, https except loopback.
	DevToBaseURL string
	// WorkerPoll is how often the worker looks for due operations.
	WorkerPoll time.Duration
}

// Load reads HCI_* environment variables.
func Load(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	c := Config{
		HTTPAddr:        def(getenv("HCI_HTTP_ADDR"), ":8080"),
		DatabaseURL:     getenv("HCI_DATABASE_URL"),
		LogLevel:        def(getenv("HCI_LOG_LEVEL"), "info"),
		LogFormat:       def(getenv("HCI_LOG_FORMAT"), "json"),
		StaticTokens:    getenv("HCI_STATIC_TOKENS"),
		BlogBaseURL:     def(getenv("HCI_BLOG_BASE_URL"), "http://localhost:8080"),
		DevToBaseURL:    def(getenv("HCI_DEVTO_BASE_URL"), "https://dev.to"),
		WorkerPoll:      2 * time.Second,
		MaxBodyBytes:    4 << 20,
		ShutdownTimeout: 15 * time.Second,
	}
	if v := getenv("HCI_MAX_BODY_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return c, fmt.Errorf("HCI_MAX_BODY_BYTES: invalid value %q", v)
		}
		c.MaxBodyBytes = n
	}
	if v := getenv("HCI_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return c, fmt.Errorf("HCI_SHUTDOWN_TIMEOUT: invalid value %q", v)
		}
		c.ShutdownTimeout = d
	}
	if v := getenv("HCI_WORKER_POLL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return c, fmt.Errorf("HCI_WORKER_POLL: invalid value %q", v)
		}
		c.WorkerPoll = d
	}
	if !strings.HasPrefix(c.BlogBaseURL, "http://") && !strings.HasPrefix(c.BlogBaseURL, "https://") {
		return c, fmt.Errorf("HCI_BLOG_BASE_URL: must start with http:// or https://, got %q", c.BlogBaseURL)
	}
	if u, err := url.Parse(c.DevToBaseURL); err != nil || u.Host == "" || u.User != nil ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		return c, fmt.Errorf("HCI_DEVTO_BASE_URL: must be an https URL (http only for localhost)")
	}
	if c.DatabaseURL == "" {
		return c, errors.New("HCI_DATABASE_URL is required")
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		return c, fmt.Errorf("HCI_LOG_FORMAT: must be json or text, got %q", c.LogFormat)
	}
	c.LogLevel = strings.ToLower(c.LogLevel)
	return c, nil
}

func def(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
