package social

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/identity"
)

const keyName = "SOCIAL_KEY"

// MaxNote is how long a note can be. Many servers cut or fold longer ones.
const MaxNote = 500

var (
	// ErrOff means the account does not exist or is turned off.
	ErrOff = errors.New("social: the account is off")
	// ErrNobody means no account was found at that address.
	ErrNobody = errors.New("no account was found there")
	// ErrBlocked means the account, or its server, is blocked.
	ErrBlocked = errors.New("that account or its server is blocked")
	// ErrNoItem means there is no such post, or it cannot be shared or answered.
	ErrNoItem = errors.New("that is not here any more")
	// ErrLength means a note is empty or too long.
	ErrLength = fmt.Errorf("write between 1 and %d characters", MaxNote)
	// errRefused marks an answer from another server that trying again will not change.
	errRefused = errors.New("social: refused")
)

// Doer sends a request. It must refuse addresses that are not on the public
// internet: the addresses come from strangers.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Keys keeps the account's private key, encrypted.
type Keys interface {
	Put(ctx context.Context, ws identity.ID, name, value string) (string, error)
	Resolve(ws identity.ID, ref string) (string, error)
}

// Service is one blog's account. The editor and the worker both use it.
type Service struct {
	Pool      *pgxpool.Pool
	Workspace identity.ID
	Base      string // the blog's address, without a slash at the end
	Keys      Keys
	HTTP      Doer
	Log       *slog.Logger
	Clock     func() time.Time
	// Article reads a live post. False: there is none.
	Article func(ctx context.Context, id string) (Article, bool, error)
	// PlainHTTP reaches other servers without TLS. For tests only.
	PlainHTTP bool
}

func (s *Service) ws() string { return s.Workspace.String() }

type querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Account reads the settings. The zero value is an account nobody set up.
func (s *Service) Account(ctx context.Context) (Account, error) {
	var a Account
	var v string
	err := s.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, s.ws(), Setting).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(v), &a)
	}
	return a, err
}

// Save sets the account up or changes it. The handle stays once it is chosen:
// followers know the account by it. Posts that are live when it is turned on are
// not sent to anybody, so nobody gets a flood of old posts.
func (s *Service) Save(ctx context.Context, handle, about string, on bool) (Account, error) {
	a, err := s.Account(ctx)
	if err != nil {
		return a, err
	}
	was := a.On
	if a.PublicKey == "" {
		if !ValidHandle(handle) {
			return a, errors.New("a name can have up to 30 small letters, digits and _, and starts and ends with a letter or digit")
		}
		private, public, err := newKey()
		if err != nil {
			return a, err
		}
		if _, err := s.Keys.Put(ctx, s.Workspace, keyName, private); err != nil {
			return a, err
		}
		a.Handle, a.PublicKey, a.Since = handle, public, s.Clock().UTC().Truncate(time.Second)
	}
	if utf8.RuneCountInString(about) > MaxNote {
		return a, fmt.Errorf("the text about the blog can hold %d characters", MaxNote)
	}
	a.About, a.On = about, on
	v, err := json.Marshal(a)
	if err != nil {
		return a, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if on && !was {
			if _, err := tx.Exec(ctx, `INSERT INTO social_posts (workspace_id, post_id, version, told, gone)
				SELECT workspace_id, id, version, false, removed_at IS NOT NULL FROM owned_blog_posts WHERE workspace_id=$1
				ON CONFLICT DO NOTHING`, s.ws()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
			ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, s.ws(), Setting, string(v))
		return err
	})
	return a, err
}

// Changed tells followers that the name, text or picture of the account changed.
func (s *Service) Changed(ctx context.Context, name, icon, image string) error {
	a, err := s.Account(ctx)
	if err != nil || !a.On {
		return err
	}
	return s.fanOut(ctx, s.Pool, Wrap(s.Base, "Update", Profile(s.Base, a, name, icon, image)))
}

// Person is an account on another server.
type Person struct {
	ID                              int64
	URI, Handle, Name, URL, Picture string
	Inbox, SharedInbox              string
	KeyID, PublicKey                string
	Fetched                         time.Time
	Follower                        bool
	Followed                        string // "", "asked" or "yes": whether the blog follows them
	FollowURI                       string
	Blocked                         bool
}

const personCols = `p.id, p.uri, p.handle, p.name, p.url, p.picture, p.inbox, p.shared_inbox, p.key_id, p.public_key, p.fetched_at, p.follower_since IS NOT NULL, p.followed, p.follow_uri, p.blocked`

