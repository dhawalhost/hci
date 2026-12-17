// Package secrets resolves secret references stored on destinations. Tables hold
// references only; values are read at call time and never persisted or logged.
package secrets

import (
	"errors"
	"regexp"
	"strings"

	"github.com/dhawalhost/hci/internal/identity"
)

// ErrBadReference and ErrNotFound never include secret values.
var (
	ErrBadReference = errors.New("secrets: reference must look like env:NAME with NAME matching [A-Z0-9_]{1,64}")
	ErrNotFound     = errors.New("secrets: referenced secret is not set")
)

var refRe = regexp.MustCompile(`^env:([A-Z0-9_]{1,64})$`)

// Env resolves "env:NAME" to the variable HCI_SECRET_<workspace>_<NAME>.
//
// The fixed prefix and workspace segment are a security boundary: config_ref is
// supplied by API clients, so it must not be able to name arbitrary process
// variables (which would be sent to a third party as an API key) or another
// workspace's secret.
type Env struct{ Getenv func(string) string }

// Validate checks the reference syntax only.
func (Env) Validate(ref string) error {
	if !refRe.MatchString(ref) {
		return ErrBadReference
	}
	return nil
}

// Resolve returns the secret value for the workspace.
func (e Env) Resolve(ws identity.ID, ref string) (string, error) {
	m := refRe.FindStringSubmatch(ref)
	if m == nil {
		return "", ErrBadReference
	}
	v := strings.TrimSpace(e.Getenv("HCI_SECRET_" + ws.String() + "_" + m[1]))
	if v == "" {
		return "", ErrNotFound
	}
	return v, nil
}
