package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

const (
	codePrefix    = "hcic_"
	accessPrefix  = "hcia_"
	refreshPrefix = "hcir_"

	codeTTL    = 2 * time.Minute
	accessTTL  = time.Hour
	refreshTTL = 90 * 24 * time.Hour // counted again from every use

	// An app may ask twice at once, or lose the answer. Within this time a spent
	// refresh token still works; after it, somebody else has a copy.
	refreshGrace = time.Minute

	maxAssistants = 50
)

// AssistantScopes are what an AI app may be allowed, in the order they are shown.
var AssistantScopes = []string{ScopeRead, ScopeWrite}

// ErrGrant is a code or refresh token that opens nothing.
var ErrGrant = errors.New("invalid grant")

// ErrTooMany says that enough apps are connected.
var ErrTooMany = errors.New("too many assistants")

// Assistant is an AI app that somebody let in.
type Assistant struct {
	ID        identity.ID
	Name      string
	ClientID  string
	Host      string // where its sign-in went back to
	Scopes    []string
	CreatedBy string
	Created   time.Time
	Used      *time.Time // to the nearest hour
}

// Tokens are what an app gets for a code or a refresh token.
type Tokens struct {
	Access, Refresh string
	Scopes          []string
	Seconds         int // how long Access works
}

// Assistants let AI apps in with OAuth 2.1: a code for one use, bound to the app
// by PKCE, then short access tokens and a refresh token that changes with each
// use. Only hashes are stored.
type Assistants struct {
	Pool *pgxpool.Pool
	IDs  *identity.Generator
	// Still reports whether this person may let apps in today. An app stops
	// working when the person who let it in may not.
	Still func(ctx context.Context, email string) (bool, error)
}

func fresh(prefix string) string { return prefix + rand.Text() + rand.Text() }

// Let writes down that a person let an app in, and returns the code for the app.
func (a Assistants) Let(ctx context.Context, ws identity.ID, app Assistant, redirect, challenge string) (string, error) {
	code := fresh(codePrefix)
	err := pgx.BeginFunc(ctx, a.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM assistant_tokens WHERE expires_at < now()`); err != nil {
			return err
		}
		id := a.IDs.New().String()
		tag, err := tx.Exec(ctx, `INSERT INTO assistants (id, workspace_id, name, client_id, host, scopes, created_by)
			SELECT $1,$2,$3,$4,$5,$6,$7 WHERE (SELECT count(*) FROM assistants a WHERE a.workspace_id=$2 AND `+live+`) < $8`,
			id, ws.String(), app.Name, app.ClientID, app.Host, app.Scopes, app.CreatedBy, maxAssistants)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrTooMany
		}
		_, err = tx.Exec(ctx, `INSERT INTO assistant_tokens (hash, assistant_id, kind, redirect_uri, challenge, expires_at)
			VALUES ($1,$2,'code',$3,$4,$5)`, hash(code), id, redirect, challenge, time.Now().Add(codeTTL))
		return err
	})
	return code, err
}

// live is true of an app a that can still get in: one with a refresh token left.
const live = `a.revoked_at IS NULL AND EXISTS (SELECT 1 FROM assistant_tokens t WHERE t.assistant_id=a.id AND t.kind='refresh' AND t.expires_at > now())`

// Exchange gives tokens for a code. redirect may be empty: OAuth 2.1 no longer
// asks for it here, because PKCE does its work.
func (a Assistants) Exchange(ctx context.Context, clientID, code, redirect, verifier string) (Tokens, error) {
	return a.spend(ctx, "code", clientID, code, func(sent, challenge string, spent *time.Time) bool {
		sum := sha256.Sum256([]byte(verifier))
		proof := base64.RawURLEncoding.EncodeToString(sum[:])
		return spent == nil && (redirect == "" || redirect == sent) && subtle.ConstantTimeCompare([]byte(proof), []byte(challenge)) == 1
	})
}

// Refresh gives new tokens for a refresh token.
func (a Assistants) Refresh(ctx context.Context, clientID, token string) (Tokens, error) {
	return a.spend(ctx, "refresh", clientID, token, func(_, _ string, spent *time.Time) bool {
		return spent == nil || time.Since(*spent) < refreshGrace
	})
}

// spend uses up a code or refresh token. If good says no, the token was copied or
// tampered with, so the app is stopped: its owner can let it in again.
func (a Assistants) spend(ctx context.Context, kind, clientID, token string, good func(redirect, challenge string, spent *time.Time) bool) (out Tokens, err error) {
	refused := false
	err = pgx.BeginFunc(ctx, a.Pool, func(tx pgx.Tx) error {
		var id, by, redirect, challenge string
		var spent *time.Time
		err := tx.QueryRow(ctx, `SELECT a.id, a.scopes, a.created_by, t.redirect_uri, t.challenge, t.spent_at
			FROM assistant_tokens t JOIN assistants a ON a.id=t.assistant_id
			WHERE t.hash=$1 AND t.kind=$2 AND a.client_id=$3 AND t.expires_at > now() AND a.revoked_at IS NULL FOR UPDATE OF t`,
			hash(token), kind, clientID).Scan(&id, &out.Scopes, &by, &redirect, &challenge, &spent)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrGrant
		}
		if err != nil {
			return err
		}
		still, err := a.Still(ctx, by)
		if err != nil {
			return err
		}
		if !still {
			return ErrGrant
		}
		if !good(redirect, challenge, spent) {
			refused = true // and keep that: an error here would undo it
			_, err = tx.Exec(ctx, `UPDATE assistants SET revoked_at=now() WHERE id=$1`, id)
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE assistant_tokens SET spent_at=COALESCE(spent_at, now()) WHERE hash=$1`, hash(token)); err != nil {
			return err
		}
		out.Access, out.Refresh, out.Seconds = fresh(accessPrefix), fresh(refreshPrefix), int(accessTTL.Seconds())
		_, err = tx.Exec(ctx, `INSERT INTO assistant_tokens (hash, assistant_id, kind, expires_at) VALUES ($1,$3,'access',$4), ($2,$3,'refresh',$5)`,
			hash(out.Access), hash(out.Refresh), id, time.Now().Add(accessTTL), time.Now().Add(refreshTTL))
		return err
	})
	if err == nil && refused {
		err = ErrGrant
	}
	if err != nil {
		return Tokens{}, err
	}
	return out, nil
}

