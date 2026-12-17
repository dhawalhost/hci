// Package setup prepares a self-hosted database in one step, for platforms
// (Docker Compose, Portainer, CasaOS) where running SQL by hand is awkward.
package setup

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/migrations"
)

// Options names what to create. Empty role names mean hci_app and hci_blog_app.
type Options struct {
	WorkspaceID  string
	AppPassword  string
	BlogPassword string
	AppRole      string
	BlogRole     string
}

// Passwords go into connection URLs, so keep to characters that need no escaping.
var (
	passwordRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	roleRe     = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
)

// Run applies migrations, then creates the two database logins, the workspace
// and its blog destination. It is safe to run on every start: existing things
// are kept, and passwords are set to the ones given. db needs a role that can
// create roles.
func Run(ctx context.Context, db *postgres.DB, o Options) error {
	if o.AppRole == "" {
		o.AppRole = "hci_app"
	}
	if o.BlogRole == "" {
		o.BlogRole = "hci_blog_app"
	}
	ws, err := identity.Parse(o.WorkspaceID)
	if err != nil {
		return errors.New("HCI_WORKSPACE_ID must be a ULID")
	}
	if !passwordRe.MatchString(o.AppPassword) || !passwordRe.MatchString(o.BlogPassword) {
		return errors.New("database passwords must be 16 to 128 characters: letters, digits, - or _ (try: openssl rand -hex 24)")
	}
	if !roleRe.MatchString(o.AppRole) || !roleRe.MatchString(o.BlogRole) {
		return errors.New("invalid role name")
	}
	if _, err := postgres.Migrate(ctx, db.Pool, migrations.FS); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	for _, l := range []struct{ name, password, group string }{
		{o.AppRole, o.AppPassword, "hci_runtime"},
		{o.BlogRole, o.BlogPassword, "hci_blog"},
	} {
		if err := login(ctx, db, l.name, l.password, l.group); err != nil {
			return fmt.Errorf("login %s: %w", l.name, err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO workspaces (id, name, created_at) VALUES ($1,'blog',now())
		ON CONFLICT (id) DO NOTHING`, ws.String()); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	ids := identity.NewGenerator(time.Now, rand.New(rand.NewSource(time.Now().UnixNano()))) // #nosec G404 -- ids, not secrets
	svc := app.NewPublishingService(db, ids, time.Now, app.NewAdapters(db, ids, time.Now, ""))
	_, err = svc.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: ws,
		Actor: publishing.Actor{Type: "system", ID: "setup"}, RequestID: "setup", Kind: ownedblog.Kind, AccountID: "main"})
	if err != nil && !errors.Is(err, publishing.ErrDestinationExists) {
		return fmt.Errorf("blog destination: %w", err)
	}
	return nil
}

// login creates or updates a login role that belongs to group. Role statements
// take no parameters, so the server quotes them with format().
func login(ctx context.Context, db *postgres.DB, name, password, group string) error {
	var exists bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=$1)`, name).Scan(&exists); err != nil {
		return err
	}
	verb := "CREATE"
	if exists {
		verb = "ALTER"
	}
	var alter, grant string
	if err := db.Pool.QueryRow(ctx, `SELECT format($1 || ' ROLE %I LOGIN PASSWORD %L', $2::text, $3::text), format('GRANT %I TO %I', $4::text, $2::text)`,
		verb, name, password, group).Scan(&alter, &grant); err != nil {
		return err
	}
	if _, err := db.Pool.Exec(ctx, alter); err != nil {
		return err
	}
	_, err := db.Pool.Exec(ctx, grant)
	return err
}
