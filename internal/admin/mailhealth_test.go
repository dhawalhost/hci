package admin_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/newsletter"
)

// broken is a mail server that fails while err is set.
type broken struct {
	*outbox
	err error
}

func (b *broken) Send(ctx context.Context, m newsletter.Message) error {
	if b.err != nil {
		return b.err
	}
	return b.outbox.Send(ctx, m)
}

// The owner sees that email fails and why, and sends what is stuck once it works.
func TestEmailTrouble(t *testing.T) {
	p := newPostbox(t)
	server := &broken{outbox: p.outbox}
	p.sender.Mail = newsletter.Watched{Mailer: server, Pool: p.db.Runtime.Pool, Log: p.sender.Log}
	at, base := p.write("title", "Letter", "body", "Hello.")
	p.publish(at, base)
	p.joins("reader@example.com")
	p.post("/subscribers/retry") // nothing is stuck, so this is a test
	p.mail()
	const down, some = "Emails are not going out", "Some emails did not go out"
	if page := p.get("/subscribers"); strings.Contains(page, down) || strings.Contains(page, some) {
		t.Fatal("trouble while all is well")
	}
	again := func() {
		p.exec(`UPDATE newsletter_deliveries SET next_at=now()`)
		p.mail()
	}

	// The key stops working: one confirmation and one copy of a post get stuck.
	server.err = &newsletter.SendError{Kind: newsletter.Login, Said: "535 key invalid"}
	p.ask("POST", "/subscribe", url.Values{"email": {"new@example.com"}}, "198.51.100.77", laptop)
	p.exec(`INSERT INTO newsletter_issues (workspace_id, post_id, created_by) SELECT workspace_id, id, 'test' FROM owned_blog_posts`)
	p.exec(`INSERT INTO newsletter_deliveries (workspace_id, post_id, subscriber_id) SELECT b.workspace_id, b.id, s.id FROM owned_blog_posts b, newsletter_subscribers s WHERE s.status='active'`)
	for range 4 { // more than it is tried
		again()
	}
	page := p.get("/subscribers")
	for _, want := range []string{down, "refused the key or password", "535 key invalid", "1 person signed up", "1 copy of a post is", "Send them again", "An email last went out"} {
		if !strings.Contains(page, want) {
			t.Errorf("subscribers page lacks %q", want)
		}
	}
	if home := p.get("/"); !strings.Contains(home, "are not going out") {
		t.Error("the Posts page says nothing")
	}

	// It works again: what was given up on is still offered, and goes out once.
	server.err = nil
	p.exec(`UPDATE mail_health SET failing_since=NULL`)
	if page = p.get("/subscribers"); !strings.Contains(page, some) || strings.Contains(page, down) {
		t.Error("what is stuck is forgotten")
	}
	p.post("/subscribers/retry")
	if sent := p.mail(); len(sent) != 2 {
		t.Fatalf("sent %d, want 2", len(sent))
	}
	if sent := p.mail(); len(sent) != 0 {
		t.Fatalf("sent %d twice", len(sent))
	}
	if page = p.get("/subscribers"); strings.Contains(page, some) || strings.Contains(page, down) {
		t.Error("trouble after it was solved")
	}

	// Nothing is stuck but the server is down: the button sends a test to the owner.
	server.err = errors.New("something else")
	p.exec(`UPDATE mail_health SET failing_since=now(), failed_at=now(), kind='reach'`)
	if page = p.get("/subscribers"); !strings.Contains(page, "Send me a test") {
		t.Error("no test offered")
	}
	server.err = nil
	p.post("/subscribers/retry")
	if sent := p.mail(); len(sent) != 1 || !strings.Contains(sent[0].Subject, "email works") {
		t.Fatalf("test: %+v", sent)
	}

	// An address that does not exist says nothing about the server.
	server.err = &newsletter.SendError{Kind: newsletter.Reader, Said: "550 no such mailbox"}
	p.ask("POST", "/subscribe", url.Values{"email": {"typo@example.com"}}, "198.51.100.78", laptop)
	for range 4 {
		again()
	}
	if page = p.get("/subscribers"); strings.Contains(page, some) || strings.Contains(page, down) {
		t.Error("one bad address counts as trouble")
	}
}
