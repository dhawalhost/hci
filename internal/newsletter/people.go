package newsletter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Person is one subscriber with everything known about them.
type Person struct {
	Subscriber
	Confirmed, Left    *time.Time
	Path, Source       string // what brought the sign-up
	Consent            string
	LabelIDs, NewsIDs  []int64
	Emails, More, Less int
	Automations        int
	Seen               *time.Time // last on the blog, signed in
	Comments           int
	Fields             []Field
	Inviter            string // who brought them
	InviterID          int64
	Friends            int // how many they brought
}

var ErrNobody = errors.New("newsletter: there is no such subscriber")

func (l List) Person(ctx context.Context, ws string, id int64) (p Person, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT s.id, s.email, s.name, s.status, s.created_at, s.imported, s.confirmed_at, s.left_at, s.joined_path, s.joined_source, s.consent,
			ARRAY(SELECT label_id FROM newsletter_labelled WHERE subscriber_id=s.id), ARRAY(SELECT newsletter_id FROM newsletter_members WHERE subscriber_id=s.id),
			(SELECT count(*) FROM newsletter_deliveries WHERE subscriber_id=s.id AND state='sent'),
			(SELECT count(*) FROM newsletter_feedback WHERE subscriber_id=s.id AND more), (SELECT count(*) FROM newsletter_feedback WHERE subscriber_id=s.id AND NOT more),
			(SELECT count(*) FROM newsletter_step_sends WHERE subscriber_id=s.id AND ok), s.account_at, s.seen_at,
			(SELECT count(*) FROM comments WHERE subscriber_id=s.id), COALESCE(f.email,''), COALESCE(f.id,0), invited(s.id)
		FROM newsletter_subscribers s LEFT JOIN newsletter_subscribers f ON f.id=s.invited_by WHERE s.workspace_id=$1 AND s.id=$2`, ws, id).
		Scan(&p.ID, &p.Email, &p.Name, &p.Status, &p.Created, &p.Imported, &p.Confirmed, &p.Left, &p.Path, &p.Source, &p.Consent, &p.LabelIDs, &p.NewsIDs, &p.Emails, &p.More, &p.Less, &p.Automations, &p.Account, &p.Seen, &p.Comments, &p.Inviter, &p.InviterID, &p.Friends)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNobody
	}
	if err == nil {
		p.Fields, err = l.Fields(ctx, ws, id)
	}
	return p, err
}

// SavePerson sets a subscriber's name and labels, and takes them out of the
// newsletters not listed. answers are by field. The owner cannot sign somebody up: only the reader can.
func (l List) SavePerson(ctx context.Context, ws string, id int64, name string, labels, letters []int64, answers map[int64]string) error {
	name = cutName(name)
	return pgx.BeginFunc(ctx, l.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE newsletter_subscribers SET name=$3 WHERE workspace_id=$1 AND id=$2`, ws, id, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNobody
		}
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM newsletter_labelled WHERE subscriber_id=$1 AND label_id <> ALL($2)`, []any{id, some(labels)}},
			{`INSERT INTO newsletter_labelled (label_id, subscriber_id) SELECT id, $1 FROM newsletter_labels WHERE id=ANY($2) AND workspace_id=$3 ON CONFLICT DO NOTHING`, []any{id, some(labels), ws}},
			{`DELETE FROM newsletter_members WHERE subscriber_id=$1 AND newsletter_id <> ALL($2)`, []any{id, some(letters)}},
			{`UPDATE newsletter_subscribers s SET status='unsubscribed', left_at=now(), confirm_due=false WHERE id=$1 AND status='active'
				AND NOT EXISTS (SELECT 1 FROM newsletter_members m WHERE m.subscriber_id=s.id)`, []any{id}},
		} {
			if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
				return err
			}
		}
		for field, v := range answers {
			if err := answer(ctx, tx, ws, field, id, v); err != nil {
				return err
			}
		}
		return nil
	})
}

func some(ids []int64) []int64 { // a nil slice would be NULL, and "<> ALL(NULL)" matches nothing
	if ids == nil {
		return []int64{}
	}
	return ids
}

func cutName(s string) string {
	s = oneLine(strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), ""))
	if utf8.RuneCountInString(s) > 80 {
		s = string([]rune(s)[:80])
	}
	return s
}

// Import limits. A longer list goes in as several files.
const (
	MaxImport     = 2 << 20
	maxImportRows = 20000
)

// Imported says what an import did.
type Imported struct {
	Added, Known, Left, Bad int // Left: unsubscribed here or in the file, so not added
}

// Import adds subscribers from a CSV file with a heading row. Whoever has left
// is never brought back, and nobody already here is changed except for labels.
func (l List) Import(ctx context.Context, ws string, file []byte, consent string, labels []int64) (out Imported, err error) {
	file = bytes.TrimPrefix(file, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(file) {
		return out, errors.New("newsletter: the file is not plain text in UTF-8")
	}
	r := csv.NewReader(bytes.NewReader(file))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	if head, _, _ := bytes.Cut(file, []byte("\n")); bytes.Count(head, []byte(";")) > bytes.Count(head, []byte(",")) {
		r.Comma = ';'
	}
	head, err := r.Read()
	if err != nil {
		return out, errors.New("newsletter: the file is empty")
	}
	col := func(names ...string) int {
		return slices.IndexFunc(head, func(h string) bool { return slices.Contains(names, strings.ToLower(strings.Trim(h, " \"'"))) })
	}
	email, name, status, tags := col("email", "e-mail", "email address", "email_address"), col("name", "full name", "first name", "first_name"),
		col("status", "subscribed_to_emails", "active_subscription"), col("labels", "tags")
	fields, err := l.Fields(ctx, ws, 0)
	if err != nil {
		return out, err
	}
	if email < 0 {
		return out, errors.New("newsletter: the first row must name the columns, and one must be email")
	}
	cell := func(row []string, i int) string {
		if i < 0 || i >= len(row) {
			return ""
		}
		return strings.TrimPrefix(strings.TrimSpace(row[i]), "'")
	}
	err = pgx.BeginFunc(ctx, l.Pool, func(tx pgx.Tx) error {
		seen := map[string]bool{}
		known := map[string]int64{} // label ids by name
		for n := 0; ; n++ {
			row, err := r.Read()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return errors.New("newsletter: the file could not be read as CSV")
			}
			if n >= maxImportRows {
				return errors.New("newsletter: the file has more than 20,000 rows; split it")
			}
			addr := strings.ToLower(cell(row, email))
			if addr == "" && len(row) == 1 {
				continue
			}
			if !Address(addr) {
				out.Bad++
				continue
			}
			if seen[addr] {
				continue
			}
			seen[addr] = true
			switch strings.ToLower(cell(row, status)) {
			case "", "active", "subscribed", "true", "yes", "1", "free", "paid", "comped":
			default:
				out.Left++
				continue
			}
			var id int64
			err = tx.QueryRow(ctx, `INSERT INTO newsletter_subscribers (workspace_id, email, name, status, token, confirm_due, confirmed_at, imported, consent)
				VALUES ($1,$2,$3,'active',$4,false,now(),true,$5) ON CONFLICT (workspace_id, email) DO NOTHING RETURNING id`,
				ws, addr, cutName(cell(row, name)), rand.Text(), consent).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				var st string
				if err := tx.QueryRow(ctx, `SELECT id, status FROM newsletter_subscribers WHERE workspace_id=$1 AND email=$2`, ws, addr).Scan(&id, &st); err != nil {
					return err
				}
				if st == "unsubscribed" {
					out.Left++
					continue
				}
				out.Known++
			} else if err != nil {
				return err
			} else {
				out.Added++
				for _, f := range fields { // a column may be named like a field
					if v := cell(row, col(strings.ToLower(f.Name))); v != "" {
						if f.Kind == "yes" && !slices.Contains([]string{"yes", "true", "1"}, strings.ToLower(v)) {
							continue
						}
						if err := answer(ctx, tx, ws, f.ID, id, v); err != nil {
							return err
						}
					}
				}
			}
			mine := slices.Clone(labels)
			for _, t := range strings.FieldsFunc(cell(row, tags), func(c rune) bool { return c == ',' || c == ';' }) {
				t, ok := labelName(t)
				if !ok {
					continue
				}
				key := strings.ToLower(t)
				if known[key] == 0 {
					var id int64
					if err := tx.QueryRow(ctx, `INSERT INTO newsletter_labels (workspace_id, name) VALUES ($1,$2)
						ON CONFLICT (workspace_id, lower(name)) DO UPDATE SET name=newsletter_labels.name RETURNING id`, ws, t).Scan(&id); err != nil {
						return err
					}
					known[key] = id
				}
				mine = append(mine, known[key])
			}
			if len(mine) > 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO newsletter_labelled (label_id, subscriber_id, imported)
					SELECT id, $2, true FROM newsletter_labels WHERE workspace_id=$1 AND id=ANY($3) ON CONFLICT DO NOTHING`, ws, id, mine); err != nil {
					return err
				}
			}
		}
	})
	if err != nil {
		return Imported{}, err
	}
	return out, nil
}

