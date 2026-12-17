// Sources: files and systems a post comes from.
package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

// Files uploaded here are tracked as one "provider", keyed by file name.
const uploadProvider, uploadAccount = "upload", "editor"

type sourcesPage struct {
	Items      []SourceRow
	Post       string // limit to one post
	Candidates []SourceRow
	Name       string // file that needs a decision
}

type sourcePage struct {
	S     content.Source
	Title string
	Seen  []content.Observation
}

func (s *server) showSources(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, sp *sourcesPage) {
	rows, err := s.svc.Data.Sources(r.Context(), s.ws, sp.Post)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	sp.Items = rows
	s.render(w, status, "sources", page{Title: "Sources", Section: "sources", Email: sess.Email, CSRF: sess.CSRF, Message: msg, Sources: sp})
}

func (s *server) sources(w http.ResponseWriter, r *http.Request, sess session) {
	post := ""
	if id, err := identity.Parse(r.URL.Query().Get("post")); err == nil {
		post = id.String()
	}
	s.showSources(w, r, sess, http.StatusOK, "", &sourcesPage{Post: post})
}

// outcome says in words what reading a file did.
func outcome(res content.IngestResult) string {
	switch {
	case res.Conflict != nil:
		return "The post had changed too, so the file was kept beside it. Resolve it under Conflicts."
	case res.Outcome == content.ObsUnparseable:
		return "The file was recorded but could not be read."
	case res.Outcome == content.ObsStale:
		return "That is older than what was last seen, so nothing changed."
	case res.Outcome == content.ObsImported:
		return "Imported as a new post. It is not public until you publish it."
	case res.Outcome == content.ObsRevisionCreated:
		return "The post now has the file's text. Publish it when ready."
	}
	return "Nothing to change."
}

// ingestError words the refusals a writer can do something about.
func ingestError(err error) string {
	switch {
	case errors.Is(err, content.ErrSourceReadOnly):
		return "That source is read-only."
	case errors.Is(err, content.ErrSourceWriteNotGranted):
		return "That source may not change the post. Allow it to write first."
	case errors.Is(err, content.ErrSourceAlreadyBound):
		return "That external item is already connected to a post."
	case errors.Is(err, content.ErrLocationInUse):
		return "Another source already tracks that location."
	case errors.Is(err, content.ErrStaleObservation), errors.Is(err, content.ErrObservationTokenReuse):
		return "That version was already seen."
	}
	return explain(err)
}

func (s *server) importFile(w http.ResponseWriter, r *http.Request, sess session) {
	sp := &sourcesPage{}
	refuse := func(msg string) { s.showSources(w, r, sess, http.StatusUnprocessableEntity, msg, sp) }
	name, data, err := uploaded(r, content.DefaultLimits().MaxRawBytes)
	if err != nil {
		refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		return
	}
	act, _ := actor(sess)
	now := time.Now().UTC()
	sum := sha256.Sum256(data)
	token := now.Format("20060102150405.000000") + "-" + hex.EncodeToString(sum[:6])
	cmd := content.ImportCommand{WorkspaceID: s.ws, Actor: act, RequestID: request,
		IdempotencyKey: onceKey("import", name, token, r.PostForm.Get("same"), r.PostForm.Get("new")),
		Provider:       uploadProvider, ExternalAccount: uploadAccount, ExternalID: name, Location: name,
		ObservedToken: token, ObservedAt: now, Content: data,
		WriteEnabled: true, ForceNew: r.PostForm.Get("new") != ""}
	if same, err := identity.Parse(r.PostForm.Get("same")); err == nil {
		cmd.ReplacesSourceID = &same
	}
	res, err := s.svc.Content.ImportSnapshot(r.Context(), cmd)
	var ambiguous *content.IdentityAmbiguousError
	switch {
	case errors.As(err, &ambiguous):
		sp.Name = name
		for _, c := range ambiguous.Candidates {
			sp.Candidates = append(sp.Candidates, SourceRow{ID: c.SourceID.String(), Asset: c.AssetID.String(), Location: c.Location})
		}
		refuse("This looks like a file already tracked under another name. Choose the file again and say which it is.")
	case err != nil:
		if msg := ingestError(err); msg != "" {
			refuse(msg)
			return
		}
		s.fail(w, r, sess, err, "")
	default:
		s.showSources(w, r, sess, http.StatusOK, outcome(res), sp)
	}
}

