package admin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/schedule"
)

type mailPanel struct {
	Post    string // the blog post's id; empty: not on the blog yet
	Active  int
	Issue   *newsletter.Issue
	Letters []newsletter.Newsletter
	Groups  []newsletter.Group
	Chosen  newsletter.Plan
}

// Choice reports whether there is more than "everybody" to choose.
func (m mailPanel) Choice() bool { return len(m.Letters) > 1 || len(m.Groups) > 0 }

// postMail is the page where a post is emailed.
type postMail struct {
	ID, Base, Title string
	Mail            *mailPanel
	Plan            *plan
	Behind          bool // the blog has an older version, and that is what is sent
	Chosen          newsletter.Plan
	Reach           int
	Size            int // KB
	Long            bool
	View            string // address of the preview
	Links           []mailLinkRow
	Blog            bool // the blog can be published to
	Only            bool // send it only by email, so all of it
	Whole           bool // the newsletter sends whole posts
}

type mailLinkRow struct {
	Code, URL string
	Clicks    int
}

// mail says how a post stands with email, or nil when mail is off.
func (s *server) mail(ctx context.Context, targets []target, asset identity.ID) (*mailPanel, error) {
	if s.svc.Newsletter == nil {
		return nil, nil
	}
	m, list, ws := &mailPanel{}, s.letters(), s.ws.String()
	for _, t := range targets {
		if t.Post != "" {
			m.Post = t.Post
		}
	}
	var err, err2, err3 error
	m.Active, err = list.Active(ctx, ws)
	m.Letters, err2 = list.Newsletters(ctx, ws)
	m.Groups, err3 = list.Groups(ctx, ws)
	if err := errors.Join(err, err2, err3); err != nil {
		return m, err
	}
	issue, found, err := list.Issue(ctx, ws, m.Post, asset.String())
	if found {
		m.Issue = &issue
	}
	return m, err
}

func planOf(v url.Values) newsletter.Plan {
	id, _ := strconv.ParseInt(v.Get("newsletter"), 10, 64)
	return newsletter.Plan{Newsletter: id, Audience: v.Get("audience"), Subject: strings.Join(strings.Fields(v.Get("subject")), " ")}
}

func planQuery(p newsletter.Plan) string {
	return url.Values{"newsletter": {strconv.FormatInt(p.Newsletter, 10)}, "audience": {p.Audience}, "subject": {p.Subject}}.Encode()
}

// where notes whether the blog takes part, and whether the owner chose to send
// the post only by email.
func (p *postMail) where(targets []target, how string) {
	for _, t := range targets {
		if !t.Copy {
			p.Blog, p.Behind = true, t.Post != "" && t.Behind
		}
	}
	p.Only = p.Mail.Post == "" && (!p.Blog || how == "only")
}

func (p *postMail) query(chosen newsletter.Plan) string {
	if p.Only {
		return planQuery(chosen) + "&how=only"
	}
	return planQuery(chosen)
}

func (s *server) postEmail(w http.ResponseWriter, r *http.Request, sess session) {
	s.showPostEmail(w, r, sess, http.StatusOK, told(r, map[string]string{"tested": "A test is on its way to " + sess.Email + ".",
		"sent": "Queued for %. It goes out in the next few minutes.", "going": "On its way. It goes out in the next few minutes.",
		"planned": "Set. It goes out by itself at that time.", "fixed": "Fixed. The link in the emails already sent leads there now."}), planOf(r.URL.Query()))
}

