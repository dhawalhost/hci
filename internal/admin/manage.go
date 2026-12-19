// The management pages: connections, publishing activity, conflicts, sources.
package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

const request = "admin"

// ---- connections ----------------------------------------------------------

type connection struct {
	ID, Name, Account string
	Devto, Site       bool
	Stored            bool // Stored: the key was entered here
	Problem           string
}

// siteForm is one connect form on the page.
type siteForm struct {
	Kind, Name, Help string
	Fields           []SiteField
}

type connectionsPage struct {
	Items   []connection
	CanKeys bool
	Sites   []siteForm
}

func (s *server) showConnections(w http.ResponseWriter, r *http.Request, sess session, status int, msg string) {
	dests, err := s.svc.Publishing.ListDestinations(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	cp := &connectionsPage{CanKeys: s.svc.Keys != nil && s.svc.DevTo != nil}
	if s.svc.Keys != nil {
		for _, x := range s.svc.Sites {
			cp.Sites = append(cp.Sites, siteForm{Kind: x.Kind, Name: x.Name, Help: x.Help, Fields: x.Fields})
		}
	}
	for _, d := range dests {
		c := connection{ID: d.ID.String(), Name: destinationNames[d.Kind], Account: d.AccountID, Devto: d.Kind == devto.Kind, Site: isSite(d.Kind),
			Stored: strings.HasPrefix(d.ConfigRef, "db:")}
		if c.Name == "" {
			c.Name = d.Kind
		}
		if (c.Devto || c.Site) && d.ConfigRef == "" {
			c.Problem = "No key. Connect it below to publish here."
		}
		cp.Items = append(cp.Items, c)
	}
	s.render(w, status, "connections", page{Title: "Connections", Section: "connections", Email: sess.Email, CSRF: sess.CSRF,
		Message: msg, Connections: cp})
}

func (s *server) connections(w http.ResponseWriter, r *http.Request, sess session) {
	msg := ""
	if r.URL.Query().Get("ok") != "" {
		msg = "Done."
	}
	s.showConnections(w, r, sess, http.StatusOK, msg)
}

// connectDevto checks a key with DEV, stores it encrypted and registers (or
// updates) the destination. The key is never shown again or logged.
func (s *server) connectDevto(w http.ResponseWriter, r *http.Request, sess session) {
	refuse := func(msg string) { s.showConnections(w, r, sess, http.StatusUnprocessableEntity, msg) }
	if s.svc.Keys == nil || s.svc.DevTo == nil {
		refuse("Set HCI_SECRETS_KEY on the server first.")
		return
	}
	key := strings.TrimSpace(r.PostForm.Get("key"))
	if key == "" || len(key) > 200 || strings.ContainsAny(key, " \r\n\t") {
		refuse("Paste the API key from DEV.")
		return
	}
	ctx := r.Context()
	user, err := s.svc.DevTo.CheckKey(ctx, key)
	if err != nil {
		s.log.Warn("DEV key check failed", "err", err.Error())
		refuse("DEV did not accept that key, or could not be reached.")
		return
	}
	sum := sha256.Sum256([]byte(strings.ToLower(user)))
	ref, err := s.svc.Keys.Put(ctx, s.ws, "DEVTO_"+strings.ToUpper(hex.EncodeToString(sum[:8])), key)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	_, act := actor(sess)
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, d := range dests {
		if d.Kind == devto.Kind && strings.EqualFold(d.AccountID, user) {
			if err := s.svc.Publishing.SetDestinationKey(ctx, s.ws, act, request, d.ID, ref); err != nil {
				s.fail(w, r, sess, err, "")
				return
			}
			http.Redirect(w, r, "/connections?ok=1", http.StatusSeeOther)
			return
		}
	}
	if _, err := s.svc.Publishing.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: s.ws, Actor: act,
		RequestID: request, Kind: devto.Kind, AccountID: user, ConfigRef: ref}); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/connections?ok=1", http.StatusSeeOther)
}