// ExportHead names the columns of Export. Import reads them back.
var ExportHead = []string{"email", "name", "status", "labels", "newsletters", "signed_up", "confirmed", "came_from", "consent", "account"}

// Export calls row for the heading, then for each subscriber the filter finds.
// Each field is one more column.
func (l List) Export(ctx context.Context, ws string, f Filter, row func([]string) error) error {
	fields, err := l.Fields(ctx, ws, 0)
	if err != nil {
		return err
	}
	head, more := slices.Clone(ExportHead), ""
	for _, f := range fields {
		head = append(head, f.Name)
		more += `, COALESCE((SELECT value FROM reader_answers WHERE subscriber_id=s.id AND field_id=` + strconv.FormatInt(f.ID, 10) + `),'')`
	}
	if err := row(head); err != nil {
		return err
	}
	cond, args := f.where(ws)
	rows, err := l.Pool.Query(ctx, `SELECT s.email, s.name, s.status,
			COALESCE((SELECT string_agg(b.name, ', ' ORDER BY lower(b.name)) FROM newsletter_labelled x JOIN newsletter_labels b ON b.id=x.label_id WHERE x.subscriber_id=s.id), ''),
			COALESCE((SELECT string_agg(n.name, ', ' ORDER BY n.id) FROM newsletter_members x JOIN newsletters n ON n.id=x.newsletter_id WHERE x.subscriber_id=s.id), ''),
			s.created_at::text, COALESCE(s.confirmed_at::text,''), s.joined_source, s.consent, COALESCE(s.account_at::text,'')`+more+`
		FROM newsletter_subscribers s WHERE s.workspace_id=$1`+cond+` ORDER BY s.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		v := make([]string, len(head))
		to := make([]any, len(v))
		for i := range v {
			to[i] = &v[i]
		}
		if err := rows.Scan(to...); err != nil {
			return err
		}
		if err := row(v); err != nil {
			return err
		}
	}
	return rows.Err()
}
