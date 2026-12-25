package newsletter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
)

// List is the owner's view of one workspace's subscribers, newsletters and issues.
type List struct{ Pool *pgxpool.Pool }

type Subscriber struct {
	ID                  int64
	Email, Name, Status string
	Created             time.Time
	Imported            bool
	Labels              []string
	Account             *time.Time // first signed in
}

// Issue says how emailing one post went.
type Issue struct {
	Post                  string // the blog post's id, or the post's own when it is only an email
	Newsletter, Audience  string
	Subject               string
	OnBlog                bool
	Sent, Waiting, Failed int
	More, Less            int // feedback
	Created               time.Time
}

var (
	ErrNoSubscribers = errors.New("newsletter: nobody in that group is subscribed")
	ErrAlreadySent   = errors.New("newsletter: this post was already emailed")
	ErrNotPublished  = errors.New("newsletter: the post is not on the blog")
	ErrGone          = errors.New("newsletter: that newsletter or group no longer exists")
	ErrTaken         = errors.New("newsletter: that name is already used")
)

// Filter picks subscribers. An empty field does not narrow it.
type Filter struct {
	Q          string `json:"q,omitempty"` // part of the address or name
	Status     string `json:"status,omitempty"`
	Label      int64  `json:"label,omitempty"`
	Without    int64  `json:"without,omitempty"` // label they must not have
	Newsletter int64  `json:"newsletter,omitempty"`
	Account    string `json:"account,omitempty"` // "yes": has signed in; "no"
	Field      int64  `json:"field,omitempty"`   // answered this field
	Answer     string `json:"answer,omitempty"`  // with these words in it
	Source     string `json:"source,omitempty"`  // site they came from
	From       string `json:"from,omitempty"`    // signed up on or after, YYYY-MM-DD
	To         string `json:"to,omitempty"`
}

// Tidy drops what cannot be used, such as a date that is not one.
func (f Filter) Tidy() Filter {
	if !slices.Contains([]string{"pending", "active", "unsubscribed"}, f.Status) {
		f.Status = ""
	}
	if f.Account != "yes" && f.Account != "no" {
		f.Account = ""
	}
	for _, d := range []*string{&f.From, &f.To} {
		if _, err := time.Parse(time.DateOnly, *d); err != nil {
			*d = ""
		}
	}
	clean := func(s string) string {
		s = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), ""))
		if len(s) > 100 {
			s = strings.ToValidUTF8(s[:100], "")
		}
		return s
	}
	f.Q, f.Source, f.Answer = clean(f.Q), clean(f.Source), clean(f.Answer)
	if f.Field == 0 {
		f.Answer = ""
	}
	return f
}

