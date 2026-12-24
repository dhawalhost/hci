// Package devto is the DEV.to (Forem API v1) destination adapter.
//
// The API has no idempotency keys, no version tokens, no delete and no owner
// read-by-id for drafts. The adapter therefore: tags each write with a hidden
// HTML-comment marker so an earlier attempt can be found again; derives the
// version token from the remote representation; implements delete as unpublish;
// and reads through GET /api/articles/me/all.
package devto

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// Kind is the destination kind.
const Kind = "devto"

const (
	acceptHeader = "application/vnd.forem.api-v1+json"
	userAgent    = "hci-publisher/1.0"
	// writeSettle delays reconciliation after an ambiguous write so a slow
	// request can finish before we look for it.
	writeSettle   = 60 * time.Second
	maxResponse   = 64 << 20
	defaultPerPg  = 100
	defaultMaxPgs = 50
)

// Adapter implements publishing.Adapter.
type Adapter struct {
	BaseURL       string // https://dev.to
	Secrets       secrets.Resolver
	HTTP          *http.Client
	WriteInterval time.Duration // DEV allows one write per second per key
	MediaBase     string        // public address that serves uploaded pictures
	PerPage       int
	MaxPages      int

	mu        sync.Mutex
	lastWrite map[string]time.Time // keyed by hash of the API key
}

