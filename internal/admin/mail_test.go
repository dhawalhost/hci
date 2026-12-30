package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/newsletter"
)

// postbox is a desk with the worker's mail going to a box.
type postbox struct {
	*desk
	*outbox
	sender *newsletter.Sender
}

func newPostbox(t *testing.T) *postbox {
	p := &postbox{desk: newDesk(t), outbox: &outbox{}}
	p.sender = &newsletter.Sender{Pool: p.db.Runtime.Pool, Mail: p.outbox, BlogBaseURL: p.site, Title: "Blog", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return p
}

// mail runs the worker once and returns what it sent.
func (p *postbox) mail() []newsletter.Message {
	p.t.Helper()
	p.sent = nil
	if err := p.sender.Once(context.Background()); err != nil {
		p.t.Fatal(err)
	}
	return p.sent
}

func (p *postbox) exec(sql string, args ...any) {
	p.t.Helper()
	if _, err := p.db.Owner.Exec(context.Background(), sql, args...); err != nil {
		p.t.Fatal(err)
	}
}

func (p *postbox) text(sql string, args ...any) (s string) {
	p.t.Helper()
	if err := p.db.Owner.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		p.t.Fatal(err)
	}
	return s
}

func (p *postbox) get(path string) string {
	p.t.Helper()
	code, page, _ := p.me.do("GET", path, nil, "")
	if code != 200 {
		p.t.Fatalf("GET %s: %d %s", path, code, page)
	}
	return page
}

func (p *postbox) token(email string) string {
	p.t.Helper()
	return p.text(`SELECT token FROM newsletter_subscribers WHERE email=$1`, email)
}

// joins signs somebody up on the blog and confirms it.
func (p *postbox) joins(email string, kv ...string) string {
	p.t.Helper()
	v := url.Values{"email": {email}}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	p.exec(`DELETE FROM newsletter_tests`)
	if res := p.ask(http.MethodPost, "/subscribe", v, "198.51.100."+strconv.Itoa(1+p.number(`SELECT count(*) FROM newsletter_subscribers`)), laptop); res.StatusCode != 200 {
		p.t.Fatalf("subscribe: %d", res.StatusCode)
	}
	tok := p.token(email)
	p.ask(http.MethodPost, "/confirm", url.Values{"token": {tok}}, "198.51.100.1", laptop)
	return tok
}

func one(t *testing.T, sent []newsletter.Message, to string) newsletter.Message {
	t.Helper()
	if len(sent) != 1 || sent[0].To != to {
		t.Fatalf("sent %d, want one to %s: %+v", len(sent), to, sent)
	}
	return sent[0]
}

