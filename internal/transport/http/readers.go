package httptransport

import (
	"bytes"
	"context"
	"encoding/csv"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
)

type subscriberDTO struct {
	ID         int64     `json:"id"`
	Email      string    `json:"email"`
	Name       string    `json:"name"`
	Status     string    `json:"status"` // pending, active or unsubscribed
	Labels     []string  `json:"labels"`
	Imported   bool      `json:"imported"`
	HasAccount bool      `json:"has_account"`
	CreatedAt  time.Time `json:"created_at"`

	// Only when one is read by its id.
	Newsletters []int64           `json:"newsletters,omitempty"`
	ConfirmedAt *time.Time        `json:"confirmed_at,omitempty"`
	LeftAt      *time.Time        `json:"left_at,omitempty"`
	Consent     string            `json:"consent,omitempty"`
	CameFrom    string            `json:"came_from,omitempty"`
	Answers     map[string]string `json:"answers,omitempty"` // to the owner's own questions
}

func toSubscriberDTO(s newsletter.Subscriber) subscriberDTO {
	if s.Labels == nil {
		s.Labels = []string{}
	}
	return subscriberDTO{ID: s.ID, Email: s.Email, Name: s.Name, Status: s.Status, Labels: s.Labels, Imported: s.Imported,
		HasAccount: s.Account != nil, CreatedAt: s.Created}
}

func numberIn(r *http.Request) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		return 0, newErr(400, "invalid_id", "Path parameter id is not a number.")
	}
	return n, nil
}

func (s *server) labels(ctx context.Context, ws identity.ID) (byID map[int64]string, byName map[string]int64, err error) {
	all, err := s.Readers.Labels(ctx, ws.String())
	byID, byName = map[int64]string{}, map[string]int64{}
	for _, l := range all {
		byID[l.ID], byName[strings.ToLower(l.Name)] = l.Name, l.ID
	}
	return byID, byName, err
}

