package blog

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// SignUp is what a reader filled in. Only the address is needed.
type SignUp struct {
	Email, Token, Name string
	Letters            []int64 // newsletters chosen; none: the main one
	Label              string  // from the form; ignored unless the owner allowed it
	Friend             string  // the code of the reader who sent them
}

// Letter is a newsletter readers can choose.
type Letter struct {
	ID           int64
	Name, About  string
	Main, Chosen bool
}

// Subscriptions records sign-ups. Mail is sent elsewhere, by the worker.
type Subscriptions interface {
	Subscribe(ctx context.Context, in SignUp) error
	// Letters lists the newsletters on offer, and whether to ask for a name.
	Letters(ctx context.Context) ([]Letter, bool, error)
	// The rest take the token from an email's link and report whether it was known.
	Confirm(ctx context.Context, token string) (bool, error)
	Unsubscribe(ctx context.Context, token string, letter int64) (bool, error) // 0: from everything
	Choices(ctx context.Context, token string) (all []Letter, name string, err error)
	Choose(ctx context.Context, token string, letters []int64, name string) (bool, error)
	Feedback(ctx context.Context, token, post string, more bool) (bool, error)
}

// Subscribe implements Subscriptions through the functions the public role may call.
func (s PostgresStore) Subscribe(ctx context.Context, in SignUp) error {
	if in.Letters == nil {
		in.Letters = []int64{}
	}
	args := []any{s.WorkspaceID, in.Email, in.Token, in.Name, in.Letters, in.Label}
	if in.Friend != "" {
		_, err := s.Pool.Exec(ctx, `SELECT blog_sign_up($1,$2,$3,$4,$5,$6,$7)`, append(args, in.Friend)...)
		return err
	}
	_, err := s.Pool.Exec(ctx, `SELECT blog_sign_up($1,$2,$3,$4,$5,$6)`, args...)
	return err
}

func (s PostgresStore) Letters(ctx context.Context) (out []Letter, ask bool, err error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, name, about, main, ask_name FROM blog_newsletters($1)`, s.WorkspaceID)
	if err != nil {
		return nil, false, err
	}
	out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (l Letter, err error) {
		err = r.Scan(&l.ID, &l.Name, &l.About, &l.Main, &ask)
		l.Chosen = l.Main
		return l, err
	})
	return out, ask, err
}

func (s PostgresStore) yes(ctx context.Context, sql string, args ...any) (ok bool, err error) {
	err = s.Pool.QueryRow(ctx, sql, append([]any{s.WorkspaceID}, args...)...).Scan(&ok)
	return ok, err
}

func (s PostgresStore) Confirm(ctx context.Context, token string) (bool, error) {
	return s.yes(ctx, `SELECT blog_confirm($1,$2)`, token)
}

func (s PostgresStore) Unsubscribe(ctx context.Context, token string, letter int64) (bool, error) {
	if letter != 0 {
		return s.yes(ctx, `SELECT blog_leave($1,$2,$3)`, token, letter)
	}
	return s.yes(ctx, `SELECT blog_unsubscribe($1,$2)`, token)
}

func (s PostgresStore) Choices(ctx context.Context, token string) (out []Letter, name string, err error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, name, about, chosen, who FROM blog_choices($1,$2)`, s.WorkspaceID, token)
	if err != nil {
		return nil, "", err
	}
	out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (l Letter, err error) {
		err = r.Scan(&l.ID, &l.Name, &l.About, &l.Chosen, &name)
		return l, err
	})
	return out, name, err
}

func (s PostgresStore) Choose(ctx context.Context, token string, letters []int64, name string) (bool, error) {
	if letters == nil {
		letters = []int64{}
	}
	return s.yes(ctx, `SELECT blog_choose($1,$2,$3,$4)`, token, letters, name)
}

func (s PostgresStore) Feedback(ctx context.Context, token, post string, more bool) (bool, error) {
	return s.yes(ctx, `SELECT blog_feedback($1,$2,$3,$4)`, token, post, more)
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
	Letter                string // the newsletter to leave
	Post, More            string // what the feedback is about
	Manage                bool   // link to the choices
	Form                  bool   // show the sign-up form
	Letters               []Letter
	AskName               bool
	Name, Label, Friend   string
}

func (s *server) say(w http.ResponseWriter, r *http.Request, status int, n notice) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin") // the address may hold the reader's token
	if n.Form {
		var err error
		if n.Letters, n.AskName, err = s.site.Subscriptions.Letters(r.Context()); err != nil {
			s.fail(w, r, err)
			return
		}
		if len(n.Letters) < 2 {
			n.Letters = nil // nothing to choose
		}
		n.Label, n.Friend = r.FormValue("label"), cut(r.FormValue("by"), 40)
	}
	s.render(w, r, status, "subscribe", page{Title: n.Heading + " · " + s.site.Title, Notice: n})
}

func (s *server) subscribePage(w http.ResponseWriter, r *http.Request) {
	s.say(w, r, http.StatusOK, notice{Heading: "Get new posts by email", Text: "No spam. Unsubscribe with one click.", Form: true})
}

const maxLetters = 20

