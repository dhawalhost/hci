package blog

import (
	"context"
	"errors"
)

// Invite is what a reader sees about the friends they brought.
type Invite struct {
	Code            string
	Friends, Needed int
	Reward          string // the label they get for it; empty: none
}

// Left is how many friends are still missing.
func (i Invite) Left() int { return max(0, i.Needed-i.Friends) }

type inviteStore interface {
	// Invite is nil while the owner has not turned this on.
	Invite(ctx context.Context, session string) (*Invite, error)
}

func (s PostgresStore) Invite(ctx context.Context, session string) (*Invite, error) {
	var i Invite
	err := notThere(s.Pool.QueryRow(ctx, `SELECT code, friends, needed, reward FROM blog_invite($1,$2)`, s.WorkspaceID, session).Scan(&i.Code, &i.Friends, &i.Needed, &i.Reward))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return &i, err
}
