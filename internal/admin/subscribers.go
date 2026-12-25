package admin

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/newsletter"
)

type subscribersPage struct {
	Found, Active int
	Items         []newsletter.Subscriber
	More          string // address of the next page
	Filter        newsletter.Filter
	Query         string // the filter as a query string
	Filtered      bool
	Labels        []newsletter.Label
	Letters       []newsletter.Newsletter
	Groups        []groupRow
	Person        *newsletter.Person
	Fields        []newsletter.Field
	Look          string // a link to the blog as this person sees it
	Accounts      bool
	Mail          newsletter.Health
}

type groupRow struct {
	ID        int64
	Name, URL string
	Current   bool
}

func (s *server) letters() newsletter.List { return *s.svc.Newsletter }

func filterOf(v url.Values) newsletter.Filter {
	id := func(k string) int64 { n, _ := strconv.ParseInt(v.Get(k), 10, 64); return n }
	return newsletter.Filter{Q: v.Get("q"), Status: v.Get("status"), Label: id("label"), Without: id("without"), Newsletter: id("newsletter"),
		Account: v.Get("account"), Field: id("field"), Answer: v.Get("answer"),
		Source: v.Get("source"), From: v.Get("from"), To: v.Get("to")}.Tidy()
}

func queryOf(f newsletter.Filter) string {
	q := url.Values{}
	for k, v := range map[string]string{"q": f.Q, "status": f.Status, "source": f.Source, "from": f.From, "to": f.To, "account": f.Account, "answer": f.Answer} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for k, v := range map[string]int64{"label": f.Label, "without": f.Without, "newsletter": f.Newsletter, "field": f.Field} {
		if v != 0 {
			q.Set(k, strconv.FormatInt(v, 10))
		}
	}
	return q.Encode()
}

func (s *server) mailPage(title, section string, sess session, msg string) page {
	return page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Section: "subscribers", Part: section, Message: msg}
}

// told reads the outcome of an action from a redirect's query, by a fixed key.
func told(r *http.Request, messages map[string]string) string {
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil {
		n = 0
	}
	return strings.ReplaceAll(messages[r.URL.Query().Get("did")], "%", strconv.Itoa(n))
}

func (s *server) subscribers(w http.ResponseWriter, r *http.Request, sess session) {
	if s.svc.Newsletter == nil {
		s.render(w, http.StatusOK, "subscribers", s.mailPage("Subscribers", "people", sess, ""))
		return
	}
	s.showSubscribers(w, r, sess, http.StatusOK, told(r, map[string]string{"saved": "Saved.", "deleted": "Deleted.", "marked": "Label given to %.", "unmarked": "Label taken from %.",
		"retried": "Sending % again. Look here in a minute to see whether it worked.", "tested": "A test email to you is on its way. Look here in a minute to see whether it worked."}), filterOf(r.URL.Query()))
}

func (s *server) showSubscribers(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, f newsletter.Filter) {
	ctx, ws, list := r.Context(), s.ws.String(), s.letters()
	below, _ := strconv.ParseInt(r.URL.Query().Get("below"), 10, 64)
	p := &subscribersPage{Filter: f, Query: queryOf(f), Filtered: f != newsletter.Filter{}}
	var err1, err2, err3, err4, err5, err6, err7 error
	p.Items, p.Found, err1 = list.Subscribers(ctx, ws, f, below)
	p.Active, err2 = list.Active(ctx, ws)
	p.Labels, err3 = list.Labels(ctx, ws)
	p.Letters, err4 = list.Newsletters(ctx, ws)
	groups, err5 := list.Segments(ctx, ws)
	p.Fields, err6 = list.Fields(ctx, ws, 0)
	p.Mail, err7 = list.Health(ctx, ws)
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, g := range groups {
		p.Groups = append(p.Groups, groupRow{g.ID, g.Name, "/subscribers?" + queryOf(g.Filter), g.Filter == f})
	}
	if len(p.Items) == newsletter.PageSize {
		q, _ := url.ParseQuery(p.Query)
		q.Set("below", strconv.FormatInt(p.Items[len(p.Items)-1].ID, 10))
		p.More = "/subscribers?" + q.Encode()
	}
	out := s.mailPage("Subscribers", "people", sess, msg)
	out.Subscribers = p
	s.render(w, status, "subscribers", out)
}

// problem turns an error meant for the owner into a sentence, or returns "".
func problem(err error) string {
	if msg, ok := strings.CutPrefix(err.Error(), "newsletter: "); ok {
		return strings.ToUpper(msg[:1]) + msg[1:] + "."
	}
	return ""
}

