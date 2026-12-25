package admin_test

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// where lists the tables that hold the word, in text or in bytes.
func (d *desk) where(word string) []string {
	d.t.Helper()
	ctx := context.Background()
	rows, err := d.db.Owner.Query(ctx, `SELECT tablename::text FROM pg_tables WHERE schemaname='public'`)
	if err != nil {
		d.t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		d.t.Fatal(err)
	}
	var in []string
	for _, n := range names {
		var found bool
		if err := d.db.Owner.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+pgx.Identifier{n}.Sanitize()+` x WHERE position($1 IN lower(x::text)) > 0 OR position($2 IN x::text) > 0)`,
			word, hex.EncodeToString([]byte(word))).Scan(&found); err != nil {
			d.t.Fatalf("%s: %v", n, err)
		}
		if found {
			in = append(in, n)
		}
	}
	return in
}

func (d *desk) one(sql string, args ...any) string {
	d.t.Helper()
	var v string
	if err := d.db.Owner.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func (d *desk) run(sql string, args ...any) {
	d.t.Helper()
	if _, err := d.db.Owner.Exec(context.Background(), sql, args...); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
}

func TestDeleteForGood(t *testing.T) {
	d := newDesk(t)
	const word = "xyzzyplugh" // in the title, the address and the text
	kept, _ := d.write("title", "Another", "slug", "another", "body", "Stays.")
	at, base := d.write("title", "My "+word, "slug", word, "body", "Password "+word+".")
	id := strings.TrimPrefix(at, "/posts/")
	d.publish(at, base)
	_, page, _ := d.post(at, "do", "save", "base", base, "title", "My "+word, "body", "Password "+word+", changed.")
	base = field(t, page, "base")
	d.post(at + "/share")
	d.post(at+"/schedule", "base", base, "destination", d.dest, "at", time.Now().Add(48*time.Hour).UTC().Format("2006-01-02T15:04"), "zone", "UTC")

	// What readers, emails, other servers and a connected file leave behind.
	post := d.one(`SELECT id FROM owned_blog_posts WHERE slug=$1`, word)
	d.run(`INSERT INTO comments (workspace_id, post_id, name, body, approved) VALUES ($1,$2,'Ann','About `+word+`', true)`, ws, post)
	d.run(`INSERT INTO gift_links (workspace_id, post_id, token_hash) VALUES ($1,$2,'h')`, ws, post)
	d.run(`INSERT INTO newsletter_subscribers (workspace_id, email, token, status) VALUES ($1,'a@example.com','t','active')`, ws)
	d.run(`INSERT INTO newsletter_issues (workspace_id, post_id, asset_id, created_by, title, html) VALUES ($1,$2,$3,'x',$4,$4)`, ws, post, id, word)
	d.run(`INSERT INTO newsletter_deliveries (workspace_id, post_id, subscriber_id) SELECT $1,$2,id FROM newsletter_subscribers`, ws, post)
	d.run(`INSERT INTO newsletter_links (workspace_id, code, post_id, url) VALUES ($1,'c',$2,'https://x.example/`+word+`')`, ws, post)
	d.run(`INSERT INTO newsletter_clicks (workspace_id, code, day, visitor) VALUES ($1,'c',now(),decode(repeat('00',16),'hex'))`, ws)
	d.run(`INSERT INTO social_posts (workspace_id, post_id, version, told) VALUES ($1,$2,1,true)`, ws, post)
	d.run(`INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,'social','{"on":true}')`, ws)
	d.run(`INSERT INTO social_deliveries (workspace_id, inbox, body) VALUES ($1,'https://y.example',$2), ($1,'https://y.example',$3)`, ws,
		`{"type":"Update","object":{"id":"/social/posts/`+post+`","content":"`+word+`"}}`, `{"type":"Delete","object":"/social/posts/`+post+`"}`)
	const source = "01J00000000000000000000001"
	d.run(`INSERT INTO content_sources (id, workspace_id, asset_id, kind, provider, external_account, external_id, location, authority_mode, last_synced_revision_id)
		SELECT $1,$2,id,'git','github','me',$4,$4,'shared',head_revision_id FROM content_assets WHERE id=$3`, source, ws, id, word+".md")
	d.run(`INSERT INTO source_observations (id, workspace_id, source_id, asset_id, observed_token, source_hash, parse_status, outcome, payload)
		VALUES ('01J00000000000000000000002',$1,$2,$3,'tok',repeat('a',64),'unparseable','unparseable',$4)`, ws, source, id, []byte(word))
	d.run(`INSERT INTO content_conflicts (id, workspace_id, asset_id, base_revision_id, candidate_revision_id, source_id)
		SELECT '01J00000000000000000000003',$1,id,head_revision_id,head_revision_id,$2 FROM content_assets WHERE id=$3`, ws, source, id)

	// Not while it is live, not without the tick, not by somebody else.
	erase := func(kv ...string) (int, string, string) {
		return d.post(at+"/delete", append([]string{"base", base}, kv...)...)
	}
	_, page, _ = d.me.do("GET", at+"/delete", nil, "")
	has(t, "live", page, "still in 1 place", "Blog")
	if code, page, _ := erase("sure", "1"); code != 409 || !strings.Contains(page, "Take the post down everywhere first") {
		t.Fatalf("deleted a live post: %d %s", code, page)
	}
	if code, page, _ := d.post(at+"/takedown", "base", base, "nonce", "down", "destination", d.dest); code != 200 {
		t.Fatalf("take down: %d %s", code, page)
	}
	if code, page, _ := erase("sure", "1"); code != 409 || !strings.Contains(page, "still being sent") {
		t.Errorf("followers were not told yet: %d %s", code, page)
	}
	d.run(`UPDATE social_posts SET gone=true`)
	_, page, _ = d.me.do("GET", at+"/delete", nil, "")
	has(t, "page", page, "all 2 versions", "1 comment by", "email made from it", "synced with", "cannot be undone")
	if code, _, _ := erase(); code != 422 {
		t.Errorf("without the tick: %d", code)
	}
	if code, _, _ := d.post(at+"/delete", "sure", "1", "base", "old"); code != 409 {
		t.Errorf("from an old page: %d", code)
	}
	d.run(`INSERT INTO staff (workspace_id, email, role, name, slug) VALUES ($1,'kim@example.com','administrator','Kim','kim')`, ws)
	kim, ok := d.as("kim@example.com", "kim")
	if !ok {
		t.Fatal("kim is not let in")
	}
	if code, page, _ := kim.post(at+"/delete", "sure", "1", "base", base); code != 403 || !strings.Contains(page, "Only an owner") {
		t.Errorf("an administrator deleted it: %d", code)
	}
	if _, page := kim.get(at); strings.Contains(page, at+"/delete") {
		t.Error("an administrator is offered to delete it")
	}

	// A place that cannot take posts down: the owner has to say it was done there.
	d.run(`INSERT INTO destinations (id, workspace_id, kind, account_id, capabilities) VALUES ('01J00000000000000000000004',$1,'hashnode','h','{"update":true}')`, ws)
	d.run(`INSERT INTO publications (id, workspace_id, asset_id, destination_id, remote_content_id, status) VALUES ('01J00000000000000000000005',$1,$2,'01J00000000000000000000004','r','published')`, ws, id)
	if code, page, _ := erase("sure", "1"); code != 422 || !strings.Contains(page, "I removed it from Hashnode") {
		t.Errorf("a copy was forgotten: %d %s", code, page)
	}

	before := d.where(word)
	if len(before) < 10 {
		t.Fatalf("the test proves little: the word is only in %v", before)
	}
	code, page, to := erase("sure", "1", "removed", "01J00000000000000000000004")
	if code != 200 || to != "/" || !strings.Contains(page, "Deleted for good.") {
		t.Fatalf("delete: %d %s %s", code, to, page)
	}
	if in := d.where(word); len(in) > 0 {
		t.Errorf("the word is still in %v", in)
	}
	if n := d.one(`SELECT count(*)::text FROM social_deliveries WHERE body LIKE '%Delete%'`); n != "1" {
		t.Error("the news that it is gone was dropped")
	}
	if code, _, _ := d.me.do("GET", at, nil, ""); code != 404 {
		t.Errorf("its page: %d", code)
	}
	if code, _, _ := d.me.do("GET", kept, nil, ""); code != 200 {
		t.Errorf("the other post: %d", code)
	}
	if code, _ := d.read("/posts/" + word); code != 404 {
		t.Errorf("on the blog: %d", code)
	}
	_, page, _ = d.me.do("GET", "/log", nil, "")
	has(t, "log", page, "deleted a post for good", "a post since deleted")
	// The address is free again.
	d.write("title", "New", "slug", word, "body", "Fresh.")
}

// Nothing but erase_asset ends a history, whatever the setting says.
func TestHistoryStillCannotBeDeleted(t *testing.T) {
	d := newDesk(t)
	at, _ := d.write("title", "One", "slug", "one", "body", "x")
	id := strings.TrimPrefix(at, "/posts/")
	other, _ := d.write("title", "Two", "slug", "two", "body", "y")
	ctx := context.Background()
	try := func(what string, begin func(context.Context) (pgx.Tx, error), setting, sql string) {
		tx, err := begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('hci.erasing',$1,true)`, setting); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql); err == nil {
			t.Errorf("%s: allowed", what)
		}
	}
	try("the editor's role", d.db.Runtime.Pool.Begin, id, `DELETE FROM content_revisions`)
	try("no setting", d.db.Owner.Begin, "", `DELETE FROM content_revisions`)
	try("another post", d.db.Owner.Begin, strings.TrimPrefix(other, "/posts/"), `DELETE FROM content_revisions WHERE asset_id='`+id+`'`)
	try("a change", d.db.Owner.Begin, id, `UPDATE content_revisions SET message='x'`)
	try("all at once", d.db.Owner.Begin, id, `TRUNCATE content_revisions CASCADE`)
}
