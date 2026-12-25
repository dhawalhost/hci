package newsletter

import (
	"context"
	"errors"
	"log/slog"
	"net/textproto"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Why an email did not go out.
const (
	Reach   = "reach"   // no connection, or it was lost
	Login   = "login"   // the key or password was refused
	From    = "sender"  // the address emails are sent from was refused
	Refused = "refused" // the server did not take the email
	Reader  = "reader"  // it is about this one address; others may be fine
)

// SendError says why an email did not go out, in words safe to log and show.
type SendError struct {
	Kind string
	Said string // the server's own words, without addresses
}

func (e *SendError) Error() string { return "mail " + e.Kind + ": " + e.Said }

var anAddress = regexp.MustCompile(`[^\s<>"'(),:;]+@[^\s<>"'(),:;]+`)

// failed explains an error of one stage. A server that says nothing went away.
func failed(kind string, err error) error {
	var answer *textproto.Error
	said := err.Error()
	if errors.As(err, &answer) {
		said = strconv.Itoa(answer.Code) + " " + answer.Msg
	} else {
		kind = Reach
	}
	return &SendError{Kind: kind, Said: cut(anAddress.ReplaceAllString(oneLine(said), "(address)"), 200)}
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// aboutReader reports whether an email failed because of who it was for.
func aboutReader(err error) bool {
	var e *SendError
	return errors.As(err, &e) && e.Kind == Reader
}

// Watched is a mail server that remembers whether it works, for the owner to see.
type Watched struct {
	Mailer
	Pool *pgxpool.Pool
	Log  *slog.Logger
}

// Send implements Mailer.
func (w Watched) Send(ctx context.Context, m Message) error {
	err := w.Mailer.Send(ctx, m)
	if err != nil && ctx.Err() != nil {
		return err // stopping, which says nothing about the server
	}
	var note error
	if err == nil {
		_, note = w.Pool.Exec(ctx, `UPDATE mail_health SET worked_at=now(), failing_since=NULL, failed_at=NULL, kind='', said=''`)
	} else {
		e := &SendError{Kind: Refused}
		if !errors.As(err, &e) {
			e.Said = "no reason given"
		}
		w.Log.WarnContext(ctx, "email not sent", "why", e.Kind, "said", e.Said)
		if e.Kind != Reader {
			_, note = w.Pool.Exec(ctx, `UPDATE mail_health SET failing_since=COALESCE(failing_since, now()), failed_at=now(), kind=$1, said=$2`, e.Kind, e.Said)
		}
	}
	if note != nil {
		w.Log.WarnContext(ctx, "mail health not kept", "err", note.Error())
	}
	return err // never the note's: a message that went out must not be sent again
}

// Health is whether email goes out, and what is stuck because it did not.
type Health struct {
	Worked, Since, Tried *time.Time // Since is nil when the last email went out
	Kind, Said           string
	SignUps, Posts       int // confirmations and copies of posts that wait
}

func (h Health) Down() bool { return h.Since != nil }
func (h Health) Stuck() int { return h.SignUps + h.Posts }

// Why is the reason in a sentence.
func (h Health) Why() string {
	switch h.Kind {
	case Login:
		return "The mail server refused the key or password."
	case From:
		return "The mail server refused the address emails are sent from."
	case Reach:
		return "The mail server could not be reached."
	}
	return "The mail server refused the email."
}

// Fix is what the owner can do about it.
func (h Health) Fix() string {
	switch h.Kind {
	case Login:
		return "Make a new key at your mail provider, save it on the server and restart the worker."
	case From:
		return "Check at your mail provider that the domain of that address is verified."
	case Reach:
		return "This often passes by itself. If it does not, check the server's name and port."
	}
	return "Your mail provider's own log may say more."
}

const (
	stuckSignUp = `workspace_id=$1 AND status='pending' AND (confirm_failed OR (confirm_due AND confirm_attempts > 0))`
	stuckPost   = `d.workspace_id=$1 AND (d.undelivered OR (d.state='queued' AND d.attempts > 0))
		AND EXISTS (SELECT 1 FROM newsletter_subscribers s WHERE s.id=d.subscriber_id AND s.status='active')`
)

// Health reads how email is doing.
func (l List) Health(ctx context.Context, ws string) (h Health, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT worked_at, failing_since, failed_at, kind, said,
			(SELECT count(*) FROM newsletter_subscribers WHERE `+stuckSignUp+`), (SELECT count(*) FROM newsletter_deliveries d WHERE `+stuckPost+`)
		FROM mail_health`, ws).Scan(&h.Worked, &h.Since, &h.Tried, &h.Kind, &h.Said, &h.SignUps, &h.Posts)
	return h, err
}

// Retry queues what is stuck again and says how many emails that is.
func (l List) Retry(ctx context.Context, ws string) (n int, err error) {
	err = l.Pool.QueryRow(ctx, `WITH a AS (UPDATE newsletter_subscribers SET confirm_due=true, confirm_attempts=0, confirm_failed=false WHERE `+stuckSignUp+` RETURNING 1),
		b AS (UPDATE newsletter_deliveries d SET state='queued', attempts=0, next_at=now(), undelivered=false WHERE `+stuckPost+` RETURNING 1)
		SELECT (SELECT count(*) FROM a) + (SELECT count(*) FROM b)`, ws).Scan(&n)
	return n, err
}
