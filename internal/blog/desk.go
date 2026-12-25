package blog

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// The team's bar: links from a page of the blog to the same post in the editor.
// It is shown to a browser that followed a link from the editor. It opens
// nothing by itself, because the editor asks who is there.

type deskStore interface {
	// DeskEnter trades a link's secret for the browser's. Both are hashes.
	DeskEnter(ctx context.Context, link, session string) (bool, error)
	// Desk gives the address of the editor; empty: this is nobody from the team.
	Desk(ctx context.Context, session string) (string, error)
	DeskLeave(ctx context.Context, session string) error
}

func (s PostgresStore) DeskEnter(ctx context.Context, link, session string) (bool, error) {
	return s.yes(ctx, `SELECT blog_staff_enter($1,$2,$3)`, link, session)
}

func (s PostgresStore) Desk(ctx context.Context, session string) (string, error) {
	var editor *string
	if err := s.Pool.QueryRow(ctx, `SELECT blog_staff($1,$2)`, s.WorkspaceID, session).Scan(&editor); err != nil || editor == nil {
		return "", err
	}
	return *editor, nil
}

func (s PostgresStore) DeskLeave(ctx context.Context, session string) error {
	_, err := s.Pool.Exec(ctx, `SELECT blog_staff_leave($1,$2)`, s.WorkspaceID, session)
	return err
}

func notThere(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s *server) deskCookie() string {
	if s.secureSite() {
		return "__Host-desk"
	}
	return "desk"
}

// deskPass is the hash of what the browser holds; empty: nothing.
func (s *server) deskPass(r *http.Request) string {
	c, err := r.Cookie(s.deskCookie())
	if err != nil || c.Value == "" || len(c.Value) > 200 {
		return ""
	}
	return HashSecret(c.Value)
}

func (s *server) desk(r *http.Request) string {
	store, ok := s.store.(deskStore)
	pass := s.deskPass(r)
	if !ok || pass == "" {
		return ""
	}
	editor, err := store.Desk(r.Context(), pass)
	if err != nil {
		s.log.WarnContext(r.Context(), "team bar unavailable", "err", err)
	}
	return editor
}

func (s *server) setDesk(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: s.deskCookie(), Value: value, Path: "/", MaxAge: age, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureSite()})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func (s *server) deskEnter(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(deskStore)
	if !ok || len(r.PathValue("token")) > 200 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	pass := newSecret()
	in, err := store.DeskEnter(r.Context(), HashSecret(r.PathValue("token")), HashSecret(pass))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in {
		s.setDesk(w, pass, 30*24*3600)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther) // a used link, too: they may only have pressed it twice
}

func (s *server) deskLeave(w http.ResponseWriter, r *http.Request) {
	if s.foreign(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if store, ok := s.store.(deskStore); ok && s.deskPass(r) != "" {
		if err := store.DeskLeave(r.Context(), s.deskPass(r)); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.setDesk(w, "", -1)
	http.Redirect(w, r, localPath(r.PostFormValue("back")), http.StatusSeeOther)
}