func (s *server) showPostEmail(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, chosen newsletter.Plan) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	ctx, ws := r.Context(), s.ws.String()
	asset, head, e, err := s.load(ctx, id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if e.Mail == nil {
		s.message(w, r, http.StatusConflict, sess, "Pages are not emailed", "Only posts go out by email.", "")
		return
	}
	e.Mail.Chosen = chosen
	p := &postMail{ID: id.String(), Base: head.ID.String(), Title: asset.Title, Mail: e.Mail, Plan: e.Plan, Chosen: chosen}
	if e.Form.Title != "" {
		p.Title = e.Form.Title
	}
	p.where(e.Targets, r.FormValue("how"))
	if p.Mail.Issue != nil {
		if p.Links, err = s.mailLinks(ctx, p.Mail.Issue.Post); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	} else {
		_, f, err := s.letters().Audience(ctx, ws, chosen.Audience)
		if errors.Is(err, newsletter.ErrGone) {
			chosen.Audience, p.Chosen.Audience, err = "", "", nil
		}
		if err == nil {
			p.Reach, err = s.letters().Reach(ctx, ws, chosen.Newsletter, f)
		}
		var m newsletter.Message
		if err == nil {
			m, err = s.composed(r, sess, p, chosen)
		}
		if err != nil {
			s.done(w, r, sess, err, "")
			return
		}
		p.Size, p.Long = (len(m.HTML)+1023)>>10, len(m.HTML) > newsletter.ClipAt
		p.View = "/posts/" + p.ID + "/email/view?" + p.query(chosen)
	}
	out := s.mailPage("Email: "+p.Title, "", sess, msg)
	out.Section, out.PostMail = "posts", p
	s.render(w, status, "email", out)
}

// letterFor composes the post in the chosen newsletter's design.
func (s *server) letterFor(r *http.Request, p *postMail, chosen newsletter.Plan) (newsletter.Newsletter, newsletter.Letter, error) {
	n, _, err := s.letter(r, chosen.Newsletter)
	if err != nil {
		return n, newsletter.Letter{}, err
	}
	l, err := s.letters().Letter(r.Context(), s.ws.String(), newsletter.Mailing{Plan: chosen, Post: p.Mail.Post, Asset: p.ID, Revision: p.Base})
	l.Issue, p.Whole = p.ID, n.Design.Whole
	if !p.Only {
		l.URL = s.mailSite().Base + "/"
	}
	return n, l, err
}

func (s *server) composed(r *http.Request, sess session, p *postMail, chosen newsletter.Plan) (newsletter.Message, error) {
	n, l, err := s.letterFor(r, p, chosen)
	return newsletter.Compose(s.mailSite(), n, l).Sample(sess.Email, sampleName, "sample"), err
}

func (s *server) previewPostEmail(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	_, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil || e.Mail == nil {
		http.NotFound(w, r)
		return
	}
	p := &postMail{ID: id.String(), Base: head.ID.String(), Mail: e.Mail}
	p.where(e.Targets, r.URL.Query().Get("how"))
	m, err := s.composed(r, sess, p, planOf(r.URL.Query()))
	if err != nil {
		s.done(w, r, sess, err, "")
		return
	}
	s.showMail(w, m.HTML)
}

