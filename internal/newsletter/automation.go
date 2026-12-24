package newsletter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/identity"
)

// Automation is a row of emails that follows a sign-up, or a label, by itself.
type Automation struct {
	ID         int64
	Name       string
	Starts     string // "joined" or "label"
	Newsletter int64  // for "joined": only this newsletter's new readers; 0: anybody
	Label      int64
	Since      *time.Time // nil: off
	Steps      []Step

	Started, Going, Done, Left int
}

// Step waits, then sends an email or gives a label.
type Step struct {
	ID       string
	Position int
	Hours    int    // to wait after the step before
	Does     string // "email" or "label"
	Subject  string
	Body     string // Markdown
	Label    int64

	Sent, Failed, Clickers int
}

// Wait splits the hours into the days and hours the form shows.
func (s Step) Wait() (w struct{ Days, Hours int }) {
	w.Days, w.Hours = s.Hours/24, s.Hours%24
	return w
}

// Check reports the first thing wrong, in words for the owner.
func (s Step) Check() error {
	switch {
	case s.Hours < 0 || s.Hours > 365*24:
		return errors.New("the wait can be up to a year")
	case s.Does == "label" && s.Label == 0:
		return errors.New("choose the label to give")
	case s.Does == "email" && (strings.TrimSpace(s.Subject) == "" || utf8.RuneCountInString(s.Subject) > 300):
		return errors.New("the email needs a subject")
	case s.Does == "email" && (strings.TrimSpace(s.Body) == "" || len(s.Body) > 100_000):
		return errors.New("the email needs some text")
	case s.Does != "label" && s.Does != "email":
		return errors.New("choose what the step does")
	}
	return nil
}

// Letter is the email the step sends. All of it can use the reader's name.
func (s Step) Letter() Letter {
	html := ownedblog.RenderMailMarkdown(s.Body)
	html = strings.NewReplacer(ownedblog.MailStart, "", ownedblog.MailEnd, "").Replace(html)
	return Letter{Subject: s.Subject, HTML: ownedblog.MailStart + html + ownedblog.MailEnd}
}

// Automations lists them with their steps and figures.
func (l List) Automations(ctx context.Context, ws string) ([]Automation, error) {
	rows, err := l.Pool.Query(ctx, `SELECT a.id, a.name, a.starts, COALESCE(a.newsletter_id,0), COALESCE(a.label_id,0), a.on_since,
			COALESCE((SELECT json_agg(json_build_object('ID', t.id, 'Position', t.position, 'Hours', t.wait_hours, 'Does', t.does, 'Subject', t.subject, 'Body', t.body, 'Label', COALESCE(t.label_id,0),
				'Sent', (SELECT count(*) FROM newsletter_step_sends x WHERE x.step_id=t.id AND x.ok), 'Failed', (SELECT count(*) FROM newsletter_step_sends x WHERE x.step_id=t.id AND NOT x.ok),
				'Clickers', (SELECT count(DISTINCT (c.day, c.visitor)) FROM newsletter_links k JOIN newsletter_clicks c ON c.workspace_id=k.workspace_id AND c.code=k.code WHERE k.workspace_id=a.workspace_id AND k.post_id=t.id)
			) ORDER BY t.position) FROM newsletter_steps t WHERE t.automation_id=a.id), '[]'),
			(SELECT count(*) FROM newsletter_runs r WHERE r.automation_id=a.id), (SELECT count(*) FROM newsletter_runs r WHERE r.automation_id=a.id AND r.state IN ('waiting','sending')),
			(SELECT count(*) FROM newsletter_runs r WHERE r.automation_id=a.id AND r.state='done'), (SELECT count(*) FROM newsletter_runs r WHERE r.automation_id=a.id AND r.state='left')
		FROM newsletter_automations a WHERE a.workspace_id=$1 ORDER BY a.id`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (a Automation, err error) {
		var raw []byte
		if err = r.Scan(&a.ID, &a.Name, &a.Starts, &a.Newsletter, &a.Label, &a.Since, &raw, &a.Started, &a.Going, &a.Done, &a.Left); err == nil {
			err = json.Unmarshal(raw, &a.Steps)
		}
		return a, err
	})
}