// New returns an adapter with production defaults. Redirects are never followed:
// Go would forward the custom api-key header to the redirect target.
func New(baseURL string, sec secrets.Resolver) *Adapter {
	return &Adapter{BaseURL: strings.TrimRight(baseURL, "/"), Secrets: sec, WriteInterval: 1100 * time.Millisecond,
		HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Capabilities: delete means unpublish; version checks are read-then-write only.
func (a *Adapter) Capabilities(context.Context) (publishing.Capabilities, error) {
	return publishing.Capabilities{Update: true, Delete: true, IdempotencyReference: true, OptimisticConcurrency: false,
		UnsupportedBlocks: "verbatim_markdown", Draft: true, CanonicalURL: true}, nil
}

// ValidateConfig requires a secret reference.
func (a *Adapter) ValidateConfig(ref string) error { return a.Secrets.Validate(ref) }

type payload struct {
	title string
	body  string
	desc  string
	tags  []string
	cover string
}

func build(req publishing.PublishRequest) (payload, error) {
	title := normalizeTitle(req.Title)
	terminal := func(code, msg string) error { return publishing.NewAdapterError(publishing.ClassTerminal, code, msg) }
	if title == "" {
		return payload{}, terminal("invalid_title", "DEV requires a title")
	}
	if utf8.RuneCountInString(title) > maxTitle {
		return payload{}, terminal("invalid_title", "DEV titles are limited to 128 characters")
	}
	body := renderMarkdown(ownedblog.Elsewhere(req.Document), title)
	if strings.TrimSpace(body) == "" {
		return payload{}, terminal("empty_body", "nothing to publish")
	}
	if len(body) > maxBody-64 {
		return payload{}, terminal("body_too_large", "DEV limits the article body to 800 KB")
	}
	return payload{title: title, body: body, desc: req.Document.Metadata.Description, tags: devTags(req.Document.Metadata.Tags)}, nil
}

// build makes addresses of uploaded pictures whole, so DEV can fetch them.
func (a *Adapter) build(req publishing.PublishRequest) (payload, error) {
	p, err := build(req)
	if err != nil {
		return p, err
	}
	cover := req.Document.Metadata.Cover
	if strings.HasPrefix(cover, "/") {
		cover = a.MediaBase + cover
	}
	if strings.HasPrefix(cover, "https://") {
		p.cover = cover
	}
	p.body = strings.ReplaceAll(p.body, "](/media/", "]("+a.MediaBase+"/media/")
	return p, nil
}

func hashOf(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(append([]byte("devto:v1\n"), b...))
	return hex.EncodeToString(h[:])
}

// contentHash covers title and body only: DEV rewrites tags through aliases and
// moderator adjustments, which would make verification fail for good.
func contentHash(title, body string) string {
	return hashOf([]string{normalizeTitle(title), stripMarker(body)})
}

// Fingerprint implements publishing.Adapter.
func (a *Adapter) Fingerprint(req publishing.PublishRequest) (string, error) {
	p, err := a.build(req)
	if err != nil {
		return "", err
	}
	return contentHash(p.title, p.body), nil
}

type article struct {
	ID           int64    `json:"id"`
	Title        string   `json:"title"`
	BodyMarkdown string   `json:"body_markdown"`
	Published    bool     `json:"published"`
	URL          string   `json:"url"`
	CanonicalURL string   `json:"canonical_url"`
	Slug         string   `json:"slug"`
	TagList      []string `json:"tag_list"`
}

func (x article) remote() publishing.RemotePublication {
	tags := append([]string{}, x.TagList...)
	sort.Strings(tags)
	ch := contentHash(x.Title, x.BodyMarkdown)
	return publishing.RemotePublication{RemoteID: strconv.FormatInt(x.ID, 10), URL: x.URL, CanonicalURL: x.CanonicalURL, Slug: x.Slug,
		ContentHash: ch, VersionToken: hashOf([]any{ch, tags, x.Published})}
}

// ---- HTTP ----------------------------------------------------------------

func (a *Adapter) key(t publishing.Target) (string, error) {
	k, err := a.Secrets.Resolve(t.WorkspaceID, t.ConfigRef)
	if err != nil {
		// Auth class pauses the operation until the operator provides the secret.
		return "", publishing.NewAdapterError(publishing.ClassAuth, "secret_unavailable", err.Error())
	}
	return k, nil
}

// CheckKey asks DEV whose key this is. The key is used for this call only.
func (a *Adapter) CheckKey(ctx context.Context, key string) (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	if err := a.do(ctx, http.MethodGet, "/api/users/me", key, nil, &me); err != nil {
		return "", err
	}
	if me.Username == "" {
		return "", errors.New("devto: the response named no user")
	}
	return me.Username, nil
}

// throttle spaces writes made with one key.
func (a *Adapter) throttle(ctx context.Context, key string) error {
	if a.WriteInterval <= 0 {
		return nil
	}
	h := hashOf(key)
	a.mu.Lock()
	if a.lastWrite == nil {
		a.lastWrite = map[string]time.Time{}
	}
	at := time.Now()
	if next := a.lastWrite[h].Add(a.WriteInterval); next.After(at) {
		at = next
	}
	a.lastWrite[h] = at
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		// Nothing was sent.
		return publishing.NewAdapterError(publishing.ClassRetryable, "throttled_locally", ctx.Err().Error())
	case <-time.After(time.Until(at)):
		return nil
	}
}

func (a *Adapter) do(ctx context.Context, method, path, key string, in, out any) error {
	write := method != http.MethodGet
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return publishing.NewAdapterError(publishing.ClassTerminal, "encode", err.Error())
		}
		body = bytes.NewReader(b)
	}
	if write {
		if err := a.throttle(ctx, key); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.BaseURL+path, body)
	if err != nil {
		return publishing.NewAdapterError(publishing.ClassTerminal, "bad_request_url", err.Error())
	}
	req.Header.Set("api-key", key)
	req.Header.Set("Accept", acceptHeader)
	req.Header.Set("User-Agent", userAgent)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// unknown is the class for "the request may have taken effect".
	unknown := func(code, msg string) error {
		if !write {
			return publishing.NewAdapterError(publishing.ClassRetryable, code, msg)
		}
		return &publishing.AdapterError{Class: publishing.ClassAmbiguous, Code: code, Message: msg, RetryAfter: writeSettle}
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" { // definitely never sent
			return publishing.NewAdapterError(publishing.ClassRetryable, "connect_failed", err.Error())
		}
		return unknown("transport_error", err.Error())
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return unknown("bad_response", "response unreadable or too large")
	}
	switch s := resp.StatusCode; {
	case s >= 200 && s < 300:
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return unknown("bad_response", "response is not the expected JSON")
			}
		}
		return nil
	case s == http.StatusTooManyRequests:
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &publishing.AdapterError{Class: publishing.ClassRateLimited, Code: "rate_limited", Message: "DEV rate limit",
			RetryAfter: time.Duration(max(secs, 1)) * time.Second}
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return publishing.NewAdapterError(publishing.ClassAuth, "unauthorized", "DEV rejected the API key")
	case s == http.StatusNotFound:
		return publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "article not found")
	case s >= 500:
		return unknown("server_error", fmt.Sprintf("DEV returned %d", s))
	case s >= 400:
		msg := remoteError(raw)
		// These refusals suggest an earlier attempt of ours already landed.
		if strings.Contains(msg, "last five minutes") {
			return &publishing.AdapterError{Class: publishing.ClassAmbiguous, Code: "possible_duplicate", Message: msg, RetryAfter: writeSettle}
		}
		return publishing.NewAdapterError(publishing.ClassTerminal, "rejected", fmt.Sprintf("DEV returned %d: %s", s, msg))
	default: // redirects are not followed
		return publishing.NewAdapterError(publishing.ClassTerminal, "unexpected_status", fmt.Sprintf("DEV returned %d", s))
	}
}