// where narrows newsletter_subscribers s. Its placeholders follow those in args.
func (f Filter) where(args ...any) (string, []any) {
	var b strings.Builder
	add := func(cond string, v any) {
		args = append(args, v)
		b.WriteString(" AND " + strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.Q != "" {
		add(`(position(lower(?) in s.email) > 0 OR position(lower(?) in lower(s.name)) > 0)`, f.Q)
	}
	if f.Status != "" {
		add(`s.status = ?`, f.Status)
	}
	if f.Label != 0 {
		add(`EXISTS (SELECT 1 FROM newsletter_labelled l WHERE l.subscriber_id = s.id AND l.label_id = ?)`, f.Label)
	}
	if f.Without != 0 {
		add(`NOT EXISTS (SELECT 1 FROM newsletter_labelled l WHERE l.subscriber_id = s.id AND l.label_id = ?)`, f.Without)
	}
	if f.Newsletter != 0 {
		add(`EXISTS (SELECT 1 FROM newsletter_members m WHERE m.subscriber_id = s.id AND m.newsletter_id = ?)`, f.Newsletter)
	}
	if f.Account != "" {
		add(`(s.account_at IS NOT NULL) = ?`, f.Account == "yes")
	}
	if f.Field != 0 {
		add(`EXISTS (SELECT 1 FROM reader_answers a WHERE a.subscriber_id = s.id AND a.field_id = ?)`, f.Field)
	}
	if f.Answer != "" {
		add(`EXISTS (SELECT 1 FROM reader_answers a WHERE a.subscriber_id = s.id AND a.field_id = `+strconv.FormatInt(f.Field, 10)+` AND position(lower(?) in lower(a.value)) > 0)`, f.Answer)
	}
	if f.Source != "" {
		add(`s.joined_source = ?`, f.Source)
	}
	if f.From != "" {
		add(`s.created_at >= ?::date`, f.From)
	}
	if f.To != "" {
		add(`s.created_at < ?::date + 1`, f.To)
	}
	return b.String(), args
}

// PageSize is how many subscribers one page of the list shows.
const PageSize = 100

// Subscribers lists the newest first, from below the given id (0: the top), and
// how many the filter finds in all.
func (l List) Subscribers(ctx context.Context, ws string, f Filter, below int64) ([]Subscriber, int, error) {
	cond, args := f.where(ws)
	var n int
	if err := l.Pool.QueryRow(ctx, `SELECT count(*) FROM newsletter_subscribers s WHERE s.workspace_id=$1`+cond, args...).Scan(&n); err != nil {
		return nil, 0, err
	}
	args = append(args, below, PageSize)
	rows, err := l.Pool.Query(ctx, `SELECT s.id, s.email, s.name, s.status, s.created_at, s.imported,
			ARRAY(SELECT b.name FROM newsletter_labelled l JOIN newsletter_labels b ON b.id=l.label_id WHERE l.subscriber_id=s.id ORDER BY lower(b.name)), s.account_at
		FROM newsletter_subscribers s WHERE s.workspace_id=$1`+cond+
		fmt.Sprintf(` AND ($%d=0 OR s.id < $%d) ORDER BY s.id DESC LIMIT $%d`, len(args)-1, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Subscriber])
	return list, n, err
}

// Active counts who a main-newsletter email would reach.
func (l List) Active(ctx context.Context, ws string) (int, error) {
	n, err := l.Reach(ctx, ws, 0, Filter{})
	if errors.Is(err, ErrGone) {
		return 0, nil
	}
	return n, err
}

// Reach counts who gets an email sent to a group of a newsletter's readers. 0 is
// the main newsletter.
func (l List) Reach(ctx context.Context, ws string, letter int64, f Filter) (n int, err error) {
	f.Status, f.Newsletter = "active", 0
	cond, args := f.where(ws, letter)
	err = l.Pool.QueryRow(ctx, `SELECT count(*) FROM newsletter_subscribers s JOIN newsletter_members g ON g.subscriber_id=s.id
		JOIN newsletters n ON n.id=g.newsletter_id AND n.workspace_id=s.workspace_id AND (n.id=$2 OR $2=0 AND n.main)
		WHERE s.workspace_id=$1`+cond, args...).Scan(&n)
	return n, err
}

// Remove deletes a subscriber and their address for good.
func (l List) Remove(ctx context.Context, ws string, id int64) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM newsletter_subscribers WHERE workspace_id=$1 AND id=$2`, ws, id)
	return err
}

// Issue reports on a post, by its id on the blog or its own, or found=false if
// it was never emailed.
func (l List) Issue(ctx context.Context, ws, post, asset string) (i Issue, found bool, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT i.post_id, COALESCE(n.name,''), i.audience, COALESCE(i.subject,''), i.on_blog, i.created_at,
			(SELECT count(*) FROM newsletter_feedback f WHERE f.workspace_id=i.workspace_id AND f.post_id=i.post_id AND f.more),
			(SELECT count(*) FROM newsletter_feedback f WHERE f.workspace_id=i.workspace_id AND f.post_id=i.post_id AND NOT f.more),
			(SELECT count(*) FROM newsletter_deliveries d WHERE d.workspace_id=i.workspace_id AND d.post_id=i.post_id AND d.state='sent'),
			(SELECT count(*) FROM newsletter_deliveries d WHERE d.workspace_id=i.workspace_id AND d.post_id=i.post_id AND d.state IN ('queued','sending')),
			(SELECT count(*) FROM newsletter_deliveries d WHERE d.workspace_id=i.workspace_id AND d.post_id=i.post_id AND d.state='failed')
		FROM newsletter_issues i LEFT JOIN newsletters n ON n.id=i.newsletter_id
		WHERE i.workspace_id=$1 AND (i.post_id=$2 OR i.asset_id=$3 OR i.post_id=$3) LIMIT 1`, ws, post, asset).
		Scan(&i.Post, &i.Newsletter, &i.Audience, &i.Subject, &i.OnBlog, &i.Created, &i.More, &i.Less, &i.Sent, &i.Waiting, &i.Failed)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

// Plan is how to email a post.
type Plan struct {
	Newsletter int64  `json:"newsletter,omitempty"` // 0: the main one
	Audience   string `json:"audience,omitempty"`   // see Group; empty: all its readers
	Subject    string `json:"subject,omitempty"`    // empty: the title
}

// Mailing is one post to email.
type Mailing struct {
	Plan
	Post     string // its id on the blog; empty: only by email
	Asset    string
	Revision string // the version to send when it is only an email
	By       string
}

// Group is a saved group ("group:3") or a label ("label:7") to send to.
type Group struct{ Key, Name string }

// Groups lists what an email can be narrowed to.
func (l List) Groups(ctx context.Context, ws string) ([]Group, error) {
	rows, err := l.Pool.Query(ctx, `SELECT 'group:'||id, name FROM newsletter_segments WHERE workspace_id=$1
		UNION ALL SELECT 'label:'||id, 'Label: '||name FROM newsletter_labels WHERE workspace_id=$1 ORDER BY 2`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Group])
}

