package admin_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var signInLinkRe = regexp.MustCompile(`/sign-in/link\?token=([A-Za-z0-9_-]+)`)

// member is a browser on the blog that follows redirects and keeps cookies.
func (p *postbox) member() browser {
	jar, _ := cookiejar.New(nil)
	return browser{p.t, p.site, &http.Client{Jar: jar}}
}

func (p *postbox) says(b browser, path string, kv ...string) (int, string) {
	p.t.Helper()
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	code, page, _ := b.do("POST", path, v, p.site)
	return code, page
}

// signsIn follows the link in an email, as a reader does.
func (p *postbox) signsIn(email string) browser {
	p.t.Helper()
	b := p.member()
	if code, page := p.says(b, "/sign-in", "email", email); code != 200 {
		p.t.Fatalf("sign-in: %d %s", code, page)
	}
	for _, m := range p.mail() {
		if m.To == email {
			if t := signInLinkRe.FindStringSubmatch(m.Text); t != nil {
				if code, page := p.says(b, "/sign-in/link", "token", t[1]); code != 200 {
					p.t.Fatalf("link: %d %s", code, page)
				}
				return b
			}
		}
	}
	p.t.Fatal("no sign-in email")
	return b
}

const forMembers = "Lead for all.\n\n> [!PREVIEWEND]\n\nFor those inside.\n\n> [!LABEL] go_fans\n>\n> A word for fans.\n\n> [!VISITORS]\n>\n> Not for members."

