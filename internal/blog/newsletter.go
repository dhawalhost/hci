package blog

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"
)

// Subscriptions records sign-ups. Mail is sent elsewhere, by the worker.
type Subscriptions interface {
	Subscribe(ctx context.Context, email, token string) error
	// Confirm and Unsubscribe report whether the token was known.
	Confirm(ctx context.Context, token string) (bool, error)
	Unsubscribe(ctx context.Context, token string) (bool, error)
}

// Subscribe implements Subscriptions through the functions the public role may call.
func (s PostgresStore) Subscribe(ctx context.Context, email, token string) error {
	_, err := s.Pool.Exec(ctx, `SELECT blog_subscribe($1,$2,$3)`, s.WorkspaceID, email, token)
	return err
}

func (s PostgresStore) Confirm(ctx context.Context, token string) (ok bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT blog_confirm($1,$2)`, s.WorkspaceID, token).Scan(&ok)
	return ok, err
}

func (s PostgresStore) Unsubscribe(ctx context.Context, token string) (ok bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT blog_unsubscribe($1,$2)`, s.WorkspaceID, token).Scan(&ok)
	return ok, err
}

// validEmail accepts one plain address and returns it in lower case.
func validEmail(in string) (string, bool) {
	in = strings.ToLower(strings.TrimSpace(in))
	a, err := mail.ParseAddress(in)
	if err != nil || a.Address != in || len(in) > 254 {
		return "", false
	}
	_, domain, _ := strings.Cut(in, "@")
	return in, strings.Contains(domain, ".")
}

// limiter allows each client a few sign-ups an hour. The database has its own
// limits, so this only needs to stop one noisy client.
type limiter struct {
	mu    sync.Mutex
	since time.Time
	seen  map[string]int
}

const signUpsPerHour = 10

func (l *limiter) allow(client string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.since) > time.Hour {
		l.since, l.seen = time.Now(), map[string]int{}
	}
	l.seen[client]++
	return l.seen[client] <= signUpsPerHour
}

// client is the address a request came from, as the proxy in front reports it.
func client(r *http.Request) string {
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		parts := strings.Split(f, ",") // the last one was added by our own proxy
		return strings.TrimSpace(parts[len(parts)-1])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type notice struct {
	Heading, Text string
	// Action, if set, is where the button posts the token.
	Action, Button, Token string
	Form                  bool // show the sign-up form
}

func (s *server) say(w http.ResponseWriter, r *http.Request, status int, n notice) {
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, status, "subscribe", page{Title: n.Heading + " · " + s.site.Title, Notice: n})
}

func (s *server) subscribePage(w http.ResponseWriter, r *http.Request) {
	s.say(w, r, http.StatusOK, notice{Heading: "Get new posts by email", Text: "No spam. Unsubscribe with one click.", Form: true})
}

func (s *server) subscribe(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	// The answer is the same whether or not the address is already known.
	sent := notice{Heading: "Check your inbox", Text: "If the address is new, a link to confirm it is on its way."}
	if r.PostFormValue("website") != "" { // a field people cannot see: only bots fill it
		s.say(w, r, http.StatusOK, sent)
		return
	}
	email, ok := validEmail(r.PostFormValue("email"))
	if !ok {
		s.say(w, r, http.StatusBadRequest, notice{Heading: "That address did not look right", Text: "Check it and try again.", Form: true})
		return
	}
	if !s.limit.allow(client(r)) {
		s.say(w, r, http.StatusTooManyRequests, notice{Heading: "Too many sign-ups", Text: "Try again in an hour."})
		return
	}
	if err := s.site.Subscriptions.Subscribe(r.Context(), email, rand.Text()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.joined(r, email)
	if s.site.OnSubscribe != nil {
		s.site.OnSubscribe() // the confirmation email should not wait for the next poll
	}
	s.say(w, r, http.StatusOK, sent)
}

// Following a link only shows a button: mail scanners open links on their own.
func (s *server) confirmPage(w http.ResponseWriter, r *http.Request) {
	s.say(w, r, http.StatusOK, notice{Heading: "Confirm your subscription", Text: "Press the button to start getting new posts.",
		Action: "/confirm", Button: "Confirm", Token: r.URL.Query().Get("token")})
}

func (s *server) unsubscribePage(w http.ResponseWriter, r *http.Request) {
	s.say(w, r, http.StatusOK, notice{Heading: "Unsubscribe", Text: "Press the button to stop getting emails.",
		Action: "/unsubscribe", Button: "Unsubscribe", Token: r.URL.Query().Get("token")})
}

func (s *server) confirm(w http.ResponseWriter, r *http.Request) {
	s.byToken(w, r, s.site.Subscriptions.Confirm, notice{Heading: "You are subscribed", Text: "New posts will arrive by email."})
}

func (s *server) unsubscribe(w http.ResponseWriter, r *http.Request) {
	s.byToken(w, r, s.site.Subscriptions.Unsubscribe, notice{Heading: "You are unsubscribed", Text: "No more emails will be sent."})
}

// byToken takes the token from the form, or from the address for a mail
// program's own unsubscribe button (RFC 8058).
func (s *server) byToken(w http.ResponseWriter, r *http.Request, act func(context.Context, string) (bool, error), done notice) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	ok, err := act(r.Context(), r.FormValue("token"))
	switch {
	case err != nil:
		s.fail(w, r, err)
	case !ok:
		s.say(w, r, http.StatusNotFound, notice{Heading: "This link no longer works", Text: "Sign up again to get a new one.", Form: true})
	default:
		s.say(w, r, http.StatusOK, done)
	}
}