func (s *server) forgetKey(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil || s.svc.Keys == nil {
		s.showConnections(w, r, sess, http.StatusNotFound, "There is no such connection.")
		return
	}
	ctx := r.Context()
	_, act := actor(sess)
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, d := range dests {
		if d.ID == id && strings.HasPrefix(d.ConfigRef, "db:") {
			err := s.svc.Keys.Delete(ctx, s.ws, d.ConfigRef)
			if err == nil {
				err = s.svc.Publishing.SetDestinationKey(ctx, s.ws, act, request, id, "")
			}
			if err != nil {
				s.fail(w, r, sess, err, "")
				return
			}
			http.Redirect(w, r, "/connections?ok=1", http.StatusSeeOther)
			return
		}
	}
	s.showConnections(w, r, sess, http.StatusNotFound, "There is no stored key for that connection.")
}

// ---- activity -------------------------------------------------------------

func (s *server) activityRows(r *http.Request) ([]ActivityRow, error) {
	rows, err := s.svc.Data.Activity(r.Context(), s.ws)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range rows {
		a := &rows[i]
		if n := destinationNames[a.Kind]; n != "" {
			a.Kind = n
		}
		if seen[a.Publication] {
			continue // only the latest operation can be acted on
		}
		seen[a.Publication] = true
		if a.Status.Active() {
			continue
		}
		a.Retry = a.Status == publishing.OpFailedTerminal && a.Type != publishing.OpReconcile
		a.Check = a.Remote
		a.Overwrite = a.Remote && a.State == publishing.StatusOutOfSync && !a.HeldAsDraft
	}
	return rows, nil
}

func (s *server) showActivity(w http.ResponseWriter, r *http.Request, sess session, status int, msg string) {
	rows, err := s.activityRows(r)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.render(w, status, "activity", page{Title: "Activity", Section: "activity", Email: sess.Email, CSRF: sess.CSRF, Message: msg, Activity: rows})
}

func (s *server) activity(w http.ResponseWriter, r *http.Request, sess session) {
	msg := ""
	if r.URL.Query().Get("ok") != "" {
		msg = "Sent. Reload in a few seconds to see the result."
	}
	s.showActivity(w, r, sess, http.StatusOK, msg)
}

// act retries, checks or overwrites, from the latest operation of a publication.
func (s *server) act(w http.ResponseWriter, r *http.Request, sess session) {
	rows, err := s.activityRows(r)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	var row *ActivityRow
	for i := range rows {
		if rows[i].Operation == r.PathValue("id") {
			row = &rows[i]
		}
	}
	do := r.PostForm.Get("do")
	if row == nil || !(do == "retry" && row.Retry || do == "check" && row.Check || do == "overwrite" && row.Overwrite) {
		s.showActivity(w, r, sess, http.StatusConflict, "That is no longer possible. The list below is current.")
		return
	}
	ctx := r.Context()
	pubID, err := identity.Parse(row.Publication)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	_, act := actor(sess)
	cmd := publishing.EnqueueCommand{WorkspaceID: s.ws, Actor: act, RequestID: request, PublicationID: pubID,
		IdempotencyKey: onceKey("act", row.Operation, do, row.Updated.String())}
	switch do {
	case "check":
		cmd.Type = publishing.OpReconcile
	case "retry":
		cmd.Type = row.Type
		if row.Type != publishing.OpDelete {
			desired, err := identity.Parse(row.Desired)
			if err != nil {
				s.fail(w, r, sess, err, "")
				return
			}
			cmd.DesiredRevisionID, cmd.Draft = &desired, row.Draft
		}
	case "overwrite":
		assetID, err := identity.Parse(row.Asset)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		asset, err := s.svc.Content.GetAsset(ctx, s.ws, assetID)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		cmd.Type, cmd.DesiredRevisionID, cmd.OverwriteRemote = publishing.OpUpdate, asset.HeadRevisionID, true
	}
	if _, err := s.svc.Publishing.EnqueueOperation(ctx, cmd); err != nil {
		if msg := explain(err); msg != "" {
			s.showActivity(w, r, sess, http.StatusConflict, msg)
			return
		}
		if errors.Is(err, publishing.ErrStateInvalid) || errors.Is(err, publishing.ErrCapability) {
			s.showActivity(w, r, sess, http.StatusConflict, "That is not possible for this post right now.")
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/activity?ok=1", http.StatusSeeOther)
}

// ---- conflicts ------------------------------------------------------------

type diffLine struct {
	Mark, Text string // Mark: "" same, "-" only in latest, "+" only in the other
}

type conflictPage struct {
	ID, Asset, Title, Status string
	Head, Text, Other        string
	Nonce                    string
	Diff                     []diffLine
	Open                     bool
}

// diff lines up two texts by their longest common run of lines.
func diff(a, b string) []diffLine {
	x, y := strings.Split(strings.TrimRight(a, "\n"), "\n"), strings.Split(strings.TrimRight(b, "\n"), "\n")
	if len(x)*len(y) > 4_000_000 {
		return nil // too long to compare line by line
	}
	n := make([][]int, len(x)+1)
	for i := range n {
		n[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				n[i][j] = n[i+1][j+1] + 1
			} else {
				n[i][j] = max(n[i+1][j], n[i][j+1])
			}
		}
	}
	var out []diffLine
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out, i, j = append(out, diffLine{Text: x[i]}), i+1, j+1
		case j == len(y) || i < len(x) && n[i+1][j] >= n[i][j+1]:
			out, i = append(out, diffLine{"-", x[i]}), i+1
		default:
			out, j = append(out, diffLine{"+", y[j]}), j+1
		}
	}
	return out
}

