package social

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/identity"
)

const (
	batch    = 50
	together = 8 // requests to other servers at the same time
	// oldPost is the age at which a new post is not news: an import, say.
	oldPost = 7 * 24 * time.Hour
	// keepFor is how long the reader keeps what others wrote.
	keepFor = 60 * 24 * time.Hour
)

// retries are the waits after a delivery fails. Then it is given up.
var retries = []time.Duration{time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 48 * time.Hour}

// Runner does the work of every account, in the worker.
type Runner struct {
	Pool *pgxpool.Pool
	// Service gives the account of one workspace.
	Service func(ws identity.ID) *Service
	Wake    <-chan struct{}
}

// Run works until ctx ends: whenever it is woken, and every so often.
func (r *Runner) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.Wake:
		}
	}
}

// Tick does what is due.
func (r *Runner) Tick(ctx context.Context) {
	rows, err := r.Pool.Query(ctx, `SELECT workspace_id FROM site_keys WHERE name=$1`, Setting)
	if err != nil {
		return // the database is away; the next round tries again
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, id := range all {
		ws, err := identity.Parse(id)
		if err != nil {
			continue
		}
		s := r.Service(ws)
		if err := s.Work(ctx); err != nil && ctx.Err() == nil {
			s.Log.ErrorContext(ctx, "social web", "err", err.Error())
		}
	}
}

// Work takes in what arrived, tells followers about posts and delivers messages.
func (s *Service) Work(ctx context.Context) error {
	a, err := s.Account(ctx)
	if err != nil || !a.On {
		return err
	}
	return errors.Join(s.receive(ctx), s.announce(ctx), s.deliver(ctx), s.tidy(ctx))
}

// letter is a message that came in.
type letter struct {
	ID    int64
	Heads map[string]string
	Body  []byte
	At    time.Time
	Tries int
}

func (s *Service) receive(ctx context.Context) error {
	for {
		// Whoever takes a message has ten minutes for it; then it counts as not done.
		rows, err := s.Pool.Query(ctx, `UPDATE social_inbox SET tries=tries+1, due=now()+interval '10 minutes' WHERE id IN (
				SELECT id FROM social_inbox WHERE workspace_id=$1 AND due<=now() ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED)
			RETURNING id, headers, body, at, tries`, s.ws(), batch)
		if err != nil {
			return err
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[letter])
		if err != nil {
			return err
		}
		// What one account sent is read in order; different accounts do not wait for each other.
		from, order := map[string][]letter{}, []string{}
		for _, l := range got {
			var m struct{ Actor any }
			_ = json.Unmarshal(l.Body, &m)
			who := ref(m.Actor)
			if from[who] == nil {
				order = append(order, who)
			}
			from[who] = append(from[who], l)
		}
		each(order, func(who string) {
			l := from[who]
			sortLetters(l)
			for _, one := range l {
				s.read(ctx, one)
			}
		})
		if len(got) < batch || ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func sortLetters(l []letter) {
	for i := 1; i < len(l); i++ {
		for j := i; j > 0 && l[j].ID < l[j-1].ID; j-- {
			l[j], l[j-1] = l[j-1], l[j]
		}
	}
}

func each[T any](all []T, fn func(T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, together)
	for _, one := range all {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			fn(one)
		})
	}
	wg.Wait()
}

func (s *Service) read(ctx context.Context, l letter) {
	err := s.take(ctx, l)
	if err != nil && !errors.Is(err, errRefused) && !errors.Is(err, errSignature) && l.Tries < 4 {
		s.Log.InfoContext(ctx, "social message waits", "err", err.Error())
		return
	}
	if err != nil {
		s.Log.InfoContext(ctx, "social message dropped", "err", err.Error())
	}
	if _, err := s.Pool.Exec(ctx, `DELETE FROM social_inbox WHERE id=$1`, l.ID); err != nil {
		s.Log.ErrorContext(ctx, "social message not cleared", "err", err.Error())
	}
}

// take checks who sent a message and does what it says.
func (s *Service) take(ctx context.Context, l letter) error {
	var m map[string]any
	if json.Unmarshal(l.Body, &m) != nil {
		return fmt.Errorf("%w: not JSON", errRefused)
	}
	uri := ref(m["actor"])
	if !s.reachable(uri) || Host(uri) == Host(s.Base) {
		return fmt.Errorf("%w: no sender", errRefused)
	}
	if blocked, err := s.blockedHost(ctx, uri); err != nil || blocked {
		return err
	}
	who, err := s.sender(ctx, uri, l)
	if err != nil || who.Blocked {
		return err
	}
	object := m["object"]
	inner, _ := object.(map[string]any)
	switch text(m, "type") {
	case "Follow":
		if ref(object) != Actor(s.Base) {
			return nil
		}
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE social_people SET follower_since=COALESCE(follower_since, now()) WHERE id=$1`, who.ID); err != nil {
				return err
			}
			if err := s.notice(ctx, tx, "follow", who.ID, 0, ""); err != nil {
				return err
			}
			back := map[string]any{"id": text(m, "id"), "type": "Follow", "actor": who.URI, "object": Actor(s.Base)}
			return s.send(ctx, tx, who.Inbox, s.say("Accept", back, []string{who.URI}, nil))
		})
	case "Accept":
		_, err = s.Pool.Exec(ctx, `UPDATE social_people SET followed='yes' WHERE id=$1 AND followed='asked'`, who.ID)
	case "Reject":
		_, err = s.Pool.Exec(ctx, `UPDATE social_people SET followed='', follow_uri='' WHERE id=$1`, who.ID)
	case "Like", "Announce":
		return s.reacted(ctx, who, m)
	case "Undo":
		return s.undone(ctx, who, inner)
	case "Create":
		return s.wrote(ctx, who, inner)
	case "Update":
		if text(inner, "id") == who.URI {
			_, err = s.fetchPerson(ctx, who.URI)
			return err
		}
		return s.rewrote(ctx, who, inner)
	case "Delete":
		if at := ref(object); at == who.URI {
			_, err = s.Pool.Exec(ctx, `DELETE FROM social_people WHERE id=$1`, who.ID)
		} else {
			_, err = s.Pool.Exec(ctx, `DELETE FROM social_items WHERE workspace_id=$1 AND uri=$2 AND person_id=$3`, s.ws(), at, who.ID)
		}
	}
	return err
}

// sender finds the account that signed a message and checks the signature. An
// account may have a new key, so a failure with an old copy is checked once more.
func (s *Service) sender(ctx context.Context, uri string, l letter) (Person, error) {
	sig, err := parseSignature(l.Heads["signature"])
	if err != nil {
		return Person{}, err
	}
	good := func(p Person) error {
		key, err := parsePublic(p.PublicKey)
		if err != nil {
			return err
		}
		if p.KeyID != sig.KeyID {
			return fmt.Errorf("%w: another key", errSignature)
		}
		return sig.check(key, l.Heads, Host(s.Base), "/ap/inbox", l.Body, l.At)
	}
	p, err := s.person(ctx, s.Pool, "uri", uri)
	known := err == nil
	if err != nil && !errors.Is(err, ErrNobody) {
		return p, err
	}
	if known {
		if err = good(p); err == nil || p.Fetched.After(s.Clock().Add(-time.Minute)) {
			return p, err
		}
	}
	// A closed account answers nothing any more, so its last message cannot be
	// checked. If the server itself says it is gone, that is proof enough.
	p2, err := s.fetchPerson(ctx, uri)
	if err != nil {
		if known && errors.Is(err, errRefused) && strings.HasSuffix(err.Error(), " answered 410") {
			_, err = s.Pool.Exec(ctx, `DELETE FROM social_people WHERE id=$1`, p.ID)
			return Person{Blocked: true}, err
		}
		return p, err
	}
	return p2, good(p2)
}

func (s *Service) notice(ctx context.Context, q querier, kind string, person, item int64, post string) error {
	_, err := q.Exec(ctx, `INSERT INTO social_notices (workspace_id, kind, person_id, item_id, post_id) VALUES ($1,$2,$3,NULLIF($4::bigint,0),NULLIF($5,'')) ON CONFLICT DO NOTHING`,
		s.ws(), kind, person, item, post)
	return err
}

// ours finds which post or note of the blog an address means.
func (s *Service) ours(ctx context.Context, uri string) (item int64, post string, err error) {
	rest, ok := strings.CutPrefix(uri, s.Base+"/")
	if !ok {
		return 0, "", nil
	}
	rest, _, _ = strings.Cut(rest, "#")
	kind, key, _ := strings.Cut(strings.TrimPrefix(rest, "ap/"), "/")
	switch kind {
	case "posts":
		err = s.Pool.QueryRow(ctx, `SELECT id FROM owned_blog_posts WHERE workspace_id=$1 AND (id=$2 OR slug=$2) AND removed_at IS NULL LIMIT 1`, s.ws(), key).Scan(&post)
	case "notes":
		err = s.Pool.QueryRow(ctx, `SELECT id FROM social_items WHERE workspace_id=$1 AND uri=$2 AND person_id IS NULL`, s.ws(), NoteURI(s.Base, key)).Scan(&item)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return item, post, err
}

var noticeOf = map[string]string{"Like": "like", "Announce": "boost"}

func (s *Service) reacted(ctx context.Context, who Person, m map[string]any) error {
	uri := ref(m["object"])
	item, post, err := s.ours(ctx, uri)
	if err != nil {
		return err
	}
	if item != 0 || post != "" {
		return s.notice(ctx, s.Pool, noticeOf[text(m, "type")], who.ID, item, post)
	}
	if text(m, "type") != "Announce" || who.Followed != "yes" || !s.reachable(uri) || Host(uri) == Host(s.Base) {
		return nil
	}
	// Somebody the blog follows passed on what somebody else wrote.
	var id int64
	err = s.Pool.QueryRow(ctx, `UPDATE social_items SET boosted_by=CASE WHEN followed THEN boosted_by ELSE $3 END, followed=true WHERE workspace_id=$1 AND uri=$2 AND NOT private RETURNING id`,
		s.ws(), uri, who.ID).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if blocked, err := s.blockedHost(ctx, uri); err != nil || blocked {
		return err
	}
	doc, err := s.document(ctx, uri)
	if err != nil {
		return err
	}
	by := ref(first(doc["attributedTo"]))
	if Host(by) != Host(uri) {
		return fmt.Errorf("%w: written elsewhere", errRefused)
	}
	author, err := s.person(ctx, s.Pool, "uri", by)
	if errors.Is(err, ErrNobody) {
		author, err = s.fetchPerson(ctx, by)
	}
	if err != nil || author.Blocked {
		return err
	}
	_, err = s.keep(ctx, author, doc, true, who.ID)
	return err
}

func first(v any) any {
	if l := list(v); len(l) > 0 {
		return l[0]
	}
	return nil
}

func (s *Service) undone(ctx context.Context, who Person, inner map[string]any) error {
	var err error
	switch kind := text(inner, "type"); kind {
	case "Follow":
		_, err = s.Pool.Exec(ctx, `UPDATE social_people SET follower_since=NULL WHERE id=$1`, who.ID)
		if err == nil {
			_, err = s.Pool.Exec(ctx, `DELETE FROM social_notices WHERE person_id=$1 AND kind='follow'`, who.ID)
		}
	case "Like", "Announce":
		item, post, err := s.ours(ctx, ref(inner["object"]))
		if err != nil {
			return err
		}
		if item != 0 || post != "" {
			_, err = s.Pool.Exec(ctx, `DELETE FROM social_notices WHERE person_id=$1 AND kind=$2 AND COALESCE(item_id,0)=$3 AND COALESCE(post_id,'')=$4`, who.ID, noticeOf[kind], item, post)
		} else if kind == "Announce" {
			_, err = s.Pool.Exec(ctx, `DELETE FROM social_items WHERE workspace_id=$1 AND uri=$2 AND boosted_by=$3 AND like_uri='' AND boost_uri=''
				AND NOT EXISTS (SELECT 1 FROM social_notices n WHERE n.item_id=social_items.id)`, s.ws(), ref(inner["object"]), who.ID)
		}
		return err
	}
	return err
}

var written = map[string]bool{"Note": true, "Article": true, "Page": true, "Question": true, "Image": true, "Video": true, "Audio": true, "Event": true}

// wrote takes in something new: an answer to the blog, a mention of it, or a post
// by somebody it follows. Anything else is not kept.
func (s *Service) wrote(ctx context.Context, who Person, o map[string]any) error {
	uri := text(o, "id")
	if !written[text(o, "type")] || Host(uri) != Host(who.URI) || ref(first(o["attributedTo"])) != who.URI {
		return nil
	}
	above := ref(o["inReplyTo"])
	item, post, err := s.ours(ctx, above)
	if err != nil {
		return err
	}
	kind := ""
	if item != 0 || post != "" {
		kind = "reply"
	} else {
		for _, t := range list(o["tag"]) {
			if m, _ := t.(map[string]any); text(m, "type") == "Mention" && text(m, "href") == Actor(s.Base) {
				kind = "mention"
			}
		}
	}
	// Half of a talk between others says little, so only what starts one is shown.
	read := who.Followed == "yes" && above == "" && !private(o)
	if kind == "" && !read {
		return nil
	}
	id, err := s.keep(ctx, who, o, read, 0)
	if err != nil || kind == "" || id == 0 {
		return err
	}
	if kind == "mention" {
		post = ""
	}
	return s.notice(ctx, s.Pool, kind, who.ID, id, post)
}

// private reports whether something was meant for named people only.
func private(o map[string]any) bool {
	for _, k := range []string{"to", "cc"} {
		for _, v := range list(o[k]) {
			if at, _ := v.(string); at == Public || at == "as:Public" || at == "Public" || strings.HasSuffix(at, "/followers") {
				return false
			}
		}
	}
	return true
}

// shown is the part of a document that is kept.
func shown(o map[string]any) (html, title, warning, address string, pictures []Picture) {
	html, title, warning = clean(text(o, "content")), "", ""
	if text(o, "type") == "Note" || text(o, "type") == "Question" {
		warning = words(text(o, "summary"), 300)
	} else {
		title = words(text(o, "name"), 300)
	}
	if html == "" {
		html = clean(text(o, "summary"))
	}
	for _, c := range append(list(o["oneOf"]), list(o["anyOf"])...) {
		if m, _ := c.(map[string]any); m != nil {
			html += "<p>○ " + clean(words(text(m, "name"), 200)) + "</p>"
		}
	}
	add := func(v any) {
		m, _ := v.(map[string]any)
		at := link(m)
		if m != nil && len(pictures) < 4 && strings.HasPrefix(at, "https://") && webAddress(at) && (text(m, "type") == "Image" || strings.HasPrefix(text(m, "mediaType"), "image/")) {
			pictures = append(pictures, Picture{URL: at, Alt: words(text(m, "name"), 1000)})
		}
	}
	add(first(o["image"]))
	for _, a := range list(o["attachment"]) {
		add(a)
	}
	if address = link(o["url"]); !webAddress(address) {
		address = text(o, "id")
	}
	return html, title, warning, address, pictures
}

// keep stores an item. It returns 0 if somebody else already has that address.
func (s *Service) keep(ctx context.Context, who Person, o map[string]any, read bool, booster int64) (int64, error) {
	html, title, warning, address, pictures := shown(o)
	if html == "" && title == "" && len(pictures) == 0 {
		return 0, nil
	}
	if pictures == nil {
		pictures = []Picture{}
	}
	now := s.Clock()
	at, err := time.Parse(time.RFC3339, text(o, "published"))
	if err != nil || at.After(now) || booster != 0 { // what is passed on is news now
		at = now
	}
	var id int64
	err = s.Pool.QueryRow(ctx, `INSERT INTO social_items (workspace_id, uri, person_id, url, title, warning, html, pictures, answers, private, followed, boosted_by, at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12::bigint,0),$13)
		ON CONFLICT (workspace_id, uri) DO UPDATE SET followed=social_items.followed OR EXCLUDED.followed WHERE social_items.person_id=EXCLUDED.person_id
		RETURNING id`, s.ws(), text(o, "id"), who.ID, address, title, warning, html, pictures, cut(ref(o["inReplyTo"]), 2000), private(o), read, booster, at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Service) rewrote(ctx context.Context, who Person, o map[string]any) error {
	html, title, warning, _, pictures := shown(o)
	if pictures == nil {
		pictures = []Picture{}
	}
	_, err := s.Pool.Exec(ctx, `UPDATE social_items SET html=$4, title=$5, warning=$6, pictures=$7 WHERE workspace_id=$1 AND uri=$2 AND person_id=$3`,
		s.ws(), text(o, "id"), who.ID, html, title, warning, pictures)
	return err
}

// announce compares the live posts with what followers know, and tells them of
// new, changed and removed ones. So it does not matter how a post got there.
func (s *Service) announce(ctx context.Context) error {
	type change struct {
		ID                string
		Version           int64
		Removed           bool
		Known, Told, Gone bool
	}
	rows, err := s.Pool.Query(ctx, `SELECT p.id, p.version, p.removed_at IS NOT NULL, s.post_id IS NOT NULL, COALESCE(s.told,false), COALESCE(s.gone,false)
		FROM owned_blog_posts p LEFT JOIN social_posts s ON s.workspace_id=p.workspace_id AND s.post_id=p.id
		WHERE p.workspace_id=$1 AND COALESCE(p.document->'metadata'->>'kind','')<>'page' AND (s.post_id IS NULL OR s.version<>p.version) ORDER BY p.created_at, p.id`, s.ws())
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[change])
	if err != nil {
		return err
	}
	for _, c := range all {
		var m map[string]any
		told := c.Told
		switch {
		case c.Removed:
			if c.Told && !c.Gone {
				m = s.gone(PostURI(s.Base, c.ID))
			}
		case c.Known && !c.Told, c.Gone:
			// Nobody was told, or was told it is gone, which other servers take as final.
		default:
			a, live, err := s.Article(ctx, c.ID)
			if err != nil {
				return err
			}
			if !live {
				continue
			}
			if c.Told {
				m = Wrap(s.Base, "Update", a.Object(s.Base))
			} else if s.Clock().Sub(a.Published) < oldPost {
				m, told = Wrap(s.Base, "Create", a.Object(s.Base)), true
			}
		}
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			// Only one worker gets past this for each version.
			tag, err := tx.Exec(ctx, `INSERT INTO social_posts AS s (workspace_id, post_id, version, told, gone) VALUES ($1,$2,$3,$4,$5)
				ON CONFLICT (workspace_id, post_id) DO UPDATE SET version=EXCLUDED.version, told=EXCLUDED.told, gone=s.gone OR EXCLUDED.gone WHERE s.version<EXCLUDED.version`,
				s.ws(), c.ID, c.Version, told, c.Removed)
			if err != nil || tag.RowsAffected() == 0 || m == nil {
				return err
			}
			return s.fanOut(ctx, tx, m)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) deliver(ctx context.Context) error {
	type parcel struct {
		ID          int64
		Inbox, Body string
		Tries       int
	}
	key, err := s.key(ctx)
	if err != nil {
		return err
	}
	for {
		rows, err := s.Pool.Query(ctx, `UPDATE social_deliveries SET tries=tries+1, due=now()+interval '5 minutes' WHERE id IN (
				SELECT id FROM social_deliveries WHERE workspace_id=$1 AND due<=now() ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED)
			RETURNING id, inbox, body, tries`, s.ws(), batch)
		if err != nil {
			return err
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[parcel])
		if err != nil {
			return err
		}
		each(got, func(p parcel) {
			status, err := 0, error(nil)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Inbox, bytes.NewReader([]byte(p.Body)))
			if err == nil {
				req.Header.Set("Content-Type", MediaType)
				req.Header.Set("User-Agent", "HCI (+"+s.Base+")")
				if err = sign(req, keyID(s.Base), key, []byte(p.Body), s.Clock()); err == nil {
					var resp *http.Response
					if resp, err = s.HTTP.Do(req); err == nil {
						status = resp.StatusCode
						_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
						_ = resp.Body.Close()
					}
				}
			}
			if ctx.Err() != nil {
				return // it goes out after the restart
			}
			switch {
			case status >= 200 && status < 300:
			case !refused(status) && p.Tries <= len(retries):
				s.after(ctx, `UPDATE social_deliveries SET due=now()+$2 WHERE id=$1`, p.ID, retries[p.Tries-1])
				return
			case status == http.StatusGone:
				s.after(ctx, `UPDATE social_people SET follower_since=NULL WHERE workspace_id=$1 AND inbox=$2`, s.ws(), p.Inbox)
			default:
				s.Log.InfoContext(ctx, "social delivery given up", "server", Host(p.Inbox), "status", status)
			}
			s.after(ctx, `DELETE FROM social_deliveries WHERE id=$1`, p.ID)
		})
		if len(got) < batch || ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func (s *Service) after(ctx context.Context, sql string, args ...any) {
	if _, err := s.Pool.Exec(ctx, sql, args...); err != nil {
		s.Log.ErrorContext(ctx, "social delivery not recorded", "err", err.Error())
	}
}

// tidy forgets what the reader no longer needs, and people it knew only for that.
func (s *Service) tidy(ctx context.Context) error {
	old := s.Clock().Add(-keepFor)
	_, err := s.Pool.Exec(ctx, `DELETE FROM social_items i WHERE i.workspace_id=$1 AND i.at<$2 AND i.person_id IS NOT NULL AND i.like_uri='' AND i.boost_uri=''
		AND NOT EXISTS (SELECT 1 FROM social_notices n WHERE n.item_id=i.id)`, s.ws(), old)
	if err == nil {
		_, err = s.Pool.Exec(ctx, `DELETE FROM social_people p WHERE p.workspace_id=$1 AND p.fetched_at<$2 AND p.follower_since IS NULL AND p.followed='' AND NOT p.blocked
			AND NOT EXISTS (SELECT 1 FROM social_items i WHERE i.person_id=p.id OR i.boosted_by=p.id) AND NOT EXISTS (SELECT 1 FROM social_notices n WHERE n.person_id=p.id)`, s.ws(), old)
	}
	return err
}
