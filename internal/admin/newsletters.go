package admin

import (
	"errors"
	"html/template"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/newsletter"
)

type newslettersPage struct {
	Items    []newsletter.Newsletter
	One      *newsletter.Newsletter
	Fonts    []newsletter.Font
	Settings newsletter.Settings
	Embed    string // HTML to paste into another site

	Automations []newsletter.Automation
	Automation  *newsletter.Automation
	Labels      []newsletter.Label
	Files       []files.File // to hand out
}

// Blank and NewStep fill the forms that add something.
func (newslettersPage) Blank() newsletter.Automation { return newsletter.Automation{} }
func (newslettersPage) NewStep() newsletter.Step     { return newsletter.Step{} }

// LabelName and LetterName say what an automation refers to.
func (p newslettersPage) LabelName(id int64) string {
	for _, l := range p.Labels {
		if l.ID == id {
			return l.Name
		}
	}
	return "a deleted label"
}

func (p newslettersPage) LetterName(id int64) string {
	for _, n := range p.Items {
		if n.ID == id {
			return n.Name
		}
	}
	return ""
}

func (s *server) mailRoutes(mux *http.ServeMux) {
	for path, h := range map[string]handler{
		"GET /subscribers.csv":                    s.subscribersCSV,
		"POST /subscribers/import":                s.importSubscribers,
		"POST /subscribers/retry":                 s.retryMail,
		"POST /subscribers/mark":                  s.markSubscribers,
		"POST /subscribers/groups":                s.saveGroup,
		"POST /subscribers/labels":                s.saveLabel,
		"GET /subscribers/{id}":                   s.person,
		"POST /subscribers/{id}":                  s.savePerson,
		"GET /newsletters":                        s.newsletters,
		"POST /newsletters":                       s.addNewsletter,
		"POST /newsletters/settings":              s.saveMailSettings,
		"GET /newsletters/{id}":                   s.newsletter,
		"POST /newsletters/{id}":                  s.saveNewsletter,
		"POST /newsletters/{id}/remove":           s.removeNewsletter,
		"GET /newsletters/{id}/preview":           s.previewNewsletter,
		"GET /automations":                        s.automations,
		"POST /automations":                       s.addAutomation,
		"GET /automations/{id}":                   s.automation,
		"POST /automations/{id}":                  s.saveAutomation,
		"POST /automations/{id}/switch":           s.switchAutomation,
		"POST /automations/{id}/remove":           s.removeAutomation,
		"POST /automations/{id}/steps":            s.saveStep,
		"GET /automations/{id}/steps/{step}/view": s.previewStep,
		"GET /posts/{id}/email":                   s.postEmail,
		"POST /posts/{id}/email":                  s.sendPostEmail,
		"GET /posts/{id}/email/view":              s.previewPostEmail,
		"POST /posts/{id}/email/link":             s.fixLink,
	} {
		mux.HandleFunc(path, s.signedIn(h))
	}
}

func (s *server) mailSite() newsletter.Site {
	title := s.svc.BlogTitle
	if title == "" {
		title = "Blog"
	}
	return newsletter.Site{Base: strings.TrimRight(s.svc.BlogURL, "/"), Title: title}
}

// showMail answers with an email as it will arrive. Emails need styles written
// into them, so this page has its own policy: nothing runs, and it can only be
// looked at inside the editor.
func (s *server) showMail(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src https: "+s.mailSite().Base+"; frame-ancestors 'self'; sandbox")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(body)) // #nosec G104,G705 -- from ownedblog.RenderMail, which escapes; the policy above allows no scripts
}

const sampleName = "Ada"

func (s *server) letter(r *http.Request, id int64) (newsletter.Newsletter, []newsletter.Newsletter, error) {
	all, err := s.letters().Newsletters(r.Context(), s.ws.String())
	if err != nil {
		return newsletter.Newsletter{}, nil, err
	}
	for _, n := range all {
		if n.ID == id || id == 0 && n.Main {
			return n, all, nil
		}
	}
	return newsletter.Newsletter{}, all, newsletter.ErrGone
}

func (s *server) newsletters(w http.ResponseWriter, r *http.Request, sess session) {
	s.showNewsletters(w, r, sess, http.StatusOK, told(r, map[string]string{"saved": "Saved.", "deleted": "Deleted."}), nil)
}

