package blog

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// asked holds what one request has read already, so that its parts can each ask
// for the settings without another trip to the database. It ends with the
// request: the next one sees what the owner changed.
type asked struct {
	keys    once[map[string]string]
	posts   once[[]Post]
	authors once[[]Author]
}

type once[T any] struct {
	sync.Once
	v   T
	err error
}

func (o *once[T]) get(read func() (T, error)) (T, error) {
	o.Do(func() { o.v, o.err = read() })
	return o.v, o.err
}

type askedKey struct{}

// remember lets a request read each of these things at most once.
func remember(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), askedKey{}, &asked{})))
	})
}

// askedIn is what the request has read; outside a request nothing is kept.
func askedIn(ctx context.Context) *asked {
	if a, ok := ctx.Value(askedKey{}).(*asked); ok {
		return a
	}
	return &asked{}
}

// SiteKey reads a value the owner published for third parties to check (see
// migration 000022). It needs SELECT on site_keys (role hci_blog). A page asks
// for many of these few short values, so the first one brings them all.
func (s PostgresStore) SiteKey(ctx context.Context, name string) (string, bool, error) {
	all, err := askedIn(ctx).keys.get(func() (map[string]string, error) {
		rows, err := s.Pool.Query(ctx, `SELECT name, value FROM site_keys WHERE workspace_id=$1`, s.WorkspaceID)
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		var name, value string
		_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error { out[name] = value; return nil })
		return out, err
	})
	v, found := all[name]
	return v, found && err == nil, err
}

// Ahead starts reading what the page will need, all at once, because each trip
// to a database far away takes a while. Whoever needs it first waits for it.
func (s PostgresStore) Ahead(ctx context.Context, posts, authors bool) {
	if ctx.Value(askedKey{}) == nil {
		return
	}
	// A request that ends early must not cut a connection others can use.
	ctx = context.WithoutCancel(ctx)
	start := func(read func(context.Context)) {
		go func() {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			read(ctx)
		}()
	}
	start(func(ctx context.Context) { _, _, _ = s.SiteKey(ctx, "") })
	if posts {
		start(func(ctx context.Context) { _, _ = s.List(ctx, listLimit) })
	}
	if authors {
		start(func(ctx context.Context) { _, _ = s.Authors(ctx) })
	}
}

func (s *server) ahead(r *http.Request, posts, authors bool) {
	if store, ok := s.store.(interface {
		Ahead(ctx context.Context, posts, authors bool)
	}); ok {
		store.Ahead(r.Context(), posts, authors)
	}
}

func (s PostgresStore) List(ctx context.Context, limit int) ([]Post, error) {
	if limit != listLimit {
		return s.list(ctx, false, limit)
	}
	posts, err := askedIn(ctx).posts.get(func() ([]Post, error) { return s.list(ctx, false, limit) })
	return slices.Clone(posts), err
}

// Authors lists everybody who can be named on a post, also those who left. It
// needs SELECT on some columns of staff (migration 000029).
func (s PostgresStore) Authors(ctx context.Context) ([]Author, error) {
	all, err := askedIn(ctx).authors.get(func() ([]Author, error) {
		rows, err := s.Pool.Query(ctx, `SELECT slug, name, bio, picture, website FROM staff WHERE workspace_id=$1 AND slug IS NOT NULL`, s.WorkspaceID)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[Author])
	})
	return slices.Clone(all), err
}