// textOf is a revision as editable Markdown.
func textOf(rev content.Revision) string {
	if rev.Original.Format == content.FormatMarkdown {
		return strings.ReplaceAll(string(rev.Original.RawBytes), "\r\n", "\n")
	}
	f := formOf(rev, "")
	raw, err := compose(f, "")
	if err != nil {
		return ownedblog.Markdown(rev.Document)
	}
	return string(raw)
}

func (s *server) conflicts(w http.ResponseWriter, r *http.Request, sess session) {
	rows, err := s.svc.Data.Conflicts(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	msg := ""
	if r.URL.Query().Get("ok") != "" {
		msg = "Resolved."
	}
	s.render(w, http.StatusOK, "conflicts", page{Title: "Conflicts", Section: "conflicts", Email: sess.Email, CSRF: sess.CSRF, Message: msg, Conflicts: rows})
}

type loadedConflict struct {
	c           content.Conflict
	asset       content.Asset
	head, other content.Revision
}

func (s *server) loadConflict(w http.ResponseWriter, r *http.Request, sess session) (loadedConflict, bool) {
	var l loadedConflict
	missing := func() (loadedConflict, bool) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such conflict.", r.PostForm.Get("body"))
		return l, false
	}
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		return missing()
	}
	ctx := r.Context()
	if l.c, err = s.svc.Content.GetConflict(ctx, s.ws, id); errors.Is(err, content.ErrConflictNotFound) {
		return missing()
	}
	if err == nil {
		l.asset, err = s.svc.Content.GetAsset(ctx, s.ws, l.c.AssetID)
	}
	if err == nil && l.asset.HeadRevisionID != nil {
		l.head, err = s.svc.Content.GetRevision(ctx, s.ws, l.c.AssetID, *l.asset.HeadRevisionID)
	}
	if err == nil {
		l.other, err = s.svc.Content.GetRevision(ctx, s.ws, l.c.AssetID, l.c.CandidateRevisionID)
	}
	if err != nil {
		s.fail(w, r, sess, err, r.PostForm.Get("body"))
		return l, false
	}
	return l, true
}

