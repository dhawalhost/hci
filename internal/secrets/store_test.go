package secrets_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func TestStoredSecretsAreEncryptedAndBound(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	a, b := identity.MustParse("01J00000000000000000000A01"), identity.MustParse("01J00000000000000000000B01")
	db.Workspace(t, a.String(), "a")
	db.Workspace(t, b.String(), "b")
	store, err := secrets.NewStore(db.Runtime.Pool, strings.Repeat("m", 32))
	if err != nil {
		t.Fatal(err)
	}
	const value = "not-a-real-key-123"
	ref, err := store.Put(ctx, a, "K", value)
	if err != nil || ref != "db:K" {
		t.Fatal(ref, err)
	}
	r := secrets.Combined{Stored: store}
	if got, err := r.Resolve(a, ref); err != nil || got != value {
		t.Fatal(got, err)
	}
	var raw []byte
	if err := db.Owner.QueryRow(ctx, `SELECT ciphertext FROM secrets`).Scan(&raw); err != nil || strings.Contains(string(raw), value) {
		t.Fatal("stored in the clear", err)
	}
	if _, err := r.Resolve(b, ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("other workspace", err)
	}
	// A row moved to another workspace must not open.
	if _, err := db.Owner.Exec(ctx, `UPDATE secrets SET workspace_id=$1`, b.String()); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Resolve(b, ref); err == nil {
		t.Fatal("moved row decrypted", got)
	}
	wrong, _ := secrets.NewStore(db.Runtime.Pool, strings.Repeat("w", 32))
	if _, err := (secrets.Combined{Stored: wrong}).Resolve(b, ref); err == nil {
		t.Fatal("wrong master key accepted")
	}
	if _, err := (secrets.Combined{}).Resolve(a, ref); !errors.Is(err, secrets.ErrNoMasterKey) {
		t.Fatal(err)
	}
	if s, err := secrets.NewStore(db.Runtime.Pool, "short"); err == nil || s != nil {
		t.Fatal("short master key accepted")
	}
	var blog bool
	if err := db.Owner.QueryRow(ctx, `SELECT has_table_privilege('hci_blog','secrets','SELECT')`).Scan(&blog); err != nil || blog {
		t.Fatal("blog role can read secrets", err)
	}
}