// SaveAutomation changes one, or adds it, switched off, when its id is 0.
func (l List) SaveAutomation(ctx context.Context, ws string, a Automation) (int64, error) {
	a.Name = strings.Join(strings.Fields(a.Name), " ")
	if a.Name == "" || utf8.RuneCountInString(a.Name) > 80 {
		return 0, errors.New("newsletter: an automation needs a name of up to 80 characters")
	}
	if a.Starts == "label" && a.Label == 0 {
		return 0, errors.New("newsletter: choose the label that starts it")
	}
	if a.Starts != "label" {
		a.Starts, a.Label = "joined", 0
	} else {
		a.Newsletter = 0
	}
	// A label or newsletter of another workspace reads as none.
	const mine = `(SELECT id FROM newsletters WHERE workspace_id=$1 AND id=$4), (SELECT id FROM newsletter_labels WHERE workspace_id=$1 AND id=$5)`
	if a.ID == 0 {
		err := l.Pool.QueryRow(ctx, `INSERT INTO newsletter_automations (workspace_id, name, starts, newsletter_id, label_id) SELECT $1,$2,$3,`+mine+` RETURNING id`,
			ws, a.Name, a.Starts, a.Newsletter, a.Label).Scan(&a.ID)
		return a.ID, err
	}
	_, err := l.Pool.Exec(ctx, `UPDATE newsletter_automations SET name=$2, starts=$3, (newsletter_id, label_id) = (SELECT `+mine+`) WHERE workspace_id=$1 AND id=$6`,
		ws, a.Name, a.Starts, a.Newsletter, a.Label, a.ID)
	return a.ID, err
}

// Switch turns an automation on, from now, or off. Off, nobody new starts and
// those on their way wait where they are.
func (l List) Switch(ctx context.Context, ws string, id int64, on bool) error {
	if !on {
		_, err := l.Pool.Exec(ctx, `UPDATE newsletter_automations SET on_since=NULL WHERE workspace_id=$1 AND id=$2`, ws, id)
		return err
	}
	tag, err := l.Pool.Exec(ctx, `UPDATE newsletter_automations a SET on_since=COALESCE(on_since, now()) WHERE workspace_id=$1 AND id=$2
		AND EXISTS (SELECT 1 FROM newsletter_steps t WHERE t.automation_id=a.id)`, ws, id)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("newsletter: add a step before turning it on")
	}
	return err
}

func (l List) RemoveAutomation(ctx context.Context, ws string, id int64) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM newsletter_automations WHERE workspace_id=$1 AND id=$2`, ws, id)
	return err
}

var stepIDs = identity.NewSystemGenerator()

const maxSteps = 20

// SaveStep changes a step, or adds one at the end when its id is empty.
func (l List) SaveStep(ctx context.Context, ws string, automation int64, s Step) error {
	if s.Does == "label" {
		s.Subject, s.Body = "", ""
	} else {
		s.Label = 0
	}
	if err := s.Check(); err != nil {
		return fmt.Errorf("newsletter: %w", err)
	}
	return pgx.BeginFunc(ctx, l.Pool, func(tx pgx.Tx) error {
		var last, n int
		// The lock keeps two new steps from taking the same place.
		if err := tx.QueryRow(ctx, `SELECT id FROM newsletter_automations WHERE workspace_id=$1 AND id=$2 FOR UPDATE`, ws, automation).Scan(&automation); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(position),0), count(*) FROM newsletter_steps WHERE automation_id=$1`, automation).Scan(&last, &n); err != nil {
			return err
		}
		const label = `(SELECT id FROM newsletter_labels WHERE workspace_id=$1 AND id=$7)`
		if s.ID != "" {
			_, err := tx.Exec(ctx, `UPDATE newsletter_steps SET wait_hours=$3, does=$4, subject=$5, body=$6, label_id=`+label+` WHERE automation_id=$2 AND id=$8`,
				ws, automation, s.Hours, s.Does, s.Subject, s.Body, s.Label, s.ID)
			return err
		}
		if n >= maxSteps {
			return errors.New("newsletter: an automation can have 20 steps")
		}
		_, err := tx.Exec(ctx, `INSERT INTO newsletter_steps (id, automation_id, position, wait_hours, does, subject, body, label_id) VALUES ($8,$2,$9,$3,$4,$5,$6,`+label+`)`,
			ws, automation, s.Hours, s.Does, s.Subject, s.Body, s.Label, stepIDs.New().String(), last+1)
		return err
	})
}