// Item is something written on the social web.
type Item struct {
	ID                            int64
	Person                        int64 // 0: the blog itself
	Name, Handle, Profile, Avatar string
	URI, URL, Title, Warning      string
	HTML                          string // cleaned
	Pictures                      []Picture
	Answers                       string
	Private, Liked, Boosted       bool
	Booster                       string // who the blog follows passed it on
	At                            time.Time
}

type Picture struct {
	URL string `json:"url"`
	Alt string `json:"alt"`
}

const itemCols = `i.id, COALESCE(i.person_id,0), COALESCE(p.name,''), COALESCE(p.handle,''), COALESCE(p.url,''), COALESCE(p.picture,''), i.uri, i.url, i.title, i.warning, i.html, i.pictures,
	i.answers, i.private, i.like_uri<>'', i.boost_uri<>'', COALESCE(b.name,''), i.at`

const itemFrom = ` FROM social_items i LEFT JOIN social_people p ON p.id=i.person_id LEFT JOIN social_people b ON b.id=i.boosted_by `

// Page is how many items a list shows.
const Page = 40

// Feed is what people the blog follows wrote or passed on, newest first, before a
// time if it is given.
func (s *Service) Feed(ctx context.Context, before time.Time) ([]Item, error) {
	return s.items(ctx, `i.followed AND NOT COALESCE(p.blocked,false)`, before)
}

// Notes are the blog's own, newest first.
func (s *Service) Notes(ctx context.Context, before time.Time) ([]Item, error) {
	return s.items(ctx, `i.person_id IS NULL`, before)
}

func (s *Service) items(ctx context.Context, where string, before time.Time) ([]Item, error) {
	if before.IsZero() {
		before = s.Clock().Add(time.Hour)
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+itemCols+itemFrom+`WHERE i.workspace_id=$1 AND i.at<$2 AND `+where+` ORDER BY i.at DESC, i.id DESC LIMIT $3`, s.ws(), before, Page)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
}

// Notice is something that happened to the blog's account.
type Notice struct {
	ID                            int64
	Kind                          string // follow, like, boost, reply, mention
	Person                        int64
	Name, Handle, Profile, Avatar string
	Followed                      string
	Post, PostTitle               string // the slug and title of the post it is about
	Item                          int64
	Seen                          bool
	At                            time.Time
	About                         *Item `db:"-"` // the reply or mention, or the note that was liked
}

// Notices are the newest things people did.
func (s *Service) Notices(ctx context.Context, before int64) ([]Notice, error) {
	rows, err := s.Pool.Query(ctx, `SELECT n.id, n.kind, p.id, p.name, p.handle, p.url, p.picture, p.followed, COALESCE(o.slug,''), COALESCE(o.title,''), COALESCE(n.item_id,0), n.seen, n.at
		FROM social_notices n JOIN social_people p ON p.id=n.person_id LEFT JOIN owned_blog_posts o ON o.workspace_id=n.workspace_id AND o.id=n.post_id
		WHERE n.workspace_id=$1 AND NOT p.blocked AND ($2=0 OR n.id<$2) ORDER BY n.id DESC LIMIT $3`, s.ws(), before, Page)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Notice])
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, n := range list {
		ids = append(ids, n.Item)
	}
	rows, err = s.Pool.Query(ctx, `SELECT `+itemCols+itemFrom+`WHERE i.workspace_id=$1 AND i.id=ANY($2)`, s.ws(), ids)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
	if err != nil {
		return nil, err
	}
	for i := range list {
		for j := range items {
			if items[j].ID == list[i].Item {
				list[i].About = &items[j]
			}
		}
	}
	return list, nil
}

