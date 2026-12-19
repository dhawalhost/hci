// Package cms holds what the WordPress, Ghost and Hashnode destinations share:
// how a failed call is sorted for the worker, how an account's settings are read
// from the secret store, and how content is compared after a round trip.
package cms

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// Doer sends requests. *plugins.Client satisfies it, so these destinations are
// reached over public HTTPS only, and never at a private address.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

const (
	maxResponse = 16 << 20
	// settle delays reconciliation after an ambiguous write so a slow request
	// can finish before the worker looks.
	settle = 60 * time.Second
)

// Account is what a destination keeps in the secret store: the settings of one
// account, as JSON. The table holds only the reference.
type Account map[string]string

// Load reads the account behind a destination's config reference.
func Load(sec secrets.Resolver, t publishing.Target) (Account, error) {
	raw, err := sec.Resolve(t.WorkspaceID, t.ConfigRef)
	if err != nil {
		// Auth class pauses the operation until the secret is available again.
		return nil, publishing.NewAdapterError(publishing.ClassAuth, "secret_unavailable", err.Error())
	}
	a := Account{}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, publishing.NewAdapterError(publishing.ClassAuth, "bad_settings", "the stored account settings are not readable")
	}
	return a, nil
}

// Encode is how an account is stored.
func (a Account) Encode() string {
	b, _ := json.Marshal(a)
	return string(b)
}

// Call makes one request. in is sent as JSON (nil for none), out receives a JSON
// reply (nil to ignore it). name is the service, for messages. A write that may
// have taken effect is reported as ambiguous, so the worker looks before it resends.
func Call(ctx context.Context, d Doer, name string, req *http.Request, in, out any) error {
	write := req.Method != http.MethodGet
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return publishing.NewAdapterError(publishing.ClassTerminal, "encode", err.Error())
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
		req.ContentLength = int64(len(b))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(ctx)
	req.Header.Set("User-Agent", "hci-publisher/1.0")
	unknown := func(code, msg string) error {
		if !write {
			return publishing.NewAdapterError(publishing.ClassRetryable, code, msg)
		}
		return &publishing.AdapterError{Class: publishing.ClassAmbiguous, Code: code, Message: msg, RetryAfter: settle}
	}
	resp, err := d.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" { // never sent
			return publishing.NewAdapterError(publishing.ClassRetryable, "connect_failed", "could not connect to "+name)
		}
		return unknown("transport_error", name+" did not answer")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return unknown("bad_response", "the response was unreadable or too large")
	}
	switch s := resp.StatusCode; {
	case s >= 200 && s < 300:
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return unknown("bad_response", name+" did not answer with the expected JSON")
			}
		}
		return nil
	case s == http.StatusTooManyRequests:
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &publishing.AdapterError{Class: publishing.ClassRateLimited, Code: "rate_limited", Message: name + " rate limit",
			RetryAfter: time.Duration(max(secs, 1)) * time.Second}
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return publishing.NewAdapterError(publishing.ClassAuth, "unauthorized", name+" rejected the credentials")
	case s == http.StatusNotFound:
		return publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "not found on "+name)
	case s == http.StatusConflict || s == http.StatusPreconditionFailed:
		return publishing.NewAdapterError(publishing.ClassRemoteChanged, "version_mismatch", "the post changed on "+name+" since the last delivery")
	case s >= 500:
		return unknown("server_error", fmt.Sprintf("%s returned %d", name, s))
	case s >= 400:
		return publishing.NewAdapterError(publishing.ClassTerminal, "rejected", fmt.Sprintf("%s returned %d: %s", name, s, Snippet(raw)))
	default:
		return publishing.NewAdapterError(publishing.ClassTerminal, "unexpected_status", fmt.Sprintf("%s returned %d", name, s))
	}
}

// Snippet shortens a reply so it can go in a message.
func Snippet(raw []byte) string {
	s := strings.Join(strings.Fields(string(raw)), " ")
	if r := []rune(s); len(r) > 300 {
		return string(r[:300])
	}
	return s
}

var (
	tagRe   = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRe = regexp.MustCompile(`\s+`)
)

// Text reduces HTML or Markdown to its words. A site may rewrite markup (add
// classes, rewrap paragraphs, turn quotes curly) but not the text, so
// verification compares this and not the markup.
func Text(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
}

// Hash is the content hash of a title and body, as the site reports them.
func Hash(kind, title, body string) string {
	h := sha256.Sum256([]byte(kind + ":v1\n" + strings.Join(strings.Fields(title), " ") + "\n" + Text(body)))
	return hex.EncodeToString(h[:])
}

// Token makes a version token from what the site reports as its version.
func Token(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:16])
}

// Title cleans a title the way a site would show it.
func Title(t string) string { return strings.Join(strings.Fields(t), " ") }

// NotFound reports whether err is the not-found class.
func NotFound(err error) bool {
	var ae *publishing.AdapterError
	return errors.As(err, &ae) && ae.Class == publishing.ClassNotFound
}

// Terminal makes a refusal that retrying cannot fix.
func Terminal(code, msg string) error {
	return publishing.NewAdapterError(publishing.ClassTerminal, code, msg)
}

// Ambiguous says a write was accepted but did not report what it made.
func Ambiguous(code, msg string) error {
	return &publishing.AdapterError{Class: publishing.ClassAmbiguous, Code: code, Message: msg, RetryAfter: settle}
}