// Audience resolves a group's key to its name and filter.
func (l List) Audience(ctx context.Context, ws, key string) (string, Filter, error) {
	if key == "" {
		return "", Filter{}, nil
	}
	kind, num, _ := strings.Cut(key, ":")
	id, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return "", Filter{}, ErrGone
	}
	var name string
	f := Filter{Label: id}
	switch kind {
	case "label":
		err = l.Pool.QueryRow(ctx, `SELECT name FROM newsletter_labels WHERE workspace_id=$1 AND id=$2`, ws, id).Scan(&name)
	case "group":
		var raw []byte
		if err = l.Pool.QueryRow(ctx, `SELECT name, filter FROM newsletter_segments WHERE workspace_id=$1 AND id=$2`, ws, id).Scan(&name, &raw); err == nil {
			f = Filter{}
			err = json.Unmarshal(raw, &f)
		}
	default:
		err = ErrGone
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrGone
	}
	return name, f, err
}

// Letter reads what a mailing says: the version live on the blog, or for one that
// is only an email the version named.
func (l List) Letter(ctx context.Context, ws string, m Mailing) (Letter, error) {
	var out Letter
	var raw []byte
	var err error
	if m.Post != "" {
		err = l.Pool.QueryRow(ctx, `SELECT COALESCE(m.document, p.document), p.title, p.html FROM owned_blog_posts p
			LEFT JOIN owned_blog_members m ON m.workspace_id=p.workspace_id AND m.post_id=p.id WHERE p.workspace_id=$1 AND p.id=$2 AND p.removed_at IS NULL`, ws, m.Post).
			Scan(&raw, &out.Title, &out.HTML)
	} else {
		err = l.Pool.QueryRow(ctx, `SELECT r.document, a.title, '' FROM content_revisions r JOIN content_assets a ON a.workspace_id=r.workspace_id AND a.id=r.asset_id
			WHERE r.workspace_id=$1 AND r.asset_id=$2 AND r.id=$3 AND a.deleted_at IS NULL`, ws, m.Asset, m.Revision).Scan(&raw, &out.Title, &out.HTML)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotPublished
	}
	if err != nil {
		return out, err
	}
	var doc content.CanonicalDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out, err
	}
	if len(doc.Blocks) > 0 {
		out.HTML = ownedblog.RenderMail(doc)
	}
	if m.Post == "" && doc.Metadata.Title != "" {
		out.Title = doc.Metadata.Title
	}
	out.Access = append([]string{}, doc.Metadata.Access...) // never NULL
	out.Description, out.Cover, out.Subject = doc.Metadata.Description, doc.Metadata.Cover, m.Subject
	if out.Subject == "" {
		out.Subject = out.Title
	}
	return out, nil
}