// Unseen counts what nobody has looked at yet.
func (s *Service) Unseen(ctx context.Context) (n int, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT count(*) FROM social_notices n JOIN social_people p ON p.id=n.person_id WHERE n.workspace_id=$1 AND NOT n.seen AND NOT p.blocked`, s.ws()).Scan(&n)
	return n, err
}

// Seen marks notices up to one as read.
func (s *Service) Seen(ctx context.Context, upTo int64) error {
	_, err := s.Pool.Exec(ctx, `UPDATE social_notices SET seen=true WHERE workspace_id=$1 AND id<=$2 AND NOT seen`, s.ws(), upTo)
	return err
}

// People lists who follows the blog, whom it follows and who is blocked.
func (s *Service) People(ctx context.Context) ([]Person, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+personCols+` FROM social_people p
		WHERE p.workspace_id=$1 AND (p.follower_since IS NOT NULL OR p.followed<>'' OR p.blocked) ORDER BY lower(p.name), p.id LIMIT 1000`, s.ws())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Person])
}

func (s *Service) person(ctx context.Context, q querier, where string, arg any) (Person, error) {
	rows, err := q.Query(ctx, `SELECT `+personCols+` FROM social_people p WHERE p.workspace_id=$1 AND p.`+where+`=$2`, s.ws(), arg)
	if err != nil {
		return Person{}, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Person])
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNobody
	}
	return p, err
}

func (s *Service) blockedHost(ctx context.Context, uri string) (bool, error) {
	var yes bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM social_blocked_servers WHERE workspace_id=$1 AND host=$2)`, s.ws(), Host(uri)).Scan(&yes)
	return yes, err
}

// BlockedServers lists servers nothing is taken from.
func (s *Service) BlockedServers(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT host FROM social_blocked_servers WHERE workspace_id=$1 ORDER BY host`, s.ws())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// key is the account's private key, or ErrOff.
func (s *Service) key(ctx context.Context) (*rsa.PrivateKey, error) {
	a, err := s.Account(ctx)
	if err != nil {
		return nil, err
	}
	if !a.On {
		return nil, ErrOff
	}
	text, err := s.Keys.Resolve(s.Workspace, "db:"+keyName)
	if err != nil {
		return nil, err
	}
	return parsePrivate(text)
}

const maxAnswer = 1 << 20

func (s *Service) scheme() string {
	if s.PlainHTTP {
		return "http"
	}
	return "https"
}

// get reads a JSON document from another server, following up to three redirects.
// It returns where the document was in the end.
func (s *Service) get(ctx context.Context, address, accept string, key *rsa.PrivateKey) (map[string]any, string, error) {
	for range 4 {
		u, err := url.Parse(address)
		if err != nil || u.Scheme != s.scheme() || u.Host == "" {
			return nil, "", fmt.Errorf("%w: not a web address", errRefused)
		}
		u.Fragment = ""
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %v", errRefused, err)
		}
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", "HCI (+"+s.Base+")")
		if key != nil {
			if err := sign(req, keyID(s.Base), key, nil, s.Clock()); err != nil {
				return nil, "", err
			}
		}
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return nil, "", err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
		_ = resp.Body.Close()
		if err != nil {
			return nil, "", err
		}
		switch {
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			to, err := u.Parse(resp.Header.Get("Location"))
			if err != nil || resp.Header.Get("Location") == "" {
				return nil, "", fmt.Errorf("%w: bad redirect", errRefused)
			}
			address = to.String()
			continue
		case refused(resp.StatusCode):
			return nil, "", fmt.Errorf("%w: %s answered %d", errRefused, u.Host, resp.StatusCode)
		case resp.StatusCode != http.StatusOK:
			return nil, "", fmt.Errorf("%s answered %d", u.Host, resp.StatusCode)
		case len(body) > maxAnswer:
			return nil, "", fmt.Errorf("%w: the answer is too large", errRefused)
		// A file somebody uploaded to a server must not pass for one of its accounts.
		case !strings.Contains(resp.Header.Get("Content-Type"), "json"):
			return nil, "", fmt.Errorf("%w: the answer is not JSON", errRefused)
		}
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, "", fmt.Errorf("%w: the answer is not JSON", errRefused)
		}
		return doc, u.String(), nil
	}
	return nil, "", fmt.Errorf("%w: too many redirects", errRefused)
}

// refused reports whether asking again is pointless.
func refused(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return false // 401: they may just not have reached our key
	}
	return status >= 400 && status < 500
}

// document reads an ActivityPub document and makes sure it is what its server says
// lives at that address.
func (s *Service) document(ctx context.Context, address string) (map[string]any, error) {
	key, err := s.key(ctx)
	if err != nil {
		return nil, err
	}
	for range 2 {
		doc, at, err := s.get(ctx, address, `application/ld+json; profile="https://www.w3.org/ns/activitystreams", application/activity+json`, key)
		if err != nil {
			return nil, err
		}
		id := text(doc, "id")
		if id == at {
			return doc, nil
		}
		address = id // ask for it by its own name, once
	}
	return nil, fmt.Errorf("%w: the document has another address", errRefused)
}

var personKinds = map[string]bool{"Person": true, "Service": true, "Application": true, "Organization": true, "Group": true}

// fetchPerson reads an account from its server and keeps it.
func (s *Service) fetchPerson(ctx context.Context, uri string) (Person, error) {
	doc, err := s.document(ctx, uri)
	if err != nil {
		return Person{}, err
	}
	return s.keepPerson(ctx, doc)
}

func (s *Service) keepPerson(ctx context.Context, doc map[string]any) (Person, error) {
	id, name := text(doc, "id"), text(doc, "preferredUsername")
	key, _ := doc["publicKey"].(map[string]any)
	inbox := text(doc, "inbox")
	if !personKinds[text(doc, "type")] || id == Actor(s.Base) || name == "" || !s.reachable(inbox) || text(key, "owner") != id {
		return Person{}, fmt.Errorf("%w: not an account", errRefused)
	}
	if _, err := parsePublic(text(key, "publicKeyPem")); err != nil {
		return Person{}, fmt.Errorf("%w: the account has no usable key", errRefused)
	}
	ends, _ := doc["endpoints"].(map[string]any)
	shared := text(ends, "sharedInbox")
	if !s.reachable(shared) {
		shared = ""
	}
	p := Person{URI: id, Handle: cut(name, 100) + "@" + Host(id), Name: words(text(doc, "name"), 100), URL: link(doc["url"]), Picture: link(doc["icon"]),
		Inbox: inbox, SharedInbox: shared, KeyID: text(key, "id"), PublicKey: text(key, "publicKeyPem")}
	if p.Name == "" {
		p.Name = cut(name, 100)
	}
	if !webAddress(p.URL) {
		p.URL = id
	}
	if !webAddress(p.Picture) {
		p.Picture = ""
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO social_people (workspace_id, uri, handle, name, url, picture, inbox, shared_inbox, key_id, public_key, fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (workspace_id, uri) DO UPDATE SET handle=EXCLUDED.handle, name=EXCLUDED.name, url=EXCLUDED.url, picture=EXCLUDED.picture, inbox=EXCLUDED.inbox,
			shared_inbox=EXCLUDED.shared_inbox, key_id=EXCLUDED.key_id, public_key=EXCLUDED.public_key, fetched_at=EXCLUDED.fetched_at`,
		s.ws(), p.URI, p.Handle, p.Name, p.URL, p.Picture, p.Inbox, p.SharedInbox, p.KeyID, p.PublicKey, s.Clock())
	if err != nil {
		return p, err
	}
	return s.person(ctx, s.Pool, "uri", id)
}

