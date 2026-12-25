package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/admin"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/pluginstub"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/schedule"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/social"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

// TestE2EServer is not a test of its own: it serves the real editor, worker and
// blog over a throwaway database, with a stand-in sign-in provider, for the
// Playwright tests in e2e/. It runs until interrupted.
func TestE2EServer(t *testing.T) {
	blogAddr, adminAddr := os.Getenv("HCI_E2E_BLOG_ADDR"), os.Getenv("HCI_E2E_ADMIN_ADDR")
	if blogAddr == "" || adminAddr == "" {
		t.Skip("run by the Playwright tests in e2e/")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	ids := identity.NewSystemGenerator()
	wsID := identity.MustParse(ws)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	blogURL, adminURL := "http://"+blogAddr, "http://"+adminAddr

	// Publication dates are fixed, so screenshots do not change from day to day.
	var published atomic.Int64
	published.Store(time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC).Unix())
	adapters := app.NewAdapters(db.Runtime, ids, func() time.Time { return time.Unix(published.Load(), 0).UTC() }, blogURL)
	pubs := app.NewPublishingService(db.Runtime, ids, time.Now, adapters)
	// A plugin the owner installs through the Plugins page, kept in memory.
	keys, err := secrets.NewStore(db.Runtime.Pool, strings.Repeat("e", 32))
	if err != nil {
		t.Fatal(err)
	}
	plugged := plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())
	directory := &plugins.Directory{Store: postgres.PluginStore{DB: db.Runtime}, Secrets: secrets.Combined{Stored: keys}, HTTP: plugged, Clock: time.Now}
	pubs.Dynamic = directory
	pluginSvc := &plugins.Service{UoW: db.Runtime, Store: postgres.PluginStore{DB: db.Runtime}, Audit: postgres.AuditRepo{}, Secrets: keys,
		HTTP: plugged, IDs: ids, Clock: time.Now}
	dest, err := pubs.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: wsID,
		Actor: publishing.Actor{Type: "system", ID: "e2e"}, Kind: "owned_blog", AccountID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	worker := app.NewPublishingWorker(db.Runtime, ids, time.Now, adapters, "e2e")
	worker.Dynamic = directory
	hookWake := wake.New()
	worker.Drained = hookWake.Kick
	fan := &plugins.Fanout{Store: postgres.DeliveryStore{DB: db.Runtime}, IDs: ids, Clock: time.Now}
	disp := &plugins.Dispatcher{Deliveries: postgres.DeliveryStore{DB: db.Runtime}, Plugins: postgres.PluginStore{DB: db.Runtime}, Secrets: secrets.Combined{Stored: keys},
		HTTP: plugged, Clock: time.Now, Log: quiet, Wake: hookWake.C(), Posts: postgres.Posts{Pool: db.Runtime.Pool}}
	hooked := make(chan struct{})
	go func() { defer close(hooked); disp.Run(ctx, time.Minute) }()
	defer func() { stop(); <-hooked }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx, 50*time.Millisecond, func(ctx context.Context, e publishing.OutboxEvent) error {
			return fan.Handle(ctx, plugins.Event{ID: e.ID, WorkspaceID: e.WorkspaceID, Type: e.EventType, AggregateID: e.AggregateID, Payload: e.Payload, At: e.CreatedAt})
		})
	}()
	defer func() { stop(); <-done }()

	timeWake := wake.New()
	runner := &schedule.Runner{Book: schedule.Book{Pool: db.Runtime.Pool}, Publishing: pubs, Newsletter: &newsletter.List{Pool: db.Runtime.Pool},
		Clock: time.Now, Log: quiet, Wake: timeWake.C()}
	timed := make(chan struct{})
	go func() { defer close(timed); runner.Run(ctx, time.Minute) }()
	defer func() { stop(); <-timed }()

	serve := func(addr string, h http.Handler) {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { _ = srv.Close() })
	}
	idp := newProvider(t)
	// The blog on the social web, and a friend: another blog, with an account of its own.
	friendURL := "http://" + os.Getenv("HCI_E2E_FRIEND_ADDR")
	account := func(id, base string) *social.Service {
		s := app.NewSocial(db.Runtime, secrets.Combined{Stored: keys}, base, quiet)(identity.MustParse(id))
		s.HTTP, s.PlainHTTP = plugged, true
		return s
	}
	const friendID = "01J00000000000000000000FR1"
	db.Workspace(t, friendID, "friend")
	people, friend := account(ws, blogURL), account(friendID, friendURL)
	if _, err := friend.Save(ctx, "maria", "A friend who answers.", true); err != nil {
		t.Fatal(err)
	}
	talked := make(chan struct{})
	go func() {
		defer close(talked)
		for ctx.Err() == nil {
			_, _ = people.Work(ctx), friend.Work(ctx)
			time.Sleep(200 * time.Millisecond)
		}
	}()
	defer func() { stop(); <-talked }()
	pictures, uploads := media.Store{Pool: db.Runtime.Pool, WorkspaceID: ws}, files.Store{Pool: db.Runtime.Pool, WorkspaceID: ws}
	editor, err := admin.NewHandler(ctx, admin.Config{BaseURL: adminURL, Issuer: idp.URL, ClientID: "client", ClientSecret: "secret",
		AllowedEmails: []string{"owner@example.com"}, SessionKey: strings.Repeat("k", 32), WorkspaceID: wsID},
		admin.Services{Content: app.NewContentService(db.Runtime, ids, time.Now), Publishing: pubs,
			Posts: admin.PostList{Pool: db.Runtime.Pool}, Media: &pictures, Files: &uploads,
			Data: admin.Queries{Pool: db.Runtime.Pool}, BlogURL: blogURL, BlogTitle: "Dhawal Host", Newsletter: &newsletter.List{Pool: db.Runtime.Pool}, Plugins: pluginSvc, Social: people, Wake: timeWake.Kick}, quiet, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	serve(adminAddr, editor)
	if addr := os.Getenv("HCI_E2E_PLUGIN_ADDR"); addr != "" {
		// The signing secret is shown once on the page; the test hands it to the stub here.
		stub := pluginstub.New("", time.Now)
		mux := http.NewServeMux()
		mux.HandleFunc("POST /_secret", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 256))
			stub.SetSecret(strings.TrimSpace(string(b)))
			w.WriteHeader(http.StatusNoContent)
		})
		mux.Handle("/", stub)
		serve(addr, mux)
	}

	// Posts are written and published the way the owner does it.
	jar, _ := cookiejar.New(nil)
	owner := browser{t, adminURL, &http.Client{Jar: jar}}
	owner.do("GET", "/login", nil, "")
	// Two posts carry a cover picture, so those layouts are checked too.
	covers := map[string]string{}
	for i, name := range []string{"leases-not-locks", "small-services"} {
		covers[name], err = pictures.Save(ctx, hills(t, i))
		if err != nil {
			t.Fatal(err)
		}
	}
	// Oldest first: the last one is the newest post on the home page.
	for i, name := range []string{"publishing-twice", "short-note", "restore-test", "leases-not-locks", "markdown-as-source", "small-services"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "e2e", "fixtures", name+".md"))
		if err != nil {
			t.Fatal(err)
		}
		p, err := content.ParseMarkdown(raw, content.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(strings.TrimPrefix(string(raw), "---\n"), "\n---\n")
		_, page, _ := owner.do("GET", "/new", nil, "")
		m := p.Document.Metadata
		_, page, at := owner.do("POST", "/new", url.Values{"csrf": {field(t, page, "csrf")}, "nonce": {field(t, page, "nonce")}, "do": {"save"},
			"title": {m.Title}, "slug": {m.Slug}, "description": {m.Description}, "tags": {strings.Join(m.Tags, ", ")},
			"body": {strings.TrimLeft(body, "\n")}, "cover": {covers[name]}}, adminURL)
		published.Store(time.Date(2026, 1, 5+7*i, 9, 0, 0, 0, time.UTC).Unix())
		owner.do("POST", at.Path+"/publish", url.Values{"csrf": {field(t, page, "csrf")}, "nonce": {field(t, page, "nonce")},
			"base": {field(t, page, "base")}, "destination": {dest.ID.String()}, "do": {"publish"}}, adminURL)
		wait := time.Now().Add(20 * time.Second)
		for {
			var n int
			if err := db.Owner.QueryRow(ctx, `SELECT count(*) FROM owned_blog_posts`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == i+1 {
				break
			}
			if time.Now().After(wait) {
				t.Fatalf("%s was not published", name)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	published.Store(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC).Unix())

	// One draft is waiting for the owner's approval, as an assistant would leave it.
	_, page, _ := owner.do("GET", "/new", nil, "")
	_, page, at := owner.do("POST", "/new", url.Values{"csrf": {field(t, page, "csrf")}, "nonce": {field(t, page, "nonce")}, "do": {"save"},
		"title": {"Drafted by an assistant"}, "slug": {"assistant-draft"}, "body": {"A draft waiting for a person to read it."}}, adminURL)
	_, err = pubs.RequestPublication(ctx, publishing.RequestCommand{WorkspaceID: wsID, Actor: publishing.Actor{Type: publishing.ActorAgent, ID: "assistant"},
		AssetID: identity.MustParse(strings.TrimPrefix(at.Path, "/posts/")), RevisionID: identity.MustParse(field(t, page, "base")),
		DestinationID: dest.ID, Note: "Facts: checked against the code. Tone: plain."})
	if err != nil {
		t.Fatal(err)
	}

	// And one the owner is still writing.
	_, page, _ = owner.do("GET", "/new", nil, "")
	owner.do("POST", "/new", url.Values{"csrf": {field(t, page, "csrf")}, "nonce": {field(t, page, "nonce")}, "do": {"save"},
		"title": {"What a backup is for"}, "slug": {"backup-is-for"}, "body": {"Nobody wants a backup. They want the thing back, on the day it is gone, in less time than it takes to lose patience.\n\nSo the measure is not whether the job ran. It is how long the restore takes, and whether anyone has tried it since the schema last changed."}}, adminURL)

	// Mail goes to a mailbox the tests can read, instead of a mail server.
	box := &mailbox{}
	server := &switched{Mailer: box}
	sender := &newsletter.Sender{Pool: db.Runtime.Pool, Mail: newsletter.Watched{Mailer: server, Pool: db.Runtime.Pool, Log: quiet}, BlogBaseURL: blogURL, Title: "Dhawal Host", Log: quiet}
	sent := make(chan struct{})
	go func() { defer close(sent); sender.Run(ctx, 100*time.Millisecond) }()
	defer func() { stop(); <-sent }()
	aside := http.NewServeMux()
	aside.Handle("/", box)
	// The mail server refuses the key until it is told to stop.
	aside.HandleFunc("POST /mail/{does}", func(_ http.ResponseWriter, r *http.Request) { server.refuses.Store(r.PathValue("does") == "refuse") })
	// Says who signs in next. Without an address it is the owner again.
	aside.HandleFunc("POST /as", func(_ http.ResponseWriter, r *http.Request) {
		idp.claims = nil
		if email := r.URL.Query().Get("email"); email != "" {
			idp.claims = map[string]any{"sub": email, "email": email}
		}
	})
	// The friend does what the tests ask: follow the blog, write a note, or like and answer the newest thing it said.
	aside.HandleFunc("POST /friend/{do}", func(w http.ResponseWriter, r *http.Request) {
		err := func() error {
			switch r.PathValue("do") {
			case "follow":
				p, err := friend.Find(r.Context(), r.URL.Query().Get("who"))
				if err != nil {
					return err
				}
				return friend.Follow(r.Context(), p.ID)
			case "write":
				return friend.Write(r.Context(), r.URL.Query().Get("text"), 0)
			}
			feed, err := friend.Feed(r.Context(), time.Time{})
			if err != nil {
				return err
			}
			if len(feed) == 0 {
				return social.ErrNoItem
			}
			return errors.Join(friend.Like(r.Context(), feed[0].ID, true), friend.Write(r.Context(), r.URL.Query().Get("text"), feed[0].ID))
		}()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
		}
	})
	serve(os.Getenv("HCI_E2E_MAIL_ADDR"), aside)
	// Fixed days in the past, so the Readers page looks the same on every run.
	for _, sql := range []string{
		`INSERT INTO visit_days (workspace_id, day) SELECT $1, d::date FROM generate_series('2026-02-01'::date, '2026-03-02', interval '1 day') d`,
		`INSERT INTO visits (workspace_id, day, visitor, path, source, country, device, views, first_at, last_at)
		 SELECT $1, d::date, decode(md5(n::text), 'hex'),
			(ARRAY['/posts/small-services','/','/posts/leases-not-locks','/topics/go'])[1 + n % 4],
			(ARRAY['google','','Hacker News','newsletter','dev.to'])[1 + (n/2) % 5],
			(ARRAY['IN','US','DE','IN',''])[1 + (n/3) % 5], (ARRAY['computer','phone','computer','tablet'])[1 + (n/5) % 4], 1 + n % 3, d, d
		 FROM generate_series('2026-02-01'::date, '2026-03-02', interval '1 day') WITH ORDINALITY g(d, i),
			generate_series(1, (6 + i + 9 * abs(sin(i::float8)) + CASE WHEN i = 19 THEN 40 ELSE 0 END)::int) n`,
	} {
		if _, err := db.Owner.Exec(ctx, sql, ws); err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{
		`INSERT INTO newsletter_subscribers (workspace_id, email, name, status, token, confirm_due, confirmed_at)
			VALUES ($1,'first.reader@example.com','Asha','active','seeded',false,now())`,
		`INSERT INTO newsletters (workspace_id, name, about, design) VALUES ($1,'Short links','Five things worth reading, on Fridays','{"font":"sans","accent":"#1d5c43"}')`,
		`INSERT INTO newsletter_labels (workspace_id, name, by_form) VALUES ($1,'Came to the talk',true)`,
		`INSERT INTO newsletter_labelled (label_id, subscriber_id) SELECT b.id, s.id FROM newsletter_labels b, newsletter_subscribers s WHERE b.workspace_id=$1`,
		`INSERT INTO newsletter_automations (workspace_id, name, starts, label_id) SELECT $1, 'After the talk', 'label', id FROM newsletter_labels`,
		`INSERT INTO newsletter_steps (id, automation_id, position, wait_hours, does, subject, body)
			SELECT '01J0000000000000000000ST01', id, 1, 0, 'email', 'The slides from the talk', 'Hi {name, "there"},' || chr(10) || chr(10) || 'Here are [the slides](https://example.com/slides.pdf).' FROM newsletter_automations WHERE workspace_id=$1`,
	} {
		if _, err := db.Owner.Exec(ctx, sql, ws); err != nil {
			t.Fatal(err)
		}
	}
	// The public blog runs as its own database role, as in production.
	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_blog`)
		return err
	}
	asReader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(asReader.Close)
	store := blog.PostgresStore{Pool: asReader, WorkspaceID: ws}

	// The blog opens last, so the tests start only when the posts are there.
	public, err := blog.NewHandler(blog.Site{BaseURL: blogURL, Title: "Dhawal Host", Tagline: "Notes on building and running software.",
		Author: "Dhawal", About: "I build software and run it. These are the notes I wish I had had.", Media: pictures, Files: uploads, Subscriptions: store},
		store, quiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := blog.NewHandler(blog.Site{BaseURL: friendURL, Title: "Maria’s notes", Author: "Maria"}, blog.PostgresStore{Pool: asReader, WorkspaceID: friendID}, quiet, nil)
	if err != nil {
		t.Fatal(err)
	}
	serve(os.Getenv("HCI_E2E_FRIEND_ADDR"), other)
	serve(blogAddr, public)
	<-ctx.Done()
}

// hills draws a quiet landscape, standing in for a writer's photograph.
func hills(t *testing.T, seed int) []byte {
	const w, h = 1600, 900
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	layers := []color.RGBA{{150, 172, 190, 255}, {104, 131, 140, 255}, {62, 90, 92, 255}, {36, 54, 56, 255}}
	for x := range w {
		for y := range h {
			c := color.RGBA{uint8(205 + 35*y/h), uint8(213 + 15*y/h), uint8(222 - 20*y/h), 255}
			for i, l := range layers {
				top := float64(h)*(0.45+0.13*float64(i)) + 70*math.Sin(float64(x)/float64(190+40*i)+float64(2*i+3*seed))
				if float64(y) > top {
					c = l
				}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

type switched struct {
	newsletter.Mailer
	refuses atomic.Bool
}

func (s *switched) Send(ctx context.Context, m newsletter.Message) error {
	if s.refuses.Load() {
		return &newsletter.SendError{Kind: newsletter.Login, Said: "535 Authentication credentials invalid"}
	}
	return s.Mailer.Send(ctx, m)
}

type mailbox struct {
	mu  sync.Mutex
	got []newsletter.Message
}

func (m *mailbox) Send(_ context.Context, msg newsletter.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, msg)
	return nil
}

func (m *mailbox) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = json.NewEncoder(w).Encode(m.got)
}