// sendPostEmail previews, tests, sends or plans. It is the only way, besides a
// planned publication, that a post is mailed: the signed-in owner asks for it.
func (s *server) sendPostEmail(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	chosen, do := planOf(r.PostForm), r.PostForm.Get("do")
	at := "/posts/" + id.String() + "/email?" + planQuery(chosen)
	if r.PostForm.Get("how") == "only" {
		at += "&how=only"
	}
	if do != "test" && do != "send" && do != "later" {
		http.Redirect(w, r, at, http.StatusSeeOther)
		return
	}
	refuse := func(msg string) {
		s.showPostEmail(w, r, sess, http.StatusUnprocessableEntity, "Not sent. "+msg, chosen)
	}
	if utf8.RuneCountInString(chosen.Subject) > 300 {
		chosen.Subject = ""
		refuse("The subject can have 300 characters.")
		return
	}
	_, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if e.Mail == nil || e.Mail.Issue != nil {
		http.Redirect(w, r, at, http.StatusSeeOther)
		return
	}
	p := &postMail{ID: id.String(), Base: head.ID.String(), Mail: e.Mail}
	p.where(e.Targets, r.PostForm.Get("how"))
	n, l, err := s.letterFor(r, p, chosen)
	if err != nil {
		s.done(w, r, sess, err, "")
		return
	}
	if do == "test" {
		s.done(w, r, sess, s.test(r, sess, n, l), at+"&did=tested")
		return
	}
	_, f, err := s.letters().Audience(r.Context(), s.ws.String(), chosen.Audience)
	reach := 0
	if err == nil {
		reach, err = s.letters().Reach(r.Context(), s.ws.String(), chosen.Newsletter, f)
	}
	if err != nil {
		s.done(w, r, sess, err, "")
		return
	}
	switch {
	case r.PostForm.Get("base") != head.ID.String():
		refuse("The post changed after you opened this page. Check the preview, then send it.")
		return
	case r.PostForm.Get("sure") == "":
		refuse("Tick the box first: an email cannot be taken back.")
		return
	case reach == 0:
		refuse("Nobody in that group is subscribed.")
		return
	case e.Plan != nil && e.Plan.Problem == "":
		refuse("This post is already set to go out at a certain time. Change or cancel that first.")
		return
	}
	_, act := actor(sess)
	if do == "send" && e.Mail.Post != "" {
		n, err := s.letters().Queue(r.Context(), s.ws.String(), newsletter.Mailing{Plan: chosen, Post: e.Mail.Post, Asset: id.String(), By: act.ID})
		s.wake()
		s.done(w, r, sess, err, "/posts/"+id.String()+"/email?did=sent&n="+strconv.Itoa(n))
		return
	}
	item := schedule.Item{Workspace: s.ws.String(), Asset: id.String(), Revision: head.ID.String(), At: time.Now(), Email: true, Actor: act.ID, Mail: chosen}
	did := "going"
	if do == "later" {
		did = "planned"
		when, err := moment(r.PostForm.Get("at"), r.PostForm.Get("zone"))
		if err != nil || !when.After(time.Now()) || when.After(time.Now().Add(maxAhead)) {
			refuse("Choose a day and a time that is still to come, within two years.")
			return
		}
		item.At = when
	}
	if r.PostForm.Get("how") == "both" && e.Mail.Post == "" {
		for _, t := range e.Targets {
			if !t.Copy {
				item.Destinations = []string{t.ID.String()}
			}
		}
	}
	err = s.book().Put(r.Context(), item)
	s.wake()
	s.done(w, r, sess, err, "/posts/"+id.String()+"/email?did="+did)
}

func (s *server) mailLinks(ctx context.Context, issue string) (out []mailLinkRow, err error) {
	rows, err := s.svc.Data.Pool.Query(ctx, `SELECT l.code, l.url, (SELECT count(*) FROM newsletter_clicks c WHERE c.workspace_id=l.workspace_id AND c.code=l.code)
		FROM newsletter_links l WHERE l.workspace_id=$1 AND l.post_id=$2 ORDER BY 3 DESC, l.url LIMIT 200`, s.ws.String(), issue)
	return collect(rows, err, func(r pgx.Rows, l *mailLinkRow) error { return r.Scan(&l.Code, &l.URL, &l.Clicks) })
}

// fixLink changes where a link in emails already sent leads.
func (s *server) fixLink(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	to := strings.TrimSpace(r.PostForm.Get("url"))
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || len(to) > 2000 || strings.ContainsAny(to, " \t\r\n\"<>\\") {
		s.showPostEmail(w, r, sess, http.StatusUnprocessableEntity, "Not changed: the address must start with https://.", newsletter.Plan{})
		return
	}
	_, err = s.svc.Data.Pool.Exec(r.Context(), `UPDATE newsletter_links l SET url=$3 FROM newsletter_issues i
		WHERE l.workspace_id=$1 AND l.code=$2 AND i.workspace_id=l.workspace_id AND i.post_id=l.post_id`, s.ws.String(), r.PostForm.Get("code"), to)
	s.done(w, r, sess, err, "/posts/"+id.String()+"/email?did=fixed")
}