func TestMembersInTheEditor(t *testing.T) {
	d := newPostbox(t)
	d.mail()

	// A post for members cannot go out while nobody can sign in.
	at, base := d.write("title", "Inside", "slug", "inside", "limits", "1", "for", "members", "body", forMembers)
	has(t, "editor", d.get(at), `value="members" checked`, "Turn on accounts")
	if code, page, _ := d.post(at+"/publish", "base", base, "nonce", "1", "destination", d.dest); code != 409 || !strings.Contains(page, "readers cannot sign in yet") {
		t.Fatalf("published while accounts are off: %d", code)
	}
	if code, page, _ := d.post(at+"/schedule", "base", base, "at", "2027-06-01T10:00", "zone", "UTC", "destination", d.dest); code != 422 || !strings.Contains(page, "readers cannot sign in yet") {
		t.Errorf("scheduled while accounts are off: %d", code)
	}
	_, page, _ := d.post("/accounts", "on", "1")
	has(t, "accounts", page, "Readers can sign in now.", "Nobody has an account yet.")
	d.publish(at, base)

	// The preview as different readers.
	d.post("/subscribers/labels", "name", "go_fans", "do", "save")
	see := func(as string) string {
		_, page, _ := d.post(at, "do", "preview", "base", base, "limits", "1", "for", "members", "title", "Inside", "body", forMembers, "as", as)
		_, page, _ = strings.Cut(page, `id="preview"`)
		return page
	}
	has(t, "own view", see(""), "Everybody can read up to here", "Only for members with the label go_fans", "A word for fans.", "Not for members.")
	visitor := see("visitors")
	has(t, "as a visitor", visitor, "Lead for all.", "This reader stops here.")
	hasNot(t, "as a visitor", visitor, "For those inside.", "A word for fans.")
	member := see("members")
	has(t, "as a member", member, "For those inside.")
	hasNot(t, "as a member", member, "A word for fans.", "Not for members.")
	has(t, "as a fan", see("label:go_fans"), "A word for fans.")
	if code, page, _ := d.post(at, "do", "save", "base", base, "nonce", "2", "limits", "1", "for", "label", "title", "Inside", "body", "b"); code != 422 || !strings.Contains(page, "Choose at least one label") {
		t.Errorf("no label chosen: %d", code)
	}
	// A form without the choice, such as an old open page, keeps what was set.
	_, saved, _ := d.post(at, "do", "save", "base", base, "nonce", "3", "title", "Inside", "body", forMembers+"\n\nMore.")
	has(t, "kept", saved, `value="members" checked`)
	d.publish(at, field(t, saved, "base"))

	// Fields, and a reader who fills one in.
	d.post("/accounts/fields", "name", "City", "kind", "text", "asked", "1", "do", "save")
	d.post("/accounts/fields", "name", "Paid by card", "kind", "yes", "do", "save")
	if code, page, _ := d.post("/accounts/fields", "name", "city", "kind", "text", "do", "save"); code != 422 {
		t.Errorf("the same field twice: %d %s", code, page)
	}
	d.joins("ada@example.com", "name", "Ada")
	d.mail()
	ada := d.signsIn("ada@example.com")
	_, page, _ = ada.do("GET", "/posts/inside", nil, "")
	has(t, "signed in", page, "For those inside.", "More.")
	hasNot(t, "signed in", page, "A word for fans.", "Not for members.")
	_, page = d.read("/posts/inside")
	has(t, "visitor", page, "Lead for all.")
	hasNot(t, "visitor", page, "For those inside.", "A word for fans.")
	_, page, _ = ada.do("GET", "/account", nil, "")
	has(t, "account", page, "City")
	hasNot(t, "account", page, "Paid by card")
	city := d.text(`SELECT id::text FROM reader_fields WHERE name='City'`)
	card := d.text(`SELECT id::text FROM reader_fields WHERE name='Paid by card'`)
	d.says(ada, "/account", "name", "Ada", "field-"+city, "Pune", "field-"+card, "yes", "letter", d.text(`SELECT id::text FROM newsletters LIMIT 1`))
	if n := d.number(`SELECT count(*) FROM reader_answers`); n != 1 {
		t.Errorf("answers: %d; a reader must not fill in the owner's field", n)
	}

	// The list and the person.
	has(t, "filter", d.get("/subscribers?account=yes&field="+city+"&answer=pun"), "ada@example.com", "has an account", "1 found")
	hasNot(t, "filter", d.get("/subscribers?account=no"), "ada@example.com")
	hasNot(t, "filter", d.get("/subscribers?field="+city+"&answer=delhi"), "ada@example.com")
	id := d.text(`SELECT id::text FROM newsletter_subscribers WHERE email='ada@example.com'`)
	has(t, "person", d.get("/subscribers/"+id), "Pune", "<dt>Account</dt>", "Last here", "See the blog as this person")
	label := d.text(`SELECT id::text FROM newsletter_labels WHERE name='go_fans'`)
	letter := d.text(`SELECT id::text FROM newsletters LIMIT 1`)
	d.post("/subscribers/"+id, "name", "Ada", "label", label, "letter", letter, "field", city, "answer-"+city, "Mumbai", "field", card, "answer-"+card, "yes")
	_, page, _ = ada.do("GET", "/posts/inside", nil, "")
	has(t, "with the label", page, "A word for fans.")
	export := d.get("/subscribers.csv")
	has(t, "export", export, ",City,Paid by card\n", ",Mumbai,yes\n")

	// Seeing the blog as that person.
	_, page, _ = d.post("/subscribers/" + id + "/look")
	link := signInLinkRe.FindStringSubmatch(page)
	if link == nil {
		t.Fatalf("no link to look with: %s", page)
	}
	me := d.member()
	d.says(me, "/sign-in/link", "token", link[1])
	_, page, _ = me.do("GET", "/posts/inside", nil, "")
	has(t, "as Ada", page, "A word for fans.")
	d.post("/comments", "open", "1")
	if code, _ := d.says(me, "/posts/inside/comments", "comment", "I am not Ada"); code == 200 && d.number(`SELECT count(*) FROM comments`) != 0 {
		t.Error("the owner could comment as a reader")
	}
	if code, _ := d.says(d.member(), "/sign-in/link", "token", link[1]); code == 200 {
		t.Error("the link worked twice")
	}

	// A gift link opens the post for anybody, until it is stopped.
	_, page, _ = d.post(at + "/gift")
	gift := regexp.MustCompile(`/gift/[A-Za-z0-9_-]+`).FindString(page)
	if gift == "" {
		t.Fatalf("no gift link: %s", page)
	}
	_, page = d.read(gift)
	has(t, "gift", page, "For those inside.")
	hasNot(t, "gift", page, "A word for fans.")
	has(t, "opens", d.get(at), "Opened 1 time.")
	hasNot(t, "shown once", d.get(at), gift)
	d.post(at + "/ungift")
	if _, page := d.read(gift); strings.Contains(page, "For those inside.") {
		t.Error("a stopped gift link still works")
	}
}

