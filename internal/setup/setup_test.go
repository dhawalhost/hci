package setup_test

import (
	"context"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/setup"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func TestRunIsRepeatableAndLeastPrivilege(t *testing.T) {
	ctx := context.Background()
	d := pgtest.New(t)
	db, err := postgres.Connect(ctx, d.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	o := setup.Options{WorkspaceID: "01J0000000000000000000HC10", AppRole: d.Name + "_app", BlogRole: d.Name + "_blog",
		AppPassword: "first-app-password", BlogPassword: "first-blog-password"}
	if err := setup.Run(ctx, db, o); err != nil {
		t.Fatal(err)
	}
	o.AppPassword = "second-app-password" // a changed password takes effect on restart
	if err := setup.Run(ctx, db, o); err != nil {
		t.Fatal(err)
	}
	var workspaces, destinations int
	if err := d.Owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM workspaces), (SELECT count(*) FROM destinations)`).
		Scan(&workspaces, &destinations); err != nil || workspaces != 1 || destinations != 1 {
		t.Fatalf("workspaces=%d destinations=%d err=%v", workspaces, destinations, err)
	}

	for _, c := range []struct {
		role, password, sql string
		allowed             bool
	}{
		{o.AppRole, o.AppPassword, `SELECT 1 FROM content_assets`, true},
		{o.AppRole, o.AppPassword, `DELETE FROM content_revisions`, false},
		{o.BlogRole, o.BlogPassword, `SELECT 1 FROM owned_blog_posts`, true},
		{o.BlogRole, o.BlogPassword, `SELECT 1 FROM content_assets`, false},
	} {
		u, err := url.Parse(d.URL)
		if err != nil {
			t.Fatal(err)
		}
		u.User = url.UserPassword(c.role, c.password)
		conn, err := pgx.Connect(ctx, u.String())
		if err != nil {
			t.Fatalf("connect as %s: %v", c.role, err)
		}
		if _, err := conn.Exec(ctx, c.sql); (err == nil) != c.allowed {
			t.Errorf("%s: %s: allowed=%v err=%v", c.role, c.sql, c.allowed, err)
		}
		_ = conn.Close(ctx)
	}

	o.BlogPassword = "short"
	if err := setup.Run(ctx, db, o); err == nil {
		t.Error("weak password accepted")
	}
}