func (l List) RemoveStep(ctx context.Context, ws string, automation int64, id string) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM newsletter_steps t USING newsletter_automations a WHERE t.automation_id=a.id AND a.workspace_id=$1 AND a.id=$2 AND t.id=$3`, ws, automation, id)
	return err
}

// automations starts runs for whoever joined or was labelled, then does the
// steps that are due. Like posts, an email is marked before it is sent.
func (s *Sender) automations(ctx context.Context) error {
	// Imported people did not just sign up, so they start nothing.
	if _, err := s.Pool.Exec(ctx, `INSERT INTO newsletter_runs (automation_id, subscriber_id, next_at)
		SELECT a.id, s.id, now() + make_interval(hours => t.wait_hours)
		FROM newsletter_automations a
		JOIN LATERAL (SELECT wait_hours FROM newsletter_steps WHERE automation_id=a.id ORDER BY position LIMIT 1) t ON true
		JOIN newsletter_subscribers s ON s.workspace_id=a.workspace_id AND s.status='active'
		WHERE a.on_since IS NOT NULL AND CASE WHEN a.starts='label'
			THEN EXISTS (SELECT 1 FROM newsletter_labelled x WHERE x.label_id=a.label_id AND x.subscriber_id=s.id AND NOT x.imported AND greatest(x.added_at, s.confirmed_at) >= a.on_since)
			ELSE (NOT s.imported AND s.confirmed_at >= a.on_since AND a.newsletter_id IS NULL)
				OR EXISTS (SELECT 1 FROM newsletter_members m WHERE m.newsletter_id=a.newsletter_id AND m.subscriber_id=s.id AND
					CASE WHEN s.imported THEN m.added_at > s.confirmed_at AND m.added_at >= a.on_since ELSE greatest(m.added_at, s.confirmed_at) >= a.on_since END) END
		ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	// Whoever unsubscribed drops out. A run left mid-send by a crash moves on:
	// its email may have gone.
	if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_runs r SET state='left' FROM newsletter_subscribers s WHERE s.id=r.subscriber_id AND r.state='waiting' AND s.status<>'active'`); err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `WITH claimed AS (
			UPDATE newsletter_runs r SET state='sending', attempts=attempts+1, next_at=now()+interval '15 minutes'
			WHERE (automation_id, subscriber_id) IN (SELECT q.automation_id, q.subscriber_id FROM newsletter_runs q JOIN newsletter_automations a ON a.id=q.automation_id
				WHERE q.state IN ('waiting','sending') AND q.next_at <= now() AND a.on_since IS NOT NULL ORDER BY q.next_at LIMIT $1 FOR UPDATE OF q SKIP LOCKED)
			RETURNING r.automation_id, r.subscriber_id, r.position, r.attempts)
		SELECT c.automation_id, c.subscriber_id, c.attempts, a.workspace_id, COALESCE(a.newsletter_id,0), s.email, s.name, s.token,
			COALESCE(t.id,''), COALESCE(t.position,0), COALESCE(t.does,''), COALESCE(t.subject,''), COALESCE(t.body,''), COALESCE(t.label_id,0),
			EXISTS (SELECT 1 FROM newsletter_step_sends x WHERE x.step_id=t.id AND x.subscriber_id=c.subscriber_id), reader_keys(s.id)
		FROM claimed c JOIN newsletter_automations a ON a.id=c.automation_id JOIN newsletter_subscribers s ON s.id=c.subscriber_id
		LEFT JOIN LATERAL (SELECT * FROM newsletter_steps WHERE automation_id=c.automation_id AND position>c.position ORDER BY position LIMIT 1) t ON true`, batch)
	if err != nil {
		return err
	}
	type due struct {
		Automation, Subscriber int64
		Attempts               int
		Workspace              string
		Newsletter             int64
		Email, Name, Token     string
		Step                   string
		Position               int
		Does, Subject, Body    string
		Label                  int64
		Tried                  bool // recorded as sent already
		Keys                   []string
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	drafts, news := map[string]Draft{}, s.newsletters()
	for _, d := range list {
		if d.Step == "" { // the last step was removed meanwhile
			if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_runs SET state='done' WHERE automation_id=$1 AND subscriber_id=$2`, d.Automation, d.Subscriber); err != nil {
				return err
			}
			continue
		}
		switch {
		case d.Does == "label":
			if _, err := s.Pool.Exec(ctx, `INSERT INTO newsletter_labelled (label_id, subscriber_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, d.Label, d.Subscriber); err != nil {
				return err
			}
		case !d.Tried:
			draft, ok := drafts[d.Step]
			if !ok {
				n, err := news.get(ctx, d.Workspace, d.Newsletter)
				if err != nil {
					return err
				}
				draft = s.compose(ctx, d.Workspace, d.Step, n, Step{Subject: d.Subject, Body: d.Body}.Letter())
				drafts[d.Step] = draft
			}
			record := func(ok bool) error {
				_, err := s.Pool.Exec(ctx, `INSERT INTO newsletter_step_sends (step_id, subscriber_id, ok) VALUES ($1,$2,$3)
					ON CONFLICT (step_id, subscriber_id) DO UPDATE SET ok=EXCLUDED.ok, at=now()`, d.Step, d.Subscriber, ok)
				return err
			}
			if err := record(true); err != nil {
				return err
			}
			if err := s.Mail.Send(ctx, draft.For(d.Email, d.Name, d.Token, d.Keys)); err != nil {
				s.Log.WarnContext(ctx, "automation email not sent", "subscriber", d.Subscriber, "step", d.Step, "attempt", d.Attempts)
				if d.Attempts < maxAttempts {
					if _, err := s.Pool.Exec(ctx, `WITH x AS (DELETE FROM newsletter_step_sends WHERE step_id=$3 AND subscriber_id=$2)
						UPDATE newsletter_runs SET state='waiting', next_at=now()+make_interval(mins => 5*attempts) WHERE automation_id=$1 AND subscriber_id=$2`, d.Automation, d.Subscriber, d.Step); err != nil {
						return err
					}
					continue
				}
				if err := record(false); err != nil {
					return err
				}
			}
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_runs r SET position=$3, attempts=0,
				state=CASE WHEN n.wait_hours IS NULL THEN 'done' ELSE 'waiting' END, next_at=now()+make_interval(hours => COALESCE(n.wait_hours,0))
			FROM (SELECT (SELECT wait_hours FROM newsletter_steps WHERE automation_id=$1 AND position>$3 ORDER BY position LIMIT 1) AS wait_hours) n
			WHERE r.automation_id=$1 AND r.subscriber_id=$2`, d.Automation, d.Subscriber, d.Position); err != nil {
			return err
		}
	}
	return nil
}