func (s *Service) reachable(address string) bool {
	return webAddress(address) && strings.HasPrefix(address, s.scheme()+"://")
}

// Find looks up an account by @name@server or by its address, and keeps it.
func (s *Service) Find(ctx context.Context, asked string) (Person, error) {
	asked = strings.TrimSpace(asked)
	address := asked
	if !webAddress(asked) {
		name, host, ok := strings.Cut(strings.TrimPrefix(asked, "@"), "@")
		host = strings.ToLower(host)
		if u, err := url.Parse("https://" + host); !ok || name == "" || err != nil || u.Host != host || u.Hostname() == "" {
			return Person{}, errors.New("write it as @name@server")
		}
		doc, _, err := s.get(ctx, s.scheme()+"://"+host+"/.well-known/webfinger?resource="+url.QueryEscape("acct:"+name+"@"+host), "application/jrd+json, application/json", nil)
		if err != nil {
			return Person{}, fmt.Errorf("%w: %v", ErrNobody, err)
		}
		address = ""
		for _, l := range list(doc["links"]) {
			m, _ := l.(map[string]any)
			if t := text(m, "type"); text(m, "rel") == "self" && (strings.Contains(t, "activity+json") || strings.Contains(t, "activitystreams")) {
				address = text(m, "href")
				break
			}
		}
	}
	if blocked, err := s.blockedHost(ctx, address); err != nil || blocked {
		return Person{}, errors.Join(err, ErrBlocked)
	}
	p, err := s.fetchPerson(ctx, address)
	if err != nil {
		return p, fmt.Errorf("%w: %w", ErrNobody, err)
	}
	return p, nil
}

