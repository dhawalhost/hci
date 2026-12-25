// Package staff keeps the people who write and run the blog, and what each may do.
package staff

import (
	"context"
	"errors"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Role is how much somebody may do. Each role may do all that the ones below it may.
type Role int

const (
	Nobody        Role = iota
	Contributor        // writes their own drafts and asks for them to be published
	Author             // publishes their own posts
	Editor             // changes and publishes every post, and reads comments
	Administrator      // everything but changing the owner
	Owner              // named in the settings of the server, not here
)

var roleNames = []string{"", "contributor", "author", "editor", "administrator", "owner"}

func (r Role) String() string { return roleNames[r] }

// RoleOf reads a role's name. Unknown names are Nobody.
func RoleOf(name string) Role {
	for i, n := range roleNames {
		if n == name {
			return Role(i)
		}
	}
	return Nobody
}

// Person is one of the staff.
type Person struct {
	ID           int64
	Email        string
	Role         Role
	Name         string
	Slug         string // address of the author page; empty until there is a name
	Bio          string
	Picture      string
	Website      string
	Alerts       Alerts
	Created      time.Time
	Joined, Seen *time.Time
	Removed      *time.Time
}

// Alerts are the emails a person asked for.
type Alerts struct{ Comments, SignUps, Requests, Answers bool }

// Called is the name to show to other staff.
func (p Person) Called() string {
	if p.Name != "" {
		return p.Name
	}
	return p.Email
}

var (
	ErrGone   = errors.New("staff: there is no such person")
	ErrExists = errors.New("staff: that address is already on the team")
)

// Problem is something the person filling in a form can correct.
type Problem string

func (p Problem) Error() string { return string(p) }

// Store reads and changes the staff of one workspace.
type Store struct {
	Pool      *pgxpool.Pool
	Workspace string
}

const cols = `id, email, role, name, COALESCE(slug,''), bio, picture, website, comments_told IS NOT NULL, sign_ups_told IS NOT NULL,
	requests_told IS NOT NULL, answers_told IS NOT NULL, created_at, joined_at, seen_at, removed_at`

func scan(row pgx.Row) (p Person, err error) {
	var role string
	err = row.Scan(&p.ID, &p.Email, &role, &p.Name, &p.Slug, &p.Bio, &p.Picture, &p.Website, &p.Alerts.Comments, &p.Alerts.SignUps,
		&p.Alerts.Requests, &p.Alerts.Answers, &p.Created, &p.Joined, &p.Seen, &p.Removed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrGone
	}
	p.Role = RoleOf(role)
	return p, err
}

// Enter finds the person behind a signed-in address, and notes that they were
// here. ErrGone means they may not come in. owner says the server's settings
// name the address; that alone makes somebody an owner.
func (s Store) Enter(ctx context.Context, email, subject string, owner bool) (Person, error) {
	p, err := scan(s.Pool.QueryRow(ctx, `SELECT `+cols+` FROM staff WHERE workspace_id=$1 AND email=$2`, s.Workspace, email))
	if owner && (errors.Is(err, ErrGone) || err == nil && (p.Role != Owner || p.Removed != nil)) {
		p, err = scan(s.Pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, email, role) VALUES ($1,$2,'owner')
			ON CONFLICT (workspace_id, email) DO UPDATE SET role='owner', removed_at=NULL RETURNING `+cols, s.Workspace, email))
	}
	if err != nil {
		return p, err
	}
	// Somebody who was the owner, and is no longer named, has no role of their own.
	if p.Removed != nil || p.Role == Owner && !owner {
		return Person{}, ErrGone
	}
	_, err = s.Pool.Exec(ctx, `UPDATE staff SET subject=$2, seen_at=now(), joined_at=COALESCE(joined_at, now())
		WHERE id=$1 AND (subject<>$2 OR seen_at IS NULL OR seen_at < now() - interval '5 minutes')`, p.ID, subject)
	return p, err
}

// RoleNow is the role somebody who is not here at the moment has today. Nobody:
// they left, or never came.
func (s Store) RoleNow(ctx context.Context, email string) (Role, error) {
	p, err := scan(s.Pool.QueryRow(ctx, `SELECT `+cols+` FROM staff WHERE workspace_id=$1 AND email=$2 AND removed_at IS NULL AND role<>'owner'`, s.Workspace, email))
	if errors.Is(err, ErrGone) {
		return Nobody, nil
	}
	return p.Role, err
}

// List gives everybody, the highest role first and those who left last.
func (s Store) List(ctx context.Context) ([]Person, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+cols+` FROM staff WHERE workspace_id=$1
		ORDER BY removed_at IS NOT NULL, array_position(ARRAY['owner','administrator','editor','author','contributor'], role), lower(name), id`, s.Workspace)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Person, error) { return scan(r) })
}

func (s Store) Get(ctx context.Context, id int64) (Person, error) {
	return scan(s.Pool.QueryRow(ctx, `SELECT `+cols+` FROM staff WHERE workspace_id=$1 AND id=$2`, s.Workspace, id))
}

func checkName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if n := utf8.RuneCountInString(name); n == 0 || n > 60 {
		return "", Problem("Write a name of at most 60 characters.")
	}
	return name, nil
}

func checkRole(r Role) error {
	if r < Contributor || r > Administrator {
		return Problem("Choose what this person may do.")
	}
	return nil
}

// Invite adds somebody, or brings back somebody who left. They keep their slug.
func (s Store) Invite(ctx context.Context, email, name string, role Role) (Person, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		return Person{}, Problem("That email address does not look right.")
	}
	name, err := checkName(name)
	if err != nil {
		return Person{}, err
	}
	if err := checkRole(role); err != nil {
		return Person{}, err
	}
	var p Person
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		p, err = scan(tx.QueryRow(ctx, `INSERT INTO staff AS t (workspace_id, email, role) VALUES ($1,$2,$3)
			ON CONFLICT (workspace_id, email) DO UPDATE SET role=$3, removed_at=NULL, created_at=now(), joined_at=NULL, seen_at=NULL,
				comments_told=NULL, sign_ups_told=NULL, requests_told=NULL, answers_told=NULL WHERE t.removed_at IS NOT NULL
			RETURNING `+cols, s.Workspace, email, role.String()))
		if errors.Is(err, ErrGone) {
			return ErrExists
		}
		if err != nil {
			return err
		}
		p.Name = name
		p.Slug, err = s.rename(ctx, tx, p.ID, name)
		return err
	})
	return p, err
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// rename sets a name. The first one also makes the slug, which then stays.
func (s Store) rename(ctx context.Context, tx pgx.Tx, id int64, name string) (string, error) {
	base := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(base) > 70 {
		base = strings.Trim(base[:70], "-")
	}
	if base == "" {
		base = "author"
	}
	// One at a time, so two people of one name cannot both get its slug.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('staff' || $1))`, s.Workspace); err != nil {
		return "", err
	}
	slug := base
	for i := 2; ; i++ {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM staff WHERE workspace_id=$1 AND slug=$2 AND id<>$3)`, s.Workspace, slug, id).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			break
		}
		slug = base + "-" + strconv.Itoa(i)
	}
	err := tx.QueryRow(ctx, `UPDATE staff SET name=$2, slug=COALESCE(slug,$3) WHERE id=$1 RETURNING slug`, id, name, slug).Scan(&slug)
	return slug, err
}

func checkProfile(p *Person) (err error) {
	if p.Name, err = checkName(p.Name); err != nil {
		return err
	}
	p.Bio, p.Website, p.Picture = strings.TrimSpace(p.Bio), strings.TrimSpace(p.Website), strings.TrimSpace(p.Picture)
	switch {
	case utf8.RuneCountInString(p.Bio) > 500:
		return Problem("Keep the text about you under 500 characters.")
	case p.Website != "" && (len(p.Website) > 500 || !address.MatchString(p.Website)):
		return Problem("The website must start with https://.")
	case p.Picture != "" && (len(p.Picture) > 500 || !address.MatchString(p.Picture) && !uploaded.MatchString(p.Picture)):
		return Problem("The picture must be an uploaded one or an https:// address.")
	}
	return nil
}

var (
	address  = regexp.MustCompile(`^https://[^\s"'<>\\]+$`)
	uploaded = regexp.MustCompile(`^/media/[0-9a-f]{64}\.[a-z]+$`)
)

// SaveProfile stores what readers see of a person: name, bio, picture, website.
func (s Store) SaveProfile(ctx context.Context, p Person) error {
	if err := checkProfile(&p); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE staff SET bio=$3, picture=$4, website=$5 WHERE workspace_id=$1 AND id=$2`,
			s.Workspace, p.ID, p.Bio, p.Picture, p.Website)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrGone
		}
		if err == nil {
			_, err = s.rename(ctx, tx, p.ID, p.Name)
		}
		return err
	})
}

// SaveAlerts stores which emails a person wants. One that is turned on starts from now.
func (s Store) SaveAlerts(ctx context.Context, id int64, a Alerts) error {
	_, err := s.Pool.Exec(ctx, `UPDATE staff SET
		comments_told = CASE WHEN $3 THEN COALESCE(comments_told, now()) END, sign_ups_told = CASE WHEN $4 THEN COALESCE(sign_ups_told, now()) END,
		requests_told = CASE WHEN $5 THEN COALESCE(requests_told, now()) END, answers_told = CASE WHEN $6 THEN COALESCE(answers_told, now()) END
		WHERE workspace_id=$1 AND id=$2`, s.Workspace, id, a.Comments, a.SignUps, a.Requests, a.Answers)
	return err
}

// SetRole changes what somebody may do. The owner's role is not kept here.
func (s Store) SetRole(ctx context.Context, id int64, role Role) error {
	if err := checkRole(role); err != nil {
		return err
	}
	return s.change(ctx, `UPDATE staff SET role=$3 WHERE workspace_id=$1 AND id=$2 AND role<>'owner' AND removed_at IS NULL`, id, role.String())
}

// Remove takes away somebody's access at once. Their posts keep their name.
func (s Store) Remove(ctx context.Context, id int64) error {
	return s.change(ctx, `UPDATE staff SET removed_at=now(), comments_told=NULL, sign_ups_told=NULL, requests_told=NULL, answers_told=NULL
		WHERE workspace_id=$1 AND id=$2 AND role<>'owner' AND removed_at IS NULL`, id)
}

func (s Store) change(ctx context.Context, sql string, id int64, more ...any) error {
	tag, err := s.Pool.Exec(ctx, sql, append([]any{s.Workspace, id}, more...)...)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrGone
	}
	return err
}

// Here notes that somebody has a post open, and names who else does.
func (s Store) Here(ctx context.Context, asset string, id int64) ([]string, error) {
	if _, err := s.Pool.Exec(ctx, `INSERT INTO editing (workspace_id, asset_id, staff_id) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, asset_id, staff_id) DO UPDATE SET seen_at=now()`, s.Workspace, asset, id); err != nil {
		return nil, err
	}
	if _, err := s.Pool.Exec(ctx, `DELETE FROM editing WHERE workspace_id=$1 AND seen_at < now() - interval '1 hour'`, s.Workspace); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT COALESCE(NULLIF(p.name,''), p.email) FROM editing e JOIN staff p ON p.id=e.staff_id
		WHERE e.workspace_id=$1 AND e.asset_id=$2 AND e.staff_id<>$3 AND e.seen_at > now() - interval '1 minute' ORDER BY 1`, s.Workspace, asset, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