// alerts tells the owner about new comments and subscribers, at most every ten
// minutes, so a busy hour is a few emails and not a hundred.
func (s *Sender) alerts(ctx context.Context) error {
	// A little behind now, so a row still being written is not passed over.
	rows, err := s.Pool.Query(ctx, `WITH due AS (
			SELECT workspace_id, alert_to, comments_told, sign_ups_told, now() - interval '2 seconds' AS upto FROM newsletter_settings t
			WHERE alert_to<>'' AND (alerted_at IS NULL OR alerted_at < now() - interval '10 minutes') AND (
				EXISTS (SELECT 1 FROM comments c WHERE c.workspace_id=t.workspace_id AND c.created_at > t.comments_told AND c.created_at <= now() - interval '2 seconds')
				OR EXISTS (SELECT 1 FROM newsletter_subscribers n WHERE n.workspace_id=t.workspace_id AND NOT n.imported AND n.confirmed_at > t.sign_ups_told AND n.confirmed_at <= now() - interval '2 seconds'))
			FOR UPDATE SKIP LOCKED),
		told AS (UPDATE newsletter_settings t SET alerted_at=now(), comments_told=CASE WHEN t.comments_told IS NOT NULL THEN d.upto END,
				sign_ups_told=CASE WHEN t.sign_ups_told IS NOT NULL THEN d.upto END FROM due d WHERE t.workspace_id=d.workspace_id)
		SELECT d.alert_to,
			COALESCE((SELECT json_agg(json_build_object('Post', p.title, 'Name', c.name, 'Body', c.body) ORDER BY c.id) FROM (SELECT * FROM comments c
				WHERE c.workspace_id=d.workspace_id AND c.created_at > d.comments_told AND c.created_at <= d.upto ORDER BY c.id LIMIT 20) c JOIN owned_blog_posts p ON p.id=c.post_id), '[]'),
			(SELECT count(*) FROM comments c WHERE c.workspace_id=d.workspace_id AND c.created_at > d.comments_told AND c.created_at <= d.upto),
			(SELECT count(*) FROM newsletter_subscribers n WHERE n.workspace_id=d.workspace_id AND NOT n.imported AND n.confirmed_at > d.sign_ups_told AND n.confirmed_at <= d.upto)
		FROM due d`)
	if err != nil {
		return err
	}
	type due struct {
		To                string
		Raw               []byte
		Comments, SignUps int
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	for _, d := range list {
		var said []struct{ Post, Name, Body string }
		if err := json.Unmarshal(d.Raw, &said); err != nil {
			return err
		}
		var parts []string
		var b strings.Builder
		if d.Comments > 0 {
			parts = append(parts, count(d.Comments, "new comment"))
			b.WriteString("Comments wait for you in the editor, under Comments.\n\n")
			for _, c := range said {
				b.WriteString(c.Name + " on \"" + c.Post + "\":\n" + c.Body + "\n\n")
			}
			if d.Comments > len(said) {
				fmt.Fprintf(&b, "And %d more.\n\n", d.Comments-len(said))
			}
		}
		if d.SignUps > 0 {
			parts = append(parts, count(d.SignUps, "new subscriber"))
			b.WriteString(count(d.SignUps, "new subscriber") + " confirmed. See them in the editor, under Subscribers.\n\n")
		}
		b.WriteString("You can turn these emails off in the editor, under Subscribers, Newsletters.\n")
		if err := s.Mail.Send(ctx, Message{To: d.To, Subject: s.Title + ": " + strings.Join(parts, ", "), Text: b.String()}); err != nil {
			s.Log.WarnContext(ctx, "alert not sent", "err", err.Error())
		}
	}
	return nil
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}
