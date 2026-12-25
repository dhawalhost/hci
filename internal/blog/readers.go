package blog

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
)

// AccountsSetting is the site_keys name that lets readers sign in, when "on".
const AccountsSetting = "accounts"

// Reader is who is signed in.
type Reader struct {
	Email, Name string
	Keys        []string // what they can open; see content.AccessMembers
	Viewer      bool     // the owner, looking at the blog as this reader
}

// Account is what a reader sees and changes about themselves.
type Account struct {
	Email, Name string
	Since       time.Time
	Replies     bool // email them when somebody answers their comment
	Letters     []Letter
	Fields      []Field
}

// Field is something else the owner asks readers.
type Field struct {
	ID    int64
	Name  string
	Kind  string // "text" or "yes"
	Value string
}

// readerStore keeps accounts. Every secret given to it is a hash already.
type readerStore interface {
	// SignInAsk queues an email. It reports false only when too many were asked for in all.
	SignInAsk(ctx context.Context, email, ask, back string) (bool, error)
	// SignInCode and SignInLink open a session. said is "ok", "new" (the first
	// time), "wrong" or "gone"; back is the page they started from.
	SignInCode(ctx context.Context, ask, code, session string) (said, back string, err error)
	SignInLink(ctx context.Context, link, session string) (said, back string, err error)
	// SignInFor says whose link it is; empty: nobody's.
	SignInFor(ctx context.Context, link string) (string, error)
	Reader(ctx context.Context, session string) (*Reader, error)
	SignOut(ctx context.Context, session string, everywhere bool) error
	Account(ctx context.Context, session string) (Account, error)
	SaveAccount(ctx context.Context, session string, a Account, letters []int64) (bool, error)
	DeleteAccount(ctx context.Context, session string) (bool, error)
	// Quiet stops the emails about replies, by the token in one.
	Quiet(ctx context.Context, token string) (bool, error)
	// Read gives a reader's version of a post; found is false when it is the
	// same for everybody.
	Read(ctx context.Context, post, session string) (lead, rest string, may, found bool, err error)
	Gift(ctx context.Context, token string) (slug, lead, rest string, access []string, err error)
}

func (s PostgresStore) SignInAsk(ctx context.Context, email, ask, back string) (bool, error) {
	return s.yes(ctx, `SELECT blog_sign_in_ask($1,$2,$3,$4)`, email, ask, back)
}

func (s PostgresStore) SignInCode(ctx context.Context, ask, code, session string) (said, back string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT said, goes FROM blog_sign_in_code($1,$2,$3,$4)`, s.WorkspaceID, ask, code, session).Scan(&said, &back)
	return said, back, err
}

func (s PostgresStore) SignInLink(ctx context.Context, link, session string) (said, back string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT said, goes FROM blog_sign_in_link($1,$2,$3)`, s.WorkspaceID, link, session).Scan(&said, &back)
	return said, back, err
}

func (s PostgresStore) SignInFor(ctx context.Context, link string) (string, error) {
	var email *string
	if err := s.Pool.QueryRow(ctx, `SELECT blog_sign_in_look($1,$2)`, s.WorkspaceID, link).Scan(&email); err != nil || email == nil {
		return "", err
	}
	return *email, nil
}