// Authenticate finds the app behind a request. To the rest of HCI it is an agent
// like any other: it can never publish.
func (a Assistants) Authenticate(r *http.Request) (Principal, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(token, accessPrefix) || len(token) > 200 {
		return Principal{}, ErrUnauthenticated
	}
	ctx := r.Context()
	var id, ws, name, by string
	var scopes []string
	var stale bool
	err := a.Pool.QueryRow(ctx, `SELECT a.id, a.workspace_id, a.name, a.created_by, a.scopes, a.used_at IS NULL OR a.used_at < now() - interval '1 hour'
		FROM assistant_tokens t JOIN assistants a ON a.id=t.assistant_id
		WHERE t.hash=$1 AND t.kind='access' AND t.expires_at > now() AND a.revoked_at IS NULL`, hash(token)).Scan(&id, &ws, &name, &by, &scopes, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, err
	}
	still, err := a.Still(ctx, by)
	if err != nil {
		return Principal{}, err
	}
	if !still {
		return Principal{}, ErrUnauthenticated
	}
	wsID, err := identity.Parse(ws)
	if err != nil {
		return Principal{}, err
	}
	if stale {
		if _, err := a.Pool.Exec(ctx, `UPDATE assistants SET used_at=now() WHERE id=$1`, id); err != nil {
			return Principal{}, err
		}
	}
	return Principal{WorkspaceID: wsID, Actor: content.Actor{Type: ActorAgent, ID: name + " (AI app)"}, Scopes: agentScopes(scopes)}, nil
}

// agentScopes turns what a person allowed into what the API asks an agent for.
func agentScopes(allowed []string) (out []string) {
	if slices.Contains(allowed, ScopeRead) {
		out = append(out, ScopeRead)
	}
	if slices.Contains(allowed, ScopeWrite) {
		out = append(out, ScopeDraft, ScopeRequestPublish)
	}
	return out
}

// List gives the apps that can get in, newest first.
func (a Assistants) List(ctx context.Context, ws identity.ID) ([]Assistant, error) {
	rows, err := a.Pool.Query(ctx, `SELECT a.id, a.name, a.client_id, a.host, a.scopes, a.created_by, a.created_at, a.used_at FROM assistants a
		WHERE a.workspace_id=$1 AND `+live+` ORDER BY a.id DESC`, ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (one Assistant, err error) {
		var id string
		if err = r.Scan(&id, &one.Name, &one.ClientID, &one.Host, &one.Scopes, &one.CreatedBy, &one.Created, &one.Used); err != nil {
			return one, err
		}
		one.ID, err = identity.Parse(id)
		return one, err
	})
}

// Stop ends an app's way in at once. It returns the app's name, or "" if there is
// no such app.
func (a Assistants) Stop(ctx context.Context, ws, id identity.ID) (name string, err error) {
	err = a.Pool.QueryRow(ctx, `UPDATE assistants SET revoked_at=now() WHERE workspace_id=$1 AND id=$2 AND revoked_at IS NULL RETURNING name`, ws.String(), id.String()).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return name, err
}