// Queue emails a post to the readers its plan names. A post goes out once,
// and what goes out is what it says now.
func (l List) Queue(ctx context.Context, ws string, m Mailing) (int, error) {
	issue := m.Post
	if issue == "" {
		issue = m.Asset
	}
	if _, sent, err := l.Issue(ctx, ws, issue, m.Asset); err != nil {
		return 0, err
	} else if sent {
		return 0, ErrAlreadySent
	}
	letter, err := l.Letter(ctx, ws, m)
	if err != nil {
		return 0, err
	}
	group, f, err := l.Audience(ctx, ws, m.Audience)
	if err != nil {
		return 0, err
	}
	tx, err := l.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var news int64
	err = tx.QueryRow(ctx, `SELECT id FROM newsletters WHERE workspace_id=$1 AND (id=$2 OR $2=0 AND main)`, ws, m.Newsletter).Scan(&news)
	if errors.Is(err, pgx.ErrNoRows) {
		if m.Newsletter == 0 { // made with the first subscriber
			return 0, ErrNoSubscribers
		}
		return 0, ErrGone
	}
	if err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO newsletter_issues (workspace_id, post_id, created_by, asset_id, newsletter_id, on_blog, audience, subject, title, description, html, access)
		VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING`,
		ws, issue, m.By, m.Asset, news, m.Post != "", group, letter.Subject, letter.Title, letter.Description, letter.HTML, letter.Access)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrAlreadySent
	}
	f.Status, f.Newsletter = "active", news
	cond, args := f.where(ws, issue)
	tag, err = tx.Exec(ctx, `INSERT INTO newsletter_deliveries (workspace_id, post_id, subscriber_id)
		SELECT s.workspace_id, $2, s.id FROM newsletter_subscribers s WHERE s.workspace_id=$1`+cond, args...)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrNoSubscribers
	}
	return int(tag.RowsAffected()), tx.Commit(ctx)
}

// Newsletters lists them, the main one first.
func (l List) Newsletters(ctx context.Context, ws string) ([]Newsletter, error) {
	if _, err := l.Pool.Exec(ctx, `SELECT newsletter_main($1)`, ws); err != nil {
		return nil, err
	}
	rows, err := l.Pool.Query(ctx, `SELECT n.id, n.name, n.about, n.main, n.offered, n.from_name, n.reply_to, n.design,
			(SELECT count(*) FROM newsletter_members m JOIN newsletter_subscribers s ON s.id=m.subscriber_id WHERE m.newsletter_id=n.id AND s.status='active')
		FROM newsletters n WHERE n.workspace_id=$1 ORDER BY n.main DESC, n.id`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Newsletter, error) {
		var n Newsletter
		var raw []byte
		if err := r.Scan(&n.ID, &n.Name, &n.About, &n.Main, &n.Offered, &n.FromName, &n.ReplyTo, &raw, &n.Members); err != nil {
			return n, err
		}
		return n, json.Unmarshal(raw, &n.Design)
	})
}

// SaveNewsletter changes one, or adds it when its id is 0. A new one can start
// with everybody who gets the main one.
func (l List) SaveNewsletter(ctx context.Context, ws string, n Newsletter, everybody bool) (int64, error) {
	design, err := json.Marshal(n.Design)
	if err != nil {
		return 0, err
	}
	if n.ID != 0 {
		_, err = l.Pool.Exec(ctx, `UPDATE newsletters SET name=$3, about=$4, offered=$5, from_name=$6, reply_to=$7, design=$8 WHERE workspace_id=$1 AND id=$2`,
			ws, n.ID, n.Name, n.About, n.Offered, n.FromName, n.ReplyTo, design)
		return n.ID, err
	}
	err = pgx.BeginFunc(ctx, l.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO newsletters (workspace_id, name, about, offered, from_name, reply_to, design) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
			ws, n.Name, n.About, n.Offered, n.FromName, n.ReplyTo, design).Scan(&n.ID); err != nil || !everybody {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO newsletter_members (newsletter_id, subscriber_id)
			SELECT $2, m.subscriber_id FROM newsletter_members m JOIN newsletters n ON n.id=m.newsletter_id WHERE n.workspace_id=$1 AND n.main`, ws, n.ID)
		return err
	})
	return n.ID, err
}

