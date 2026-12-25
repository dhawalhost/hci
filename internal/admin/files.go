package admin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/files"
)

type filesPage struct {
	Items  []fileRow
	Used   string
	Limit  string
	Max    int64
	Bucket bool
}

type fileRow struct {
	files.File
	In []pageLink // where the last saved version uses it
}

type pageLink struct{ Address, Title string }

func (s *server) fileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /files", s.signedIn(s.files))
	mux.HandleFunc("POST /files", s.addFile)
	mux.HandleFunc("GET /files/{id}/{name}", s.signedIn(func(w http.ResponseWriter, r *http.Request, _ session) {
		s.svc.Files.ServeHTTP(w, r)
	}))
	mux.HandleFunc("POST /files/{id}/remove", s.signedIn(s.removeFile))
}

func (s *server) files(w http.ResponseWriter, r *http.Request, sess session) {
	list, err := s.svc.Files.List(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	used, err := s.svc.Files.Used(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	in, err := s.fileUses(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	f := &filesPage{Used: files.Bytes(used), Max: s.svc.Files.Limit(), Limit: files.Bytes(s.svc.Files.Limit()), Bucket: s.svc.Files.Bucket != nil}
	for _, x := range list {
		f.Items = append(f.Items, fileRow{x, in[x.ID]})
	}
	s.render(w, http.StatusOK, "files", page{Title: "Files", Email: sess.Email, CSRF: sess.CSRF, Section: "files", Files: f,
		Message: told(r, map[string]string{"deleted": "Deleted. A copy may be found at its old address for up to a day."})})
}

// fileUses finds each file's address in the last version of every post, and in
// the emails of automations.
func (s *server) fileUses(ctx context.Context) (map[string][]pageLink, error) {
	rows, err := s.svc.Data.Pool.Query(ctx, `SELECT DISTINCT m[1], '/posts/' || a.id, COALESCE(NULLIF(r.document->'metadata'->>'title',''), a.slug, 'Untitled')
		FROM content_assets a JOIN content_revisions r ON r.workspace_id=a.workspace_id AND r.id=a.head_revision_id
		CROSS JOIN LATERAL regexp_matches(r.document::text, '/files/([0-9a-f]{32})/', 'g') m
		WHERE a.workspace_id=$1 AND a.deleted_at IS NULL
		UNION SELECT DISTINCT m[1], '/automations/' || t.automation_id, t.subject FROM newsletter_steps t
		JOIN newsletter_automations u ON u.id=t.automation_id CROSS JOIN LATERAL regexp_matches(t.body, '/files/([0-9a-f]{32})/', 'g') m
		WHERE u.workspace_id=$1 ORDER BY 3`, s.ws.String())
	if err != nil {
		return nil, err
	}
	out := map[string][]pageLink{}
	var id string
	var l pageLink
	_, err = pgx.ForEachRow(rows, []any{&id, &l.Address, &l.Title}, func() error {
		out[id] = append(out[id], l)
		return nil
	})
	return out, err
}

// fromScript guards requests that the editor's script makes. The CSRF token
// travels in a header, which another site cannot set.
func (s *server) fromScript(r *http.Request) (int, string) {
	sess, ok := s.session(r)
	if !ok {
		return http.StatusUnauthorized, "You are signed out. Sign in again in another tab."
	}
	if sess.Who.Role < needs(r.Pattern) {
		return http.StatusForbidden, "Your role does not allow that."
	}
	if o := r.Header.Get("Origin"); (o != "" && o != s.base.Scheme+"://"+s.base.Host) ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.CSRF)) != 1 {
		return http.StatusForbidden, "Reload the page and try again."
	}
	return http.StatusOK, ""
}

// addFile stores the request's body as a file. The name is in the address.
func (s *server) addFile(w http.ResponseWriter, r *http.Request) {
	answer := func(status int, v map[string]string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if status, problem := s.fromScript(r); problem != "" {
		answer(status, map[string]string{"error": problem})
		return
	}
	f, err := s.svc.Files.Upload(w, r, r.URL.Query().Get("name"))
	switch {
	case errors.Is(err, files.ErrEmpty):
		answer(http.StatusUnprocessableEntity, map[string]string{"error": "That file is empty."})
	case errors.Is(err, files.ErrTooLarge):
		answer(http.StatusRequestEntityTooLarge, map[string]string{"error": "Files can be at most " + files.Bytes(s.svc.Files.Limit()) + "."})
	case errors.Is(err, files.ErrFull):
		answer(http.StatusInsufficientStorage, map[string]string{"error": "There is no room for more files. Delete some under More, Files, or set up a bucket."})
	case err != nil:
		s.log.Error("file not stored", "err", err.Error())
		answer(http.StatusInternalServerError, map[string]string{"error": "The file could not be saved."})
	default:
		answer(http.StatusOK, map[string]string{"url": f.Address(), "kind": f.Kind(), "about": f.About(), "name": f.Name})
	}
}

func (s *server) removeFile(w http.ResponseWriter, r *http.Request, sess session) {
	if r.PostForm.Get("sure") != "1" {
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Not deleted", "Tick the box to delete the file.", "")
		return
	}
	if err := s.svc.Files.Remove(r.Context(), r.PathValue("id")); err != nil && !errors.Is(err, files.ErrNotFound) {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/files?did=deleted", http.StatusSeeOther)
}

// withFile adds a file that was chosen beside an email's text to its end.
func (s *server) withFile(ctx context.Context, body, id string) (string, error) {
	if id == "" || s.svc.Files == nil {
		return body, nil
	}
	f, err := s.svc.Files.Get(ctx, id)
	if err != nil || strings.Contains(body, f.Address()) {
		return body, err
	}
	return strings.TrimRight(body, "\n") + "\n\n[Download " + strings.NewReplacer("[", "", "]", "", "_", `\_`).Replace(f.Name) + "](" + f.Address() + " \"button\")\n", nil
}
