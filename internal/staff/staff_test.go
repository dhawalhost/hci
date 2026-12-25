package staff_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/dhawalhost/hci/internal/staff"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func TestStaff(t *testing.T) {
	const ws, other = "01J00000000000000000000A01", "01J00000000000000000000A02"
	ctx, db := context.Background(), pgtest.New(t)
	db.Workspace(t, ws, "w")
	db.Workspace(t, other, "o")
	s := staff.Store{Pool: db.Runtime.Pool, Workspace: ws}
	if _, err := s.Enter(ctx, "a@example.com", "a", false); !errors.Is(err, staff.ErrGone) {
		t.Fatalf("a stranger: %v", err)
	}
	one, err := s.Invite(ctx, " A@Example.com ", "José  Núñez", staff.Author)
	if err != nil || one.Email != "a@example.com" || one.Name != "José Núñez" || one.Slug == "" {
		t.Fatalf("invite: %+v %v", one, err)
	}
	two, err := s.Invite(ctx, "b@example.com", "José Núñez", staff.Editor)
	if err != nil || two.Slug == one.Slug {
		t.Fatalf("the same name twice: %q %q %v", one.Slug, two.Slug, err)
	}
	if _, err := (staff.Store{Pool: db.Runtime.Pool, Workspace: other}).Enter(ctx, "a@example.com", "a", false); !errors.Is(err, staff.ErrGone) {
		t.Errorf("staff of one workspace got into another: %v", err)
	}

	// Leaving and coming back keeps the person, and so the bylines.
	if err := s.Remove(ctx, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enter(ctx, "a@example.com", "a", false); !errors.Is(err, staff.ErrGone) {
		t.Errorf("somebody removed: %v", err)
	}
	back, err := s.Invite(ctx, "a@example.com", "José Núñez", staff.Contributor)
	if err != nil || back.ID != one.ID || back.Slug != one.Slug || back.Role != staff.Contributor {
		t.Errorf("back again: %+v %v", back, err)
	}

	// The owner comes from the configuration. Once not named there, they are out.
	own, err := s.Enter(ctx, "me@example.com", "me", true)
	if err != nil || own.Role != staff.Owner {
		t.Fatalf("owner: %+v %v", own, err)
	}
	if err := s.SetRole(ctx, own.ID, staff.Author); err == nil {
		t.Error("the owner's role was changed")
	}
	if _, err := s.Enter(ctx, "me@example.com", "me", false); !errors.Is(err, staff.ErrGone) {
		t.Errorf("a former owner: %v", err)
	}

	// The public blog can read names, never addresses or roles.
	tx, err := db.Owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE hci_blog`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(name) FROM staff WHERE workspace_id=$1 AND slug IS NOT NULL`, ws).Scan(&n); err != nil || n != 2 {
		t.Errorf("names: %d %v", n, err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(email) FROM staff`).Scan(&n); err == nil {
		t.Error("the blog can read addresses of the staff")
	}
}