// RemoveNewsletter deletes one that is not the main one. Its readers stay
// subscribed to the others; those who had only this one are unsubscribed.
func (l List) RemoveNewsletter(ctx context.Context, ws string, id int64) error {
	return pgx.BeginFunc(ctx, l.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE newsletter_subscribers s SET status='unsubscribed', left_at=now(), confirm_due=false
			WHERE s.workspace_id=$1 AND s.status='active' AND EXISTS (SELECT 1 FROM newsletter_members m JOIN newsletters n ON n.id=m.newsletter_id WHERE m.subscriber_id=s.id AND n.id=$2 AND NOT n.main)
			  AND NOT EXISTS (SELECT 1 FROM newsletter_members m WHERE m.subscriber_id=s.id AND m.newsletter_id<>$2)`, ws, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM newsletters WHERE workspace_id=$1 AND id=$2 AND NOT main`, ws, id)
		return err
	})
}

// Label marks subscribers, for the owner's own use.
type Label struct {
	ID     int64
	Name   string
	ByForm bool // a sign-up form may add it
	Count  int
}

func (l List) Labels(ctx context.Context, ws string) ([]Label, error) {
	rows, err := l.Pool.Query(ctx, `SELECT b.id, b.name, b.by_form, (SELECT count(*) FROM newsletter_labelled x WHERE x.label_id=b.id)
		FROM newsletter_labels b WHERE b.workspace_id=$1 ORDER BY lower(b.name)`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Label])
}

var labelStrip = strings.NewReplacer(",", " ", ";", " ", "\"", " ")

func labelName(s string) (string, bool) {
	s = strings.Join(strings.Fields(labelStrip.Replace(s)), " ")
	return s, s != "" && utf8.RuneCountInString(s) <= 60
}

// SaveLabel changes a label, or adds it when id is 0.
func (l List) SaveLabel(ctx context.Context, ws string, b Label) error {
	name, ok := labelName(b.Name)
	if !ok {
		return errors.New("newsletter: a label needs a name of up to 60 characters")
	}
	var err error
	if b.ID != 0 {
		_, err = l.Pool.Exec(ctx, `UPDATE newsletter_labels SET name=$3, by_form=$4 WHERE workspace_id=$1 AND id=$2`, ws, b.ID, name, b.ByForm)
	} else {
		_, err = l.Pool.Exec(ctx, `INSERT INTO newsletter_labels (workspace_id, name, by_form) VALUES ($1,$2,$3)`, ws, name, b.ByForm)
	}
	return taken(err)
}

func taken(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrTaken
	}
	return err
}