func (s *server) showNewsletters(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, typed *newsletter.Settings) {
	ctx, ws, list := r.Context(), s.ws.String(), s.letters()
	p := &newslettersPage{}
	var err1, err2, err3 error
	p.Items, err1 = list.Newsletters(ctx, ws)
	p.Labels, err2 = list.Labels(ctx, ws)
	p.Settings, err3 = list.Settings(ctx, ws)
	if err := errors.Join(err1, err2, err3); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if p.Settings.AlertTo == "" {
		p.Settings.AlertTo = sess.Email
	}
	if typed != nil {
		p.Settings = *typed
	}
	p.Embed = `<form action="` + template.HTMLEscapeString(s.mailSite().Base) + `/subscribe" method="post">
  <input type="email" name="email" placeholder="Your email" aria-label="Your email" required>
  <button>Subscribe</button>
</form>`
	out := s.mailPage("Newsletters", "newsletters", sess, msg)
	out.Letters = p
	s.render(w, status, "newsletters", out)
}

func (s *server) addNewsletter(w http.ResponseWriter, r *http.Request, sess session) {
	n := newsletter.Newsletter{Name: oneLineOf(r, "name"), About: oneLineOf(r, "about"), Offered: true}
	if err := n.Check(); err != nil {
		s.showNewsletters(w, r, sess, http.StatusUnprocessableEntity, "Not added: "+err.Error()+".", nil)
		return
	}
	id, err := s.letters().SaveNewsletter(r.Context(), s.ws.String(), n, r.PostForm.Get("everybody") != "")
	s.done(w, r, sess, err, "/newsletters/"+strconv.FormatInt(id, 10))
}

func oneLineOf(r *http.Request, k string) string {
	return strings.Join(strings.Fields(r.PostForm.Get(k)), " ")
}

var domainRe = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)

func (s *server) saveMailSettings(w http.ResponseWriter, r *http.Request, sess session) {
	v := newsletter.Settings{AskName: r.PostForm.Get("ask_name") != "", AlertTo: strings.TrimSpace(r.PostForm.Get("alert_to")),
		Comments: r.PostForm.Get("comments") != "", SignUps: r.PostForm.Get("sign_ups") != "", Invites: r.PostForm.Get("invites") != ""}
	v.InviteCount, _ = strconv.Atoi(r.PostForm.Get("invite_count"))
	v.InviteLabel, _ = strconv.ParseInt(r.PostForm.Get("invite_label"), 10, 64)
	domains := strings.Fields(strings.ToLower(strings.NewReplacer(",", " ", "@", " ").Replace(r.PostForm.Get("blocked"))))
	v.BlockedDomains = strings.Join(domains, "\n")
	refuse := func(msg string) {
		s.showNewsletters(w, r, sess, http.StatusUnprocessableEntity, "Not saved: "+msg+".", &v)
	}
	for _, d := range domains {
		if !domainRe.MatchString(d) {
			refuse("“" + d + "” is not a domain such as example.com")
			return
		}
	}
	if len(domains) > 500 {
		refuse("at most 500 domains can be blocked")
		return
	}
	if (v.Comments || v.SignUps) && !newsletter.Address(v.AlertTo) {
		refuse("the address for alerts does not look right")
		return
	}
	s.done(w, r, sess, s.letters().SaveSettings(r.Context(), s.ws.String(), v), "/newsletters?did=saved")
}

func (s *server) newsletter(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	n, _, err := s.letter(r, id)
	if errors.Is(err, newsletter.ErrGone) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such newsletter.", "")
		return
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.showNewsletter(w, sess, http.StatusOK, told(r, map[string]string{"saved": "Saved. The preview shows it."}), n)
}

func (s *server) showNewsletter(w http.ResponseWriter, sess session, status int, msg string, n newsletter.Newsletter) {
	p := s.mailPage(n.Name, "newsletters", sess, msg)
	p.Letters = &newslettersPage{One: &n, Fonts: newsletter.Fonts}
	s.render(w, status, "newsletter", p)
}

