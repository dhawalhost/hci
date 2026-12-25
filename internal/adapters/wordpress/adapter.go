// Package wordpress is the destination for a WordPress site, through its REST
// API and an application password. A site that has the REST API turned off, or
// that rejects application passwords, cannot be used.
//
// WordPress has no idempotency keys, so Capabilities say so and the worker will
// not resend a create it cannot prove failed. Delete unpublishes (back to a
// draft) and never moves a post to the trash.
package wordpress

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/dhawalhost/hci/internal/adapters/cms"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// Kind is the destination kind.
const Kind = "wordpress"

// Adapter implements publishing.Adapter.
type Adapter struct {
	HTTP    cms.Doer
	Secrets secrets.Resolver
	// MediaBase is the public address that serves uploaded pictures and files.
	MediaBase string
}

// New returns an adapter that reaches sites through h.
func New(h cms.Doer, sec secrets.Resolver) *Adapter { return &Adapter{HTTP: h, Secrets: sec} }

// Capabilities: updates and unpublishing work; creates cannot be confirmed.
func (a *Adapter) Capabilities(context.Context) (publishing.Capabilities, error) {
	return publishing.Capabilities{Update: true, Delete: true, UnsupportedBlocks: "verbatim_markdown"}, nil
}

// ValidateConfig requires a secret reference.
func (a *Adapter) ValidateConfig(ref string) error { return a.Secrets.Validate(ref) }

type post struct {
	ID          int64  `json:"id"`
	Link        string `json:"link"`
	Slug        string `json:"slug"`
	Status      string `json:"status"`
	ModifiedGMT string `json:"modified_gmt"`
	Title       struct {
		Raw string `json:"raw"`
	} `json:"title"`
	Content struct {
		Raw string `json:"raw"`
	} `json:"content"`
}

func (p post) remote() publishing.RemotePublication {
	return publishing.RemotePublication{RemoteID: strconv.FormatInt(p.ID, 10), URL: p.Link, CanonicalURL: p.Link, Slug: p.Slug,
		ContentHash: cms.Hash(Kind, p.Title.Raw, p.Content.Raw), VersionToken: cms.Token(p.ModifiedGMT, p.Status)}
}

type payload struct{ title, html string }

func (a *Adapter) build(req publishing.PublishRequest) (payload, error) {
	title := cms.Title(req.Title)
	if title == "" {
		return payload{}, cms.Terminal("invalid_title", "WordPress needs a title")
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
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(acct["site"], "/")+"/wp-json/wp/v2"+path, nil)
	if err != nil {
		return cms.Terminal("bad_request_url", "the site address is not usable")
	}
	req.SetBasicAuth(acct["user"], acct["password"])
	req.Header.Set("Accept", "application/json")
	return cms.Call(ctx, a.HTTP, "WordPress", req, in, out)
}

// CheckAccount asks the site who the credentials belong to. Nothing is stored.
func (a *Adapter) CheckAccount(ctx context.Context, acct cms.Account) (string, error) {
	var me struct {
		Name string `json:"name"`
	}
	if err := a.send(ctx, acct, http.MethodGet, "/users/me?context=edit", nil, &me); err != nil {
		return "", err
	}
	u, err := url.Parse(acct["site"])
	if err != nil || u.Host == "" {
		return "", cms.Terminal("bad_site", "the site address is not valid")
	}
	return u.Host, nil
}

func body(p payload, slug, status string) map[string]string {
	b := map[string]string{"title": p.title, "content": p.html, "status": status}
	if slug != "" {
		b["slug"] = slug
	}
	return b
}

func written(p post) (publishing.RemotePublication, error) {
	if p.ID <= 0 {
		return publishing.RemotePublication{}, cms.Ambiguous("missing_remote_id", "WordPress accepted the write but returned no post id")
	}
	return publishing.RemotePublication{RemoteID: strconv.FormatInt(p.ID, 10), URL: p.Link}, nil
}

func validID(id string) error {
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
		return cms.Terminal("invalid_remote_id", "the remote id is not a WordPress post id")
	}
	return nil
}

// Create publishes a new post.
func (a *Adapter) Create(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	p, err := a.build(req)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	var out post
	if err := a.request(ctx, req.Target, http.MethodPost, "/posts?context=edit", body(p, req.Slug, "publish"), &out); err != nil {
		return publishing.RemotePublication{}, err
	}
	return written(out)
}

// Update replaces the post. The version check is read-then-write.
func (a *Adapter) Update(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	var none publishing.RemotePublication
	p, err := a.build(req)
	if err != nil {
		return none, err
	}
	if err := validID(req.RemoteID); err != nil {
		return none, err
	}
	if req.ExpectedVersionToken != "" {
		cur, err := a.get(ctx, req.Target, req.RemoteID)
		if err != nil {
			return none, err
		}
		if cur.remote().VersionToken != req.ExpectedVersionToken {
			return none, publishing.NewAdapterError(publishing.ClassRemoteChanged, "version_mismatch", "the post changed on WordPress since the last delivery")
		}
	}
	var out post
	if err := a.request(ctx, req.Target, http.MethodPost, "/posts/"+req.RemoteID+"?context=edit", body(p, "", "publish"), &out); err != nil {
		return none, err
	}
	return written(out)
}

// Delete unpublishes: the post goes back to a draft.
func (a *Adapter) Delete(ctx context.Context, req publishing.DeleteRequest) error {
	if err := validID(req.RemoteID); err != nil {
		return err
	}
	err := a.request(ctx, req.Target, http.MethodPost, "/posts/"+req.RemoteID, map[string]string{"status": "draft"}, nil)
	if cms.NotFound(err) {
		return nil
	}
	return err
}

func (a *Adapter) get(ctx context.Context, t publishing.Target, id string) (post, error) {
	var p post
	if err := validID(id); err != nil {
		return p, err
	}
	err := a.request(ctx, t, http.MethodGet, "/posts/"+id+"?context=edit", nil, &p)
	return p, err
}

// Get returns the live post. A post that is not published counts as not found.
func (a *Adapter) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	p, err := a.get(ctx, t, id)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	if p.Status != "publish" {
		return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "the post is not published")
	}
	return p.remote(), nil
}

// FindByIdempotencyReference: WordPress keeps no reference, so nothing is found.
func (a *Adapter) FindByIdempotencyReference(context.Context, publishing.Target, string) (publishing.RemotePublication, bool, error) {
	return publishing.RemotePublication{}, false, nil
}

var (
	_ publishing.Adapter         = (*Adapter)(nil)
	_ publishing.ConfigValidator = (*Adapter)(nil)
)
