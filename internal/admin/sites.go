// Connecting a publishing site: WordPress, Ghost or Hashnode. The owner pastes
// the site's credentials, HCI checks them with the site, keeps them encrypted
// and registers the destination. They are never shown again.
package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/dhawalhost/hci/internal/adapters/cms"
	"github.com/dhawalhost/hci/internal/adapters/ghost"
	"github.com/dhawalhost/hci/internal/adapters/hashnode"
	"github.com/dhawalhost/hci/internal/adapters/wordpress"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// SiteField is one box on a site's connect form.
type SiteField struct {
	Name, Label, Placeholder, Help, Input string
	Optional                              bool
}

// Site is a kind of publishing site the owner can connect.
type Site struct {
	Kind, Name, Help string
	Fields           []SiteField
	// Check asks the site whether the credentials work. It returns the id the
	// destination is registered under, and the settings to keep (cleaned up).
	Check func(ctx context.Context, values map[string]string) (account string, keep cms.Account, err error)
}

// DefaultSites are the sites HCI can publish to, reached through h. checkURL
// validates the address a person typed.
func DefaultSites(h cms.Doer, checkURL func(string) (*url.URL, error)) []Site {
	none := secrets.Env{} // the adapters used here only check; they never resolve a reference
	site := func(v map[string]string) (string, error) {
		u, err := checkURL(strings.TrimSpace(v["site"]))
		if err != nil {
			return "", errBadSite
		}
		return strings.TrimRight(u.String(), "/"), nil
	}
	return []Site{
		{Kind: wordpress.Kind, Name: "WordPress",
			Help: "On your site: Users, Profile, Application Passwords. Name one “HCI” and copy the password it shows once. The site must allow the REST API and use https.",
			Fields: []SiteField{
				{Name: "site", Label: "Site address", Input: "url", Placeholder: "https://example.com"},
				{Name: "user", Label: "Username", Input: "text"},
				{Name: "password", Label: "Application password", Input: "password"}},
			Check: func(ctx context.Context, v map[string]string) (string, cms.Account, error) {
				base, err := site(v)
				if err != nil {
					return "", nil, err
				}
				acct := cms.Account{"site": base, "user": strings.TrimSpace(v["user"]), "password": strings.TrimSpace(v["password"])}
				id, err := wordpress.New(h, none).CheckAccount(ctx, acct)
				return id, acct, err
			}},
		{Kind: ghost.Kind, Name: "Ghost",
			Help: "In Ghost admin: Settings, Integrations, Add custom integration. Copy the Admin API key (it looks like 64f…:9ab…). Not the Content API key.",
			Fields: []SiteField{
				{Name: "site", Label: "Site address", Input: "url", Placeholder: "https://example.ghost.io"},
				{Name: "key", Label: "Admin API key", Input: "password"}},
			Check: func(ctx context.Context, v map[string]string) (string, cms.Account, error) {
				base, err := site(v)
				if err != nil {
					return "", nil, err
				}
				acct := cms.Account{"site": base, "key": strings.TrimSpace(v["key"])}
				id, err := ghost.New(h, none).CheckAccount(ctx, acct)
				return id, acct, err
			}},
		{Kind: hashnode.Kind, Name: "Hashnode",
			Help: "On Hashnode: Account settings, Developer, Generate new token. Hashnode cannot unpublish a post, so taking one down is done on Hashnode.",
			Fields: []SiteField{
				{Name: "token", Label: "Personal access token", Input: "password"},
				{Name: "publication", Label: "Publication id", Input: "text", Optional: true,
					Help: "Leave empty to use your first publication."}},
			Check: func(ctx context.Context, v map[string]string) (string, cms.Account, error) {
				token := strings.TrimSpace(v["token"])
				pubs, err := hashnode.New(h, none).Publications(ctx, token)
				if err != nil {
					return "", nil, err
				}
				want := strings.TrimSpace(v["publication"])
				for _, p := range pubs {
					if want == "" || p.ID == want {
						u, _ := url.Parse(p.URL)
						host := p.ID
						if u != nil && u.Host != "" {
							host = u.Host
						}
						return host, cms.Account{"token": token, "publication": p.ID}, nil
					}
				}
				return "", nil, errNoPublication
			}},
	}
}

var (
	errBadSite       = errors.New("the site address is not valid")
	errNoPublication = errors.New("that token has no such publication")
)

func (s *server) siteByKind(kind string) (Site, bool) {
	for _, x := range s.svc.Sites {
		if x.Kind == kind {
			return x, true
		}
	}
	return Site{}, false
}

// connectSite checks the credentials with the site, keeps them encrypted and
// registers the destination, or replaces the credentials of one already there.
func (s *server) connectSite(w http.ResponseWriter, r *http.Request, sess session) {
	refuse := func(msg string) { s.showConnections(w, r, sess, http.StatusUnprocessableEntity, msg) }
	site, ok := s.siteByKind(r.PathValue("kind"))
	if !ok || s.svc.Keys == nil {
		refuse("Set HCI_SECRETS_KEY on the server first.")
		return
	}
	values := map[string]string{}
	for _, f := range site.Fields {
		v := strings.TrimSpace(r.PostForm.Get(f.Name))
		if v == "" && !f.Optional {
			refuse("Fill in " + strings.ToLower(f.Label) + ".")
			return
		}
		if len(v) > 2048 {
			refuse(f.Label + " is too long.")
			return
		}
		values[f.Name] = v
	}
	ctx := r.Context()
	account, keep, err := site.Check(ctx, values)
	if err != nil {
		s.log.Warn("site check failed", "site", site.Kind, "err", err.Error())
		switch {
		case errors.Is(err, errBadSite):
			refuse("That site address is not valid. Use the https:// address of a public site.")
		case errors.Is(err, errNoPublication):
			refuse("That token has no publication with that id.")
		default:
			refuse(site.Name + " did not accept those details, or could not be reached.")
		}
		return
	}
	sum := sha256.Sum256([]byte(strings.ToLower(account)))
	ref, err := s.svc.Keys.Put(ctx, s.ws, strings.ToUpper(site.Kind)+"_"+strings.ToUpper(hex.EncodeToString(sum[:8])), keep.Encode())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	_, act := actor(sess)
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, d := range dests {
		if d.Kind == site.Kind && strings.EqualFold(d.AccountID, account) {
			if err := s.svc.Publishing.SetDestinationKey(ctx, s.ws, act, request, d.ID, ref); err != nil {
				s.fail(w, r, sess, err, "")
				return
			}
			http.Redirect(w, r, "/connections?ok=1", http.StatusSeeOther)
			return
		}
	}
	if _, err := s.svc.Publishing.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: s.ws, Actor: act,
		RequestID: request, Kind: site.Kind, AccountID: account, ConfigRef: ref}); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/connections?ok=1", http.StatusSeeOther)
}