// send queues one message for one inbox.
func (s *Service) send(ctx context.Context, q querier, inbox string, message map[string]any) error {
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO social_deliveries (workspace_id, inbox, body) VALUES ($1,$2,$3)`, s.ws(), inbox, string(body))
	return err
}

// fanOut queues a message for every follower, once for each server that allows it,
// and for the people named.
func (s *Service) fanOut(ctx context.Context, q querier, message map[string]any, also ...int64) error {
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO social_deliveries (workspace_id, inbox, body)
		SELECT DISTINCT workspace_id, COALESCE(NULLIF(shared_inbox,''), inbox), $2 FROM social_people
		WHERE workspace_id=$1 AND NOT blocked AND (follower_since IS NOT NULL OR id=ANY($3))`, s.ws(), string(body), also)
	return err
}

func (s *Service) say(kind string, object any, to, cc []string) map[string]any {
	m := map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": activity(s.Base), "type": kind, "actor": Actor(s.Base), "object": object}
	if to != nil {
		m["to"] = to
	}
	if cc != nil {
		m["cc"] = cc
	}
	return m
}

// undo takes back an earlier message.
func (s *Service) undo(kind, id string, object any, to, cc []string) map[string]any {
	inner := map[string]any{"id": id, "type": kind, "actor": Actor(s.Base), "object": object}
	return s.say("Undo", inner, to, cc)
}

// Follow asks an account to send what it writes.
func (s *Service) Follow(ctx context.Context, id int64) error {
	return s.withPerson(ctx, id, func(tx pgx.Tx, p Person) error {
		if p.Blocked {
			return ErrBlocked
		}
		if p.Followed != "" {
			return nil
		}
		m := s.say("Follow", p.URI, []string{p.URI}, nil)
		if _, err := tx.Exec(ctx, `UPDATE social_people SET followed='asked', follow_uri=$2 WHERE id=$1`, id, m["id"]); err != nil {
			return err
		}
		return s.send(ctx, tx, p.Inbox, m)
	})
}

// Unfollow stops it. What came in stays until it is old.
func (s *Service) Unfollow(ctx context.Context, id int64) error {
	return s.withPerson(ctx, id, func(tx pgx.Tx, p Person) error { return s.unfollow(ctx, tx, p) })
}

func (s *Service) unfollow(ctx context.Context, tx pgx.Tx, p Person) error {
	if p.Followed == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE social_people SET followed='', follow_uri='' WHERE id=$1`, p.ID); err != nil {
		return err
	}
	return s.send(ctx, tx, p.Inbox, s.undo("Follow", p.FollowURI, p.URI, []string{p.URI}, nil))
}

// Block takes nothing more from an account and sends it nothing.
func (s *Service) Block(ctx context.Context, id int64) error {
	return s.withPerson(ctx, id, func(tx pgx.Tx, p Person) error { return s.block(ctx, tx, p) })
}

func (s *Service) block(ctx context.Context, tx pgx.Tx, p Person) error {
	if err := s.unfollow(ctx, tx, p); err != nil {
		return err
	}
	if p.Follower {
		follow := map[string]any{"type": "Follow", "actor": p.URI, "object": Actor(s.Base)}
		if err := s.send(ctx, tx, p.Inbox, s.say("Reject", follow, []string{p.URI}, nil)); err != nil {
			return err
		}
	}
	// The Block is what tells Bridgy Fed to stop copying to Bluesky.
	if err := s.send(ctx, tx, p.Inbox, s.say("Block", p.URI, []string{p.URI}, nil)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE social_people SET blocked=true, follower_since=NULL WHERE id=$1`, p.ID)
	return err
}

// Unblock lets an account back in. It has to follow again by itself.
func (s *Service) Unblock(ctx context.Context, id int64) error {
	return s.withPerson(ctx, id, func(tx pgx.Tx, p Person) error {
		if !p.Blocked {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE social_people SET blocked=false WHERE id=$1`, id); err != nil {
			return err
		}
		return s.send(ctx, tx, p.Inbox, s.undo("Block", activity(s.Base), p.URI, []string{p.URI}, nil))
	})
}

func (s *Service) withPerson(ctx context.Context, id int64, fn func(pgx.Tx, Person) error) error {
	if a, err := s.Account(ctx); err != nil || !a.On {
		return errors.Join(err, ErrOff)
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM social_people WHERE workspace_id=$1 AND id=$2 FOR UPDATE`, s.ws(), id); err != nil {
			return err
		}
		p, err := s.person(ctx, tx, "id", id)
		if err != nil {
			return err
		}
		return fn(tx, p)
	})
}

