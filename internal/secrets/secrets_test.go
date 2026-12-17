package secrets

import (
	"errors"
	"testing"

	"github.com/dhawalhost/hci/internal/identity"
)

func TestReferencesAreWorkspaceScoped(t *testing.T) {
	a, b := identity.MustParse("01J00000000000000000000A01"), identity.MustParse("01J00000000000000000000B01")
	env := map[string]string{"HCI_SECRET_01J00000000000000000000A01_K": "va", "HCI_DATABASE_URL": "db"}
	e := Env{Getenv: func(k string) string { return env[k] }}
	if v, err := e.Resolve(a, "env:K"); err != nil || v != "va" {
		t.Fatal(v, err)
	}
	if _, err := e.Resolve(b, "env:K"); !errors.Is(err, ErrNotFound) {
		t.Fatal("other workspace read the secret", err)
	}
	if _, err := e.Resolve(a, "env:HCI_DATABASE_URL"); !errors.Is(err, ErrNotFound) {
		t.Fatal("arbitrary variable reachable", err)
	}
	if err := e.Validate("HCI_DATABASE_URL"); !errors.Is(err, ErrBadReference) {
		t.Fatal(err)
	}
}