// GET /v1/subscribers[?status&label&q&since&before]: the newest first, 100 at a time.
func (s *server) listSubscribers(w http.ResponseWriter, r *http.Request) {
	ws, q := principalFrom(r.Context()).WorkspaceID, r.URL.Query()
	f := newsletter.Filter{Q: q.Get("q"), Status: q.Get("status"), From: q.Get("since")}.Tidy()
	if f.Status != q.Get("status") || f.From != q.Get("since") {
		writeError(w, r, s.Log, newErr(400, "invalid_query", "status is pending, active or unsubscribed, and since is a date such as 2026-01-31."))
		return
	}
	if name := q.Get("label"); name != "" {
		_, ids, err := s.labels(r.Context(), ws)
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		if f.Label = ids[strings.ToLower(name)]; f.Label == 0 {
			writeError(w, r, s.Log, newErr(404, "label_not_found", "There is no such label."))
			return
		}
	}
	var before int64
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, r, s.Log, newErr(400, "invalid_cursor", "before is the id the last answer gave as next_before."))
			return
		}
		before = n
	}
	list, total, err := s.Readers.Subscribers(r.Context(), ws.String(), f, before)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]subscriberDTO, 0, len(list))
	for _, v := range list {
		items = append(items, toSubscriberDTO(v))
	}
	out := map[string]any{"items": items, "total": total, "next_before": nil, "request_id": RequestIDFrom(r.Context())}
	if len(list) == newsletter.PageSize {
		out["next_before"] = list[len(list)-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) person(r *http.Request) (newsletter.Person, error) {
	id, err := numberIn(r)
	if err != nil {
		return newsletter.Person{}, err
	}
	return s.Readers.Person(r.Context(), principalFrom(r.Context()).WorkspaceID.String(), id)
}

func (s *server) writePerson(w http.ResponseWriter, r *http.Request, status int, id int64) {
	ws := principalFrom(r.Context()).WorkspaceID
	p, err := s.Readers.Person(r.Context(), ws.String(), id)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	names, _, err := s.labels(r.Context(), ws)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	p.Labels = nil
	for _, l := range p.LabelIDs {
		p.Labels = append(p.Labels, names[l])
	}
	slices.Sort(p.Labels)
	d := toSubscriberDTO(p.Subscriber)
	d.Newsletters, d.ConfirmedAt, d.LeftAt, d.Consent, d.CameFrom = p.NewsIDs, p.Confirmed, p.Left, p.Consent, p.Source
	for _, f := range p.Fields {
		if f.Value != "" {
			if d.Answers == nil {
				d.Answers = map[string]string{}
			}
			d.Answers[f.Name] = f.Value
		}
	}
	writeJSON(w, status, map[string]any{"subscriber": d, "request_id": RequestIDFrom(r.Context())})
}

// GET /v1/subscribers/{id}
func (s *server) getSubscriber(w http.ResponseWriter, r *http.Request) {
	id, err := numberIn(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.writePerson(w, r, http.StatusOK, id)
}

// POST /v1/subscribers. It goes the way an import does, because it is one: the
// caller must say how the person agreed, and somebody who left is not brought back.
func (s *server) addSubscriber(w http.ResponseWriter, r *http.Request) {
	ws := principalFrom(r.Context()).WorkspaceID
	var req struct {
		Email   string   `json:"email"`
		Name    string   `json:"name"`
		Labels  []string `json:"labels"`
		Consent string   `json:"consent"`
	}
	err := decodeBody(w, r, s.MaxBodyBytes, &req)
	req.Email, req.Consent = strings.ToLower(strings.TrimSpace(req.Email)), strings.TrimSpace(req.Consent)
	switch {
	case err != nil:
	case !newsletter.Address(req.Email):
		err = newErr(422, "validation_failed", "email: that is not an email address.")
	case req.Consent == "" || len(req.Consent) > 500:
		err = newErr(422, "validation_failed", "consent: say in up to 500 characters how this person agreed to your emails, such as \"ticked the box at checkout\".")
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var file bytes.Buffer
	c := csv.NewWriter(&file)
	_ = c.WriteAll([][]string{{"email", "name", "labels"}, {req.Email, req.Name, strings.Join(req.Labels, ",")}})
	got, err := s.Readers.Import(r.Context(), ws.String(), file.Bytes(), req.Consent, nil)
	if err == nil && got.Left > 0 {
		err = newErr(409, "unsubscribed", "This person unsubscribed. Only they can sign up again.")
	}
	var list []newsletter.Subscriber
	if err == nil {
		list, _, err = s.Readers.Subscribers(r.Context(), ws.String(), newsletter.Filter{Q: req.Email}, 0)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	i := slices.IndexFunc(list, func(v newsletter.Subscriber) bool { return v.Email == req.Email })
	if i < 0 {
		writeError(w, r, s.Log, newsletter.ErrNobody)
		return
	}
	status := http.StatusOK // was here already
	if got.Added > 0 {
		status = http.StatusCreated
	}
	s.did(r, "desk.subscribers_imported", "")
	s.writePerson(w, r, status, list[i].ID)
}

// PATCH /v1/subscribers/{id}. labels replaces all of them. Status can only be set
// to "unsubscribed": nobody but the reader signs a reader up.
func (s *server) changeSubscriber(w http.ResponseWriter, r *http.Request) {
	ws := principalFrom(r.Context()).WorkspaceID
	var req struct {
		Name   *string   `json:"name"`
		Labels *[]string `json:"labels"`
		Status *string   `json:"status"`
	}
	err := decodeBody(w, r, s.MaxBodyBytes, &req)
	if err == nil && req.Status != nil && *req.Status != "unsubscribed" {
		err = newErr(422, "validation_failed", "status: it can only be set to \"unsubscribed\".")
	}
	var p newsletter.Person
	if err == nil {
		p, err = s.person(r)
	}
	if err == nil && req.Labels != nil {
		p.LabelIDs, err = s.labelled(r.Context(), ws, *req.Labels)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if req.Name != nil {
		p.Name = *req.Name
	}
	if req.Status != nil {
		p.NewsIDs = nil // out of every newsletter
	}
	if err := s.Readers.SavePerson(r.Context(), ws.String(), p.ID, p.Name, p.LabelIDs, p.NewsIDs, nil); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.did(r, "desk.subscriber", "")
	s.writePerson(w, r, http.StatusOK, p.ID)
}

// labelled finds the labels with these names, and adds those there are not yet.
func (s *server) labelled(ctx context.Context, ws identity.ID, names []string) ([]int64, error) {
	if len(names) > 50 {
		return nil, newErr(422, "validation_failed", "labels: at most 50.")
	}
	_, have, err := s.labels(ctx, ws)
	if err != nil {
		return nil, err
	}
	var missing bool
	for _, n := range names {
		if have[strings.ToLower(strings.TrimSpace(n))] == 0 {
			missing = true
			if err := s.Readers.SaveLabel(ctx, ws.String(), newsletter.Label{Name: n}); err != nil {
				return nil, newErr(422, "validation_failed", "labels: a label is up to 60 characters, without commas, semicolons or quotes.")
			}
		}
	}
	if missing {
		if _, have, err = s.labels(ctx, ws); err != nil {
			return nil, err
		}
	}
	var ids []int64
	for _, n := range names {
		id := have[strings.ToLower(strings.TrimSpace(n))]
		if id == 0 { // stored under a tidied name, so it was not a plain one
			return nil, newErr(422, "validation_failed", "labels: a label is up to 60 characters, without commas, semicolons or quotes.")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// DELETE /v1/subscribers/{id} removes the person and their address for good.
func (s *server) deleteSubscriber(w http.ResponseWriter, r *http.Request) {
	p, err := s.person(r)
	if err == nil {
		err = s.Readers.Remove(r.Context(), principalFrom(r.Context()).WorkspaceID.String(), p.ID)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.did(r, "desk.subscriber_removed", "")
	w.WriteHeader(http.StatusNoContent)
}

// GET /v1/labels
func (s *server) listLabels(w http.ResponseWriter, r *http.Request) {
	all, err := s.Readers.Labels(r.Context(), principalFrom(r.Context()).WorkspaceID.String())
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	type label struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Subscribers int    `json:"subscribers"`
	}
	items := make([]label, 0, len(all))
	for _, l := range all {
		items = append(items, label{l.ID, l.Name, l.Count})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}

// GET /v1/newsletters
func (s *server) listNewsletters(w http.ResponseWriter, r *http.Request) {
	all, err := s.Readers.Newsletters(r.Context(), principalFrom(r.Context()).WorkspaceID.String())
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	type letter struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		About       string `json:"about"`
		Main        bool   `json:"main"`
		Subscribers int    `json:"subscribers"`
	}
	items := make([]letter, 0, len(all))
	for _, l := range all {
		items = append(items, letter{l.ID, l.Name, l.About, l.Main, l.Members})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}
