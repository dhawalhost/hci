package blog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
)

// PostgresStore reads one workspace's posts, of one destination if given. It needs SELECT on
// owned_blog_posts only (role hci_blog).
type PostgresStore struct {
	Pool          *pgxpool.Pool
	WorkspaceID   string
	DestinationID string
}

const metaCols = `id, slug, title, COALESCE(document->'metadata', '{}'), created_at, updated_at`

func scanPost(row pgx.Row, extra ...any) (Post, error) {
	var p Post
	var meta []byte
	if err := row.Scan(append([]any{&p.ID, &p.Slug, &p.Title, &meta, &p.Published, &p.Updated}, extra...)...); err != nil {
		return p, err
	}
	var m struct {
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
		Cover       string   `json:"cover"`

		Kind              string    `json:"kind"`
		Date              time.Time `json:"date"`
		CanonicalURL      string    `json:"canonical_url"`
		SearchTitle       string    `json:"search_title"`
		SearchDescription string    `json:"search_description"`
		SocialImage       string    `json:"social_image"`
		Access            []string  `json:"access"`
		Authors           []string  `json:"authors"`
		Layout            string    `json:"layout"`
	}
	if err := json.Unmarshal(meta, &m); err != nil {
		return p, err
	}
	p.Description, p.Cover = m.Description, m.Cover
	for _, t := range m.Tags {
		if content.HiddenTag(t) {
			p.Hidden = append(p.Hidden, t)
		} else {
			p.Tags = append(p.Tags, t)
		}
	}
	p.Page, p.Original, p.SocialImage = m.Kind == content.KindPage, m.CanonicalURL, m.SocialImage
	p.Access, p.Authors, p.Layout = m.Access, m.Authors, m.Layout
	p.SearchTitle, p.SearchDescription = m.SearchTitle, m.SearchDescription
	if !m.Date.IsZero() {
		p.Published = m.Date
		if p.Updated.Before(p.Published) {
			p.Updated = p.Published
		}
	}
	return p, nil
}

func (s PostgresStore) List(ctx context.Context, limit int) ([]Post, error) {
	return s.list(ctx, false, limit)
}

// Pages lists the live pages, by title.
func (s PostgresStore) Pages(ctx context.Context) ([]Post, error) {
	pages, err := s.list(ctx, true, listLimit)
	slices.SortFunc(pages, func(a, b Post) int { return strings.Compare(a.Title, b.Title) })
	return pages, err
}

func (s PostgresStore) list(ctx context.Context, pages bool, limit int) ([]Post, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+metaCols+`, html FROM owned_blog_posts
		WHERE workspace_id=$1 AND ($2='' OR destination_id=$2) AND removed_at IS NULL
		  AND (COALESCE(document->'metadata'->>'kind','') = 'page') = $4
		ORDER BY COALESCE((document->'metadata'->>'date')::timestamptz, created_at) DESC, id DESC LIMIT $3`,
		s.WorkspaceID, s.DestinationID, limit, pages)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Post
	for rows.Next() {
		var body string
		p, err := scanPost(rows, &body)
		if err != nil {
			return nil, err
		}
		p.HTML = body
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s PostgresStore) Get(ctx context.Context, slug string) (Post, error) {
	var body string
	var removed bool
	// A live post wins over an earlier removed one with the same slug.
	p, err := scanPost(s.Pool.QueryRow(ctx, `SELECT `+metaCols+`, html, removed_at IS NOT NULL FROM owned_blog_posts
		WHERE workspace_id=$1 AND ($2='' OR destination_id=$2) AND slug=$3
		ORDER BY (removed_at IS NULL) DESC LIMIT 1`, s.WorkspaceID, s.DestinationID, slug), &body, &removed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Post{}, ErrNotFound
	case err != nil:
		return Post{}, err
	case removed:
		return Post{}, ErrRemoved
	}
	p.HTML = body
	return p, nil
}

// Draft reads the draft a private link opens. The link carries the secret; the
// database keeps only its hash.
func (s PostgresStore) Draft(ctx context.Context, token string) (Post, error) {
	sum := sha256.Sum256([]byte(token))
	var p Post
	err := s.Pool.QueryRow(ctx, `SELECT title, description, cover, html, updated_at FROM blog_draft($1,$2)`,
		s.WorkspaceID, hex.EncodeToString(sum[:])).Scan(&p.Title, &p.Description, &p.Cover, &p.HTML, &p.Updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	p.Published = p.Updated
	return p, err
}

// Markdown rebuilds a live post's Markdown from the document it was made from.
func (s PostgresStore) Markdown(ctx context.Context, slug string) (string, error) {
	var raw []byte
	err := s.Pool.QueryRow(ctx, `SELECT document FROM owned_blog_posts
		WHERE workspace_id=$1 AND ($2='' OR destination_id=$2) AND slug=$3 AND removed_at IS NULL LIMIT 1`,
		s.WorkspaceID, s.DestinationID, slug).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	var doc content.CanonicalDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	return ownedblog.Markdown(ownedblog.Elsewhere(doc)), nil
}

// SiteKey reads a value the owner published for third parties to check (see
// migration 000022). It needs SELECT on site_keys (role hci_blog).
func (s PostgresStore) SiteKey(ctx context.Context, name string) (string, bool, error) {
	var v string
	err := s.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, s.WorkspaceID, name).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// VisitKey, Visit, Click and Joined need only their functions (migration 000025).
func (s PostgresStore) VisitKey(ctx context.Context) (key []byte, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT blog_visit_key($1)`, s.WorkspaceID).Scan(&key)
	return key, err
}

func (s PostgresStore) Visit(ctx context.Context, v Visit) error {
	_, err := s.Pool.Exec(ctx, `SELECT blog_visit($1,$2,$3,$4,$5,$6,$7)`, s.WorkspaceID, v.Who, v.Path, v.Source, v.Country, v.Device, v.Member)
	return err
}

func (s PostgresStore) Click(ctx context.Context, code string, who []byte) (string, error) {
	var to *string
	if err := s.Pool.QueryRow(ctx, `SELECT blog_click($1,$2,$3)`, s.WorkspaceID, code, who).Scan(&to); err != nil || to == nil {
		return "", err
	}
	return *to, nil
}

func (s PostgresStore) Joined(ctx context.Context, email, path string, who []byte) error {
	_, err := s.Pool.Exec(ctx, `SELECT blog_joined($1,$2,$3,$4)`, s.WorkspaceID, email, path, who)
	return err
}

// Authors lists everybody who can be named on a post, also those who left. It
// needs SELECT on some columns of staff (migration 000029).
func (s PostgresStore) Authors(ctx context.Context) ([]Author, error) {
	rows, err := s.Pool.Query(ctx, `SELECT slug, name, bio, picture, website FROM staff WHERE workspace_id=$1 AND slug IS NOT NULL`, s.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Author])
}
