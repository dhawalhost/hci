// Package schedule publishes posts at a time the owner chose.
package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/publishing"
)

// Item is one post waiting for its time.
type Item struct {
	Workspace, Asset, Revision string
	Destinations               []string
	Draft, Email               bool
	At                         time.Time
	Actor                      string
	Problem                    string
	Attempts                   int
}

// Book is the list of what is waiting.
type Book struct{ Pool *pgxpool.Pool }

const columns = `workspace_id, asset_id, revision_id, destinations, draft, email, publish_at, actor_id, problem, attempts`

func scan(row pgx.Row) (Item, error) {
	var i Item
	err := row.Scan(&i.Workspace, &i.Asset, &i.Revision, &i.Destinations, &i.Draft, &i.Email, &i.At, &i.Actor, &i.Problem, &i.Attempts)
	return i, err
}

// Put sets when a post goes out, replacing an earlier time for the same post.
func (b Book) Put(ctx context.Context, i Item) error {
	_, err := b.Pool.Exec(ctx, `INSERT INTO scheduled_posts (workspace_id, asset_id, revision_id, destinations, draft, email, publish_at, actor_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (workspace_id, asset_id) DO UPDATE SET revision_id=EXCLUDED.revision_id, destinations=EXCLUDED.destinations,
			draft=EXCLUDED.draft, email=EXCLUDED.email, publish_at=EXCLUDED.publish_at, actor_id=EXCLUDED.actor_id, problem='', attempts=0,
			claimed_until=NULL`,
		i.Workspace, i.Asset, i.Revision, i.Destinations, i.Draft, i.Email, i.At.UTC(), i.Actor)
	return err
}

// Follow makes a waiting post go out with a newer version, one its owner has just saved.
func (b Book) Follow(ctx context.Context, ws, asset, revision string) error {
	_, err := b.Pool.Exec(ctx, `UPDATE scheduled_posts SET revision_id=$3 WHERE workspace_id=$1 AND asset_id=$2`, ws, asset, revision)
	return err
}

// Sent takes places out of a plan because the post was just sent there or taken
// down by hand. A plan with nothing left is forgotten.
func (b Book) Sent(ctx context.Context, ws, asset string, places []string, blog bool) error {
	if _, err := b.Pool.Exec(ctx, `DELETE FROM scheduled_posts WHERE workspace_id=$1 AND asset_id=$2 AND destinations <@ $3::text[]`,
		ws, asset, places); err != nil {
		return err
	}
	_, err := b.Pool.Exec(ctx, `UPDATE scheduled_posts SET email = email AND NOT $4,
		destinations = ARRAY(SELECT d FROM unnest(destinations) d WHERE d <> ALL($3::text[]))
		WHERE workspace_id=$1 AND asset_id=$2 AND destinations && $3::text[]`, ws, asset, places, blog)
	return err
}

// Cancel forgets the time. The post itself is untouched.
func (b Book) Cancel(ctx context.Context, ws, asset string) error {
	_, err := b.Pool.Exec(ctx, `DELETE FROM scheduled_posts WHERE workspace_id=$1 AND asset_id=$2`, ws, asset)
	return err
}