func (s *server) subscribersCSV(w http.ResponseWriter, r *http.Request, sess session) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="subscribers-`+time.Now().UTC().Format(time.DateOnly)+`.csv"`)
	c := csv.NewWriter(w)
	err := s.letters().Export(r.Context(), s.ws.String(), filterOf(r.URL.Query()), func(row []string) error {
		for i := range row {
			row[i] = cellText(row[i])
		}
		return c.Write(row)
	})
	if c.Flush(); err != nil {
		s.log.Error("subscriber export cut short", "err", err.Error())
		panic(http.ErrAbortHandler) // half a list must not look like a whole one
	}
}

func ids(values []string) (out []int64) {
	for _, v := range values {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func (s *server) importSubscribers(w http.ResponseWriter, r *http.Request, sess session) {
	refuse := func(msg string) {
		s.showSubscribers(w, r, sess, http.StatusUnprocessableEntity, "Nothing was imported. "+msg, newsletter.Filter{})
	}
	consent := strings.Join(strings.Fields(r.PostForm.Get("consent")), " ")
	if n := utf8.RuneCountInString(consent); r.PostForm.Get("agreed") == "" || n < 5 || n > 300 {
		refuse("Say where these people agreed to get your emails, and tick the box.")
		return
	}
	_, data, err := uploaded(r, newsletter.MaxImport)
	if err != nil {
		refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		return
	}
	done, err := s.letters().Import(r.Context(), s.ws.String(), data, consent, ids(r.PostForm["label"]))
	if err != nil {
		if msg := problem(err); msg != "" {
			refuse(msg)
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	msg := fmt.Sprintf("%d added.", done.Added)
	for _, x := range []struct {
		n    int
		what string
	}{{done.Known, "were here already"}, {done.Left, "have unsubscribed, so they were left out"}, {done.Bad, "rows had no usable address"}} {
		if x.n > 0 {
			msg += fmt.Sprintf(" %d %s.", x.n, x.what)
		}
	}
	s.showSubscribers(w, r, sess, http.StatusOK, msg, newsletter.Filter{})
}

// markSubscribers gives or takes a label for everybody the list shows.
// retryMail sends what is stuck again, or a test if nothing is.
func (s *server) retryMail(w http.ResponseWriter, r *http.Request, sess session) {
	n, err := s.letters().Retry(r.Context(), s.ws.String())
	to := "/subscribers?did=retried&n=" + strconv.Itoa(n)
	if err == nil && n == 0 {
		to = "/subscribers?did=tested"
		err = s.letters().Test(r.Context(), s.ws.String(), newsletter.Message{To: sess.Email, Subject: "Test: email works", Text: "Your blog can send email.\n"})
	}
	if err == nil {
		s.wake()
	}
	s.done(w, r, sess, err, to)
}

func (s *server) markSubscribers(w http.ResponseWriter, r *http.Request, sess session) {
	q, _ := url.ParseQuery(r.PostForm.Get("filter"))
	f, on := filterOf(q), r.PostForm.Get("do") != "take"
	label, _ := strconv.ParseInt(r.PostForm.Get("give"), 10, 64)
	n, err := s.letters().Mark(r.Context(), s.ws.String(), f, label, on)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	q, _ = url.ParseQuery(queryOf(f))
	q.Set("did", "marked")
	if !on {
		q.Set("did", "unmarked")
	}
	q.Set("n", strconv.Itoa(n))
	s.wake()
	http.Redirect(w, r, "/subscribers?"+q.Encode(), http.StatusSeeOther)
}

func (s *server) wake() {
	if s.svc.Wake != nil {
		s.svc.Wake()
	}
}

func (s *server) saveGroup(w http.ResponseWriter, r *http.Request, sess session) {
	q, _ := url.ParseQuery(r.PostForm.Get("filter"))
	f := filterOf(q)
	var err error
	if r.PostForm.Get("do") == "delete" {
		id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
		err = s.letters().RemoveSegment(r.Context(), s.ws.String(), id)
	} else {
		err = s.letters().SaveSegment(r.Context(), s.ws.String(), r.PostForm.Get("name"), f)
	}
	s.done(w, r, sess, err, "/subscribers?"+queryOf(f))
}

// done goes on to a page, or explains what was wrong.
func (s *server) done(w http.ResponseWriter, r *http.Request, sess session, err error, to string) {
	if err != nil {
		if msg := problem(err); msg != "" {
			s.message(w, r, http.StatusUnprocessableEntity, sess, "Not saved", msg, "")
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *server) saveLabel(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	var err error
	did := "saved"
	if r.PostForm.Get("do") == "delete" {
		did, err = "deleted", s.letters().RemoveLabel(r.Context(), s.ws.String(), id)
	} else {
		err = s.letters().SaveLabel(r.Context(), s.ws.String(), newsletter.Label{ID: id, Name: r.PostForm.Get("name"), ByForm: r.PostForm.Get("by_form") != ""})
	}
	s.done(w, r, sess, err, "/subscribers?did="+did)
}

func (s *server) person(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s.showPerson(w, r, sess, id, "")
}

func (s *server) showPerson(w http.ResponseWriter, r *http.Request, sess session, id int64, look string) {
	ctx, ws, list := r.Context(), s.ws.String(), s.letters()
	who, err := list.Person(ctx, ws, id)
	if errors.Is(err, newsletter.ErrNobody) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such subscriber.", "")
		return
	}
	labels, err2 := list.Labels(ctx, ws)
	letters, err3 := list.Newsletters(ctx, ws)
	on, err4 := s.accountsOn(ctx)
	if err := errors.Join(err, err2, err3, err4); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	// The owner can take somebody out of a newsletter, not sign them up for one.
	letters = slices.DeleteFunc(letters, func(n newsletter.Newsletter) bool { return !slices.Contains(who.NewsIDs, n.ID) })
	p := s.mailPage(who.Email, "people", sess, told(r, map[string]string{"saved": "Saved."}))
	p.Subscribers = &subscribersPage{Person: &who, Labels: labels, Letters: letters, Look: look, Accounts: on}
	s.render(w, http.StatusOK, "person", p)
}

func (s *server) savePerson(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	answers := map[int64]string{}
	for _, f := range ids(r.PostForm["field"]) {
		answers[f] = r.PostForm.Get("answer-" + strconv.FormatInt(f, 10))
	}
	err := s.letters().SavePerson(r.Context(), s.ws.String(), id, r.PostForm.Get("name"), ids(r.PostForm["label"]), ids(r.PostForm["letter"]), answers)
	s.wake()
	s.done(w, r, sess, err, "/subscribers/"+strconv.FormatInt(id, 10)+"?did=saved")
}

func (s *server) removeSubscriber(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil && s.svc.Newsletter != nil {
		if err := s.svc.Newsletter.Remove(r.Context(), s.ws.String(), id); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	http.Redirect(w, r, "/subscribers?did=deleted", http.StatusSeeOther)
}
