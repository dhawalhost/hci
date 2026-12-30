package newsletter_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	ws   = "01J00000000000000000000A01"
	dest = "01J00000000000000000000D01"
	post = "01J00000000000000000000P01"
)

type box struct {
	got  []newsletter.Message
	fail bool
}

func (b *box) Send(_ context.Context, m newsletter.Message) error {
	if b.fail {
		return errors.New("down")
	}
	b.got = append(b.got, m)
	return nil
}

// Sign up on the public blog, confirm, get a post once, unsubscribe.
func TestSignUpConfirmSendUnsubscribe(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO destinations (id, workspace_id, kind, account_id, config_ref, capabilities, created_at)
		VALUES ($1,$2,'owned_blog','main','','{}',now())`, dest, ws)
	exec(`INSERT INTO owned_blog_posts (id, workspace_id, destination_id, slug, title, html, html_sha256, document, version, created_at, updated_at)
		VALUES ($1,$2,$3,'hello','Héllo','<p>body text</p><img src="/media/a.png">','x','{"metadata":{}}',1,now(),now())`, post, ws, dest)

	// The public blog runs as its own role, as in production.
	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_blog`)
		return err
	}
	public, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(public.Close)
	for _, sql := range []string{`SELECT email FROM newsletter_subscribers`, `UPDATE newsletter_subscribers SET status='active'`} {
		if _, err := public.Exec(ctx, sql); err == nil {
			t.Errorf("public role allowed: %s", sql)
		}
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := blog.PostgresStore{Pool: public, WorkspaceID: ws}
	h, err := blog.NewHandler(blog.Site{BaseURL: "https://blog.test", Title: "T", Author: "A", Subscriptions: store}, store, quiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, form url.Values) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	list := newsletter.List{Pool: db.Runtime.Pool}
	mailbox := &box{}
	sender := &newsletter.Sender{Pool: db.Runtime.Pool, Mail: mailbox, BlogBaseURL: "https://blog.test", Title: "T", Log: quiet}
	run := func() {
		t.Helper()
		if err := sender.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}

	if code, _ := do("POST", "/subscribe", url.Values{"email": {"not an address"}}); code != 400 {
		t.Fatalf("bad address: %d", code)
	}
	do("POST", "/subscribe", url.Values{"email": {"bot@example.com"}, "website": {"spam"}})
	// Asking twice sends one confirmation.
	for range 2 {
		if code, page := do("POST", "/subscribe", url.Values{"email": {"Reader@Example.com"}}); code != 200 || !strings.Contains(page, "Check your inbox") {
			t.Fatalf("subscribe: %d %s", code, page)
		}
	}
	mailbox.fail = true
	run() // a mail outage is retried
	mailbox.fail = false
	run()
	run()
	if len(mailbox.got) != 1 || mailbox.got[0].To != "reader@example.com" {
		t.Fatalf("confirmations: %+v", mailbox.got)
	}
	token := regexp.MustCompile(`token=([A-Z0-9]+)`).FindStringSubmatch(mailbox.got[0].Text)[1]

	// Unconfirmed addresses get no posts.
	if _, err := list.Queue(ctx, ws, newsletter.Mailing{Post: post, By: "owner"}); !errors.Is(err, newsletter.ErrNoSubscribers) {
		t.Fatalf("queue without confirmed: %v", err)
	}
	// Opening the link changes nothing; pressing the button does.
	do("GET", "/confirm?token="+token, nil)
	if n, _ := list.Active(ctx, ws); n != 0 {
		t.Fatal("opening the link confirmed")
	}
	if code, _ := do("POST", "/confirm", url.Values{"token": {token}}); code != 200 {
		t.Fatalf("confirm: %d", code)
	}
	if code, _ := do("POST", "/confirm", url.Values{"token": {"nope"}}); code != 404 {
		t.Fatalf("unknown token: %d", code)
	}
	if n, err := list.Queue(ctx, ws, newsletter.Mailing{Post: post, By: "owner"}); err != nil || n != 1 {
		t.Fatalf("queue: %d %v", n, err)
	}
	if _, err := list.Queue(ctx, ws, newsletter.Mailing{Post: post, By: "owner"}); !errors.Is(err, newsletter.ErrAlreadySent) {
		t.Fatalf("second send: %v", err)
	}
	run()
	run()
	if len(mailbox.got) != 2 {
		t.Fatalf("post sent %d times", len(mailbox.got)-1)
	}
	m := mailbox.got[1]
	if m.Subject != "Héllo" || strings.Contains(m.HTML, "/media/a.png") || !strings.Contains(m.HTML, "Read it on the blog</a>") && !strings.Contains(m.HTML, "Continue reading</a>") || !strings.Contains(m.Unsubscribe, token) {
		t.Fatalf("post mail: %+v", m)
	}
	if i, found, err := list.Issue(ctx, ws, post, ""); err != nil || !found || i.Sent != 1 {
		t.Fatalf("issue: %+v %v %v", i, found, err)
	}
	// The mail program's own button posts to the address with the token in it.
	if code, _ := do("POST", "/unsubscribe?token="+token, url.Values{"List-Unsubscribe": {"One-Click"}}); code != 200 {
		t.Fatalf("unsubscribe: %d", code)
	}
	if n, _ := list.Active(ctx, ws); n != 0 {
		t.Fatal("still subscribed")
	}
	if code, page := do("GET", "/search?q=BODY+text", nil); code != 200 || !strings.Contains(page, `href="/posts/hello"`) {
		t.Fatalf("search: %d %s", code, page)
	}
	if _, page := do("GET", "/search?q=%3Cscript%3E", nil); strings.Contains(page, "<script>") || !strings.Contains(page, "Nothing matches") {
		t.Fatalf("search escaping: %s", page)
	}
}

// The mail leaves over SMTP with the headers mail programs expect.
func TestSMTP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r, all, data := bufio.NewReader(c), strings.Builder{}, false
		say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
		say("220 test")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			all.WriteString(line)
			switch {
			case data && line == ".\r\n":
				data = false
				say("250 ok")
			case data:
			case strings.HasPrefix(line, "DATA"):
				data = true
				say("354 go")
			case strings.HasPrefix(line, "QUIT"):
				say("221 bye")
				got <- all.String()
				return
			default:
				say("250 ok")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	s := newsletter.SMTP{Host: host, Port: port, From: mail.Address{Name: "Blog", Address: "posts@example.com"}}
	if err := s.Send(context.Background(), newsletter.Message{To: "r@example.com", Subject: "Hi\r\nBcc: x@evil.test",
		Text: "plain", HTML: "<p>rich</p>", Unsubscribe: "https://blog.test/unsubscribe?token=T"}); err != nil {
		t.Fatal(err)
	}
	raw := <-got
	for _, want := range []string{"RCPT TO:<r@example.com>", "Subject: Hi Bcc: x@evil.test", "List-Unsubscribe: <https://blog.test/unsubscribe?token=T>",
		"List-Unsubscribe-Post: List-Unsubscribe=One-Click", "text/plain", "text/html"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing %q in:\n%s", want, raw)
		}
	}
	if strings.Contains(raw, "\r\nBcc:") {
		t.Error("header injected")
	}
}
