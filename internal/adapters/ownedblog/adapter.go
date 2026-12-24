// Package ownedblog is the owned-blog destination adapter. The "remote" is the
// blog's own store (owned_blog_posts), accessed only through the publishing.Adapter
// contract, so the worker treats it exactly like any external destination.
package ownedblog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/publishing"
)

const Kind = "owned_blog"

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type Adapter struct {
	DB      *postgres.DB
	IDs     *identity.Generator
	Clock   func() time.Time
	BaseURL string // e.g. https://blog.example.com (no trailing slash)
}

func (a *Adapter) Capabilities(context.Context) (publishing.Capabilities, error) {
	return publishing.Capabilities{Update: true, Delete: true, IdempotencyReference: true, OptimisticConcurrency: true,
		UnsupportedBlocks: "escaped_pre"}, nil
}

// post is what is stored. For a post that is not the same for everybody, html is
// what a visitor may see and the rest is kept apart, in some.
type post struct {
	id      string
	slug    string
	title   string
	html    string
	doc     []byte
	version int64
	removed bool
	htmlSHA string
	some    *some
}

// some is a row of owned_blog_members, which the public process cannot read.
type some struct {
	access     []string
	lead, rest string
	sha        string
}

func (m some) hash() string {
	return htmlHash(strings.Join(m.access, ",") + "\x00" + m.lead + "\x00" + m.rest)
}

// fill renders the document into the post, and returns the document everybody
// may read. doc stays all of it: that is what verification hashes.
func (p *post) fill(doc content.CanonicalDocument) (public []byte, err error) {
	if p.doc, err = json.Marshal(doc); err != nil {
		return nil, err
	}
	public, p.some = p.doc, nil
	marked := Marked(doc)
	if doc.ForSome() {
		m := some{access: append([]string{}, doc.Metadata.Access...)} // never NULL
		m.lead, m.rest = Split(marked, m.access)
		m.sha = m.hash()
		p.some, marked = &m, Resolve(m.lead, nil)
		if public, err = json.Marshal(doc.Public()); err != nil {
			return nil, err
		}
	}
	p.html = strings.ReplaceAll(marked, previewEnd+"\n", "")
	p.htmlSHA = htmlHash(p.html)
	return public, nil
}

