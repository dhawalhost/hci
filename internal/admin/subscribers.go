package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
)

type mailPanel struct {
	Post   string // the blog post's id; empty: not on the blog yet
	Active int
	Issue  *newsletter.Issue
}

type subscribersPage struct {
	Active int
	Items  []newsletter.Subscriber
}

// mail is the editor's "email this post" panel, or nil when mail is off.
func (s *server) mail(ctx context.Context, targets []target) (*mailPanel, error) {
	if s.svc.Newsletter == nil {
		return nil, nil
	}
	m := &mailPanel{}
	for _, t := range targets {
		if t.Post != "" {
			m.Post = t.Post
		}
	}
	var err error
	if m.Active, err = s.svc.Newsletter.Active(ctx, s.ws.String()); err != nil || m.Post == "" {
		return m, err
	}
	issue, found, err := s.svc.Newsletter.Issue(ctx, s.ws.String(), m.Post)
	if found {
		m.Issue = &issue
	}
	return m, err
}

// emailPost is the only way a post is mailed: the signed-in owner asks for it.
func (s *server) emailPost(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	_, _, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if e.Mail == nil || e.Mail.Post == "" || r.PostForm.Get("sure") == "" {
		http.Redirect(w, r, "/posts/"+id.String(), http.StatusSeeOther)
		return
	}
	n, err := s.svc.Newsletter.Queue(r.Context(), s.ws.String(), e.Mail.Post, sess.Email)
	switch {
	case errors.Is(err, newsletter.ErrAlreadySent), errors.Is(err, newsletter.ErrNoSubscribers), errors.Is(err, newsletter.ErrNotPublished):
		s.message(w, r, http.StatusConflict, sess, "Not sent", err.Error()[len("newsletter: "):]+".", "")
	case err != nil:
		s.fail(w, r, sess, err, "")
	default:
		http.Redirect(w, r, fmt.Sprintf("/posts/%s?emailed=%d", id, n), http.StatusSeeOther)
	}
}

func (s *server) subscribers(w http.ResponseWriter, r *http.Request, sess session) {
	if s.svc.Newsletter == nil {
		s.render(w, http.StatusOK, "subscribers", page{Title: "Subscribers", Email: sess.Email, CSRF: sess.CSRF, Section: "subscribers"})
		return
	}
	p := &subscribersPage{}
	var err error
	if p.Items, err = s.svc.Newsletter.Subscribers(r.Context(), s.ws.String()); err == nil {
		p.Active, err = s.svc.Newsletter.Active(r.Context(), s.ws.String())
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.render(w, http.StatusOK, "subscribers", page{Title: "Subscribers", Email: sess.Email, CSRF: sess.CSRF, Section: "subscribers", Subscribers: p})
}

func (s *server) removeSubscriber(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil && s.svc.Newsletter != nil {
		if err := s.svc.Newsletter.Remove(r.Context(), s.ws.String(), id); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	http.Redirect(w, r, "/subscribers", http.StatusSeeOther)
}
