package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/identity"
)

// Resolver turns a destination's secret reference into the secret.
type Resolver interface {
	Validate(ref string) error
	Resolve(ws identity.ID, ref string) (string, error)
}

// ErrNoMasterKey means stored keys cannot be read or written.
var ErrNoMasterKey = errors.New("secrets: HCI_SECRETS_KEY is not set, so stored keys cannot be used")

var (
	nameRe = regexp.MustCompile(`^[A-Z0-9_]{1,64}$`)
	dbRe   = regexp.MustCompile(`^db:([A-Z0-9_]{1,64})$`)
)

// Store keeps secrets in the database, encrypted with a master key that is not
// in the database. Each value is bound to its workspace and name, so a row
// copied elsewhere does not decrypt.
type Store struct {
	pool *pgxpool.Pool
	aead cipher.AEAD
}

// NewStore returns nil without a master key: the feature is then off.
func NewStore(pool *pgxpool.Pool, masterKey string) (*Store, error) {
	if masterKey == "" {
		return nil, nil
	}
	if len(masterKey) < 32 {
		return nil, errors.New("secrets: HCI_SECRETS_KEY must be at least 32 characters")
	}
	key := sha256.Sum256([]byte("hci secrets v1\n" + masterKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, aead: aead}, nil
}

func bound(ws identity.ID, name string) []byte { return []byte(ws.String() + "/" + name) }

// Put stores or replaces a secret and returns its reference.
func (s *Store) Put(ctx context.Context, ws identity.ID, name, value string) (string, error) {
	value = strings.TrimSpace(value)
	if !nameRe.MatchString(name) || value == "" || len(value) > 2000 {
		return "", ErrBadReference
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO secrets (workspace_id, name, nonce, ciphertext) VALUES ($1,$2,$3,$4)
		ON CONFLICT (workspace_id, name) DO UPDATE SET nonce=EXCLUDED.nonce, ciphertext=EXCLUDED.ciphertext, updated_at=now()`,
		ws.String(), name, nonce, s.aead.Seal(nil, nonce, []byte(value), bound(ws, name)))
	if err != nil {
		return "", err
	}
	return "db:" + name, nil
}

// Delete forgets the secret behind a db: reference.
func (s *Store) Delete(ctx context.Context, ws identity.ID, ref string) error {
	m := dbRe.FindStringSubmatch(ref)
	if m == nil {
		return ErrBadReference
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM secrets WHERE workspace_id=$1 AND name=$2`, ws.String(), m[1])
	return err
}

func (s *Store) get(ws identity.ID, name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var nonce, sealed []byte
	err := s.pool.QueryRow(ctx, `SELECT nonce, ciphertext FROM secrets WHERE workspace_id=$1 AND name=$2`,
		ws.String(), name).Scan(&nonce, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", errors.New("secrets: the stored secret could not be read")
	}
	plain, err := s.aead.Open(nil, nonce, sealed, bound(ws, name))
	if err != nil {
		return "", errors.New("secrets: the stored secret cannot be decrypted; was HCI_SECRETS_KEY changed?")
	}
	return string(plain), nil
}

// Combined resolves env: references from the environment and db: references
// from the store.
type Combined struct {
	Env    Env
	Stored *Store // nil when there is no master key
}

func (c Combined) Validate(ref string) error {
	if dbRe.MatchString(ref) {
		return nil
	}
	return c.Env.Validate(ref)
}

func (c Combined) Resolve(ws identity.ID, ref string) (string, error) {
	m := dbRe.FindStringSubmatch(ref)
	switch {
	case m == nil:
		return c.Env.Resolve(ws, ref)
	case c.Stored == nil:
		return "", ErrNoMasterKey
	}
	return c.Stored.get(ws, m[1])
}

// Put stores a secret, if there is somewhere to store it.
func (c Combined) Put(ctx context.Context, ws identity.ID, name, value string) (string, error) {
	if c.Stored == nil {
		return "", ErrNoMasterKey
	}
	return c.Stored.Put(ctx, ws, name, value)
}