func remoteError(raw []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	if r := []rune(e.Error); len(r) > 300 {
		return string(r[:300])
	}
	return e.Error
}

// find pages through the account's articles. Not finding a match is only
// conclusive after the last page; hitting the page cap is an error.
func (a *Adapter) find(ctx context.Context, key string, match func(article) bool) (article, bool, error) {
	per, pages := a.PerPage, a.MaxPages
	if per == 0 {
		per = defaultPerPg
	}
	if pages == 0 {
		pages = defaultMaxPgs
	}
	for page := 1; page <= pages; page++ {
		var list []article
		if err := a.do(ctx, http.MethodGet, fmt.Sprintf("/api/articles/me/all?page=%d&per_page=%d", page, per), key, nil, &list); err != nil {
			// A 404 on the list is not "article missing".
			var ae *publishing.AdapterError
			if errors.As(err, &ae) && ae.Class == publishing.ClassNotFound {
				return article{}, false, publishing.NewAdapterError(publishing.ClassRetryable, "list_unavailable", "article list returned 404")
			}
			return article{}, false, err
		}
		for _, x := range list {
			if match(x) {
				return x, true, nil
			}
		}
		if len(list) < per {
			return article{}, false, nil
		}
	}
	return article{}, false, publishing.NewAdapterError(publishing.ClassRetryable, "lookup_incomplete", "too many articles to search")
}

func byID(id string) func(article) bool {
	return func(x article) bool { return strconv.FormatInt(x.ID, 10) == id }
}

type articleBody struct {
	Title        *string   `json:"title,omitempty"`
	BodyMarkdown *string   `json:"body_markdown,omitempty"`
	Description  *string   `json:"description,omitempty"`
	Tags         *[]string `json:"tags,omitempty"`
	CanonicalURL string    `json:"canonical_url,omitempty"`
	Published    bool      `json:"published"`
	MainImage    string    `json:"main_image,omitempty"`
}

func writeBody(p payload, ref, canonical string, draft bool) map[string]articleBody {
	body := withMarker(p.body, ref)
	b := articleBody{Title: &p.title, BodyMarkdown: &body, Tags: &p.tags, CanonicalURL: canonical, Published: !draft, MainImage: p.cover}
	if p.desc != "" {
		b.Description = &p.desc
	}
	return map[string]articleBody{"article": b}
}

// writeReply is all we read from a create or update response. DEV answers writes
// in the single-article shape, where tag_list is a string rather than the array
// the list endpoint returns, so the reply must not be decoded as an article.
type writeReply struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

// written reads the id from a create/update response; the representation used
// for verification always comes from a later Get.
func written(x writeReply) (publishing.RemotePublication, error) {
	if x.ID <= 0 {
		return publishing.RemotePublication{}, &publishing.AdapterError{Class: publishing.ClassAmbiguous, Code: "missing_remote_id",
			Message: "DEV accepted the write but returned no article id", RetryAfter: writeSettle}
	}
	return publishing.RemotePublication{RemoteID: strconv.FormatInt(x.ID, 10), URL: x.URL}, nil
}

