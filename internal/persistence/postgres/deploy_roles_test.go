package postgres_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	"github.com/dhawalhost/hci/migrations"
)

// The cluster deployment (deploy/helm) migrates as a database owner that is not
// a superuser and cannot create roles; the group roles already exist.
func TestMigrateAsPlainOwner(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.New(t) // also guarantees hci_runtime and hci_blog exist
	name := admin.Name + "_plain"
	for _, sql := range []string{
		`CREATE ROLE ` + name + ` LOGIN PASSWORD 'pw' NOSUPERUSER NOCREATEROLE`,
		`CREATE DATABASE ` + name + ` OWNER ` + name + ` TEMPLATE template0`,
	} {
		if _, err := admin.Owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.Owner.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		_, _ = admin.Owner.Exec(ctx, `DROP ROLE IF EXISTS `+name)
	})
	u, err := url.Parse(admin.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User, u.Path = url.UserPassword(name, "pw"), "/"+name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	// Both application roles can use what the owner granted them, and no more.
	for role, checks := range map[string]map[string]bool{
		"hci_runtime": {`SELECT 1 FROM content_assets`: true, `SELECT 1 FROM owned_blog_posts`: true},
		"hci_blog":    {`SELECT 1 FROM owned_blog_posts`: true, `SELECT 1 FROM content_assets`: false},
	} {
		c, err := pgx.Connect(ctx, adminOn(t, admin.URL, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `SET ROLE `+role); err != nil {
			t.Fatal(err)
		}
		for sql, allowed := range checks {
			if _, err := c.Exec(ctx, sql); (err == nil) != allowed {
				t.Errorf("%s: %s: allowed=%v, err=%v", role, sql, allowed, err)
			}
		}
		_ = c.Close(ctx)
	}
}

func adminOn(t *testing.T, base, db string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + db
	return u.String()
}
