// Package hashnode is the destination for a Hashnode publication, through its
// GraphQL API and a personal access token.
//
// Hashnode can remove a post but not unpublish it, and removal cannot be undone,
// so this destination does not offer delete: take a post down from Hashnode
// itself. It has no idempotency keys, so the worker will not resend a create it
// cannot prove failed.
package hashnode

import (
	"context"
	"net/http"
	"strings"

	"github.com/dhawalhost/hci/internal/adapters/cms"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// Kind is the destination kind.
const Kind = "hashnode"

// DefaultEndpoint is Hashnode's GraphQL API.
const DefaultEndpoint = "https://gql.hashnode.com"

// Adapter implements publishing.Adapter.
type Adapter struct {
	HTTP    cms.Doer
	Secrets secrets.Resolver
	// MediaBase is the public address that serves uploaded pictures and files.
	MediaBase string
	Endpoint  string
}

// New returns an adapter that reaches Hashnode through h.
func New(h cms.Doer, sec secrets.Resolver) *Adapter {
	return &Adapter{HTTP: h, Secrets: sec, Endpoint: DefaultEndpoint}
}

// Capabilities: no delete, see the package comment.
func (a *Adapter) Capabilities(context.Context) (publishing.Capabilities, error) {
	return publishing.Capabilities{Update: true, UnsupportedBlocks: "verbatim_markdown"}, nil
}

// ValidateConfig requires a secret reference.
func (a *Adapter) ValidateConfig(ref string) error { return a.Secrets.Validate(ref) }

const postFields = `id url slug title content { markdown }`

type post struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Content struct {
		Markdown string `json:"markdown"`
	} `json:"content"`
}

func (p post) remote() publishing.RemotePublication {
	return publishing.RemotePublication{RemoteID: p.ID, URL: p.URL, CanonicalURL: p.URL, Slug: p.Slug,
		ContentHash: cms.Hash(Kind, p.Title, p.Content.Markdown), VersionToken: cms.Token(p.Title, p.Content.Markdown)}
}

type payload struct{ title, markdown string }

func (a *Adapter) build(req publishing.PublishRequest) (payload, error) {
	title := cms.Title(req.Title)
	if title == "" {
		return payload{}, cms.Terminal("invalid_title", "Hashnode needs a title")
	}
	if len([]rune(title)) > 250 {
		return payload{}, cms.Terminal("invalid_title", "Hashnode titles are limited to 250 characters")
	}
	md := strings.TrimSpace(ownedblog.Whole(ownedblog.Markdown(ownedblog.Elsewhere(req.Document)), a.MediaBase))
	if cms.Text(md) == "" {
		return payload{}, cms.Terminal("empty_body", "nothing to publish")
	}
	return payload{title: title, markdown: md}, nil
}

// Fingerprint implements publishing.Adapter.
func (a *Adapter) Fingerprint(req publishing.PublishRequest) (string, error) {
	p, err := a.build(req)
	if err != nil {
		return "", err
	}
	return cms.Hash(Kind, p.title, p.markdown), nil
}

type gqlReply struct {
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// query runs one GraphQL operation. GraphQL reports most failures with status
// 200 and an "errors" list; those did not take effect, so they are refusals.
func (a *Adapter) query(ctx context.Context, token, q string, vars map[string]any, data any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.Endpoint, nil)
	if err != nil {
		return cms.Terminal("bad_request_url", "the Hashnode address is not usable")
	}
	req.Header.Set("Authorization", token)
	var out struct {
		gqlReply
		Data any `json:"data"`
	}
	out.Data = data
	if err := cms.Call(ctx, a.HTTP, "Hashnode", req, map[string]any{"query": q, "variables": vars}, &out); err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		msg := out.Errors[0].Message
		if strings.Contains(strings.ToUpper(msg), "UNAUTHENTICATED") || strings.Contains(strings.ToLower(msg), "unauthorized") {
			return publishingAuth("unauthorized", "Hashnode rejected the token")
		}
		return cms.Terminal("rejected", "Hashnode refused it: "+cms.Snippet([]byte(msg)))
	}
	return nil
}

func (a *Adapter) run(ctx context.Context, t publishing.Target, q string, vars map[string]any, data any) (cms.Account, error) {
	acct, err := cms.Load(a.Secrets, t)
	if err != nil {
		return nil, err
	}
	return acct, a.query(ctx, acct["token"], q, vars, data)
}

// Publication is one publication the token can post to.
type Publication struct{ ID, Title, URL string }