func (s *server) saveNewsletter(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	old, _, err := s.letter(r, id)
	if err != nil {
		s.done(w, r, sess, err, "")
		return
	}
	n := old
	n.Name, n.About, n.FromName, n.ReplyTo = oneLineOf(r, "name"), oneLineOf(r, "about"), oneLineOf(r, "from_name"), strings.TrimSpace(r.PostForm.Get("reply_to"))
	n.Offered = old.Main || r.PostForm.Get("offered") != ""
	n.Design = newsletter.Design{Font: r.PostForm.Get("font"), HideName: r.PostForm.Get("show_name") == "", Cover: r.PostForm.Get("cover") != "", Whole: r.PostForm.Get("sends") == "whole",
		NoFeedback: r.PostForm.Get("feedback") == "", Footer: strings.TrimSpace(r.PostForm.Get("footer"))}
	if r.PostForm.Get("own_accent") != "" {
		n.Design.Accent = strings.ToLower(r.PostForm.Get("accent"))
	}
	header, err := s.picture(r, "header", old.Design.Header)
	if err != nil && !errors.Is(err, media.ErrType) && !errors.Is(err, media.ErrTooLarge) {
		s.fail(w, r, sess, err, "")
		return
	}
	n.Design.Header = header
	if err == nil {
		err = n.Check()
	}
	if err != nil {
		n.Design.Header = old.Design.Header
		s.showNewsletter(w, sess, http.StatusUnprocessableEntity, "Not saved: "+err.Error()+".", n)
		return
	}
	_, err = s.letters().SaveNewsletter(r.Context(), s.ws.String(), n, false)
	s.done(w, r, sess, err, "/newsletters/"+strconv.FormatInt(id, 10)+"?did=saved")
}