func (s *server) registerSource(w http.ResponseWriter, r *http.Request, sess session) {
	f := func(k string) string { return strings.TrimSpace(r.PostForm.Get(k)) }
	asset, err := identity.Parse(f("post"))
	if err != nil {
		s.showSources(w, r, sess, http.StatusNotFound, "There is no such post.", &sourcesPage{})
		return
	}
	act, _ := actor(sess)
	src, err := s.svc.Content.RegisterSource(r.Context(), content.RegisterSourceCommand{WorkspaceID: s.ws, AssetID: asset, Actor: act,
		RequestID: request, Kind: content.SourceKind(f("kind")), Provider: f("provider"), ExternalAccount: f("account"),
		ExternalID: f("external_id"), Location: f("location"), Authority: content.AuthorityMode(f("authority")), WriteEnabled: f("write") != ""})
	if err != nil {
		if msg := ingestError(err); msg != "" {
			s.showSources(w, r, sess, http.StatusUnprocessableEntity, msg, &sourcesPage{Post: asset.String()})
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/sources/"+src.ID.String(), http.StatusSeeOther)
}

func (s *server) showSource(w http.ResponseWriter, r *http.Request, sess session, status int, msg string) {
	ctx := r.Context()
	id, err := identity.Parse(r.PathValue("id"))
	var src content.Source
	if err == nil {
		src, err = s.svc.Content.GetSource(ctx, s.ws, id)
	}
	if err != nil {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such source.", "")
		return
	}
	asset, err := s.svc.Content.GetAsset(ctx, s.ws, src.AssetID)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	sp := &sourcePage{S: src, Title: asset.Title}
	for cursor := ""; ; {
		p, err := s.svc.Content.ListObservations(ctx, s.ws, id, cursor, content.MaxPageSize)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		sp.Seen = append(sp.Seen, p.Items...)
		if cursor = p.NextCursor; cursor == "" {
			break
		}
	}
	for i, j := 0, len(sp.Seen)-1; i < j; i, j = i+1, j-1 {
		sp.Seen[i], sp.Seen[j] = sp.Seen[j], sp.Seen[i] // newest first
	}
	s.render(w, status, "source", page{Title: "Source", Section: "sources", Email: sess.Email, CSRF: sess.CSRF, Message: msg, Source: sp})
}

func (s *server) source(w http.ResponseWriter, r *http.Request, sess session) {
	msg := ""
	if r.URL.Query().Get("ok") != "" {
		msg = "Saved."
	}
	s.showSource(w, r, sess, http.StatusOK, msg)
}

func (s *server) updateSource(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		s.showSource(w, r, sess, http.StatusNotFound, "")
		return
	}
	act, _ := actor(sess)
	location := strings.TrimSpace(r.PostForm.Get("location"))
	authority := content.AuthorityMode(r.PostForm.Get("authority"))
	write := r.PostForm.Get("write") != ""
	if _, err := s.svc.Content.UpdateSource(r.Context(), content.UpdateSourceCommand{WorkspaceID: s.ws, SourceID: id, Actor: act,
		RequestID: request, Location: &location, Authority: &authority, WriteEnabled: &write}); err != nil {
		if msg := ingestError(err); msg != "" {
			s.showSource(w, r, sess, http.StatusUnprocessableEntity, msg)
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/sources/"+id.String()+"?ok=1", http.StatusSeeOther)
}

func (s *server) ingestFile(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		s.showSource(w, r, sess, http.StatusNotFound, "")
		return
	}
	refuse := func(msg string) { s.showSource(w, r, sess, http.StatusUnprocessableEntity, msg) }
	_, data, err := uploaded(r, content.DefaultLimits().MaxRawBytes)
	if err != nil {
		refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		return
	}
	src, err := s.svc.Content.GetSource(r.Context(), s.ws, id)
	if err != nil {
		s.showSource(w, r, sess, http.StatusNotFound, "")
		return
	}
	act, _ := actor(sess)
	now := time.Now().UTC()
	sum := sha256.Sum256(data)
	token := now.Format("20060102150405.000000") + "-" + hex.EncodeToString(sum[:6])
	res, err := s.svc.Content.IngestSnapshot(r.Context(), content.IngestCommand{WorkspaceID: s.ws, Actor: act, RequestID: request,
		IdempotencyKey: onceKey("ingest", id.String(), token), SourceID: id, ObservedToken: token, ObservedAt: now,
		Location: src.Location, Content: data})
	if err != nil {
		if msg := ingestError(err); msg != "" {
			refuse(msg)
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	s.showSource(w, r, sess, http.StatusOK, outcome(res))
}