// Get returns the plan for one post, if it has one.
func (b Book) Get(ctx context.Context, ws, asset string) (Item, bool, error) {
	i, err := scan(b.Pool.QueryRow(ctx, `SELECT `+columns+` FROM scheduled_posts WHERE workspace_id=$1 AND asset_id=$2`, ws, asset))
	if errors.Is(err, pgx.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

// All lists what is waiting, soonest first.
func (b Book) All(ctx context.Context, ws string) ([]Item, error) {
	rows, err := b.Pool.Query(ctx, `SELECT `+columns+` FROM scheduled_posts WHERE workspace_id=$1 ORDER BY publish_at, asset_id LIMIT 500`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Item, error) { return scan(r) })
}

const (
	lease       = 5 * time.Minute
	maxAttempts = 5
)

// Runner publishes what is due.
type Runner struct {
	Book       Book
	Publishing *publishing.Service
	Newsletter *newsletter.List // nil: email is off
	Clock      func() time.Time
	Log        *slog.Logger
	Wake       <-chan struct{}
	After      func()        // runs once a post was handed over
	Patience   time.Duration // how long to wait for the blog copy; default 90s
}

// Run publishes until ctx ends. It sleeps until the next post is due, so posts
// go out on time however rarely it polls.
func (r *Runner) Run(ctx context.Context, poll time.Duration) {
	for ctx.Err() == nil {
		if err := r.Once(ctx); err != nil && ctx.Err() == nil {
			r.Log.ErrorContext(ctx, "schedule", "err", err.Error())
		}
		timer := time.NewTimer(r.sleep(ctx, poll))
		select {
		case <-ctx.Done():
		case <-r.Wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (r *Runner) sleep(ctx context.Context, poll time.Duration) time.Duration {
	var due *time.Time
	if err := r.Book.Pool.QueryRow(ctx, `SELECT min(greatest(publish_at, claimed_until)) FROM scheduled_posts WHERE problem=''`).Scan(&due); err != nil || due == nil {
		return poll
	}
	return min(max(due.Sub(r.Clock()), 0)+100*time.Millisecond, poll)
}

// Once publishes everything due now.
func (r *Runner) Once(ctx context.Context) error {
	for {
		now := r.Clock().UTC()
		i, err := scan(r.Book.Pool.QueryRow(ctx, `UPDATE scheduled_posts SET claimed_until=$2, attempts=attempts+1
			WHERE (workspace_id, asset_id) IN (SELECT workspace_id, asset_id FROM scheduled_posts
				WHERE problem='' AND publish_at <= $1 AND (claimed_until IS NULL OR claimed_until <= $1)
				ORDER BY publish_at LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING `+columns, now, now.Add(lease)))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := r.settle(ctx, i, r.publish(ctx, i)); err != nil {
			return err
		}
	}
}

// refusal is a reason that trying again will not change.
type refusal string

func (r refusal) Error() string { return string(r) }

// settle records how it went. The time and version are part of the condition, so
// a plan the owner changed meanwhile is left alone.
func (r *Runner) settle(ctx context.Context, i Item, failure error) error {
	const same = ` WHERE workspace_id=$1 AND asset_id=$2 AND publish_at=$3 AND revision_id=$4`
	var no refusal
	switch {
	case failure == nil:
		if r.After != nil {
			r.After()
		}
		_, err := r.Book.Pool.Exec(ctx, `DELETE FROM scheduled_posts`+same, i.Workspace, i.Asset, i.At, i.Revision)
		return err
	case ctx.Err() != nil:
		return ctx.Err() // the lease runs out and the next worker takes it
	case errors.As(failure, &no) || i.Attempts >= maxAttempts:
		r.Log.WarnContext(ctx, "scheduled post not published", "asset", i.Asset, "err", failure.Error())
		text := "It could not be published after several tries. Publish it yourself or choose a new time."
		if no != "" {
			text = string(no)
		}
		_, err := r.Book.Pool.Exec(ctx, `UPDATE scheduled_posts SET problem=$5, claimed_until=NULL`+same, i.Workspace, i.Asset, i.At, i.Revision, text)
		return err
	default:
		r.Log.WarnContext(ctx, "scheduled post delayed", "asset", i.Asset, "attempt", i.Attempts, "err", failure.Error())
		_, err := r.Book.Pool.Exec(ctx, `UPDATE scheduled_posts SET claimed_until=$5`+same, i.Workspace, i.Asset, i.At, i.Revision,
			r.Clock().UTC().Add(time.Duration(i.Attempts)*time.Minute))
		return err
	}
}

func (r *Runner) publish(ctx context.Context, i Item) error {
	ws, err1 := identity.Parse(i.Workspace)
	asset, err2 := identity.Parse(i.Asset)
	revision, err3 := identity.Parse(i.Revision)
	if err := errors.Join(err1, err2, err3); err != nil {
		return refusal("The plan could not be read. Choose the time again.")
	}
	all, err := r.Publishing.ListDestinations(ctx, ws)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, d := range i.Destinations {
		wanted[d] = true
	}
	// The blog goes first, so other places can name it as the original.
	var blogs, copies []publishing.Destination
	for _, d := range all {
		switch {
		case !wanted[d.ID.String()]:
		case d.Kind == ownedblog.Kind:
			blogs = append(blogs, d)
		default:
			copies = append(copies, d)
		}
	}
	if len(blogs)+len(copies) == 0 {
		return refusal("The places it was meant for are no longer connected.")
	}
	for _, d := range append(blogs, copies...) {
		op, err := r.enqueue(ctx, i, ws, asset, revision, d)
		if err != nil {
			return err
		}
		if d.Kind != ownedblog.Kind || op.IsZero() {
			continue
		}
		if err := r.wait(ctx, ws, op); err != nil {
			return err
		}
	}
	if !i.Email || r.Newsletter == nil {
		return nil
	}
	pubs, err := r.Publishing.ListPublications(ctx, ws, asset)
	if err != nil {
		return err
	}
	for _, p := range pubs {
		for _, d := range blogs {
			if p.DestinationID == d.ID && p.Status == publishing.StatusPublished {
				_, err := r.Newsletter.Queue(ctx, i.Workspace, p.RemoteContentID, i.Actor)
				if err != nil && !errors.Is(err, newsletter.ErrAlreadySent) && !errors.Is(err, newsletter.ErrNoSubscribers) {
					return err
				}
			}
		}
	}
	return nil
}

// enqueue asks for one delivery. It returns a zero id if that place already has this version.
func (r *Runner) enqueue(ctx context.Context, i Item, ws, asset, revision identity.ID, d publishing.Destination) (identity.ID, error) {
	var none identity.ID
	actor := publishing.Actor{Type: "user", ID: i.Actor}
	var caps publishing.Capabilities
	_ = json.Unmarshal(d.Capabilities, &caps)
	pubs, err := r.Publishing.ListPublications(ctx, ws, asset)
	if err != nil {
		return none, err
	}
	var pub publishing.Publication
	original := ""
	for _, p := range pubs {
		if p.DestinationID == d.ID {
			pub = p
		}
		if strings.HasPrefix(p.RemoteURL, "https://") && p.RemoteURL == p.CanonicalURL && p.Status == publishing.StatusPublished {
			original = p.RemoteURL
		}
	}
	draft := i.Draft && caps.Draft && (pub.RemoteContentID == "" || pub.Draft)
	if pub.RemoteContentID != "" && pub.DeliveredRevisionID != nil && *pub.DeliveredRevisionID == revision && pub.Draft == draft {
		return none, nil
	}
	if pub.ID.IsZero() {
		if !caps.CanonicalURL || d.Kind == ownedblog.Kind {
			original = ""
		}
		if pub, err = r.Publishing.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: ws, Actor: actor, RequestID: "schedule",
			AssetID: asset, DestinationID: d.ID, CanonicalURL: original}); err != nil {
			return none, err
		}
	}
	cmd := publishing.EnqueueCommand{WorkspaceID: ws, Actor: actor, RequestID: "schedule", PublicationID: pub.ID, Type: publishing.OpUpdate,
		DesiredRevisionID: &revision, Draft: draft}
	if pub.RemoteContentID == "" {
		cmd.Type = publishing.OpCreate
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{pub.ID.String(), string(cmd.Type), i.Revision, i.At.UTC().Format(time.RFC3339Nano)}, "\x00")))
	cmd.IdempotencyKey = "schedule-" + hex.EncodeToString(sum[:])
	res, err := r.Publishing.EnqueueOperation(ctx, cmd)
	if errors.Is(err, publishing.ErrStateInvalid) || errors.Is(err, publishing.ErrCapability) {
		return none, refusal("It could not be published in its current state. Open the post and publish it from there.")
	}
	return res.Operation.ID, err
}

// wait gives the blog copy time to appear, because the rest builds on it.
func (r *Runner) wait(ctx context.Context, ws, id identity.ID) error {
	patience := r.Patience
	if patience == 0 {
		patience = 90 * time.Second
	}
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); {
		op, err := r.Publishing.GetOperation(ctx, ws, id)
		if err != nil {
			return err
		}
		switch op.Status {
		case publishing.OpSucceeded:
			return nil
		case publishing.OpFailedTerminal:
			return refusal("The blog did not accept it: " + op.LastErrorMessage + ".")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("the blog copy is still on its way")
}
