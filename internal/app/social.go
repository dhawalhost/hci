package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/secrets"
	"github.com/dhawalhost/hci/internal/social"
)

// NewSocial returns what gives a workspace its account on the social web. Other
// servers are reached over public HTTPS only, never at a private address.
func NewSocial(db *postgres.DB, sec secrets.Combined, blogBaseURL string, log *slog.Logger) func(identity.ID) *social.Service {
	client := plugins.NewClient()
	return func(ws identity.ID) *social.Service {
		posts := blog.PostgresStore{Pool: db.Pool, WorkspaceID: ws.String()}
		return &social.Service{Pool: db.Pool, Workspace: ws, Base: blogBaseURL, Keys: sec, HTTP: client, Log: log, Clock: time.Now,
			Article: func(ctx context.Context, id string) (social.Article, bool, error) {
				return posts.SocialArticle(ctx, blogBaseURL, id)
			}}
	}
}
