package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/dhawalhost/hci/internal/newsletter"
)

const (
	laptop = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/143.0 Safari/537.36"
	phone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 Safari/604.1"
)

// visit opens a page of the blog as somebody at an address and returns the answer.
func (d *desk) visit(path, ip, ua string, headers ...string) *http.Response {
	d.t.Helper()
	return d.ask(http.MethodGet, path, nil, ip, ua, headers...)
}

func (d *desk) ask(method, path string, form url.Values, ip, ua string, headers ...string) *http.Response {
	d.t.Helper()
	req, err := http.NewRequest(method, d.site+path, strings.NewReader(form.Encode()))
	if err != nil {
		d.t.Fatal(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("CF-Connecting-IP", ip)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := d.blog.c.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res
}

func (d *desk) number(sql string, args ...any) (n int) {
	d.t.Helper()
	if err := d.db.Owner.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n
}

type outbox struct {
	mu   sync.Mutex
	sent []newsletter.Message
}

func (o *outbox) Send(_ context.Context, m newsletter.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent = append(o.sent, m)
	return nil
}

func TestReaders(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	at, base := d.write("title", "Counted", "body", "See [the site](https://example.com/a?b=1&c=2), [more](/archive) and [mail](mailto:x@example.com).")
	d.publish(at, base)
	views := func() int { return d.number(`SELECT COALESCE(sum(views),0) FROM visits`) }

	d.visit("/posts/counted", "203.0.113.1", laptop, "Referer", "https://www.google.co.in/", "CF-IPCountry", "IN")
	d.eventually("first view", func() bool { return views() == 1 })
	d.visit("/posts/counted", "203.0.113.1", laptop, "CF-IPCountry", "IN")
	d.visit("/", "203.0.113.1", laptop, "Referer", d.site+"/posts/counted", "CF-IPCountry", "IN")
	d.visit("/posts/counted?ref=Mastodon", "203.0.113.2", phone, "CF-IPCountry", "XX")
	d.eventually("four views", func() bool { return views() == 4 })
	// None of these is somebody opening a page.
	d.visit("/posts/counted", "203.0.113.3", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)")
	d.visit("/posts/counted", "203.0.113.3", "curl/8.0")
	d.visit("/posts/counted", "203.0.113.3", laptop, "Sec-Purpose", "prefetch")
	d.visit("/posts/counted", "203.0.113.3", laptop, "Sec-Fetch-Dest", "image")
	d.visit("/posts/none", "203.0.113.3", laptop)
	d.visit("/feed.xml", "203.0.113.3", laptop)
	d.visit("/?theme=journal", "203.0.113.3", laptop)
	_, _, _ = d.post(at + "/share")

	// Sign up from the post; the credit goes to the post and to the place they came from.
	d.ask(http.MethodPost, "/subscribe", url.Values{"email": {"reader@example.com"}}, "203.0.113.2", phone, "Referer", d.site+"/posts/counted")
	d.ask(http.MethodPost, "/subscribe", url.Values{"email": {"second@example.com"}}, "203.0.113.1", laptop, "Referer", d.site+"/subscribe")
	if n := d.number(`SELECT count(*) FROM newsletter_subscribers WHERE (email, joined_path, joined_source) IN
		(('reader@example.com','/posts/counted','mastodon'),('second@example.com','/posts/counted','google'))`); n != 2 {
		t.Errorf("credited sign-ups: %d", n)
	}
	for _, email := range []string{"reader@example.com", "second@example.com"} {
		var tok string
		if err := d.db.Owner.QueryRow(ctx, `SELECT token FROM newsletter_subscribers WHERE email=$1`, email).Scan(&tok); err != nil {
			t.Fatal(err)
		}
		d.ask(http.MethodPost, "/confirm", url.Values{"token": {tok}}, "203.0.113.1", laptop)
		if email[0] == 's' {
			d.ask(http.MethodPost, "/unsubscribe", url.Values{"token": {tok}}, "203.0.113.1", laptop)
		}
	}

	// The email's links lead through the blog, and only to where the post says.
	if code, page, _ := d.post(at+"/email", "do", "send", "sure", "1", "base", base); code != 200 {
		t.Fatalf("email: %d %s", code, page)
	}
	box := &outbox{}
	sender := &newsletter.Sender{Pool: d.db.Runtime.Pool, Mail: box, BlogBaseURL: d.site, Title: "Blog", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sender.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if len(box.sent) != 1 {
		t.Fatalf("sent %d", len(box.sent))
	}
	mail := box.sent[0]
	links := regexp.MustCompile(regexp.QuoteMeta(d.site)+`(/l/[a-z2-7]{16})"`).FindAllStringSubmatch(mail.HTML, -1)
	if len(links) != 3 || !strings.Contains(mail.HTML, `href="mailto:x@example.com"`) || strings.Contains(mail.Unsubscribe, "/l/") || !strings.Contains(mail.HTML, "/unsubscribe?letter=") {
		t.Fatalf("links: %v in %s", links, mail.HTML)
	}
	for i, want := range []string{"https://example.com/a?b=1&c=2", d.site + "/archive?ref=newsletter", d.site + "/posts/counted?ref=newsletter"} {
		if res := d.visit(links[i][1], "203.0.113.2", phone); res.StatusCode != 302 || res.Header.Get("Location") != want {
			t.Errorf("link %d: %d %s", i, res.StatusCode, res.Header.Get("Location"))
		}
	}
	d.visit(links[0][1], "203.0.113.2", phone)
	if res := d.visit(links[0][1], "203.0.113.9", "Mozilla/5.0 SafeLinksBot"); res.StatusCode != 302 {
		t.Errorf("a scanner is sent on too: %d", res.StatusCode)
	}
	if n := d.number(`SELECT count(*) FROM newsletter_clicks`); n != 3 {
		t.Errorf("clicks: %d", n)
	}
	if res := d.visit("/l/aaaaaaaaaaaaaaaa", "203.0.113.2", phone); res.StatusCode != 404 {
		t.Errorf("made-up link: %d", res.StatusCode)
	}

	get := func(path string) string {
		_, page, _ := d.me.do("GET", path, nil, "")
		return page
	}
	page := get("/readers")
	has(t, "readers", page, "<strong>2</strong> visitors", "4 page views", "2 reading now", ">Counted<", ">Home page<", ">Google<", ">mastodon<", ">India<", ">Phone<", ">Computer<",
		"<strong>1</strong> in all", "2 joined, 1 left", "100%", "https://example.com/a?b=1&amp;c=2", `class="line" d="M`)
	hasNot(t, "readers", page, "203.0.113", "reader@example.com", "ZgotmplZ", "NaN")
	page = get("/readers?days=7&source=google&path=" + url.QueryEscape("/posts/counted"))
	has(t, "narrowed", page, "<strong>1</strong> visitor", "2 page views", `href="/readers?days=7&amp;source=google"`)
	has(t, "country unknown", get("/readers?country=unknown"), "<strong>1</strong> visitor")
	has(t, "past", get("/readers?from=2020-01-01&to=2020-01-31"), "No visits in these days")
	has(t, "bad days", get("/readers?from=2020-02-01&to=2020-01-31"), "Choose a first and a last day")
	has(t, "too many days", get("/readers?from=1000-02-01&to=2020-01-31"), "at most two years")
	has(t, "odd input", get("/readers?days=9999999&device=%27%3B--&path=%22%3E%3Cb%3E"), "No visits in these days")
	has(t, "editor", get(at), `href="/readers?path=%2Fposts%2Fcounted"`)

	// The key goes with its day, and with it any way to know a reader again.
	if n := d.number(`SELECT octet_length(salt) FROM visit_days`); n != 32 {
		t.Errorf("key: %d bytes", n)
	}
	if _, err := d.db.Owner.Exec(ctx, `INSERT INTO visit_days VALUES ($1, current_date-9, '\x01', 1), ($1, current_date-800, '\x01', 1)`, ws); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`DELETE FROM newsletter_clicks`, `DELETE FROM visits`, `DELETE FROM visit_days WHERE day >= current_date-1`} {
		if _, err := d.db.Owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	d.number(`SELECT octet_length(blog_visit_key($1))`, ws)
	if n := d.number(`SELECT count(*) FROM visit_days WHERE day < current_date-1 AND salt IS NULL`); n != 1 {
		t.Errorf("old keys forgotten: %d", n)
	}
	if n := d.number(`SELECT count(*) FROM visit_days`); n != 2 {
		t.Errorf("days kept: %d", n)
	}
	// A flood stops at the day's limit.
	if _, err := d.db.Owner.Exec(ctx, `UPDATE visit_days SET pages=50000`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Owner.Exec(ctx, `SELECT blog_visit($1, decode(repeat('ab',16),'hex'), '/', '', '', 'phone')`, ws); err != nil {
		t.Fatal(err)
	}
	if n := views(); n != 0 {
		t.Errorf("counted past the limit: %d", n)
	}

	// Off means off: no key, no counting, no rewritten links.
	d.post("/readers/counting")
	has(t, "off", get("/readers"), "Counting is off.", "Start counting")
	if n := d.number(`SELECT count(*) FROM (SELECT blog_visit_key($1) k) x WHERE k IS NOT NULL`, ws); n != 0 {
		t.Error("a key was given while counting is off")
	}
	d.post("/readers/counting", "on", "1")
	has(t, "on again", get("/readers"), "Stop counting")

	// The blog's role may add to the figures and read none of them.
	tx, err := d.db.Owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE hci_blog`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"visits", "visit_days", "newsletter_links", "newsletter_clicks", "newsletter_subscribers", "newsletter_members",
		"newsletter_labelled", "newsletter_issues", "newsletter_settings", "newsletter_tests", "newsletter_steps", "newsletter_feedback"} {
		if _, err := tx.Exec(ctx, `SAVEPOINT s`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM `+table); err == nil {
			t.Errorf("hci_blog reads %s", table)
		}
		if _, err := tx.Exec(ctx, `ROLLBACK TO s`); err != nil {
			t.Fatal(err)
		}
	}
}