// BlockServer blocks everybody on a server, also those not known yet.
func (s *Service) BlockServer(ctx context.Context, host string, on bool) error {
	host = strings.ToLower(strings.TrimSpace(host))
	if u, err := url.Parse("https://" + host); err != nil || u.Host != host || u.Hostname() == "" {
		return errors.New("write the server as example.social")
	}
	if !on {
		_, err := s.Pool.Exec(ctx, `DELETE FROM social_blocked_servers WHERE workspace_id=$1 AND host=$2`, s.ws(), host)
		return err
	}
	if host == Host(s.Base) {
		return errors.New("that is your own blog")
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO social_blocked_servers (workspace_id, host) VALUES ($1,$2) ON CONFLICT DO NOTHING`, s.ws(), host); err != nil {
			return err
		}
		// Nothing they wrote stays either.
		_, err := tx.Exec(ctx, `DELETE FROM social_people WHERE workspace_id=$1 AND lower(split_part(split_part(uri, '://', 2), '/', 1))=$2`, s.ws(), host)
		return err
	})
}

func (s *Service) item(ctx context.Context, q querier, id int64) (Item, error) {
	rows, err := q.Query(ctx, `SELECT `+itemCols+itemFrom+`WHERE i.workspace_id=$1 AND i.id=$2`, s.ws(), id)
	if err != nil {
		return Item{}, err
	}
	it, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Item])
	if errors.Is(err, pgx.ErrNoRows) {
		return it, ErrNoItem
	}
	return it, err
}

// Like tells the writer of an item that the blog likes it, or takes that back.
func (s *Service) Like(ctx context.Context, id int64, on bool) error {
	return s.react(ctx, id, on, "Like", "like_uri")
}

// Boost passes an item on to the blog's followers, or takes that back.
func (s *Service) Boost(ctx context.Context, id int64, on bool) error {
	return s.react(ctx, id, on, "Announce", "boost_uri")
}

func (s *Service) react(ctx context.Context, id int64, on bool, kind, column string) error {
	if a, err := s.Account(ctx); err != nil || !a.On {
		return errors.Join(err, ErrOff)
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var had string
		err := tx.QueryRow(ctx, `SELECT `+column+` FROM social_items WHERE workspace_id=$1 AND id=$2 AND person_id IS NOT NULL FOR UPDATE`, s.ws(), id).Scan(&had)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoItem
		}
		if err != nil || (had != "") == on {
			return err
		}
		it, err := s.item(ctx, tx, id)
		if err != nil {
			return err
		}
		p, err := s.person(ctx, tx, "id", it.Person)
		if err != nil {
			return err
		}
		if p.Blocked {
			return ErrBlocked
		}
		var to, cc []string
		if kind == "Announce" {
			if it.Private {
				return ErrNoItem
			}
			to, cc = []string{Public}, []string{p.URI, followers(s.Base)}
		} else {
			to = []string{p.URI}
		}
		var m map[string]any
		uri := ""
		if on {
			m = s.say(kind, it.URI, to, cc)
			m["published"] = stamp(s.Clock())
			uri, _ = m["id"].(string)
		} else {
			m = s.undo(kind, had, it.URI, to, cc)
		}
		if _, err := tx.Exec(ctx, `UPDATE social_items SET `+column+`=$2 WHERE id=$1`, id, uri); err != nil {
			return err
		}
		if kind == "Announce" {
			return s.fanOut(ctx, tx, m, p.ID)
		}
		return s.send(ctx, tx, p.Inbox, m)
	})
}

// Write sends a note to the followers, or an answer to an item. An answer to a
// private message stays private.
func (s *Service) Write(ctx context.Context, typed string, answers int64) error {
	typed = strings.TrimSpace(strings.ReplaceAll(typed, "\r\n", "\n"))
	if n := utf8.RuneCountInString(typed); n == 0 || n > MaxNote {
		return ErrLength
	}
	if a, err := s.Account(ctx); err != nil || !a.On {
		return errors.Join(err, ErrOff)
	}
	var above Item
	people, named := map[string]string{}, map[int64]Person{}
	if answers != 0 {
		var err error
		if above, err = s.item(ctx, s.Pool, answers); err != nil {
			return err
		}
		if above.Person != 0 {
			p, err := s.person(ctx, s.Pool, "id", above.Person)
			if err != nil {
				return err
			}
			if p.Blocked {
				return ErrBlocked
			}
			named[p.ID] = p
			people[strings.ToLower(p.Handle)] = p.URL
			// Their server only tells them if they are named.
			if !strings.Contains(strings.ToLower(typed), "@"+strings.ToLower(p.Handle)) {
				typed = "@" + p.Handle + " " + typed
			}
		}
	}
	// A private answer names nobody else, or it would reach them too.
	for _, m := range linkRe.FindAllString(typed, -1) {
		if m[0] != '@' || above.Private || len(named) >= 5 || people[strings.ToLower(m[1:])] != "" {
			continue
		}
		if p, err := s.Find(ctx, m); err == nil && !p.Blocked {
			named[p.ID] = p
			people[strings.ToLower(m[1:])] = p.URL
		}
	}
	key := token()
	uri, body, now := NoteURI(s.Base, key), paragraphs(typed, people), s.Clock().UTC()
	to, cc := []string{Public}, []string{followers(s.Base)}
	if above.Private {
		to, cc = []string{}, nil
	}
	var tags []map[string]string
	var ids []int64
	for id, p := range named {
		ids = append(ids, id)
		tags = append(tags, map[string]string{"type": "Mention", "href": p.URI, "name": "@" + p.Handle})
		if above.Private {
			to = append(to, p.URI)
		} else {
			cc = append(cc, p.URI)
		}
	}
	for _, m := range linkRe.FindAllString(typed, -1) {
		if m[0] == '#' {
			tags = append(tags, map[string]string{"type": "Hashtag", "name": m, "href": s.Base + "/search?" + url.Values{"q": {m[1:]}}.Encode()})
		}
	}
	note := map[string]any{"@context": context1, "id": uri, "type": "Note", "attributedTo": Actor(s.Base), "content": body, "url": s.Base + "/notes/" + key,
		"published": stamp(now), "to": to}
	if cc != nil {
		note["cc"] = cc
	}
	if tags != nil {
		note["tag"] = tags
	}
	if answers != 0 {
		note["inReplyTo"] = above.URI
	}
	doc, err := json.Marshal(note)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO social_items (workspace_id, uri, url, html, answers, private, object, at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			s.ws(), uri, s.Base+"/notes/"+key, body, above.URI, above.Private, doc, now); err != nil {
			return err
		}
		m := Wrap(s.Base, "Create", note)
		if above.Private {
			for _, p := range named {
				if err := s.send(ctx, tx, p.Inbox, m); err != nil {
					return err
				}
			}
			return nil
		}
		return s.fanOut(ctx, tx, m, ids...)
	})
}

// RemoveNote deletes one of the blog's notes here and asks other servers to do the same.
func (s *Service) RemoveNote(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var uri string
		var raw []byte
		err := tx.QueryRow(ctx, `DELETE FROM social_items WHERE workspace_id=$1 AND id=$2 AND person_id IS NULL RETURNING uri, object`, s.ws(), id).Scan(&uri, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoItem
		}
		if err != nil {
			return err
		}
		// Whoever was named got it too, followers or not.
		var note map[string]any
		_ = json.Unmarshal(raw, &note)
		var named []string
		for _, t := range list(note["tag"]) {
			if m, _ := t.(map[string]any); text(m, "type") == "Mention" {
				named = append(named, text(m, "href"))
			}
		}
		rows, err := tx.Query(ctx, `SELECT id FROM social_people WHERE workspace_id=$1 AND uri=ANY($2)`, s.ws(), named)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		return s.fanOut(ctx, tx, s.gone(uri), ids...)
	})
}

func (s *Service) gone(uri string) map[string]any {
	return s.say("Delete", map[string]string{"id": uri, "type": "Tombstone"}, []string{Public}, []string{followers(s.Base)})
}

// text reads a string from a document, or "".
func text(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// list reads a value that may be one thing or several.
func list(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v[:min(len(v), 100)]
	}
	return []any{v}
}

// ref reads the address of something that is given by address or in full.
func ref(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case map[string]any:
		return text(v, "id")
	}
	return ""
}

// link reads a web address that may be wrapped in a Link or an Image, or a list of them.
func link(v any) string {
	for _, one := range list(v) {
		switch one := one.(type) {
		case string:
			return one
		case map[string]any:
			if at := text(one, "href"); at != "" {
				return at
			}
			if at := link(one["url"]); at != "" {
				return at
			}
		}
	}
	return ""
}
