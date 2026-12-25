package admin

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

type approvalRow struct {
	ID          identity.ID
	Title       string
	Destination string
	By          string
	Agent       bool // an assistant asked, not a person
	Status      publishing.RequestStatus
	Created     time.Time
}

type approvalPage struct {
	approvalRow
	Asset    identity.ID
	Sequence int64
	Note     string
	Form     form
	Preview  template.HTML
	Warnings []string
	Devto    bool
	Draft    bool // keep it non-public there: the starting choice
	Stale    bool // the post changed after the request
	Pending  bool
}

// describe fills one row from the request and the exact revision it names.
func (s *server) describe(ctx context.Context, v publishing.Request, names map[identity.ID]string) (approvalRow, form, int64, error) {
	asset, err := s.svc.Content.GetAsset(ctx, s.ws, v.AssetID)
	if err != nil {
		return approvalRow{}, form{}, 0, err
	}
	rev, err := s.svc.Content.GetRevision(ctx, s.ws, v.AssetID, v.RevisionID)
	if err != nil {
		return approvalRow{}, form{}, 0, err
	}
	f := formOf(rev, asset.Slug)
	title := f.Title
	if title == "" {
		title = asset.Title
	}
	return approvalRow{ID: v.ID, Title: title, Destination: names[v.DestinationID], By: v.RequestedBy.ID, Agent: v.RequestedBy.Type == publishing.ActorAgent,
		Status: v.Status, Created: v.CreatedAt}, f, rev.Sequence, nil
}

func (s *server) destinationLabels(ctx context.Context) (map[identity.ID]string, map[identity.ID]string, error) {
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		return nil, nil, err
	}
	names, kinds := map[identity.ID]string{}, map[identity.ID]string{}
	for _, d := range dests {
		names[d.ID], kinds[d.ID] = d.Kind, d.Kind
		if n := destinationNames[d.Kind]; n != "" {
			names[d.ID] = n
		}
	}
	return names, kinds, nil
}

func (s *server) approvals(w http.ResponseWriter, r *http.Request, sess session) {
	all, err := s.svc.Publishing.ListRequests(r.Context(), s.ws, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	names, _, err := s.destinationLabels(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	called, err := s.called(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	p := page{Title: "Approvals", Email: sess.Email, CSRF: sess.CSRF, Section: "approvals"}
	for _, v := range all {
		row, _, _, err := s.describe(r.Context(), v, names)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		row.By = called(row.By)
		p.Approvals = append(p.Approvals, row)
	}
	s.render(w, http.StatusOK, "approvals", p)
}

func (s *server) request(w http.ResponseWriter, r *http.Request, sess session) (publishing.Request, bool) {
	id, err := identity.Parse(r.PathValue("id"))
	var v publishing.Request
	if err == nil {
		v, err = s.svc.Publishing.GetRequest(r.Context(), s.ws, id)
	} else {
		err = publishing.ErrRequestNotFound
	}
	if errors.Is(err, publishing.ErrRequestNotFound) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such request.", "")
		return v, false
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return v, false
	}
	return v, true
}

func (s *server) showApproval(w http.ResponseWriter, r *http.Request, sess session, v publishing.Request, status int, msg string) {
	names, kinds, err := s.destinationLabels(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	row, f, seq, err := s.describe(r.Context(), v, names)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	asset, err := s.svc.Content.GetAsset(r.Context(), s.ws, v.AssetID)
	called, err2 := s.called(r.Context())
	if err := errors.Join(err, err2); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	row.By = called(row.By)
	a := &approvalPage{approvalRow: row, Asset: v.AssetID, Sequence: seq, Note: v.Note, Form: f,
		Devto: kinds[v.DestinationID] == "devto", Draft: true,
		Stale:   asset.HeadRevisionID == nil || *asset.HeadRevisionID != v.RevisionID,
		Pending: v.Status == publishing.RequestPending}
	a.Preview, a.Warnings, _, _, err = preview(f, "")
	if err != nil {
		a.Warnings = []string{"The text could not be previewed: " + err.Error() + "."}
	}
	s.render(w, status, "approval", page{Title: "Approve: " + a.Title, Email: sess.Email, CSRF: sess.CSRF, Section: "approvals",
		Message: msg, Approval: a})
}

func (s *server) approval(w http.ResponseWriter, r *http.Request, sess session) {
	if v, ok := s.request(w, r, sess); ok {
		s.showApproval(w, r, sess, v, http.StatusOK, "")
	}
}

// decide is the only way an agent's request becomes a publication, and it needs
// the owner's signed-in session.
func (s *server) decide(w http.ResponseWriter, r *http.Request, sess session) {
	v, ok := s.request(w, r, sess)
	if !ok {
		return
	}
	choice := r.PostForm.Get("do")
	if choice != "approve" && choice != "reject" {
		s.showApproval(w, r, sess, v, http.StatusUnprocessableEntity, "Choose approve or reject.")
		return
	}
	_, act := actor(sess)
	decided, err := s.svc.Publishing.DecideRequest(r.Context(), s.ws, act, "admin", v.ID, choice == "approve")
	switch {
	case errors.Is(err, publishing.ErrRequestNotPending):
		s.showApproval(w, r, sess, v, http.StatusConflict, "This request was already decided.")
		return
	case errors.Is(err, publishing.ErrRequestStale):
		s.showApproval(w, r, sess, v, http.StatusConflict, "The post changed after this request. Reject it and ask for a new one.")
		return
	case err != nil:
		s.fail(w, r, sess, err, "")
		return
	}
	if choice == "reject" {
		http.Redirect(w, r, "/approvals", http.StatusSeeOther)
		return
	}
	msg, queued, err := s.publishApproved(r, sess, decided)
	if !queued { // nothing was sent, so the request still waits
		if rerr := s.svc.Publishing.Reopen(context.WithoutCancel(r.Context()), s.ws, act, "admin", v.ID); rerr != nil {
			s.log.Error("request not reopened", "request", v.ID.String(), "err", rerr.Error())
		}
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if msg != "" {
		if now, gerr := s.svc.Publishing.GetRequest(r.Context(), s.ws, v.ID); gerr == nil {
			decided = now
		}
		if queued {
			msg += " Retry it under Activity."
		}
		s.showApproval(w, r, sess, decided, http.StatusConflict, strings.TrimSpace(msg))
		return
	}
	http.Redirect(w, r, "/posts/"+v.AssetID.String()+"?queued=1", http.StatusSeeOther)
}

// publishApproved sends exactly the revision that was approved.
func (s *server) publishApproved(r *http.Request, sess session, v publishing.Request) (string, bool, error) {
	rev, err := s.svc.Content.GetRevision(r.Context(), s.ws, v.AssetID, v.RevisionID)
	if err != nil {
		return "", false, err
	}
	if closed, err := s.closed(r.Context(), rev.Document); err != nil || closed {
		return accountsFirst, false, err
	}
	targets, err := s.targets(r.Context(), v.AssetID, v.RevisionID)
	if err != nil {
		return "", false, err
	}
	for _, t := range targets {
		if t.ID == v.DestinationID {
			r.PostForm.Set("nonce", v.ID.String()) // one request, one operation
			return s.send(r.Context(), r, sess, v.AssetID, v.RevisionID, t, false)
		}
	}
	return "That destination no longer exists.", false, nil
}