func (s PostgresStore) Reader(ctx context.Context, session string) (*Reader, error) {
	var r Reader
	err := s.Pool.QueryRow(ctx, `SELECT email, name, keys, viewer FROM blog_reader($1,$2)`, s.WorkspaceID, session).Scan(&r.Email, &r.Name, &r.Keys, &r.Viewer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

func (s PostgresStore) SignOut(ctx context.Context, session string, everywhere bool) error {
	_, err := s.Pool.Exec(ctx, `SELECT blog_sign_out($1,$2,$3)`, s.WorkspaceID, session, everywhere)
	return err
}

func (s PostgresStore) Account(ctx context.Context, session string) (a Account, err error) {
	var raw []byte
	if err = s.Pool.QueryRow(ctx, `SELECT blog_account($1,$2)`, s.WorkspaceID, session).Scan(&raw); err != nil {
		return a, err
	}
	if raw == nil {
		return a, ErrNotFound
	}
	return a, json.Unmarshal(raw, &a)
}

func (s PostgresStore) SaveAccount(ctx context.Context, session string, a Account, letters []int64) (bool, error) {
	if letters == nil {
		letters = []int64{}
	}
	answers := map[string]string{}
	for _, f := range a.Fields {
		answers[strconv.FormatInt(f.ID, 10)] = f.Value
	}
	return s.yes(ctx, `SELECT blog_account_save($1,$2,$3,$4,$5,$6)`, session, a.Name, letters, answers, a.Replies)
}

func (s PostgresStore) DeleteAccount(ctx context.Context, session string) (bool, error) {
	return s.yes(ctx, `SELECT blog_account_delete($1,$2)`, session)
}

func (s PostgresStore) Quiet(ctx context.Context, token string) (bool, error) {
	return s.yes(ctx, `SELECT blog_quiet($1,$2)`, token)
}

func (s PostgresStore) Read(ctx context.Context, post, session string) (lead, rest string, may, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT lead, rest, may FROM blog_read($1,$2,$3)`, s.WorkspaceID, post, session).Scan(&lead, &rest, &may)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, false, nil
	}
	return lead, rest, may, err == nil, err
}

func (s PostgresStore) Gift(ctx context.Context, token string) (slug, lead, rest string, access []string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT slug, lead, rest, access FROM blog_gift($1,$2)`, s.WorkspaceID, token).Scan(&slug, &lead, &rest, &access)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return slug, lead, rest, access, err
}

// HashSecret is how the secrets of links and sessions are stored.
func HashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newSecret() string { return rand.Text() + rand.Text() }

// accounts gives the store if readers can sign in. That takes email.
func (s *server) accounts(ctx context.Context) (readerStore, bool) {
	store, ok := s.store.(readerStore)
	keys, has := s.store.(keyStore)
	if !ok || !has || s.site.Subscriptions == nil {
		return nil, false
	}
	v, _, err := keys.SiteKey(ctx, AccountsSetting)
	if err != nil {
		s.log.WarnContext(ctx, "accounts unavailable", "err", err)
	}
	return store, v == "on"
}

func (s *server) secureSite() bool { return strings.HasPrefix(s.site.BaseURL, "https://") }

// The prefix makes browsers refuse the cookie from any other host, or without https.
func (s *server) readerCookie() string {
	if s.secureSite() {
		return "__Host-reader"
	}
	return "reader"
}

func (s *server) setSession(w http.ResponseWriter, value string, days int) {
	c := &http.Cookie{Name: s.readerCookie(), Value: value, Path: "/", MaxAge: days * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureSite()}
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// session is the hash of the reader's session; empty: they have none.
func (s *server) session(r *http.Request) string {
	c, err := r.Cookie(s.readerCookie())
	if err != nil || c.Value == "" || len(c.Value) > 200 {
		return ""
	}
	return HashSecret(c.Value)
}

type readerKey struct{}

// withReader looks up who is signed in at most once a request, when first asked.
func (s *server) withReader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		find := sync.OnceValue(func() *Reader {
			hash := s.session(r)
			if hash == "" {
				return nil
			}
			store, on := s.accounts(ctx)
			if !on {
				return nil
			}
			who, err := store.Reader(ctx, hash)
			if err != nil {
				// They see what everybody sees until it works again.
				s.log.WarnContext(ctx, "reader unavailable", "err", err)
				return nil
			}
			return who
		})
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, readerKey{}, find)))
	})
}

func readerOf(r *http.Request) *Reader {
	if find, ok := r.Context().Value(readerKey{}).(func() *Reader); ok {
		return find()
	}
	return nil
}

// AudienceVisitors is everybody who is not signed in. An audience is that, one
// of the keys of content.AccessMembers, or empty for all.
const AudienceVisitors = "visitors"

func inAudience(audience string, who *Reader) bool {
	switch {
	case audience == "":
		return true
	case who == nil:
		return audience == AudienceVisitors
	}
	return ownedblog.Opens([]string{audience}, who.Keys)
}

// gate is what stands where a post stops for this reader.
type gate struct {
	Heading, Text string
	SignIn        bool
	Back          string
}