func (s *server) removeNewsletter(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if r.PostForm.Get("sure") == "" {
		http.Redirect(w, r, "/newsletters/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
		return
	}
	s.done(w, r, sess, s.letters().RemoveNewsletter(r.Context(), s.ws.String(), id), "/newsletters?did=deleted")
}

const samplePost = `This is how the text of a post looks, with [a link](https://example.com) in your colour.

> [!NOTE] A callout
> Something worth a second look.

[Read more](https://example.com "button")

## A heading

The rest of the post comes here.
`

func (s *server) previewNewsletter(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	n, _, err := s.letter(r, id)
	if err != nil {
		s.done(w, r, sess, err, "")
		return
	}
	l := newsletter.Letter{Subject: "Your latest post", Title: "Your latest post", Description: "The summary of the post, in a sentence or two.",
		HTML: ownedblog.RenderMailMarkdown(samplePost), URL: s.mailSite().Base + "/", Issue: "sample"}
	s.showMail(w, newsletter.Compose(s.mailSite(), n, l).Sample(sess.Email, sampleName, "sample").HTML)
}

// Automations.

func (s *server) automations(w http.ResponseWriter, r *http.Request, sess session) {
	s.showAutomations(w, r, sess, 0, told(r, map[string]string{"deleted": "Deleted."}))
}

func (s *server) automation(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s.showAutomations(w, r, sess, max(id, 1), told(r, map[string]string{"saved": "Saved.", "on": "On. Whoever comes from now on gets it.",
		"off": "Off. Nobody gets anything from it until you turn it on again.", "tested": "A test is on its way to you."}))
}

func (s *server) showAutomations(w http.ResponseWriter, r *http.Request, sess session, id int64, msg string) {
	ctx, ws, list := r.Context(), s.ws.String(), s.letters()
	p := &newslettersPage{}
	var err1, err2, err3 error
	p.Items, err1 = list.Newsletters(ctx, ws)
	p.Labels, err2 = list.Labels(ctx, ws)
	p.Automations, err3 = list.Automations(ctx, ws)
	if err := errors.Join(err1, err2, err3); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if id != 0 && s.svc.Files != nil {
		var err error
		if p.Files, err = s.svc.Files.List(ctx); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	out, name := s.mailPage("Automations", "automations", sess, msg), "automations"
	out.Letters = p
	if id != 0 {
		for i := range p.Automations {
			if p.Automations[i].ID == id {
				p.Automation = &p.Automations[i]
			}
		}
		if p.Automation == nil {
			s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such automation.", "")
			return
		}
		out.Title, name = p.Automation.Name, "automation"
	}
	s.render(w, http.StatusOK, name, out)
}

const welcomeText = `Hi {name, "there"},

Thank you for subscribing. You will get new posts by email as soon as they are out.

Reply to this email if there is something you would like me to write about.
`

func automationOf(r *http.Request) newsletter.Automation {
	num := func(k string) int64 { n, _ := strconv.ParseInt(r.PostForm.Get(k), 10, 64); return n }
	return newsletter.Automation{Name: r.PostForm.Get("name"), Starts: r.PostForm.Get("starts"), Newsletter: num("newsletter"), Label: num("label")}
}

// addAutomation makes one, switched off. The welcome email comes with a text to change.
func (s *server) addAutomation(w http.ResponseWriter, r *http.Request, sess session) {
	a, welcome := automationOf(r), r.PostForm.Get("do") == "welcome"
	if welcome {
		a = newsletter.Automation{Name: "Welcome email", Starts: "joined"}
	}
	id, err := s.letters().SaveAutomation(r.Context(), s.ws.String(), a)
	if err == nil && welcome {
		err = s.letters().SaveStep(r.Context(), s.ws.String(), id, newsletter.Step{Does: "email", Subject: "Welcome to " + s.mailSite().Title, Body: welcomeText})
	}
	s.done(w, r, sess, err, "/automations/"+strconv.FormatInt(id, 10))
}

func automationPath(r *http.Request) (int64, string) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, "/automations/" + strconv.FormatInt(id, 10)
}

func (s *server) saveAutomation(w http.ResponseWriter, r *http.Request, sess session) {
	id, at := automationPath(r)
	a := automationOf(r)
	a.ID = id
	_, err := s.letters().SaveAutomation(r.Context(), s.ws.String(), a)
	s.done(w, r, sess, err, at+"?did=saved")
}

func (s *server) switchAutomation(w http.ResponseWriter, r *http.Request, sess session) {
	id, at := automationPath(r)
	on, did := r.PostForm.Get("do") == "on", "off"
	if on {
		did = "on"
	}
	s.done(w, r, sess, s.letters().Switch(r.Context(), s.ws.String(), id, on), at+"?did="+did)
}

func (s *server) removeAutomation(w http.ResponseWriter, r *http.Request, sess session) {
	id, at := automationPath(r)
	if r.PostForm.Get("sure") == "" {
		http.Redirect(w, r, at, http.StatusSeeOther)
		return
	}
	s.done(w, r, sess, s.letters().RemoveAutomation(r.Context(), s.ws.String(), id), "/automations?did=deleted")
}

func (s *server) saveStep(w http.ResponseWriter, r *http.Request, sess session) {
	id, at := automationPath(r)
	num := func(k string) int { n, _ := strconv.Atoi(r.PostForm.Get(k)); return max(min(n, 100000), 0) }
	step := newsletter.Step{ID: r.PostForm.Get("step"), Hours: 24*num("days") + num("hours"), Does: r.PostForm.Get("does"), Subject: oneLineOf(r, "subject"),
		Body: strings.ReplaceAll(r.PostForm.Get("body"), "\r\n", "\n"), Label: int64(num("label"))}
	if step.ID != "" {
		if _, err := identity.Parse(step.ID); err != nil {
			s.done(w, r, sess, newsletter.ErrGone, "")
			return
		}
	}
	if r.PostForm.Get("do") == "delete" {
		s.done(w, r, sess, s.letters().RemoveStep(r.Context(), s.ws.String(), id, step.ID), at+"?did=saved")
		return
	}
	body, err := s.withFile(r.Context(), step.Body, r.PostForm.Get("file"))
	if err == nil {
		step.Body = body
		err = s.letters().SaveStep(r.Context(), s.ws.String(), id, step)
	}
	did := "saved"
	if err == nil && r.PostForm.Get("do") == "test" && step.Does == "email" {
		var n newsletter.Newsletter
		if n, err = s.stepLetter(r, id); err == nil {
			err = s.test(r, sess, n, step.Letter())
		}
		did = "tested"
	}
	s.done(w, r, sess, err, at+"?did="+did+"#steps")
}

// stepLetter is the newsletter whose design an automation's emails use.
func (s *server) stepLetter(r *http.Request, id int64) (newsletter.Newsletter, error) {
	all, err := s.letters().Automations(r.Context(), s.ws.String())
	if err != nil {
		return newsletter.Newsletter{}, err
	}
	for _, a := range all {
		if a.ID == id {
			n, _, err := s.letter(r, a.Newsletter)
			return n, err
		}
	}
	return newsletter.Newsletter{}, newsletter.ErrGone
}

// test sends one email to the signed-in owner, and to nobody else.
func (s *server) test(r *http.Request, sess session, n newsletter.Newsletter, l newsletter.Letter) error {
	l.Subject = "Test: " + l.Subject
	err := s.letters().Test(r.Context(), s.ws.String(), newsletter.Compose(s.mailSite(), n, l).Sample(sess.Email, sampleName, "test"))
	s.wake()
	return err
}

func (s *server) previewStep(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := automationPath(r)
	all, err := s.letters().Automations(r.Context(), s.ws.String())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, a := range all {
		for _, step := range a.Steps {
			if a.ID == id && step.ID == r.PathValue("step") {
				n, _, err := s.letter(r, a.Newsletter)
				if err != nil {
					s.done(w, r, sess, err, "")
					return
				}
				s.showMail(w, newsletter.Compose(s.mailSite(), n, step.Letter()).Sample(sess.Email, sampleName, "sample").HTML)
				return
			}
		}
	}
	http.NotFound(w, r)
}