// Publications lists the publications of the token's owner, which also proves
// the token works. Nothing is stored.
func (a *Adapter) Publications(ctx context.Context, token string) ([]Publication, error) {
	var d struct {
		Me struct {
			Publications struct {
				Edges []struct {
					Node struct {
						ID, Title, URL string
					} `json:"node"`
				} `json:"edges"`
			} `json:"publications"`
		} `json:"me"`
	}
	if err := a.query(ctx, token, `query { me { publications(first: 20) { edges { node { id title url } } } } }`, nil, &d); err != nil {
		return nil, err
	}
	var out []Publication
	for _, e := range d.Me.Publications.Edges {
		out = append(out, Publication(e.Node))
	}
	return out, nil
}

func written(p post) (publishing.RemotePublication, error) {
	if p.ID == "" {
		return publishing.RemotePublication{}, cms.Ambiguous("missing_remote_id", "Hashnode accepted the write but returned no post id")
	}
	return publishing.RemotePublication{RemoteID: p.ID, URL: p.URL}, nil
}

func validID(id string) error {
	if len(id) < 8 || len(id) > 40 || strings.ContainsAny(id, " \"\\{}") {
		return cms.Terminal("invalid_remote_id", "the remote id is not a Hashnode post id")
	}
	return nil
}

// Create publishes a new post.
func (a *Adapter) Create(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	p, err := a.build(req)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	acct, err := cms.Load(a.Secrets, req.Target)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	in := map[string]any{"title": p.title, "contentMarkdown": p.markdown, "publicationId": acct["publication"], "tags": []any{}}
	if req.Slug != "" {
		in["slug"] = req.Slug
	}
	var d struct {
		PublishPost struct {
			Post post `json:"post"`
		} `json:"publishPost"`
	}
	if err := a.query(ctx, acct["token"], `mutation($input: PublishPostInput!) { publishPost(input: $input) { post { `+postFields+` } } }`,
		map[string]any{"input": in}, &d); err != nil {
		return publishing.RemotePublication{}, err
	}
	return written(d.PublishPost.Post)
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
			return none, publishing.NewAdapterError(publishing.ClassRemoteChanged, "version_mismatch", "the post changed on Hashnode since the last delivery")
		}
	}
	in := map[string]any{"id": req.RemoteID, "title": p.title, "contentMarkdown": p.markdown}
	var d struct {
		UpdatePost struct {
			Post post `json:"post"`
		} `json:"updatePost"`
	}
	if _, err := a.run(ctx, req.Target, `mutation($input: UpdatePostInput!) { updatePost(input: $input) { post { `+postFields+` } } }`,
		map[string]any{"input": in}, &d); err != nil {
		return none, err
	}
	return written(d.UpdatePost.Post)
}

// Delete is not offered; see the package comment.
func (a *Adapter) Delete(context.Context, publishing.DeleteRequest) error {
	return publishing.NewAdapterError(publishing.ClassUnsupported, "delete_unsupported",
		"Hashnode cannot unpublish a post; take it down on Hashnode")
}

func (a *Adapter) get(ctx context.Context, t publishing.Target, id string) (post, error) {
	if err := validID(id); err != nil {
		return post{}, err
	}
	var d struct {
		Post *post `json:"post"`
	}
	if _, err := a.run(ctx, t, `query($id: ID!) { post(id: $id) { `+postFields+` } }`, map[string]any{"id": id}, &d); err != nil {
		return post{}, err
	}
	if d.Post == nil || d.Post.ID == "" {
		return post{}, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "no post with this id")
	}
	return *d.Post, nil
}

// Get returns the post.
func (a *Adapter) Get(ctx context.Context, t publishing.Target, id string) (publishing.RemotePublication, error) {
	p, err := a.get(ctx, t, id)
	if err != nil {
		return publishing.RemotePublication{}, err
	}
	return p.remote(), nil
}

// FindByIdempotencyReference: Hashnode keeps no reference, so nothing is found.
func (a *Adapter) FindByIdempotencyReference(context.Context, publishing.Target, string) (publishing.RemotePublication, bool, error) {
	return publishing.RemotePublication{}, false, nil
}

func publishingAuth(code, msg string) error {
	return publishing.NewAdapterError(publishing.ClassAuth, code, msg)
}

var (
	_ publishing.Adapter         = (*Adapter)(nil)
	_ publishing.ConfigValidator = (*Adapter)(nil)
)