// Create publishes a new article.
func (a *Adapter) Create(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	p, err := a.build(req)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	key, err := a.key(req.Target)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	var out writeReply
	if err := a.do(ctx, http.MethodPost, "/api/articles", key, writeBody(p, req.OperationRef, req.CanonicalURL, req.Draft), &out); err != nil {
		return publishing.RemotePublication{}, err
	}
	return written(out)
}

func validID(id string) error {
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
		return publishing.NewAdapterError(publishing.ClassTerminal, "invalid_remote_id", "remote id is not a DEV article id")
	}
	return nil
}

// Update replaces the article. DEV has no conditional write, so the version
// check is read-then-write and cannot exclude a concurrent remote edit.
func (a *Adapter) Update(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	var none publishing.RemotePublication
	p, err := a.build(req)
	if err != nil {
		return none, err
	}
	if err := validID(req.RemoteID); err != nil {
		return none, err
	}
	key, err := a.key(req.Target)
	if err != nil {
		return none, err
	}
	if req.ExpectedVersionToken != "" {
		cur, ok, err := a.find(ctx, key, byID(req.RemoteID))
		switch {
		case err != nil:
			return none, err
		case !ok:
			return none, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "article not found")
		case cur.remote().VersionToken != req.ExpectedVersionToken:
			return none, publishing.NewAdapterError(publishing.ClassRemoteChanged, "version_mismatch", "article changed on DEV since the last delivery")
		}
	}
	var out writeReply
	if err := a.do(ctx, http.MethodPut, "/api/articles/"+req.RemoteID, key, writeBody(p, req.OperationRef, req.CanonicalURL, req.Draft), &out); err != nil {
		return none, err
	}
	return written(out)
}

// Delete unpublishes: DEV reverts the article to a draft in the author's dashboard.
func (a *Adapter) Delete(ctx context.Context, req publishing.DeleteRequest) error {
	if err := validID(req.RemoteID); err != nil {
		return err
	}
	key, err := a.key(req.Target)
	if err != nil {
		return err
	}
	err = a.do(ctx, http.MethodPut, "/api/articles/"+req.RemoteID, key, map[string]articleBody{"article": {Published: false}}, nil)
	var ae *publishing.AdapterError
	if errors.As(err, &ae) && ae.Class == publishing.ClassNotFound {
		return nil
	}
	return err
}

// Get returns the live article. A draft counts as not found: it is not published.
func (a *Adapter) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	var none publishing.RemotePublication
	key, err := a.key(t)
	if err != nil {
		return none, err
	}
	x, ok, err := a.find(ctx, key, byID(id))
	if err != nil {
		return none, err
	}
	if !ok || !x.Published {
		return none, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "no published article with this id")
	}
	return x.remote(), nil
}

// GetDraft returns the article whether or not it is published.
func (a *Adapter) GetDraft(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	var none publishing.RemotePublication
	key, err := a.key(t)
	if err != nil {
		return none, err
	}
	x, ok, err := a.find(ctx, key, byID(id))
	if err != nil {
		return none, err
	}
	if !ok {
		return none, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "no article with this id")
	}
	r := x.remote()
	r.Draft = !x.Published
	return r, nil
}

// FindByIdempotencyReference looks for the marker left by an earlier write.
func (a *Adapter) FindByIdempotencyReference(ctx context.Context, t publishing.Target, ref string) (publishing.RemotePublication, bool, error) {
	var none publishing.RemotePublication
	key, err := a.key(t)
	if err != nil {
		return none, false, err
	}
	m := marker(ref)
	x, ok, err := a.find(ctx, key, func(x article) bool { return strings.Contains(x.BodyMarkdown, m) })
	if err != nil || !ok {
		return none, false, err
	}
	return x.remote(), true, nil
}

var (
	_ publishing.Adapter         = (*Adapter)(nil)
	_ publishing.ConfigValidator = (*Adapter)(nil)
	_ publishing.Drafter         = (*Adapter)(nil)
)
