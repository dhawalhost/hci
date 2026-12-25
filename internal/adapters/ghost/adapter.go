// Package ghost is the destination for a Ghost site, through its Admin API and
// an Admin API key ("id:secret"). Each call carries a short-lived token signed
// with that key.
//
// Ghost has no idempotency keys, so the worker will not resend a create it cannot
// prove failed. Updates use Ghost's own updated_at as the version, and Ghost
// refuses a stale one. Delete unpublishes (back to a draft).
package ghost

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/cms"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// Kind is the destination kind.
const Kind = "ghost"

// Adapter implements publishing.Adapter.
type Adapter struct {
	HTTP    cms.Doer
	Secrets secrets.Resolver
	// MediaBase is the public address that serves uploaded pictures and files.
	MediaBase string
	Now       func() time.Time
}

// New returns an adapter that reaches sites through h.
func New(h cms.Doer, sec secrets.Resolver) *Adapter {
	return &Adapter{HTTP: h, Secrets: sec, Now: time.Now}
}

// Capabilities: Ghost enforces the version on update.
func (a *Adapter) Capabilities(context.Context) (publishing.Capabilities, error) {
	return publishing.Capabilities{Update: true, Delete: true, OptimisticConcurrency: true, UnsupportedBlocks: "verbatim_markdown", CanonicalURL: true}, nil
}

// ValidateConfig requires a secret reference.
func (a *Adapter) ValidateConfig(ref string) error { return a.Secrets.Validate(ref) }

