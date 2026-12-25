package admin_test

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
)

// shot uploads a picture that is not like any other and returns its address.
func (d *desk) shot(shade uint8, width int) string {
	d.t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, width, width/2))
	for i := range m.Pix {
		m.Pix[i] = uint8(i*i>>7) | 1
	}
	m.Set(0, 0, color.RGBA{shade, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		d.t.Fatal(err)
	}
	code, address := d.addPicture(b.Bytes())
	if code != 200 {
		d.t.Fatal("picture", code)
	}
	return address
}

func TestDeletePicture(t *testing.T) {
	d := newDesk(t)
	has(t, "none yet", d.get("/pictures"), "No pictures yet")
	used, spare := d.shot(1, 1400), d.shot(2, 40)
	at, base := d.write("title", "Shown", "body", "![Waves]("+used+")\n")
	d.publish(at, base)

	page := d.get("/pictures")
	has(t, "all", page, "All 2", "Not used 1", `<a href="`+at+`">Shown</a>`, "1400 × 700", spare)
	if strings.Contains(page, "as published") {
		t.Error("the same post is named twice")
	}
	page = d.get("/pictures?show=unused")
	if strings.Contains(page, used) || !strings.Contains(page, spare) {
		t.Error("not used shows the wrong ones")
	}
	has(t, "files page", d.get("/files"), `href="/pictures"`)

	// A picture dropped from the text is still on the blog until that is published.
	d.post(at, "base", field(t, d.get(at), "base"), "title", "Shown", "body", "No picture")
	has(t, "published only", d.get("/pictures"), "Shown (as published)")

	// So is one that a planned version will bring back.
	d.exec(`INSERT INTO scheduled_posts (workspace_id, asset_id, revision_id, destinations, publish_at, actor_id) SELECT workspace_id, asset_id, id, ARRAY['x'], now() + interval '1 day', 'me' FROM content_revisions WHERE id=$1`, base)
	d.exec(`UPDATE publications SET delivered_revision_id=NULL`)
	has(t, "planned only", d.get("/pictures"), "Shown (planned)")
	d.exec(`DELETE FROM scheduled_posts`)

	remove := func(address string) string { return strings.Replace(address, "/media/", "/pictures/", 1) + "/remove" }
	if code, _, _ := d.post(remove(used)); code != 422 {
		t.Error("deleted without a tick", code)
	}
	if code, _ := d.read(used + "?w=640"); code != 200 {
		t.Fatal("gone too early", code)
	}
	if code, page, where := d.post(remove(used), "sure", "1"); code != 200 || where != "/pictures" || strings.Contains(page, used) || !strings.Contains(page, spare) {
		t.Error("not deleted", code, where)
	}
	for _, a := range []string{used, used + "?w=640"} {
		if code, _ := d.read(a); code != 404 {
			t.Error("still on the blog", a, code)
		}
	}
	if n := d.number(`SELECT count(*) FROM media_sizes`); n != 0 {
		t.Error("smaller copies left", n)
	}
	if code, _ := d.read("/posts/shown"); code != 200 {
		t.Error("the post must survive", code)
	}
	if n := d.number(`SELECT count(*) FROM audit_events WHERE action='desk.picture_removed'`); n != 1 {
		t.Error("log lines", n)
	}
	if code, _, _ := d.post(remove(used), "sure", "1"); code != 200 {
		t.Error("deleting twice", code)
	}

	// Taking a post down lets go of what only the published version had.
	at, base = d.write("title", "Brief", "body", "![Waves]("+spare+")\n")
	d.publish(at, base)
	d.post(at, "base", base, "title", "Brief", "body", "No picture")
	d.post(at+"/takedown", "base", field(t, d.get(at), "base"), "nonce", "down", "destination", d.dest)
	if page := d.get("/pictures"); !strings.Contains(page, "Not used in anything saved") {
		t.Error("still held by a post that was taken down")
	}
	if again := d.shot(1, 1400); again != used {
		t.Error("another address after uploading again", again)
	}
}

// Whatever can show a picture has to be named, or somebody deletes one that is needed.
func TestPictureUsesAreFound(t *testing.T) {
	d := newDesk(t)
	pic := d.shot(3, 40)
	ws := d.one(`SELECT id FROM workspaces`)
	for _, c := range []struct{ name, sql, says string }{
		{"snippet", `INSERT INTO snippets (workspace_id, name, body) VALUES ($1, 'Bio', '![me](' || $2::text || ')')`, "Snippet Bio"},
		{"theme draft", `INSERT INTO own_themes (workspace_id, slug, draft) VALUES ($1, 'ink', 'body{background:url(' || $2::text || ')}')`, "Theme ink"},
		{"settings", `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1, 'settings', json_build_object('logo', $2::text)::text) ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, "The blog’s settings"},
		{"newsletter", `INSERT INTO newsletters (workspace_id, name, design) VALUES ($1, 'Weekly', jsonb_build_object('picture', $2::text))`, "Weekly"},
		{"author", `INSERT INTO staff (workspace_id, email, role, name, slug, picture) VALUES ($1, 'ada@example.test', 'editor', 'Ada', 'ada', $2)`, "Ada"},
	} {
		d.exec(c.sql, ws, pic)
		has(t, c.name, d.get("/pictures"), ">"+c.says+"</a>")
	}
	has(t, "none unused", d.get("/pictures?show=unused"), "Every picture is used")
}

func TestPicturesNeedAnEditor(t *testing.T) {
	d := newDesk(t)
	pic := d.shot(4, 40)
	d.exec(`INSERT INTO staff (workspace_id, email, role, name, slug) VALUES ($1, 'cy@example.test', 'author', 'Cy', 'cy')`, d.one(`SELECT id FROM workspaces`))
	cy, ok := d.as("cy@example.test", "cy")
	if !ok {
		t.Fatal("not let in")
	}
	if code, _, _ := cy.do("GET", "/pictures", nil, ""); code != http.StatusForbidden {
		t.Error("author", code)
	}
	if code, _ := d.read(pic); code != 200 {
		t.Error("picture", code)
	}
}