// forReader puts this reader's version in p. It returns the gate if there is more they cannot read.
func (s *server) forReader(r *http.Request, p *Post) (*gate, error) {
	who, may := readerOf(r), len(p.Access) == 0
	if who != nil {
		if store, ok := s.store.(readerStore); ok {
			lead, rest, opens, found, err := store.Read(r.Context(), p.ID, s.session(r))
			if err != nil {
				return nil, err
			}
			if found {
				may, p.HTML = opens, ownedblog.Resolve(lead, who.Keys)+ownedblog.Resolve(rest, who.Keys)
			}
		}
	}
	if may {
		return nil, nil
	}
	g := &gate{Heading: "The rest is for members", Text: "Signing in is free. You only need your email address.", SignIn: true, Back: p.Path()}
	if !slices.Contains(p.Access, content.AccessMembers) {
		g.Heading, g.Text = "The rest is for some members", "If you are one of them, sign in to read it."
		if who != nil {
			g.Text, g.SignIn = "Your account does not include this post.", false
		}
	}
	if _, on := s.accounts(r.Context()); !on {
		g.Text, g.SignIn = "Members cannot sign in at the moment.", false
	}
	return g, nil
}

// foreign says that another site sent this form through a visitor's browser.
func (s *server) foreign(w http.ResponseWriter, r *http.Request) bool {
	if o := r.Header.Get("Origin"); r.Header.Get("Sec-Fetch-Site") == "cross-site" || o != "" && o != "null" && o != s.site.BaseURL {
		http.Error(w, "Forms are sent from the blog's own pages.", http.StatusForbidden)
		return true
	}
	return false
}

// localPath keeps a path on this site, and turns anything else into "/".
func localPath(back string) string {
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\\\r\n\t\x00") || len(back) > 300 {
		return "/"
	}
	return back
}

type signIn struct {
	Heading, Text, Problem string
	Ask, Back              string // the code form; the page to return to
	Email                  bool   // show the address form
	Token                  string // the link's, to show its button
}

func (s *server) saySignIn(w http.ResponseWriter, r *http.Request, status int, v signIn) {
	w.Header().Set("Referrer-Policy", "same-origin") // the address may hold a secret
	s.render(w, r, status, "signin", page{Title: v.Heading + " · " + s.site.Title, Hidden: true, SignIn: &v})
}