func (a *Adapter) saveSome(ctx context.Context, tx pgx.Tx, ws string, p post) error {
	if p.some == nil {
		_, err := tx.Exec(ctx, `DELETE FROM owned_blog_members WHERE workspace_id=$1 AND post_id=$2`, ws, p.id)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO owned_blog_members (workspace_id, post_id, access, lead, rest, document, sha256) VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (workspace_id, post_id) DO UPDATE SET access=EXCLUDED.access, lead=EXCLUDED.lead, rest=EXCLUDED.rest, document=EXCLUDED.document, sha256=EXCLUDED.sha256`,
		ws, p.id, p.some.access, p.some.lead, p.some.rest, p.doc, p.some.sha)
	return err
}

func token(v int64) string { return strconv.FormatInt(v, 10) }

func (a *Adapter) remote(p post) publishing.RemotePublication {
	u := strings.TrimRight(a.BaseURL, "/") + "/posts/" + p.slug
	var doc struct {
		Metadata struct {
			Kind string `json:"kind"`
		} `json:"metadata"`
	}
	if json.Unmarshal(p.doc, &doc) == nil && doc.Metadata.Kind == content.KindPage {
		u = strings.TrimRight(a.BaseURL, "/") + "/" + p.slug
	}
	return publishing.RemotePublication{RemoteID: p.id, URL: u, CanonicalURL: u, VersionToken: token(p.version), Slug: p.slug,
		ContentHash: storedHash(p)}
}

func htmlHash(h string) string {
	sum := sha256.Sum256([]byte(h))
	return hex.EncodeToString(sum[:])
}

// storedHash recomputes the canonical hash from the stored document, and poisons
// it if the stored HTML no longer matches the hash taken when it was written, so
// out-of-band edits to either column are visible to verification. It does not
// re-render: a renderer upgrade must not look like an edit.
func storedHash(p post) string {
	var doc content.CanonicalDocument
	if err := json.Unmarshal(p.doc, &doc); err != nil {
		return "unreadable-document"
	}
	h, err := content.ContentHash(doc, content.CanonicalizationVer)
	if err != nil {
		return "unhashable-document"
	}
	if got := htmlHash(p.html); got != p.htmlSHA {
		return "html-mismatch:" + got
	}
	if p.some != nil && p.some.hash() != p.some.sha {
		return "html-mismatch:" + p.some.hash()
	}
	return h
}

func dbErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return publishing.NewAdapterError(publishing.ClassAmbiguous, "timeout", err.Error())
	}
	return publishing.NewAdapterError(publishing.ClassRetryable, "store_unavailable", err.Error())
}

func (a *Adapter) loadPost(ctx context.Context, q pgx.Tx, t publishing.Target, id string, forUpdate bool) (post, error) {
	sql := `SELECT p.id, p.slug, p.title, p.html, COALESCE(m.document, p.document), p.version, p.removed_at IS NOT NULL, p.html_sha256,
			COALESCE(m.access, '{}'), COALESCE(m.lead, ''), COALESCE(m.rest, ''), COALESCE(m.sha256, '')
		FROM owned_blog_posts p LEFT JOIN owned_blog_members m ON m.workspace_id=p.workspace_id AND m.post_id=p.id
		WHERE p.workspace_id=$1 AND p.destination_id=$2 AND p.id=$3`
	if forUpdate {
		sql += ` FOR UPDATE OF p`
	}
	var p post
	var m some
	err := q.QueryRow(ctx, sql, t.WorkspaceID.String(), t.DestinationID.String(), id).
		Scan(&p.id, &p.slug, &p.title, &p.html, &p.doc, &p.version, &p.removed, &p.htmlSHA, &m.access, &m.lead, &m.rest, &m.sha)
	if m.sha != "" {
		p.some = &m
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return p, publishing.NewAdapterError(publishing.ClassNotFound, "not_found", "post not found")
	}
	return p, err
}

func (a *Adapter) appliedPost(ctx context.Context, q pgx.Tx, t publishing.Target, ref string) (post, string, bool, error) {
	var id, kind string
	err := q.QueryRow(ctx, `SELECT o.post_id, o.kind FROM owned_blog_applied_ops o
		JOIN owned_blog_posts p ON p.workspace_id=o.workspace_id AND p.id=o.post_id
		WHERE o.workspace_id=$1 AND p.destination_id=$2 AND o.ref=$3`, t.WorkspaceID.String(), t.DestinationID.String(), ref).Scan(&id, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return post{}, "", false, nil
	}
	if err != nil {
		return post{}, "", false, err
	}
	p, err := a.loadPost(ctx, q, t, id, false)
	return p, kind, err == nil, err
}

func (a *Adapter) tx(ctx context.Context, fn func(pgx.Tx) (publishing.RemotePublication, error)) (publishing.RemotePublication, error) {
	tx, err := a.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return publishing.RemotePublication{}, dbErr(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	rp, err := fn(tx)
	if err != nil {
		var ae *publishing.AdapterError
		if errors.As(err, &ae) {
			return rp, err
		}
		return rp, dbErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		// A failed commit acknowledgement may still have committed: ambiguous.
		return rp, publishing.NewAdapterError(publishing.ClassAmbiguous, "commit_unconfirmed", err.Error())
	}
	return rp, nil
}

// Fingerprint: the blog stores the canonical document itself.
func (a *Adapter) Fingerprint(req publishing.PublishRequest) (string, error) {
	return req.ContentHash, nil
}

func (a *Adapter) Create(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	slug := req.Slug
	if slug == "" {
		slug = "p-" + strings.ToLower(req.AssetID.String())
	}
	if !slugRe.MatchString(slug) || len(slug) > 200 {
		return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassTerminal, "invalid_slug", "slug is not publishable")
	}
	return a.tx(ctx, func(tx pgx.Tx) (publishing.RemotePublication, error) {
		if p, _, found, err := a.appliedPost(ctx, tx, req.Target, req.OperationRef); err != nil {
			return publishing.RemotePublication{}, err
		} else if found {
			return a.remote(p), nil // same operation again: no duplicate
		}
		now := a.Clock().UTC()
		p := post{id: a.IDs.New().String(), slug: slug, title: req.Title, version: 1}
		public, err := p.fill(req.Document)
		if err != nil {
			return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassTerminal, "invalid_document", err.Error())
		}
		_, err = tx.Exec(ctx, `INSERT INTO owned_blog_posts (id, workspace_id, destination_id, slug, title, html, document, version, created_at, updated_at, html_sha256)
			VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8,$8,$9)`, p.id, req.Target.WorkspaceID.String(), req.Target.DestinationID.String(), p.slug, p.title, p.html, public, now, p.htmlSHA)
		if err != nil {
			if pe := pgErrCode(err); pe == "23505" {
				return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassTerminal, "slug_taken", "a live post already uses this slug")
			}
			return publishing.RemotePublication{}, err
		}
		if err := a.saveSome(ctx, tx, req.Target.WorkspaceID.String(), p); err != nil {
			return publishing.RemotePublication{}, err
		}
		if err := a.recordOp(ctx, tx, req.Target, req.OperationRef, p.id, "create", 1, now); err != nil {
			return publishing.RemotePublication{}, err
		}
		return a.remote(p), nil
	})
}

func (a *Adapter) recordOp(ctx context.Context, tx pgx.Tx, t publishing.Target, ref, postID, kind string, version int64, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO owned_blog_applied_ops (ref, workspace_id, post_id, kind, version, applied_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		ref, t.WorkspaceID.String(), postID, kind, version, now)
	return err
}

func (a *Adapter) Update(ctx context.Context, req publishing.PublishRequest) (publishing.RemotePublication, error) {
	return a.tx(ctx, func(tx pgx.Tx) (publishing.RemotePublication, error) {
		p, err := a.loadPost(ctx, tx, req.Target, req.RemoteID, true)
		if err != nil {
			return publishing.RemotePublication{}, err
		}
		if p.removed {
			return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassNotFound, "removed", "post was removed")
		}
		if ap, _, found, err := a.appliedPost(ctx, tx, req.Target, req.OperationRef); err != nil {
			return publishing.RemotePublication{}, err
		} else if found {
			return a.remote(ap), nil
		}
		if req.ExpectedVersionToken != "" && req.ExpectedVersionToken != token(p.version) {
			return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassRemoteChanged, "version_mismatch",
				"remote version "+token(p.version)+" differs from expected "+req.ExpectedVersionToken)
		}
		now := a.Clock().UTC()
		p.title, p.version = req.Title, p.version+1
		public, err := p.fill(req.Document)
		if err != nil {
			return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassTerminal, "invalid_document", err.Error())
		}
		if _, err := tx.Exec(ctx, `UPDATE owned_blog_posts SET title=$2, html=$3, document=$4, version=$5, updated_at=$6, html_sha256=$7 WHERE id=$1`,
			p.id, p.title, p.html, public, p.version, now, p.htmlSHA); err != nil {
			return publishing.RemotePublication{}, err
		}
		if err := a.saveSome(ctx, tx, req.Target.WorkspaceID.String(), p); err != nil {
			return publishing.RemotePublication{}, err
		}
		if err := a.recordOp(ctx, tx, req.Target, req.OperationRef, p.id, "update", p.version, now); err != nil {
			return publishing.RemotePublication{}, err
		}
		return a.remote(p), nil
	})
}

func (a *Adapter) Delete(ctx context.Context, req publishing.DeleteRequest) error {
	_, err := a.tx(ctx, func(tx pgx.Tx) (publishing.RemotePublication, error) {
		p, err := a.loadPost(ctx, tx, req.Target, req.RemoteID, true)
		if err != nil {
			return publishing.RemotePublication{}, err
		}
		if _, _, found, err := a.appliedPost(ctx, tx, req.Target, req.OperationRef); err != nil || found {
			return publishing.RemotePublication{}, err
		}
		if p.removed {
			return publishing.RemotePublication{}, nil // already gone: idempotent
		}
		now := a.Clock().UTC()
		p.version++
		if _, err := tx.Exec(ctx, `UPDATE owned_blog_posts SET removed_at=$2, version=$3, updated_at=$2 WHERE id=$1`, p.id, now, p.version); err != nil {
			return publishing.RemotePublication{}, err
		}
		return publishing.RemotePublication{}, a.recordOp(ctx, tx, req.Target, req.OperationRef, p.id, "delete", p.version, now)
	})
	var ae *publishing.AdapterError
	if errors.As(err, &ae) && ae.Class == publishing.ClassNotFound {
		return nil // deleting something that is not there is success
	}
	return err
}

func (a *Adapter) Get(ctx context.Context, t publishing.Target, remoteID string) (publishing.RemotePublication, error) {
	return a.tx(ctx, func(tx pgx.Tx) (publishing.RemotePublication, error) {
		p, err := a.loadPost(ctx, tx, t, remoteID, false)
		if err != nil {
			return publishing.RemotePublication{}, err
		}
		if p.removed {
			return publishing.RemotePublication{}, publishing.NewAdapterError(publishing.ClassNotFound, "removed", "post was removed")
		}
		return a.remote(p), nil
	})
}

func (a *Adapter) FindByIdempotencyReference(ctx context.Context, t publishing.Target, ref string) (publishing.RemotePublication, bool, error) {
	var found bool
	rp, err := a.tx(ctx, func(tx pgx.Tx) (publishing.RemotePublication, error) {
		p, _, ok, err := a.appliedPost(ctx, tx, t, ref)
		if err != nil || !ok {
			return publishing.RemotePublication{}, err
		}
		found = true
		return a.remote(p), nil
	})
	return rp, found, err
}

func pgErrCode(err error) string {
	var pe interface{ SQLState() string }
	if errors.As(err, &pe) {
		return pe.SQLState()
	}
	return ""
}
