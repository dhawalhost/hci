package newsletter

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Field is something else the owner keeps about readers.
type Field struct {
	ID    int64
	Name  string
	Kind  string // "text" or "yes"
	Asked bool   // on the reader's own account page
	Value string // one reader's answer, where there is one reader
}

const maxFields = 10

// Fields lists them, with the answers of the subscriber given (0: nobody's).
func (l List) Fields(ctx context.Context, ws string, who int64) ([]Field, error) {
	rows, err := l.Pool.Query(ctx, `SELECT f.id, f.name, f.kind, f.asked, COALESCE(a.value, '') FROM reader_fields f
		LEFT JOIN reader_answers a ON a.field_id=f.id AND a.subscriber_id=$2 WHERE f.workspace_id=$1 ORDER BY f.id`, ws, who)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Field])
}

// SaveField changes a field, or adds it when its id is 0. Its kind stays.
func (l List) SaveField(ctx context.Context, ws string, f Field) error {
	name, ok := labelName(f.Name)
	if !ok {
		return errors.New("newsletter: a field needs a name of up to 60 characters")
	}
	if f.ID != 0 {
		_, err := l.Pool.Exec(ctx, `UPDATE reader_fields SET name=$3, asked=$4 WHERE workspace_id=$1 AND id=$2`, ws, f.ID, name, f.Asked)
		return taken(err)
	}
	if f.Kind != "yes" {
		f.Kind = "text"
	}
	tag, err := l.Pool.Exec(ctx, `INSERT INTO reader_fields (workspace_id, name, kind, asked) SELECT $1,$2,$3,$4
		WHERE (SELECT count(*) FROM reader_fields WHERE workspace_id=$1) < $5`, ws, name, f.Kind, f.Asked, maxFields)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("newsletter: you can keep up to 10 fields")
	}
	return taken(err)
}

// RemoveField deletes a field with everybody's answers.
func (l List) RemoveField(ctx context.Context, ws string, id int64) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM reader_fields WHERE workspace_id=$1 AND id=$2`, ws, id)
	return err
}

// answer stores one reader's answer. An empty one removes it.
func answer(ctx context.Context, tx pgx.Tx, ws string, field, who int64, value string) error {
	value = oneLine(strings.ToValidUTF8(strings.ReplaceAll(value, "\x00", ""), ""))
	if r := []rune(value); len(r) > 300 {
		value = string(r[:300])
	}
	if value == "" {
		_, err := tx.Exec(ctx, `DELETE FROM reader_answers WHERE field_id=$1 AND subscriber_id=$2`, field, who)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO reader_answers (field_id, subscriber_id, value) SELECT id, $2, $3 FROM reader_fields WHERE id=$1 AND workspace_id=$4
		ON CONFLICT (field_id, subscriber_id) DO UPDATE SET value=EXCLUDED.value`, field, who, value, ws)
	return err
}

// Accounts counts readers who have signed in at least once.
func (l List) Accounts(ctx context.Context, ws string) (n int, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT count(*) FROM newsletter_subscribers WHERE workspace_id=$1 AND account_at IS NOT NULL`, ws).Scan(&n)
	return n, err
}

// ViewAs makes a link that shows its holder the blog as this subscriber sees it.
// It works once, for 20 minutes, and opens a look around, not an account.
func (l List) ViewAs(ctx context.Context, ws string, id int64) (token string, err error) {
	token, hash := secret()
	tag, err := l.Pool.Exec(ctx, `INSERT INTO reader_sign_ins (workspace_id, email, link_hash, viewer, sent_at)
		SELECT workspace_id, email, $3, true, now() FROM newsletter_subscribers WHERE workspace_id=$1 AND id=$2`, ws, id, hash)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNobody
	}
	return token, err
}

// Gift is the link that opens one post for anybody.
type Gift struct{ Opens int }

// Gift reports on a post's gift link; nil: it has none.
func (l List) Gift(ctx context.Context, ws, post string) (*Gift, error) {
	var g Gift
	err := l.Pool.QueryRow(ctx, `SELECT opens FROM gift_links WHERE workspace_id=$1 AND post_id=$2`, ws, post).Scan(&g.Opens)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &g, err
}

// MakeGift gives a post a new gift link. An older one stops working.
func (l List) MakeGift(ctx context.Context, ws, post string) (token string, err error) {
	token, hash := secret()
	_, err = l.Pool.Exec(ctx, `INSERT INTO gift_links (workspace_id, post_id, token_hash) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, post_id) DO UPDATE SET token_hash=EXCLUDED.token_hash, opens=0, created_at=now()`, ws, post, hash)
	return token, err
}

func (l List) StopGift(ctx context.Context, ws, post string) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM gift_links WHERE workspace_id=$1 AND post_id=$2`, ws, post)
	return err
}
