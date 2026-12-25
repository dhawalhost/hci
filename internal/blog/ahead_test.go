package blog_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

// trips notes what is asked of the database, and can make it seem far away.
type trips struct {
	mu   sync.Mutex
	sql  []string
	away time.Duration
}

func (c *trips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	c.sql = append(c.sql, q.SQL)
	c.mu.Unlock()
	time.Sleep(c.away)
	return ctx
}
func (*trips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *trips) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.sql
	c.sql = nil
	return out
}

// With the database on another continent every trip can be felt, so a page must
// not make the same one twice.
func TestTripsPerPage(t *testing.T) {
	ctx, db := context.Background(), pgtest.New(t)
	db.Workspace(t, ws, "w")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO destinations (id, workspace_id, kind, account_id, config_ref, capabilities, created_at)
		VALUES ($1,$2,'owned_blog','a','','{}',now())`, dest, ws)
	exec(`INSERT INTO owned_blog_posts (id, workspace_id, destination_id, slug, title, html, html_sha256, document, version, created_at, updated_at)
		VALUES ('01J00000000000000000000P01',$1,$2,'far-away','Far away','<p>text</p>','x','{"metadata":{}}',1,now(),now())`, ws, dest)

	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	count := &trips{}
	cfg.ConnConfig.Tracer = count
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_blog`)
		count.take()
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	h, err := blog.NewHandler(blog.Site{BaseURL: "https://blog.test", Title: "T", Author: "A"},
		blog.PostgresStore{Pool: pool, WorkspaceID: ws, DestinationID: dest}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	if v := os.Getenv("HCI_TEST_AWAY"); v != "" {
		if count.away, err = time.ParseDuration(v); err != nil {
			t.Fatal(err)
		}
	}
	for path, most := range map[string]int{"/": 2, "/posts/far-away": 5, "/healthz": 0} {
		get(path)
		count.take()
		from := time.Now()
		get(path)
		sql := count.take()
		t.Logf("%s: %d trips, %s", path, len(sql), time.Since(from).Round(time.Millisecond))
		if len(sql) > most {
			t.Errorf("%s makes %d trips, want at most %d:\n%s", path, len(sql), most, strings.Join(sql, "\n"))
		}
	}

	// Nothing is kept for the next request.
	if strings.Contains(get("/"), "Moved in") {
		t.Fatal("announced too early")
	}
	exec(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'settings','{"announcement":{"label":"Moved in"}}')`, ws)
	exec(`UPDATE owned_blog_posts SET title='New title' WHERE workspace_id=$1`, ws)
	if page := get("/"); !strings.Contains(page, "New title") || !strings.Contains(page, "Moved in") {
		t.Error("the home page shows what was there before")
	}
}
