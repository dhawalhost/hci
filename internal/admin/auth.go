package admin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/dhawalhost/hci/internal/staff"
)

// Sign-in is OpenID Connect (authorization code with PKCE). HCI never sees a
// password. Who may come in is an explicit list of verified email addresses: the
// owners, named in the server's settings, and the staff they add.

const (
	sessionTTL = 12 * time.Hour
	loginTTL   = 10 * time.Minute
)

type session struct {
	Subject string `json:"sub"`
	Email   string `json:"email"`
	CSRF    string `json:"csrf"`
	Expires int64  `json:"exp"`

	Who  staff.Person `json:"-"` // looked up on every request, never taken from the cookie
	next string       // where they were going when they had to sign in
}

type loginState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Expires  int64  `json:"exp"`
	Next     string `json:"next,omitempty"`
}

type authenticator struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	allowed  []string
	key      []byte
	secure   bool // served over https: cookies are Secure and host-bound
	clock    func() time.Time
}

func newAuthenticator(ctx context.Context, c Config, clock func() time.Time) (*authenticator, error) {
	if len(c.SessionKey) < 32 {
		return nil, errors.New("admin: session key must be at least 32 characters")
	}
	allowed := make([]string, 0, len(c.AllowedEmails))
	for _, e := range c.AllowedEmails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			allowed = append(allowed, e)
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("admin: list at least one allowed email")
	}
	provider, err := oidc.NewProvider(ctx, c.Issuer)
	if err != nil {
		return nil, err
	}
	return &authenticator{
		oauth: oauth2.Config{ClientID: c.ClientID, ClientSecret: c.ClientSecret, Endpoint: provider.Endpoint(),
			RedirectURL: strings.TrimRight(c.BaseURL, "/") + "/auth/callback", Scopes: []string{oidc.ScopeOpenID, "email"}},
		verifier: provider.Verifier(&oidc.Config{ClientID: c.ClientID, Now: clock}),
		allowed:  allowed, key: []byte(c.SessionKey), secure: strings.HasPrefix(c.BaseURL, "https://"), clock: clock,
	}, nil
}

func same(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }

func token() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// sign binds the value to its purpose, so one kind of cookie cannot be replayed
// as another.
func (a *authenticator) mac(purpose, body string) []byte {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(purpose + "." + body))
	return m.Sum(nil)
}

func (a *authenticator) cookieName(purpose string) string {
	if a.secure {
		return "__Host-hci_" + purpose
	}
	return "hci_" + purpose
}

func (a *authenticator) setCookie(w http.ResponseWriter, purpose string, v any, ttl time.Duration) {
	b, _ := json.Marshal(v)
	body := base64.RawURLEncoding.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: a.cookieName(purpose), // #nosec G124 -- Secure whenever served over https
		Value: body + "." + base64.RawURLEncoding.EncodeToString(a.mac(purpose, body)), Path: "/",
		MaxAge: int(ttl.Seconds()), HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode})
}

func (a *authenticator) clearCookie(w http.ResponseWriter, purpose string) {
	http.SetCookie(w, &http.Cookie{Name: a.cookieName(purpose), Path: "/", MaxAge: -1, HttpOnly: true, // #nosec G124
		Secure: a.secure, SameSite: http.SameSiteLaxMode})
}

func (a *authenticator) readCookie(r *http.Request, purpose string, v any) bool {
	c, err := r.Cookie(a.cookieName(purpose))
	if err != nil {
		return false
	}
	body, sig, ok := strings.Cut(c.Value, ".")
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if !ok || err != nil || !hmac.Equal(got, a.mac(purpose, body)) {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(b, v) == nil
}

// session returns who signed in. Whether they may still come in is for the
// caller to check.
func (a *authenticator) session(r *http.Request) (session, bool) {
	var s session
	if !a.readCookie(r, "session", &s) || a.clock().Unix() >= s.Expires {
		return session{}, false
	}
	return s, true
}

// owner reports whether the server's settings name this address.
func (a *authenticator) owner(email string) bool { return slices.Contains(a.allowed, email) }

func (a *authenticator) start(w http.ResponseWriter, r *http.Request) {
	st := loginState{State: token(), Nonce: token(), Verifier: oauth2.GenerateVerifier(), Expires: a.clock().Add(loginTTL).Unix()}
	// Only an app waiting at the door is worth coming back to. A longer address
	// would not fit in a cookie; then the person starts again from the app.
	if next := r.URL.Query().Get("next"); strings.HasPrefix(next, allowPath+"?") && len(next) <= 2500 {
		st.Next = next
	}
	a.setCookie(w, "login", st, loginTTL)
	http.Redirect(w, r, a.oauth.AuthCodeURL(st.State, oidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier)), http.StatusFound)
}

var (
	errLogin      = errors.New("sign-in could not be completed; try again")
	errNotAllowed = errors.New("this account is not allowed here")
)

// finish completes a sign-in. let decides whether this person may come in.
func (a *authenticator) finish(w http.ResponseWriter, r *http.Request, let func(*session) bool) (session, error) {
	var st loginState
	ok := a.readCookie(r, "login", &st)
	a.clearCookie(w, "login") // one use
	q := r.URL.Query()
	if !ok || a.clock().Unix() >= st.Expires || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		return session{}, errLogin
	}
	tok, err := a.oauth.Exchange(r.Context(), q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return session{}, errLogin
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return session{}, errLogin
	}
	id, err := a.verifier.Verify(r.Context(), raw) // signature, issuer, audience, expiry
	if err != nil || id.Nonce != st.Nonce {
		return session{}, errLogin
	}
	var claims struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
	}
	if err := id.Claims(&claims); err != nil {
		return session{}, errLogin
	}
	email := strings.ToLower(claims.Email)
	sess := session{Subject: id.Subject, Email: email, CSRF: token(), Expires: a.clock().Add(sessionTTL).Unix(), next: st.Next}
	if !claims.Verified || !let(&sess) {
		return session{}, errNotAllowed
	}
	a.setCookie(w, "session", sess, sessionTTL)
	return sess, nil
}

// home is the address of the editor, for an invitation.
func (a *authenticator) home() string {
	return strings.TrimSuffix(a.oauth.RedirectURL, "auth/callback")
}