// token signs a five-minute token for the Admin API, as Ghost documents.
func token(key string, now time.Time) (string, error) {
	id, secret, ok := strings.Cut(key, ":")
	raw, err := hex.DecodeString(secret)
	if !ok || id == "" || err != nil || len(raw) == 0 {
		return "", publishing_auth("bad_key", "the Admin API key must look like id:secret")
	}
	enc := base64.RawURLEncoding.EncodeToString
	head, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT", "kid": id})
	claims, _ := json.Marshal(map[string]any{"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "aud": "/admin/"})
	signing := enc(head) + "." + enc(claims)
	mac := hmac.New(sha256.New, raw)
	mac.Write([]byte(signing))
	return signing + "." + enc(mac.Sum(nil)), nil
}

func publishing_auth(code, msg string) error {
	return publishing.NewAdapterError(publishing.ClassAuth, code, msg)
}

type post struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	HTML         string `json:"html"`
	URL          string `json:"url"`
	Slug         string `json:"slug"`
	Status       string `json:"status"`
	UpdatedAt    string `json:"updated_at"`
	CanonicalURL string `json:"canonical_url"`
}

type posts struct {
	Posts []post `json:"posts"`
}

func (p post) remote() publishing.RemotePublication {
	return publishing.RemotePublication{RemoteID: p.ID, URL: p.URL, CanonicalURL: firstOf(p.CanonicalURL, p.URL), Slug: p.Slug,
		ContentHash: cms.Hash(Kind, p.Title, p.HTML), VersionToken: p.UpdatedAt}
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type payload struct{ title, html string }

func (a *Adapter) build(req publishing.PublishRequest) (payload, error) {
	title := cms.Title(req.Title)
	if title == "" {
		return payload{}, cms.Terminal("invalid_title", "Ghost needs a title")
	}
	h := ownedblog.Whole(ownedblog.Boxes(ownedblog.Render(ownedblog.Elsewhere(req.Document))), a.MediaBase)
	if cms.Text(h) == "" {
		return payload{}, cms.Terminal("empty_body", "nothing to publish")
	}
	return payload{title: title, html: h}, nil
}

// Fingerprint implements publishing.Adapter.
func (a *Adapter) Fingerprint(req publishing.PublishRequest) (string, error) {
	p, err := a.build(req)
	if err != nil {
		return "", err
	}
	return cms.Hash(Kind, p.title, p.html), nil
}

func (a *Adapter) request(ctx context.Context, t publishing.Target, method, path string, in, out any) error {
	acct, err := cms.Load(a.Secrets, t)
	if err != nil {
		return err
	}
	return a.send(ctx, acct, method, path, in, out)
}

func (a *Adapter) send(ctx context.Context, acct cms.Account, method, path string, in, out any) error {
	tok, err := token(acct["key"], a.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(acct["site"], "/")+"/ghost/api/admin"+path, nil)
	if err != nil {
		return cms.Terminal("bad_request_url", "the site address is not usable")
	}
	req.Header.Set("Authorization", "Ghost "+tok)
	req.Header.Set("Accept-Version", "v5.0")
	return cms.Call(ctx, a.HTTP, "Ghost", req, in, out)
}

// CheckAccount asks the site for its name, which proves the key works.
func (a *Adapter) CheckAccount(ctx context.Context, acct cms.Account) (string, error) {
	var out struct {
		Site struct {
			Title string `json:"title"`
		} `json:"site"`
	}
	if err := a.send(ctx, acct, http.MethodGet, "/site/", nil, &out); err != nil {
		return "", err
	}
	u, err := url.Parse(acct["site"])
	if err != nil || u.Host == "" {
		return "", cms.Terminal("bad_site", "the site address is not valid")
	}
	return u.Host, nil
}

func written(out posts) (publishing.RemotePublication, error) {
	if len(out.Posts) == 0 || out.Posts[0].ID == "" {
		return publishing.RemotePublication{}, cms.Ambiguous("missing_remote_id", "Ghost accepted the write but returned no post")
	}
	return publishing.RemotePublication{RemoteID: out.Posts[0].ID, URL: out.Posts[0].URL}, nil
}

func validID(id string) error {
	if len(id) < 8 || len(id) > 40 || strings.ContainsAny(id, "/?#. ") {
		return cms.Terminal("invalid_remote_id", "the remote id is not a Ghost post id")
	}
	return nil
}

// Create publishes a new post.
func (a *Adapter) Create(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	p, err := a.build(req)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	item := map[string]string{"title": p.title, "html": p.html, "status": "published"}
	if req.Slug != "" {
		item["slug"] = req.Slug
	}
	if req.CanonicalURL != "" {
		item["canonical_url"] = req.CanonicalURL
	}
	var out posts
	if err := a.request(ctx, req.Target, http.MethodPost, "/posts/?source=html", map[string]any{"posts": []any{item}}, &out); err != nil {
		return publishing.RemotePublication{}, err
	}
	return written(out)
}

// Update replaces the post. Ghost needs the version it last saw and refuses a
// stale one, so a remote edit is never overwritten unless the owner chose to.
func (a *Adapter) Update(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	var none publishing.RemotePublication
	p, err := a.build(req)
	if err != nil {
		return none, err
	}
	if err := validID(req.RemoteID); err != nil {
		return none, err
	}
	version := req.ExpectedVersionToken
	if version == "" { // overwrite: take the current version
		cur, err := a.get(ctx, req.Target, req.RemoteID)
		if err != nil {
			return none, err
		}
		version = cur.UpdatedAt
	}
	item := map[string]string{"title": p.title, "html": p.html, "status": "published", "updated_at": version}
	if req.CanonicalURL != "" {
		item["canonical_url"] = req.CanonicalURL
	}
	var out posts
	if err := a.request(ctx, req.Target, http.MethodPut, "/posts/"+req.RemoteID+"/?source=html", map[string]any{"posts": []any{item}}, &out); err != nil {
		return none, err
	}
	return written(out)
}

// Delete unpublishes the post.
func (a *Adapter) Delete(ctx context.Context, req publishing.DeleteRequest) error {
	if err := validID(req.RemoteID); err != nil {
		return err
	}
	cur, err := a.get(ctx, req.Target, req.RemoteID)
	if cms.NotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	item := map[string]string{"status": "draft", "updated_at": cur.UpdatedAt}
	err = a.request(ctx, req.Target, http.MethodPut, "/posts/"+req.RemoteID+"/", map[string]any{"posts": []any{item}}, nil)
	if cms.NotFound(err) {
		return nil
	}
	return err
}

func (a *Adapter) get(ctx context.Context, t publishing.Target, id string) (post, error) {
	if err := validID(id); err != nil {
		return post{}, err
	}
	var out posts
	if err := a.request(ctx, t, http.MethodGet, "/posts/"+id+"/?formats=html", nil, &out); err != nil {
		return post{}, err
	}
	if len(out.Posts) == 0 {
		return post{}, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "no post with this id")
	}
	return out.Posts[0], nil
}

// Get returns the live post. A post that is not published counts as not found.
func (a *Adapter) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	p, err := a.get(ctx, t, id)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	if p.Status != "published" {
		return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "the post is not published")
	}
	return p.remote(), nil
}

// FindByIdempotencyReference: Ghost keeps no reference, so nothing is found.
func (a *Adapter) FindByIdempotencyReference(context.Context, publishing.Target, string) (publishing.RemotePublication, bool, error) {
	return publishing.RemotePublication{}, false, nil
}

var (
	_ publishing.Adapter         = (*Adapter)(nil)
	_ publishing.ConfigValidator = (*Adapter)(nil)
)
