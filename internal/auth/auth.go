// Package auth resolves the workspace and actor from request credentials.
// Workspace and actor never come from request JSON.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

var ErrUnauthenticated = errors.New("unauthenticated")

type Principal struct {
	WorkspaceID identity.ID
	Actor       content.Actor
	Scopes      []string // agents and keys only; people and other services are not limited by scope
	Key         bool     // signed in with a key made in the editor; see Keys
}

// What an agent may be allowed to do. Publishing is not on the list.
const (
	ScopeRead           = "read"
	ScopeDraft          = "draft"
	ScopeRequestPublish = "request_publish"
)

// ActorAgent is an assistant acting with a limited token.
const ActorAgent = "agent"

// Allows reports whether an agent holds scope.
func (p Principal) Allows(scope string) bool { return slices.Contains(p.Scopes, scope) }

type principalKey struct{}

// With carries a principal that was already resolved to a handler in this program.
func With(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// Carried authenticates by what With put in the context, never by what a request says.
type Carried struct{}

func (Carried) Authenticate(r *http.Request) (Principal, error) {
	p, ok := r.Context().Value(principalKey{}).(Principal)
	if !ok {
		return Principal{}, ErrUnauthenticated
	}
	return p, nil
}

type Authenticator interface {
	Authenticate(r *http.Request) (Principal, error)
}

// StaticTokens is a development/PoC authenticator backed by configuration.
// It is NOT a production identity system (see docs/adr/0003).
type StaticTokens struct {
	byHash map[[32]byte]Principal
}

// ParseStaticTokens parses "token=WORKSPACE_ULID:actor_id[:actor_type[:scopes]],...".
// Scopes apply to agents only and are joined with "+"; the default is all of them.
func ParseStaticTokens(spec string) (*StaticTokens, error) {
	s := &StaticTokens{byHash: map[[32]byte]Principal{}}
	if strings.TrimSpace(spec) == "" {
		return s, nil
	}
	for _, entry := range strings.Split(spec, ",") {
		tok, rest, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || len(tok) < 16 {
			return nil, errors.New("static token entry must be token=workspace:actor, token >= 16 chars")
		}
		parts := strings.Split(rest, ":")
		if len(parts) < 2 || len(parts) > 4 || parts[1] == "" {
			return nil, errors.New("static token entry must be token=workspace:actor[:type[:scopes]]")
		}
		ws, err := identity.Parse(parts[0])
		if err != nil {
			return nil, fmt.Errorf("static token workspace: %w", err)
		}
		typ := "user"
		if len(parts) >= 3 {
			typ = parts[2]
		}
		switch typ {
		case "user", "service", "agent":
		default:
			return nil, fmt.Errorf("static token actor type %q invalid", typ)
		}
		pr := Principal{WorkspaceID: ws, Actor: content.Actor{Type: typ, ID: parts[1]}}
		if typ == ActorAgent {
			pr.Scopes = []string{ScopeRead, ScopeDraft, ScopeRequestPublish}
		}
		if len(parts) == 4 {
			if typ != ActorAgent {
				return nil, errors.New("static token scopes are only for agents")
			}
			pr.Scopes = strings.Split(parts[3], "+")
			for _, sc := range pr.Scopes {
				if sc != ScopeRead && sc != ScopeDraft && sc != ScopeRequestPublish {
					return nil, fmt.Errorf("static token scope %q invalid", sc)
				}
			}
		}
		s.byHash[sha256.Sum256([]byte(tok))] = pr
	}
	return s, nil
}

func (s *StaticTokens) Len() int { return len(s.byHash) }

func (s *StaticTokens) Authenticate(r *http.Request) (Principal, error) {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || tok == "" {
		return Principal{}, ErrUnauthenticated
	}
	sum := sha256.Sum256([]byte(tok))
	// Constant-time scan over hashed tokens.
	var found Principal
	match := 0
	for k, p := range s.byHash {
		eq := subtle.ConstantTimeCompare(k[:], sum[:])
		if eq == 1 {
			found = p
		}
		match |= eq
	}
	if match != 1 {
		return Principal{}, ErrUnauthenticated
	}
	return found, nil
}