func TestNewslettersAndEmailingAPost(t *testing.T) {
	d := newPostbox(t)
	d.mail()

	// A second newsletter, with its own look.
	_, page, at := d.post("/newsletters", "name", "Weekly", "about", "Every Friday")
	if !strings.HasPrefix(at, "/newsletters/") {
		t.Fatalf("add: %s %s", at, page)
	}
	weekly := strings.TrimPrefix(at, "/newsletters/")
	for name, bad := range map[string][]string{"no name": {"name", ""}, "light": {"name", "W", "own_accent", "1", "accent", "#ffff00"}, "reply": {"name", "W", "reply_to", "nobody"}} {
		if code, _, _ := d.post(at, bad...); code != 422 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, page, _ := d.post(at, "name", "Weekly", "about", "Every Friday", "offered", "1", "from_name", "Dhawal", "reply_to", "me@example.com",
		"font", "sans", "own_accent", "1", "accent", "#1d5c43", "show_name", "1", "feedback", "1", "footer", "Written in Pune."); code != 200 {
		t.Fatalf("design: %d %s", code, page)
	}
	has(t, "preview", d.get(at+"/preview"), "Written in Pune.", "#1d5c43", "Segoe UI", "Continue reading</a>")
	hasNot(t, "preview", d.get(at+"/preview"), "The rest of the post")

	// Readers choose on the blog; the owner asks for a name.
	d.post("/newsletters/settings", "ask_name", "1", "blocked", "spam.example", "alert_to", "owner@example.com")
	_, form := d.read("/subscribe")
	has(t, "subscribe page", form, "Weekly", "Every Friday", "Your name")
	both := d.joins("ada@example.com", "name", "Ada", "letter", weekly, "letter", d.text(`SELECT id::text FROM newsletters WHERE main`))
	d.joins("bob@example.com", "name", "see www.evil.test")
	d.ask(http.MethodPost, "/subscribe", url.Values{"email": {"x@mail.spam.example"}}, "198.51.100.9", laptop)
	if got := d.text(`SELECT string_agg(email||':'||name, ',' ORDER BY email) FROM newsletter_subscribers`); got != "ada@example.com:Ada,bob@example.com:" {
		t.Errorf("subscribers: %s", got)
	}

	at, base := d.write("title", "Big news", "body", "Hello all.\n\n> [!EMAIL]\n> Hi {name, \"friend\"}, only you see this.\n\nSee [the site](https://example.com/wrong).\n\n[Join](/subscribe?label=vip \"signup\")")
	mail := at + "/email"
	page = d.get(mail + "?newsletter=" + weekly)
	has(t, "email page", page, "Reaches 1 confirmed reader", "Publish it on the blog and email it", "Only by email")
	view := d.get(mail + "/view?newsletter=" + weekly)
	has(t, "preview", view, "Hi Ada, only you see this.", "#1d5c43")
	hasNot(t, "preview", view, "<form", "Join")

	// On the blog it is read there; only by email it is whole, and so it is if the newsletter says so.
	has(t, "opening", view, "Read it on the blog</a>")
	has(t, "email page", page, "a button to read on at the blog")
	alone := d.get(mail + "?how=only&newsletter=" + weekly)
	has(t, "only by email", alone, "how=only", "because the blog does not show it")
	hasNot(t, "only by email", d.get(mail+"/view?how=only&newsletter="+weekly), "Read it on the blog")
	d.post("/newsletters/"+weekly, "name", "Weekly", "sends", "whole", "offered", "1", "from_name", "Dhawal", "reply_to", "me@example.com",
		"own_accent", "1", "accent", "#1d5c43", "show_name", "1", "feedback", "1")
	hasNot(t, "whole", d.get(mail+"/view?newsletter="+weekly), "Read it on the blog</a>")
	has(t, "whole", d.get(mail+"?newsletter="+weekly), "The email has the whole post.")
	d.post("/newsletters/"+weekly, "name", "Weekly", "sends", "opening", "offered", "1", "from_name", "Dhawal", "reply_to", "me@example.com",
		"own_accent", "1", "accent", "#1d5c43", "show_name", "1", "feedback", "1")

	// A test goes to the owner alone.
	d.post(mail, "do", "test", "newsletter", weekly, "subject", "News for {name}")
	m := one(t, d.mail(), "owner@example.com")
	if m.Subject != "Test: News for Ada" || m.FromName != "Dhawal" || m.ReplyTo != "me@example.com" {
		t.Errorf("test email: %+v", m)
	}
	if code, page, _ := d.post(mail, "do", "send", "newsletter", weekly, "base", base); code != 422 || !strings.Contains(page, "Tick the box") {
		t.Errorf("unsure send: %d", code)
	}
	if code, _, _ := d.post(mail, "do", "send", "newsletter", weekly, "base", "01J00000000000000000000A09", "sure", "1"); code != 422 {
		t.Errorf("old page: %d", code)
	}

	// Published and emailed in one go.
	d.post(mail, "do", "send", "how", "both", "newsletter", weekly, "base", base, "sure", "1", "subject", "News for {name}")
	d.eventually("queued", func() bool { return d.number(`SELECT count(*) FROM newsletter_deliveries`) == 1 })
	_, post := d.read("/posts/big-news")
	has(t, "post", post, "Hello all.", `<form class="signup"`, `value="vip"`)
	hasNot(t, "post", post, "only you see this")
	hasNot(t, "home and feed", func() string { _, h := d.read("/"); _, f := d.read("/feed.xml"); return h + f }(), "only you see this")
	m = one(t, d.mail(), "ada@example.com")
	if m.Subject != "News for Ada" || !strings.Contains(m.Text, "Hi Ada") || !strings.Contains(m.Unsubscribe, "letter="+weekly) {
		t.Errorf("email: %+v", m)
	}
	if n := len(d.mail()); n != 0 {
		t.Errorf("sent again: %d", n)
	}

	// A wrong link is fixed after sending.
	code := regexp.MustCompile(`/l/([a-z2-7]{16})`).FindStringSubmatch(m.HTML)[1]
	page = d.get(mail)
	has(t, "report", page, "https://example.com/wrong", "Emailed")
	if status, _, _ := d.post(mail+"/link", "code", code, "url", "javascript:alert(1)"); status != 422 {
		t.Errorf("bad address: %d", status)
	}
	d.post(mail+"/link", "code", code, "url", "https://example.com/right")
	if res := d.visit("/l/"+code, "203.0.113.2", phone); res.Header.Get("Location") != "https://example.com/right" {
		t.Errorf("fixed link: %s", res.Header.Get("Location"))
	}

	// Feedback, one per reader, only from somebody who got it.
	issue := d.text(`SELECT post_id FROM newsletter_issues`)
	has(t, "feedback links", m.HTML, "/feedback?")
	d.ask(http.MethodPost, "/feedback", url.Values{"token": {both}, "post": {issue}, "more": {"1"}}, "203.0.113.2", phone)
	d.ask(http.MethodPost, "/feedback", url.Values{"token": {both}, "post": {issue}, "more": {"0"}}, "203.0.113.2", phone)
	d.ask(http.MethodPost, "/feedback", url.Values{"token": {d.token("bob@example.com")}, "post": {issue}, "more": {"1"}}, "203.0.113.2", phone)
	has(t, "feedback", d.get(mail), "0 asked for more like this, 1 for less.")

	// Leaving one newsletter keeps the other; leaving both unsubscribes.
	d.ask(http.MethodPost, "/unsubscribe?token="+both+"&letter="+weekly, url.Values{"List-Unsubscribe": {"One-Click"}}, "203.0.113.2", phone)
	if got := d.text(`SELECT status||count(*) FROM newsletter_subscribers s JOIN newsletter_members m ON m.subscriber_id=s.id WHERE email='ada@example.com' GROUP BY status`); got != "active1" {
		t.Errorf("after leaving one: %s", got)
	}
	_, choices := d.read("/email?token=" + both)
	has(t, "choices", choices, "Weekly", `value="Ada"`)
	d.ask(http.MethodPost, "/email", url.Values{"token": {both}, "letter": {weekly}, "name": {"Ada L"}}, "203.0.113.2", phone)
	if got := d.text(`SELECT string_agg(n.name, ',') FROM newsletter_members m JOIN newsletters n ON n.id=m.newsletter_id JOIN newsletter_subscribers s ON s.id=m.subscriber_id WHERE s.name='Ada L'`); got != "Weekly" {
		t.Errorf("chosen: %s", got)
	}
	d.ask(http.MethodPost, "/email", url.Values{"token": {both}}, "203.0.113.2", phone)
	if got := d.text(`SELECT status FROM newsletter_subscribers WHERE email='ada@example.com'`); got != "unsubscribed" {
		t.Errorf("chose nothing: %s", got)
	}
	if code, _ := d.read("/email?token=nope"); code != 404 {
		t.Errorf("unknown token: %d", code)
	}
}

func TestEmailOnlyPostAndSendingLater(t *testing.T) {
	d := newPostbox(t)
	d.joins("ada@example.com")
	d.mail()
	at, base := d.write("title", "Just for you", "body", "Not on the blog.")
	d.post(at+"/email", "do", "send", "how", "only", "base", base, "sure", "1")
	d.eventually("queued", func() bool { return d.number(`SELECT count(*) FROM newsletter_deliveries`) == 1 })
	m := one(t, d.mail(), "ada@example.com")
	if m.Subject != "Just for you" || !strings.Contains(m.HTML, "Not on the blog.") {
		t.Errorf("email: %+v", m)
	}
	if code, _ := d.read("/posts/just-for-you"); code != 404 {
		t.Errorf("it is on the blog: %d", code)
	}
	has(t, "report", d.get(at+"/email"), "only by email")
	has(t, "readers", d.get("/readers"), "Just for you")
	_, home, _ := d.me.do("GET", "/", nil, "")
	has(t, "board", home, "Email: ")

	// Planned, and the blog already has it: readers get the version that is live.
	at, base = d.write("title", "Later", "body", "Live words.")
	d.publish(at, base)
	_, page, _ := d.post(at, "title", "Later", "body", "Unpublished words.", "base", base, "do", "save", "nonce", "n")
	base = field(t, page, "base")
	has(t, "older version", d.get(at+"/email"), "Your blog has an older version")
	when := time.Now().Add(24 * time.Hour).UTC().Format("2006-01-02T15:04")
	if code, page, _ := d.post(at+"/email", "do", "later", "at", when, "zone", "UTC", "base", base, "sure", "1"); code != 200 || !strings.Contains(page, "only by email") {
		t.Fatalf("later: %d %s", code, page)
	}
	d.exec(`UPDATE scheduled_posts SET publish_at=now()`)
	if err := d.runner.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	m = one(t, d.mail(), "ada@example.com")
	if !strings.Contains(m.HTML, "Live words.") || strings.Contains(m.HTML, "Unpublished") || !strings.Contains(m.HTML, "/posts/later") {
		t.Errorf("later email: %s", m.HTML)
	}
	// The post was emailed, so it is not again.
	if d.post(at+"/email", "do", "send", "base", base, "sure", "1"); len(d.mail()) != 0 {
		t.Error("emailed twice")
	}
}

func TestLabelsGroupsImportAndExport(t *testing.T) {
	d := newPostbox(t)
	d.post("/subscribers/labels", "name", "VIP", "by_form", "1", "do", "save")
	d.post("/subscribers/labels", "name", "Secret", "do", "save")
	if _, page, _ := d.post("/subscribers/labels", "name", "vip", "do", "save"); !strings.Contains(page, "already used") {
		t.Error("two labels with one name")
	}
	d.joins("form@example.com", "label", "vip")
	left := d.joins("sly@example.com", "label", "Secret") // not offered to forms
	d.ask(http.MethodPost, "/unsubscribe", url.Values{"token": {left}}, "203.0.113.2", phone)
	d.mail()
	if got := d.text(`SELECT string_agg(s.email||'='||b.name, ',') FROM newsletter_labelled l JOIN newsletter_labels b ON b.id=l.label_id JOIN newsletter_subscribers s ON s.id=l.subscriber_id`); got != "form@example.com=VIP" {
		t.Errorf("labelled: %s", got)
	}

	file := []byte("Email,Name,Labels,Status\nann@example.com,Ann,\"vip, old blog\",active\nSLY@example.com,Sly,,active\ngone@example.com,Gone,,unsubscribed\nnot an address,,,\n=cmd@example.com,=1+1,,\n")
	if code, page := d.upload("/subscribers/import", map[string]string{"csrf": d.csrf, "consent": "old blog"}, "file", "s.csv", file); code != 422 {
		t.Errorf("no consent: %d %s", code, page)
	}
	code, page := d.upload("/subscribers/import", map[string]string{"csrf": d.csrf, "consent": "They signed up on my old blog", "agreed": "1"}, "file", "s.csv", file)
	if code != 200 {
		t.Fatalf("import: %d %s", code, page)
	}
	has(t, "import", page, "2 added.", "2 have unsubscribed", "1 rows had no usable address", "ann@example.com", "old blog")
	if n := len(d.mail()); n != 0 {
		t.Errorf("an import sent %d emails", n)
	}

	vip := d.text(`SELECT id::text FROM newsletter_labels WHERE name='VIP'`)
	page = d.get("/subscribers?label=" + vip)
	has(t, "filter", page, "2 found", "ann@example.com", "form@example.com")
	hasNot(t, "filter", page, ">sly@example.com<")
	d.post("/subscribers/groups", "name", "Anns", "filter", "q=ann&label="+vip)
	has(t, "group", d.get("/subscribers"), "Anns")
	out := d.get("/subscribers.csv?label=" + vip)
	has(t, "export", out, "email,name,status", `ann@example.com,Ann,active,"old blog, VIP"`, "They signed up on my old blog")
	hasNot(t, "export", out, "sly@")
	has(t, "formula guard", d.get("/subscribers.csv"), "'=cmd@example.com,'=1+1")

	// A post for the group reaches only the group.
	at, base := d.write("title", "For Ann", "body", "Hi.")
	group := "group:" + d.text(`SELECT id::text FROM newsletter_segments`)
	has(t, "reach", d.get(at+"/email?audience="+group), "Reaches 1 confirmed reader")
	d.post(at+"/email", "do", "send", "how", "only", "audience", group, "base", base, "sure", "1")
	d.eventually("queued", func() bool { return d.number(`SELECT count(*) FROM newsletter_deliveries`) == 1 })
	one(t, d.mail(), "ann@example.com")
	has(t, "report", d.get(at+"/email"), "Anns")

	// One subscriber: labels, and out of the newsletter.
	ann := "/subscribers/" + d.text(`SELECT id::text FROM newsletter_subscribers WHERE email='ann@example.com'`)
	has(t, "person", d.get(ann), "They signed up on my old blog", "1 posts")
	d.post(ann, "name", "Ann B", "label", vip)
	if got := d.text(`SELECT name||' '||status FROM newsletter_subscribers WHERE email='ann@example.com'`); got != "Ann B unsubscribed" {
		t.Errorf("person: %s", got)
	}
	d.post("/subscribers/mark", "filter", "q=form", "give", vip, "do", "take")
	if n := d.number(`SELECT count(*) FROM newsletter_labelled l JOIN newsletter_subscribers s ON s.id=l.subscriber_id WHERE s.email='form@example.com'`); n != 0 {
		t.Error("label not taken")
	}
}

func TestAutomationsAndAlerts(t *testing.T) {
	d := newPostbox(t)
	d.joins("before@example.com")
	d.mail()
	_, _, welcome := d.post("/automations", "do", "welcome")
	has(t, "automation", d.get(welcome), "Welcome to Blog", "Off")
	d.post("/subscribers/labels", "name", "Fan", "do", "save")
	fan := d.text(`SELECT id::text FROM newsletter_labels`)
	d.post(welcome+"/steps", "days", "2", "hours", "0", "does", "email", "subject", "Two days in", "body", "Still here, {name}? [Read](https://example.com/x)")
	d.post(welcome+"/steps", "does", "label", "label", fan)
	_, _, second := d.post("/automations", "name", "Fans", "starts", "label", "label", fan)
	if code, _, _ := d.post(second+"/switch", "do", "on"); code != 422 {
		t.Errorf("on without steps: %d", code)
	}
	d.post(second+"/steps", "does", "email", "subject", "For fans", "body", "Thanks.")
	first := d.text(`SELECT id FROM newsletter_steps WHERE subject LIKE 'Welcome%'`)
	has(t, "step preview", d.get(welcome+"/steps/"+first+"/view"), "Hi Ada,")
	d.post(welcome+"/steps", "step", first, "does", "email", "subject", "Welcome!", "body", "Hi {name, \"there\"}.", "do", "test")
	if m := one(t, d.mail(), "owner@example.com"); m.Subject != "Test: Welcome!" {
		t.Errorf("test: %+v", m)
	}
	d.joins("off@example.com")
	if n := len(d.mail()); n != 0 {
		t.Errorf("off, but %d sent", n)
	}
	d.post(welcome+"/switch", "do", "on")
	d.post(second+"/switch", "do", "on")
	if n := len(d.mail()); n != 0 {
		t.Errorf("sent to %d who were here before", n)
	}

	// Only who comes now gets it; an import does not count as coming.
	d.exec(`INSERT INTO newsletter_subscribers (workspace_id, email, status, token, confirm_due, confirmed_at, imported) VALUES ($1,'imp@example.com','active','imp',false,now(),true)`, ws)
	tok := d.joins("new@example.com")
	m := one(t, d.mail(), "new@example.com")
	if m.Subject != "Welcome!" || !strings.Contains(m.HTML, "Hi there.") || m.Unsubscribe == "" {
		t.Errorf("welcome: %+v", m)
	}
	if n := len(d.mail()); n != 0 {
		t.Errorf("the second email did not wait: %d", n)
	}
	due := func() { d.exec(`UPDATE newsletter_runs SET next_at=now() WHERE state='waiting'`) }
	due()
	if m = one(t, d.mail(), "new@example.com"); m.Subject != "Two days in" || !strings.Contains(m.HTML, "/l/") {
		t.Errorf("second: %+v", m)
	}
	due()
	got := d.mail() // gives the label
	got = append(got, d.mail()...)
	if m = one(t, got, "new@example.com"); m.Subject != "For fans" {
		t.Errorf("label starts the other: %+v", m)
	}
	has(t, "figures", d.get(welcome), "1 started, 0 on the way, 1 finished")

	// Unsubscribing stops the rest.
	quit := d.joins("quit@example.com")
	one(t, d.mail(), "quit@example.com")
	d.ask(http.MethodPost, "/unsubscribe", url.Values{"token": {quit}}, "203.0.113.2", phone)
	due()
	if n := len(d.mail()); n != 0 {
		t.Errorf("%d after unsubscribing", n)
	}
	_ = tok

	// Alerts: one email for everything new.
	if n := d.number(`SELECT count(*) FROM newsletter_settings WHERE sign_ups_told IS NOT NULL`); n != 0 {
		t.Error("alerts are on by themselves")
	}
	d.post(welcome+"/switch", "do", "off")
	d.post("/newsletters/settings", "alert_to", "owner@example.com", "comments", "1", "sign_ups", "1")
	d.exec(`UPDATE newsletter_settings SET sign_ups_told=now()-interval '1 minute'`)
	d.exec(`UPDATE newsletter_subscribers SET confirmed_at=now()-interval '1 hour'`)
	d.joins("a1@example.com")
	d.joins("a2@example.com")
	d.exec(`UPDATE newsletter_subscribers SET confirmed_at=now()-interval '10 seconds' WHERE email LIKE 'a_@example.com'`)
	if m = one(t, d.mail(), "owner@example.com"); m.Subject != "Blog: 2 new subscribers" {
		t.Errorf("alert: %+v", m)
	}
	if strings.Contains(m.Text, "a1@") {
		t.Error("addresses in the alert")
	}
	if n := len(d.mail()); n != 0 {
		t.Errorf("alerted again: %d", n)
	}
}