func (s *server) showConflict(w http.ResponseWriter, sess session, status int, msg, text string, l loadedConflict) {
	latest, other := textOf(l.head), textOf(l.other)
	if text == "" {
		text = latest
	}
	s.render(w, status, "conflict", page{Title: "Conflict", Section: "conflicts", Email: sess.Email, CSRF: sess.CSRF, Message: msg,
		Conflict: &conflictPage{ID: l.c.ID.String(), Asset: l.asset.ID.String(), Title: l.head.Document.Metadata.Title,
			Status: string(l.c.Status), Open: l.c.Status == content.ConflictOpen, Head: l.head.ID.String(),
			Text: text, Other: other, Nonce: token(), Diff: diff(latest, other)}})
}

func (s *server) conflict(w http.ResponseWriter, r *http.Request, sess session) {
	if l, ok := s.loadConflict(w, r, sess); ok {
		s.showConflict(w, sess, http.StatusOK, "", "", l)
	}
}

func (s *server) resolve(w http.ResponseWriter, r *http.Request, sess session) {
	l, ok := s.loadConflict(w, r, sess)
	if !ok {
		return
	}
	do := r.PostForm.Get("do")
	text := strings.ReplaceAll(r.PostForm.Get("body"), "\r\n", "\n")
	refuse := func(msg string) { s.showConflict(w, sess, http.StatusConflict, msg, text, l) }
	if l.c.Status != content.ConflictOpen {
		refuse("This conflict is already closed.")
		return
	}
	ctx := r.Context()
	act, _ := actor(sess)
	cmd := content.ResolveConflictCommand{WorkspaceID: s.ws, Actor: act, RequestID: request, ConflictID: l.c.ID, Action: content.ResolveDismissed}
	if do != "keep" {
		if r.PostForm.Get("head") != l.head.ID.String() {
			refuse("The post changed after you opened this page. Compare again, then save.")
			return
		}
		if do == "other" {
			text = textOf(l.other)
		}
		parsed, err := content.ParseMarkdown([]byte(text), content.DefaultLimits())
		var res content.RevisionResult
		if err == nil {
			res, err = s.svc.Content.CreateMergeRevision(ctx, content.CreateMergeRevisionCommand{WorkspaceID: s.ws, Actor: act,
				RequestID: request, IdempotencyKey: onceKey("merge", l.c.ID.String(), l.head.ID.String(), text), AssetID: l.c.AssetID,
				ParentRevisionIDs: []identity.ID{l.head.ID, l.other.ID}, ExpectedHeadID: l.head.ID, Document: parsed.Document,
				Message:  "merged in the editor",
				Original: &content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: []byte(text), Frontmatter: parsed.Frontmatter}})
		}
		if err != nil {
			if msg := explain(err); msg != "" {
				refuse(msg)
				return
			}
			s.fail(w, r, sess, err, text)
			return
		}
		if res.Revision.ID.IsZero() {
			refuse("The post changed while saving. Compare again.")
			return
		}
		cmd.Action, cmd.ResolutionRevisionID = content.ResolveMerged, &res.Revision.ID
	}
	if _, err := s.svc.Content.ResolveConflict(ctx, cmd); err != nil {
		if errors.Is(err, content.ErrResolutionInvalid) || errors.Is(err, content.ErrConflictNotOpen) {
			refuse("The merge was saved, but the conflict could not be closed. Dismiss it if the text is right.")
			return
		}
		s.fail(w, r, sess, err, text)
		return
	}
	http.Redirect(w, r, "/conflicts?ok=1", http.StatusSeeOther)
}

// ---- shared ---------------------------------------------------------------

// upload reads one posted file, or "" if none was chosen.
func uploaded(r *http.Request, limit int) (string, []byte, error) {
	f, h, err := r.FormFile("file")
	if err != nil {
		return "", nil, errors.New("choose a file")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(b) > limit {
		return "", nil, errors.New("the file is too large")
	}
	return h.Filename, b, nil
}

// isSite says whether a destination kind is one of the connectable sites.
func isSite(kind string) bool {
	switch kind {
	case "wordpress", "ghost", "hashnode":
		return true
	}
	return false
}