func (l List) RemoveLabel(ctx context.Context, ws string, id int64) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM newsletter_labels WHERE workspace_id=$1 AND id=$2`, ws, id)
	return err
}

// Mark gives a label to everybody the filter finds, or takes it from them.
func (l List) Mark(ctx context.Context, ws string, f Filter, label int64, on bool) (int, error) {
	cond, args := f.where(ws, label)
	sql := `INSERT INTO newsletter_labelled (label_id, subscriber_id) SELECT b.id, s.id FROM newsletter_subscribers s
		JOIN newsletter_labels b ON b.workspace_id=s.workspace_id AND b.id=$2 WHERE s.workspace_id=$1` + cond + ` ON CONFLICT DO NOTHING`
	if !on {
		sql = `DELETE FROM newsletter_labelled x USING newsletter_subscribers s, newsletter_labels b
			WHERE x.subscriber_id=s.id AND x.label_id=b.id AND b.id=$2 AND b.workspace_id=$1 AND s.workspace_id=$1` + cond
	}
	tag, err := l.Pool.Exec(ctx, sql, args...)
	return int(tag.RowsAffected()), err
}

// Segment is a saved filter.
type Segment struct {
	ID     int64
	Name   string
	Filter Filter
}

func (l List) Segments(ctx context.Context, ws string) ([]Segment, error) {
	rows, err := l.Pool.Query(ctx, `SELECT id, name, filter FROM newsletter_segments WHERE workspace_id=$1 ORDER BY lower(name), id`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (s Segment, err error) {
		var raw []byte
		if err = r.Scan(&s.ID, &s.Name, &raw); err == nil {
			err = json.Unmarshal(raw, &s.Filter)
		}
		return s, err
	})
}

func (l List) SaveSegment(ctx context.Context, ws, name string, f Filter) error {
	name, ok := labelName(name)
	if !ok {
		return errors.New("newsletter: a group needs a name of up to 60 characters")
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = l.Pool.Exec(ctx, `INSERT INTO newsletter_segments (workspace_id, name, filter) VALUES ($1,$2,$3)`, ws, name, raw)
	return err
}

func (l List) RemoveSegment(ctx context.Context, ws string, id int64) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM newsletter_segments WHERE workspace_id=$1 AND id=$2`, ws, id)
	return err
}

// Settings are the owner's choices about sign-ups and alerts.
type Settings struct {
	AskName        bool
	BlockedDomains string // one a line
	AlertTo        string
	Comments       bool // email the owner about new comments
	SignUps        bool // and about new subscribers

	Invites     bool  // members can bring friends
	InviteCount int   // after so many of them
	InviteLabel int64 // a member gets this label; 0: none
}

func (l List) Settings(ctx context.Context, ws string) (s Settings, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT ask_name, blocked_domains, alert_to, comments_told IS NOT NULL, sign_ups_told IS NOT NULL, invites, invite_count, COALESCE(invite_label,0) FROM newsletter_settings WHERE workspace_id=$1`, ws).
		Scan(&s.AskName, &s.BlockedDomains, &s.AlertTo, &s.Comments, &s.SignUps, &s.Invites, &s.InviteCount, &s.InviteLabel)
	if errors.Is(err, pgx.ErrNoRows) {
		s.InviteCount, err = 3, nil
	}
	return s, err
}

// SaveSettings stores them. Turning an alert on starts it from now.
func (l List) SaveSettings(ctx context.Context, ws string, s Settings) error {
	_, err := l.Pool.Exec(ctx, `INSERT INTO newsletter_settings AS t (workspace_id, ask_name, blocked_domains, alert_to, comments_told, sign_ups_told, invites, invite_count, invite_label)
		VALUES ($1,$2,$3,$4,CASE WHEN $5 THEN now() END,CASE WHEN $6 THEN now() END,$7,$8,(SELECT id FROM newsletter_labels WHERE workspace_id=$1 AND id=$9))
		ON CONFLICT (workspace_id) DO UPDATE SET ask_name=$2, blocked_domains=$3, alert_to=$4, invites=$7, invite_count=$8, invite_label=EXCLUDED.invite_label,
			comments_told=CASE WHEN $5 THEN COALESCE(t.comments_told, now()) END, sign_ups_told=CASE WHEN $6 THEN COALESCE(t.sign_ups_told, now()) END`,
		ws, s.AskName, s.BlockedDomains, s.AlertTo, s.Comments, s.SignUps, s.Invites, min(max(s.InviteCount, 1), 1000), s.InviteLabel)
	return err
}

// Test sends the owner one email, through the worker. At most 30 an hour.
func (l List) Test(ctx context.Context, ws string, m Message) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tag, err := l.Pool.Exec(ctx, `INSERT INTO newsletter_tests (workspace_id, message) SELECT $1, $2
		WHERE (SELECT count(*) FROM newsletter_tests WHERE workspace_id=$1 AND created_at > now() - interval '1 hour') < 30`, ws, raw)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("newsletter: 30 test emails went out in the last hour; wait a little")
	}
	return err
}