func TestCommentsFromMembers(t *testing.T) {
	d := newPostbox(t)
	d.mail()
	d.post("/accounts", "on", "1")
	at, base := d.write("title", "Talk", "slug", "talk", "body", "b")
	d.publish(at, base)
	d.joins("ada@example.com", "name", "Ada")
	d.joins("bob@example.com", "name", "Bob")
	d.mail()
	ada, bob := d.signsIn("ada@example.com"), d.signsIn("bob@example.com")

	if code, _, _ := d.post("/comments", "open", "1", "rules", "1", "who", "label:nobody has this"); code != 422 {
		t.Errorf("an unknown audience was taken: %d", code)
	}
	_, page, _ := d.post("/comments", "open", "1", "rules", "1", "who", "members", "trust", "1")
	has(t, "comments", page, `value="members" selected`, "What a member writes shows at once.")
	if code := d.ask(http.MethodPost, "/posts/talk/comments", url.Values{"name": {"X"}, "comment": {"hello there"}}, "198.51.100.77", laptop).StatusCode; code < 400 && d.number(`SELECT count(*) FROM comments`) != 0 {
		t.Errorf("a visitor commented: %d", code)
	}
	d.says(ada, "/posts/talk/comments", "comment", "First thought")
	first := d.text(`SELECT id::text FROM comments`)
	d.says(bob, "/posts/talk/comments", "comment", "I disagree", "above", first)
	d.says(bob, "/posts/talk/comments/"+first, "do", "like")
	d.says(bob, "/posts/talk/comments/"+first, "do", "report")
	d.mail()
	page = d.get("/comments")
	has(t, "comments", page, "Reported by 1 reader.", "1 like", "Ada: First thought", "I disagree", "Pin to the top")

	only := d.get("/comments?of=" + d.text(`SELECT id::text FROM newsletter_subscribers WHERE email='bob@example.com'`))
	has(t, "Bob's comments", only, "Only: ", "I disagree")
	hasNot(t, "Bob's comments", only, `<p class="said">First thought`)

	// The owner's answer reaches Ada once, and saving it again does not.
	d.post("/comments/"+first, "do", "show", "reply", "Thank you, Ada")
	if m := one(t, d.mail(), "ada@example.com"); !strings.Contains(m.Text, "Thank you, Ada") {
		t.Errorf("the email lacks the answer: %s", m.Text)
	}
	d.post("/comments/"+first, "do", "show", "reply", "Thank you, Ada")
	if n := len(d.mail()); n != 0 {
		t.Errorf("told %d times more", n)
	}
	d.post("/comments/"+first, "do", "keep")
	d.post("/comments/"+first, "do", "pin")
	page = d.get("/comments")
	has(t, "kept", page, "pinned", "Unpin")
	hasNot(t, "kept", page, "Reported by")
	// Deleting a comment that was answered keeps the answer.
	d.post("/comments/"+first, "do", "delete")
	_, page = d.read("/posts/talk")
	has(t, "after deleting", page, "I disagree")
	hasNot(t, "after deleting", page, "First thought", "Thank you, Ada")
}

func TestAnnouncementAndReadersByWho(t *testing.T) {
	d := newPostbox(t)
	d.mail()
	d.post("/accounts", "on", "1")
	if code, _, _ := d.post("/appearance/site", "announcement", "Join us", "announcement_for", "someone"); code != 422 {
		t.Errorf("an unknown audience was taken: %d", code)
	}
	_, page, _ := d.post("/appearance/site", "announcement", "Join us", "announcement_for", "visitors")
	has(t, "appearance", page, `value="visitors" selected`)
	d.joins("ada@example.com")
	d.mail()
	ada := d.signsIn("ada@example.com")
	_, page, _ = ada.do("GET", "/", nil, "")
	hasNot(t, "member", page, "Join us")
	_, page = d.read("/")
	has(t, "visitor", page, "Join us")

	d.exec(`INSERT INTO visit_days (workspace_id, day) VALUES ($1,'2026-02-03')`, ws)
	d.exec(`INSERT INTO visits (workspace_id, day, visitor, path, source, country, device, views, first_at, last_at, member) VALUES
		($1,'2026-02-03',decode(md5('a'),'hex'),'/','','','computer',2,now(),now(),true), ($1,'2026-02-03',decode(md5('b'),'hex'),'/','','','computer',3,now(),now(),false)`, ws)
	span := "/readers?from=2026-02-01&to=2026-02-05"
	has(t, "readers", d.get(span), "<h2>Members</h2>", "Not signed in", "<strong>2</strong> visitors")
	has(t, "members only", d.get(span+"&who=members"), "<strong>1</strong> visitor<", "2 page views", "Members <span")
}