func chosen(r *http.Request) (out []int64) {
	for _, v := range r.PostForm["letter"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && len(out) < maxLetters {
			out = append(out, id)
		}
	}
	return out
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
	in := SignUp{Email: email, Token: rand.Text(), Name: readerName(r), Letters: chosen(r), Label: cut(strings.TrimSpace(r.PostFormValue("label")), 60), Friend: cut(r.PostFormValue("by"), 40)}
	if err := s.site.Subscriptions.Subscribe(r.Context(), in); err != nil {
		s.fail(w, r, err)
		return
	}
	s.joined(r, email)
	if s.site.OnSubscribe != nil {
		s.site.OnSubscribe() // the confirmation email should not wait for the next poll
	}
	s.say(w, r, http.StatusOK, sent)
}

// readerName is one line without the marks of a web address: a name goes into
// emails, so it must not be a way to send somebody a link.
func readerName(r *http.Request) string {
	name := cut(strings.Join(strings.Fields(r.PostFormValue("name")), " "), 80)
	if strings.ContainsAny(name, "/<>@{}") || strings.Contains(name, "www.") {
		return ""
	}
	return name
}

// Following a link only shows a button: mail scanners open links on their own.
func (s *server) confirmPage(w http.ResponseWriter, r *http.Request) {
	s.say(w, r, http.StatusOK, notice{Heading: "Confirm your subscription", Text: "Press the button to start getting new posts.",
		Action: "/confirm", Button: "Confirm", Token: r.URL.Query().Get("token")})
}

func (s *server) unsubscribePage(w http.ResponseWriter, r *http.Request) {
	n := notice{Heading: "Unsubscribe", Text: "Press the button to stop getting emails.",
		Action: "/unsubscribe", Button: "Unsubscribe", Token: r.URL.Query().Get("token"), Letter: r.URL.Query().Get("letter")}
	if n.Letter == "replies" {
		n.Text = "Press the button to stop getting an email when somebody answers your comment."
	} else if n.Letter != "" {
		all, _, err := s.site.Subscriptions.Choices(r.Context(), n.Token)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		others := false
		for _, l := range all {
			if strconv.FormatInt(l.ID, 10) == n.Letter {
				n.Text = s.tell(r.Context(), "Press the button to stop getting “%s”.", l.Name)
			} else if l.Chosen {
				others = true
			}
		}
		n.Manage = others
	}
	s.say(w, r, http.StatusOK, n)
}

func (s *server) confirm(w http.ResponseWriter, r *http.Request) {
	s.byToken(w, r, s.site.Subscriptions.Confirm, notice{Heading: "You are subscribed", Text: "New posts will arrive by email."})
	if s.site.OnSubscribe != nil {
		s.site.OnSubscribe() // a welcome email may be waiting
	}
}

func (s *server) unsubscribe(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if store, ok := s.store.(readerStore); ok && r.FormValue("letter") == "replies" {
		s.byToken(w, r, store.Quiet, notice{Heading: "No more emails about replies", Text: "You can turn them on again in your account."})
		return
	}
	letter, _ := strconv.ParseInt(r.FormValue("letter"), 10, 64)
	s.byToken(w, r, func(ctx context.Context, token string) (bool, error) {
		return s.site.Subscriptions.Unsubscribe(ctx, token, letter)
	}, notice{Heading: "You are unsubscribed", Text: "Nothing more of it will be sent.", Manage: true, Token: r.FormValue("token")})
}

// choices shows what the holder of an email's link gets.
func (s *server) choices(w http.ResponseWriter, r *http.Request) {
	token := r.FormValue("token")
	all, name, err := s.site.Subscriptions.Choices(r.Context(), token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(all) == 0 {
		s.say(w, r, http.StatusNotFound, notice{Heading: "This link no longer works", Text: "Sign up again to get a new one.", Form: true})
		return
	}
	s.say(w, r, http.StatusOK, notice{Heading: "What you get by email", Text: "Untick everything to unsubscribe.", Action: "/email", Button: "Save",
		Token: token, Letters: all, Name: name, AskName: true})
}

func (s *server) choose(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	_ = r.ParseForm()
	letters := chosen(r)
	done := notice{Heading: "Saved", Text: "You get what you ticked.", Manage: true, Token: r.PostFormValue("token")}
	if len(letters) == 0 {
		done.Heading, done.Text = "You are unsubscribed", "No more emails will be sent."
	}
	s.byToken(w, r, func(ctx context.Context, token string) (bool, error) {
		return s.site.Subscriptions.Choose(ctx, token, letters, readerName(r))
	}, done)
}

func (s *server) feedbackPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n := notice{Heading: "More like this?", Text: "Press the button to say you want more emails like this one.", Action: "/feedback", Button: "More like this",
		Token: q.Get("token"), Post: q.Get("post"), More: "1"}
	if q.Get("more") != "1" {
		n.Heading, n.Text, n.Button, n.More = "Less like this?", "Press the button to say this one was not for you.", "Less like this", "0"
	}
	s.say(w, r, http.StatusOK, n)
}

func (s *server) feedback(w http.ResponseWriter, r *http.Request) {
	s.byToken(w, r, func(ctx context.Context, token string) (bool, error) {
		return s.site.Subscriptions.Feedback(ctx, token, r.PostFormValue("post"), r.PostFormValue("more") == "1")
	}, notice{Heading: "Thank you", Text: "Your answer was sent."})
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
		s.stir()
		s.say(w, r, http.StatusOK, done)
	}
}

// stir wakes the worker, because a plugin or webhook may be waiting to hear of this.
func (s *server) stir() {
	if s.site.OnSubscribe != nil {
		s.site.OnSubscribe()
	}
}
