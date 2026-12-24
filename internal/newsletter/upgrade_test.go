package newsletter_test

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	"github.com/dhawalhost/hci/migrations"
)

type kept struct{ sent []newsletter.Message }

func (k *kept) Send(_ context.Context, m newsletter.Message) error {
	k.sent = append(k.sent, m)
	return nil
}

// Subscribers from before there were several newsletters keep getting posts,
// and an email that was waiting during the upgrade still goes out.
func TestUpgradeKeepsSubscribers(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.New(t)
	name := admin.Name + "_old"
	if _, err := admin.Owner.Exec(ctx, `CREATE DATABASE `+name+` TEMPLATE template0`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Owner.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) })
	u, err := url.Parse(admin.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	files, err := filepath.Glob("../../migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	old, newer := fstest.MapFS{}, 0
	for _, f := range files {
		if b := filepath.Base(f); b < "000026" {
			data, err := os.ReadFile(f) // #nosec G304 -- our own migrations
			if err != nil {
				t.Fatal(err)
			}
			old[b] = &fstest.MapFile{Data: data}
		} else {
			newer++
		}
	}
	if _, err := postgres.Migrate(ctx, pool, old); err != nil {
		t.Fatal(err)
	}
	const ws, post = "01J00000000000000000000W01", "01J00000000000000000000P01"
	for _, sql := range []string{
		`INSERT INTO workspaces (id, name) VALUES ('` + ws + `','Main')`,
		`INSERT INTO destinations (id, workspace_id, kind, account_id) VALUES ('01J00000000000000000000D01','` + ws + `','owned_blog','blog')`,
		`INSERT INTO owned_blog_posts (id, workspace_id, destination_id, slug, title, html, html_sha256, document, version, created_at, updated_at)
			VALUES ('` + post + `','` + ws + `','01J00000000000000000000D01','old','Old post','<p>Words.</p>',repeat('0',64),'{}',1,now(),now())`,
		`INSERT INTO newsletter_subscribers (workspace_id, email, status, token, confirm_due, confirmed_at) VALUES
			('` + ws + `','a@example.com','active','ta',false,now()), ('` + ws + `','b@example.com','unsubscribed','tb',false,now())`,
		`INSERT INTO newsletter_issues (workspace_id, post_id, created_by) VALUES ('` + ws + `','` + post + `','owner')`,
		`INSERT INTO newsletter_deliveries (workspace_id, post_id, subscriber_id) SELECT workspace_id, '` + post + `', id FROM newsletter_subscribers WHERE status='active'`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if done, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil || len(done) != newer {
		t.Fatalf("upgrade: %v %v", done, err)
	}
	var members, active int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE s.status='active') FROM newsletter_members m
		JOIN newsletters n ON n.id=m.newsletter_id AND n.main JOIN newsletter_subscribers s ON s.id=m.subscriber_id`).Scan(&members, &active); err != nil || members != 2 || active != 1 {
		t.Errorf("members %d, active %d, %v", members, active, err)
	}
	box := &kept{}
	sender := &newsletter.Sender{Pool: pool, Mail: box, BlogBaseURL: "https://blog.test", Title: "Blog", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sender.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if len(box.sent) != 1 || box.sent[0].To != "a@example.com" || box.sent[0].Subject != "Old post" || !strings.Contains(box.sent[0].HTML, "Words.") {
		t.Errorf("sent: %+v", box.sent)
	}
}