// signingIn answers for the sign-in pages when there is nothing to do there.
func (s *server) signingIn(w http.ResponseWriter, r *http.Request) (readerStore, bool) {
	store, on := s.accounts(r.Context())
	if !on {
		s.missing(w, r, http.StatusNotFound)
		return nil, false
	}
	if r.Method == http.MethodPost {
		if s.foreign(w, r) {
			return nil, false
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	}
	return store, true
}

var askEmail = signIn{Heading: "Sign in or create an account", Text: "There is no password. We email you a code.", Email: true}

func (s *server) signInPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.signingIn(w, r); !ok {
		return
	}
	back := localPath(r.URL.Query().Get("back"))
	if readerOf(r) != nil {
		if back == "/" {
			back = "/account"
		}
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	v := askEmail
	v.Back = back
	s.saySignIn(w, r, http.StatusOK, v)
}

func (s *server) signInAsk(w http.ResponseWriter, r *http.Request) {
	store, ok := s.signingIn(w, r)
	if !ok {
		return
	}
	v := askEmail
	v.Back = localPath(r.PostFormValue("back"))
	email, valid := validEmail(r.PostFormValue("email"))
	if !valid {
		v.Problem = "That address did not look right. Check it and try again."
		s.saySignIn(w, r, http.StatusBadRequest, v)
		return
	}
	if !s.signInLimit.allow(client(r)) {
		v.Problem = "That is a lot of tries. Try again in an hour."
		s.saySignIn(w, r, http.StatusTooManyRequests, v)
		return
	}
	// The answer is the same whether or not the address is known, or was refused.
	sent := signIn{Heading: "Check your inbox", Text: s.tell(r.Context(), "If you can sign in with %s, an email with a code is on its way.", email), Ask: newSecret(), Back: v.Back}
	if r.PostFormValue("website") == "" { // a field people cannot see: only bots fill it
		taken, err := store.SignInAsk(r.Context(), email, HashSecret(sent.Ask), v.Back)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !taken {
			v.Problem = "Too many people are signing in just now. Try again later."
			s.saySignIn(w, r, http.StatusServiceUnavailable, v)
			return
		}
		if s.site.OnSubscribe != nil {
			s.site.OnSubscribe() // send it now, not at the next poll
		}
	}
	s.saySignIn(w, r, http.StatusOK, sent)
}

// enter finishes a sign-in: the browser gets the session the store has opened.
func (s *server) enter(w http.ResponseWriter, r *http.Request, said, back, session string) {
	s.setSession(w, session, 90)
	w.Header().Set("Cache-Control", "no-store")
	back = localPath(back)
	if said == "new" {
		back = "/account?" + url.Values{"welcome": {"1"}, "back": {back}}.Encode()
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *server) signInCode(w http.ResponseWriter, r *http.Request) {
	store, ok := s.signingIn(w, r)
	if !ok {
		return
	}
	ask, code := r.PostFormValue("ask"), strings.Join(strings.Fields(r.PostFormValue("code")), "")
	session := newSecret()
	said, back, err := store.SignInCode(r.Context(), HashSecret(ask), cut(code, 20), HashSecret(session))
	switch {
	case err != nil:
		s.fail(w, r, err)
	case said == "wrong":
		s.saySignIn(w, r, http.StatusBadRequest, signIn{Heading: "Check your inbox", Problem: "That is not the code in the email. Check it and try again.", Ask: ask, Back: localPath(r.PostFormValue("back"))})
	case said == "gone":
		v := askEmail
		v.Problem, v.Back = "That code no longer works. Ask for a new one.", localPath(r.PostFormValue("back"))
		s.saySignIn(w, r, http.StatusBadRequest, v)
	default:
		s.enter(w, r, said, back, session)
	}
}

// Following the link only shows a button: mail scanners open links on their own.
func (s *server) signInLinkPage(w http.ResponseWriter, r *http.Request) {
	store, ok := s.signingIn(w, r)
	if !ok {
		return
	}
	token := r.URL.Query().Get("token")
	email, err := store.SignInFor(r.Context(), HashSecret(token))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if email == "" {
		s.oldLink(w, r)
		return
	}
	s.saySignIn(w, r, http.StatusOK, signIn{Heading: "Sign in", Text: s.tell(r.Context(), "You are signing in as %s.", email), Token: token})
}

func (s *server) oldLink(w http.ResponseWriter, r *http.Request) {
	v := askEmail
	v.Problem, v.Back = "That link no longer works. Ask for a new one.", "/"
	s.saySignIn(w, r, http.StatusNotFound, v)
}

func (s *server) signInLink(w http.ResponseWriter, r *http.Request) {
	store, ok := s.signingIn(w, r)
	if !ok {
		return
	}
	session := newSecret()
	said, back, err := store.SignInLink(r.Context(), HashSecret(r.PostFormValue("token")), HashSecret(session))
	switch {
	case err != nil:
		s.fail(w, r, err)
	case said == "gone":
		s.oldLink(w, r)
	default:
		s.enter(w, r, said, back, session)
	}
}

func (s *server) signOut(w http.ResponseWriter, r *http.Request) {
	if s.foreign(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if store, ok := s.store.(readerStore); ok {
		if hash := s.session(r); hash != "" {
			if err := store.SignOut(r.Context(), hash, r.PostFormValue("everywhere") == "1"); err != nil {
				s.fail(w, r, err)
				return
			}
		}
	}
	s.setSession(w, "", 0)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type accountPage struct {
	Account
	Said, Problem string
	Back          string // where a new reader came from
	Only          bool   // nothing can be changed: the owner is looking
	Podcast       bool   // they can have an address of their own for it
	PodcastURL    string // just made; it cannot be shown again
	Invite        *Invite
}

// member gives the store and reader for the account pages, or answers.
func (s *server) member(w http.ResponseWriter, r *http.Request) (readerStore, *Reader) {
	store, ok := s.signingIn(w, r)
	if !ok {
		return nil, nil
	}
	who := readerOf(r)
	if who == nil {
		http.Redirect(w, r, "/sign-in?back=/account", http.StatusSeeOther)
		return nil, nil
	}
	if who.Viewer && r.Method == http.MethodPost {
		http.Error(w, "You are only looking at the blog as this reader. Nothing was changed.", http.StatusForbidden)
		return nil, nil
	}
	return store, who
}

func (s *server) showAccount(w http.ResponseWriter, r *http.Request, store readerStore, who *Reader, status int, v accountPage) {
	a, err := store.Account(r.Context(), s.session(r))
	if err != nil {
		s.gone(w, r, err)
		return
	}
	v.Account, v.Only, v.Podcast = a, who.Viewer, s.settings(r.Context()).Podcast.On
	if in, ok := s.store.(inviteStore); ok {
		if v.Invite, err = in.Invite(r.Context(), s.session(r)); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	switch q := r.URL.Query(); {
	case q.Get("saved") == "1":
		v.Said = "Saved."
	case q.Get("welcome") == "1":
		v.Said = "You have an account now."
		if v.Back = localPath(q.Get("back")); v.Back == "/" {
			v.Back = ""
		}
	}
	s.render(w, r, status, "account", page{Title: "Your account · " + s.site.Title, Hidden: true, Account: &v})
}

func (s *server) accountPage(w http.ResponseWriter, r *http.Request) {
	if store, who := s.member(w, r); who != nil {
		s.showAccount(w, r, store, who, http.StatusOK, accountPage{})
	}
}

func (s *server) saveAccount(w http.ResponseWriter, r *http.Request) {
	store, who := s.member(w, r)
	if who == nil {
		return
	}
	a, err := store.Account(r.Context(), s.session(r))
	if err != nil {
		s.gone(w, r, err)
		return
	}
	a.Name, a.Replies = readerName(r), r.PostFormValue("replies") == "1"
	for i, f := range a.Fields {
		a.Fields[i].Value = cut(clean(strings.Join(strings.Fields(r.PostFormValue("field-"+strconv.FormatInt(f.ID, 10))), " ")), 300)
	}
	ok, err := store.SaveAccount(r.Context(), s.session(r), a, chosen(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/sign-in?back=/account", http.StatusSeeOther)
		return
	}
	if s.site.OnSubscribe != nil {
		s.site.OnSubscribe() // a welcome email may be waiting
	}
	http.Redirect(w, r, "/account?saved=1", http.StatusSeeOther)
}

func (s *server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	store, who := s.member(w, r)
	if who == nil {
		return
	}
	if r.PostFormValue("sure") != "1" {
		s.showAccount(w, r, store, who, http.StatusBadRequest, accountPage{Problem: "Tick the box to delete your account. Nothing was deleted."})
		return
	}
	if _, err := store.DeleteAccount(r.Context(), s.session(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.setSession(w, "", 0)
	s.stir()
	s.say(w, r, http.StatusOK, notice{Heading: "Your account is deleted", Text: "Your address, answers and comments are gone. No more emails will be sent."})
}

// gift shows all of a post to whoever holds its gift link.
func (s *server) gift(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(readerStore)
	if !ok || len(r.PathValue("token")) > 200 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	slug, lead, rest, access, err := store.Gift(r.Context(), HashSecret(r.PathValue("token")))
	if err != nil {
		s.gone(w, r, err)
		return
	}
	p, err := s.store.Get(r.Context(), slug)
	if err != nil {
		s.gone(w, r, err)
		return
	}
	if len(access) == 0 { // everybody can read it now
		http.Redirect(w, r, p.Path(), http.StatusSeeOther)
		return
	}
	keys := append([]string{content.AccessMembers}, access...)
	p.HTML = ownedblog.Resolve(lead, keys) + ownedblog.Resolve(rest, keys)
	v := s.article(r.Context(), p)
	v.Hidden, v.Gift, v.Data, v.Canonical = true, true, nil, ""
	w.Header().Set("Referrer-Policy", "no-referrer") // the address is a secret
	s.render(w, r, http.StatusOK, "post", v)
}
