// Command migrate applies migrations and provisions workspaces.
// It must run with the migration OWNER role (HCI_MIGRATE_DATABASE_URL),
// never with the runtime role.
//
//	migrate up
//	migrate create-workspace "<name>"
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"hci/internal/identity"
	"hci/internal/persistence/postgres"
	"hci/migrations"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	url := os.Getenv("HCI_MIGRATE_DATABASE_URL")
	if url == "" {
		return fmt.Errorf("HCI_MIGRATE_DATABASE_URL is required")
	}
	if len(args) == 0 {
		return fmt.Errorf("usage: migrate up | create-workspace <name>")
	}
	ctx := context.Background()
	db, err := postgres.Connect(ctx, url, nil)
	if err != nil {
		return err
	}
	defer db.Close()
	switch args[0] {
	case "up":
		done, err := postgres.Migrate(ctx, db.Pool, migrations.FS)
		for _, v := range done {
			fmt.Println("applied", v)
		}
		if err == nil && len(done) == 0 {
			fmt.Println("up to date")
		}
		return err
	case "create-workspace":
		if len(args) != 2 {
			return fmt.Errorf("usage: migrate create-workspace <name>")
		}
		id := identity.NewSystemGenerator().New()
		if err := (postgres.WorkspaceRepo{DB: db}).Create(ctx, id, args[1], time.Now().UTC()); err != nil {
			return err
		}
		fmt.Println(id)
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
