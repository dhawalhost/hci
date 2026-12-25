package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

// What a key may be allowed to do. Reading posts is ScopeRead.
const (
	ScopeWrite    = "write"    // save posts and ask for them to be published
	ScopePublish  = "publish"  // publish, change and take down
	ScopeReaders  = "readers"  // subscribers and comments
	ScopeSettings = "settings" // how the site is set up
	ScopeWebhooks = "webhooks" // add and remove webhooks
)

// KeyScopes are all of them, in the order the editor shows them.
var KeyScopes = []string{ScopeRead, ScopeWrite, ScopePublish, ScopeReaders, ScopeSettings, ScopeWebhooks}

// keyPrefix makes a key easy to recognise, for people and for the programs that
// look for secrets in code.
const keyPrefix = "hci_"

const maxKeys = 50

// Key is one program's or assistant's way in.
type Key struct {
	ID        identity.ID
	Name      string
	Hint      string // its last letters
	Assistant bool   // it speaks for an AI assistant, so it can never publish
	Scopes    []string
	CreatedBy string
	Created   time.Time
	Used      *time.Time // to the nearest hour
	Revoked   *time.Time
}

// ErrKey is a key that cannot be made. Its text is for the person asking.
type ErrKey struct{ Why string }

func (e *ErrKey) Error() string { return e.Why }

// Keys are the keys people make in the editor. Only their hashes are stored.
type Keys struct {
	Pool *pgxpool.Pool
	IDs  *identity.Generator
}

func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Make creates a key and returns its secret, which cannot be read again.
func (k Keys) Make(ctx context.Context, ws identity.ID, by string, want Key) (string, error) {
	want.Name = strings.Join(strings.Fields(want.Name), " ")
	if want.Name == "" || utf8.RuneCountInString(want.Name) > 60 {
		return "", &ErrKey{"Give the key a name of up to 60 characters."}
	}
	var scopes []string
	for _, s := range KeyScopes { // in order, once each
		if slices.Contains(want.Scopes, s) {
			scopes = append(scopes, s)
		}
	}
	for _, s := range want.Scopes {
		if !slices.Contains(KeyScopes, s) {
			return "", &ErrKey{"There is no permission called " + s + "."}
		}
	}
	if len(scopes) == 0 {
		return "", &ErrKey{"Choose at least one thing the key may do."}
	}
	if want.Assistant && slices.ContainsFunc(scopes, func(s string) bool { return s != ScopeRead && s != ScopeWrite }) {
		return "", &ErrKey{"A key for an assistant can read and write posts, and nothing else. A person approves what goes public."}
	}
	secret := keyPrefix + rand.Text() + rand.Text()
	tag, err := k.Pool.Exec(ctx, `INSERT INTO api_keys (id, workspace_id, name, hash, hint, assistant, scopes, created_by)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8 WHERE (SELECT count(*) FROM api_keys WHERE workspace_id=$2 AND revoked_at IS NULL) < $9`,
		k.IDs.New().String(), ws.String(), want.Name, hash(secret), secret[len(secret)-4:], want.Assistant, scopes, by, maxKeys)
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg) && pg.ConstraintName == "api_keys_name_uq":
		return "", &ErrKey{"Another key has that name. Choose a different one, so you can tell them apart."}
	case err != nil:
		return "", err
	case tag.RowsAffected() == 0:
		return "", &ErrKey{fmt.Sprintf("There are %d keys already. Stop one first.", maxKeys)}
	}
	return secret, nil
}

// List gives the keys that work, newest first, and then those that were stopped.
func (k Keys) List(ctx context.Context, ws identity.ID) ([]Key, error) {
	rows, err := k.Pool.Query(ctx, `SELECT id, name, hint, assistant, scopes, created_by, created_at, used_at, revoked_at FROM api_keys
		WHERE workspace_id=$1 ORDER BY revoked_at DESC NULLS FIRST, id DESC LIMIT 100`, ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (key Key, err error) {
		var id string
		if err = r.Scan(&id, &key.Name, &key.Hint, &key.Assistant, &key.Scopes, &key.CreatedBy, &key.Created, &key.Used, &key.Revoked); err != nil {
			return key, err
		}
		key.ID, err = identity.Parse(id)
		return key, err
	})
}

// Stop ends a key at once. It returns the key's name, or "" if there is no such key.
func (k Keys) Stop(ctx context.Context, ws, id identity.ID) (name string, err error) {
	err = k.Pool.QueryRow(ctx, `UPDATE api_keys SET revoked_at=now() WHERE workspace_id=$1 AND id=$2 AND revoked_at IS NULL RETURNING name`, ws.String(), id.String()).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return name, err
}

// Authenticate finds whose key a request carries. Looking a hash up by index
// gives nothing away: an attacker cannot choose the hash of a guess.
func (k Keys) Authenticate(r *http.Request) (Principal, error) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(secret, keyPrefix) || len(secret) > 200 {
		return Principal{}, ErrUnauthenticated
	}
	var id, ws, name string
	var assistant, stale bool
	var scopes []string
	err := k.Pool.QueryRow(r.Context(), `SELECT id, workspace_id, name, assistant, scopes, used_at IS NULL OR used_at < now() - interval '1 hour'
		FROM api_keys WHERE hash=$1 AND revoked_at IS NULL`, hash(secret)).Scan(&id, &ws, &name, &assistant, &scopes, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, err
	}
	wsID, err := identity.Parse(ws)
	if err != nil {
		return Principal{}, err
	}
	if stale { // not on every request: that would be a write for every read
		if _, err := k.Pool.Exec(r.Context(), `UPDATE api_keys SET used_at=now() WHERE id=$1`, id); err != nil {
			return Principal{}, err
		}
	}
	p := Principal{WorkspaceID: wsID, Actor: content.Actor{Type: "service", ID: "key " + name}, Scopes: scopes, Key: true}
	if assistant {
		// From here on it is an agent like any other, with an agent's limits.
		p.Actor.Type, p.Key, p.Scopes = ActorAgent, false, nil
		if slices.Contains(scopes, ScopeRead) {
			p.Scopes = append(p.Scopes, ScopeRead)
		}
		if slices.Contains(scopes, ScopeWrite) {
			p.Scopes = append(p.Scopes, ScopeDraft, ScopeRequestPublish)
		}
	}
	return p, nil
}

// Either tries each in turn. Anything but "not mine" ends the search.
type Either []Authenticator

func (e Either) Authenticate(r *http.Request) (Principal, error) {
	for _, a := range e {
		if p, err := a.Authenticate(r); !errors.Is(err, ErrUnauthenticated) {
			return p, err
		}
	}
	return Principal{}, ErrUnauthenticated
}
