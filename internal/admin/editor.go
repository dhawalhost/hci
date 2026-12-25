package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/staff"
)

// form is what the writer types.
type form struct {
	Title, Slug, Description, Tags, Cover, Body string

	Page                           bool   // stands on its own, outside the list of posts
	Date                           string // the day readers see, if not the day it was published
	SearchTitle, SearchDescription string
	Canonical, SocialImage         string

	Layout string // see content.LayoutWide; empty: the usual one

	Access  []string // who may read all of it; empty: everybody
	Authors []string // slugs; empty: the blog's own author
}

// ForLabels reports whether only members with some label may read it.
func (f form) ForLabels() bool { return len(f.Access) > 0 && f.Access[0] != content.AccessMembers }

type target struct {
	ID        identity.ID
	Name      string
	Devto     bool
	Copy      bool // a copy of the blog post elsewhere
	Canonical bool // the destination can record where the original lives
	Status    publishing.PublicationStatus
	Behind    bool
	URL       string
	Exists    bool // the destination holds the post
	Draft     bool // held there, but not public
	Busy      bool
	LastError string
	Post      string       // the live post on the owned blog, for emailing it
	Offer     bool         // ticked to begin with
	Readers   template.URL // its figures, if it is on the owned blog
}

type editorPage struct {
	Action   string // where the form posts
	ID       string // empty for a new post
	Base     string // revision the text was loaded from
	Nonce    string // makes a double submit harmless
	Form     form
	Plain    bool // the rich editor would damage this text
	Preview  template.HTML
	Warnings []string
	Targets  []target
	History  []content.RevisionSummary
	Restored int64 // sequence of an older version loaded into the form
	Mail     *mailPanel
	Plan     *plan      // set to go out later
	DraftURL string     // a private link just made; it cannot be shown again
	Shared   *time.Time // a private link works until then

	CanLimit   bool       // it can be kept for some readers
	Labels     []audience // labels a reader may need
	AccountsOn bool
	As         string // whose view the preview shows
	Views      []audience
	Gift       *newsletter.Gift
	GiftURL    string // a gift link just made

	Writers []writer      // who can be an author
	Asked   []approvalRow // requests to publish it

	CanErase bool
}

func formFrom(r *http.Request) form {
	f := func(k string) string { return strings.TrimSpace(r.PostForm.Get(k)) }
	// The title and summary are one line each, however they were typed.
	line := func(k string) string { return strings.Join(strings.Fields(f(k)), " ") }
	var access []string
	switch f("for") {
	case content.AccessMembers:
		access = []string{content.AccessMembers}
	case "label":
		if access = r.PostForm["access"]; len(access) == 0 {
			access = []string{content.AccessLabel} // no label chosen; preview refuses it
		}
	}
	return form{Access: access, Title: line("title"), Slug: f("slug"), Description: line("description"), Tags: f("tags"), Cover: f("cover"),
		Body: strings.ReplaceAll(r.PostForm.Get("body"), "\r\n", "\n"),
		Page: f("page") != "", Date: f("date"), SearchTitle: line("search_title"), SearchDescription: line("search_description"),
		Canonical: f("canonical_url"), SocialImage: f("social_image"), Layout: f("layout")}
}

// extras reads the fields saved versions may lack, because they were written
// before HCI knew them.
func extras(raw string) content.DocumentMetadata {
	parsed, err := content.ParseMarkdown([]byte(raw), content.DefaultLimits())
	if err != nil {
		return content.DocumentMetadata{}
	}
	return parsed.Document.Metadata
}

// day is the date of a stored time.
func day(stored string) string {
	d, _, _ := strings.Cut(stored, "T")
	return d
}

// check finds what the writer must correct before the text can be saved.
func check(f form, saved content.DocumentMetadata, now time.Time) string {
	if f.Date != "" {
		d, err := time.Parse(time.DateOnly, f.Date)
		if err != nil {
			return "The date must look like 2026-01-31."
		}
		if d.After(now.UTC()) {
			return "The date is in the future. To publish later, save the post and use Publish later."
		}
	}
	if f.Canonical != "" && saved.CanonicalURL == "" {
		return "The address of the original must start with https:// and have no #part."
	}
	if f.SocialImage != "" && saved.SocialImage == "" {
		return "The social picture must be an uploaded picture or an https:// address."
	}
	return ""
}

func splitFrontmatter(raw string) (map[string]any, string) {
	meta := map[string]any{}
	rest, ok := strings.CutPrefix(raw, "---\n")
	if !ok {
		return meta, raw
	}
	head, body, ok := strings.Cut(rest, "\n---\n")
	if !ok || yaml.Unmarshal([]byte(head), &meta) != nil {
		return map[string]any{}, raw
	}
	return meta, strings.TrimLeft(body, "\n")
}

// compose writes the fields back as Markdown with frontmatter, keeping keys the
// form does not show.
func compose(f form, old string) ([]byte, error) {
	meta, _ := splitFrontmatter(old)
	set := func(k string, v any, empty bool) {
		if empty {
			delete(meta, k)
		} else {
			meta[k] = v
		}
	}
	var tags []string
	for _, t := range strings.Split(f.Tags, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	set("title", f.Title, f.Title == "")
	set("slug", f.Slug, f.Slug == "")
	set("description", f.Description, f.Description == "")
	set("tags", tags, len(tags) == 0)
	set("cover", f.Cover, f.Cover == "")
	if f.Page {
		meta["type"] = content.KindPage
	} else if meta["type"] == content.KindPage {
		delete(meta, "type")
	}
	was := extras(old)
	if !slices.Equal(f.Access, was.Access) {
		set("access", f.Access, len(f.Access) == 0)
	}
	if !slices.Equal(f.Authors, was.Authors) {
		set("authors", f.Authors, len(f.Authors) == 0)
	}
	// A value HCI could not read was never shown, so an empty field must not delete it.
	for _, x := range []struct{ key, now, was string }{{"search_title", f.SearchTitle, was.SearchTitle},
		{"search_description", f.SearchDescription, was.SearchDescription}, {"canonical_url", f.Canonical, was.CanonicalURL},
		{"social_image", f.SocialImage, was.SocialImage}, {"date", f.Date, day(was.Date)}, {"layout", f.Layout, was.Layout}} {
		if x.now != x.was {
			set(x.key, x.now, x.now == "")
		}
	}
	head, err := yaml.Marshal(meta)
	if err != nil {
		return nil, err
	}
	return []byte("---\n" + string(head) + "---\n\n" + f.Body), nil
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(title string) string {
	s := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 80 {
		s = strings.Trim(s[:80], "-")
	}
	return s
}

func formOf(rev content.Revision, slug string) form {
	m := rev.Document.Metadata
	body, more := "", m
	if rev.Original.Format == content.FormatMarkdown && len(rev.Original.RawBytes) > 0 {
		raw := strings.ReplaceAll(string(rev.Original.RawBytes), "\r\n", "\n")
		_, body = splitFrontmatter(raw)
		more = extras(raw)
	} else {
		body = ownedblog.Markdown(rev.Document)
	}
	if slug == "" {
		slug = m.Slug
	}
	return form{Access: more.Access, Authors: more.Authors, Title: m.Title, Slug: slug, Description: m.Description, Tags: strings.Join(m.Tags, ", "), Cover: m.Cover, Body: body,
		Page: more.Kind == content.KindPage, Date: day(more.Date), SearchTitle: more.SearchTitle, SearchDescription: more.SearchDescription,
		Canonical: more.CanonicalURL, SocialImage: more.SocialImage, Layout: more.Layout}
}

var errNoLabel = errors.New("admin: no label chosen")

func preview(f form, old string) (template.HTML, []string, content.ParsedMarkdown, []byte, error) {
	if slices.Contains(f.Access, content.AccessLabel) {
		return "", nil, content.ParsedMarkdown{}, nil, errNoLabel
	}
	raw, err := compose(f, old)
	if err != nil {
		return "", nil, content.ParsedMarkdown{}, nil, err
	}
	parsed, err := content.ParseMarkdown(raw, content.DefaultLimits())
	if err != nil {
		return "", nil, parsed, raw, err
	}
	var warns []string
	if slices.ContainsFunc(parsed.Warnings, func(w content.ParseWarning) bool { return w.Kind != "table" }) {
		warns = append(warns, "Some parts, such as HTML, are not supported yet and will appear as plain source.")
	}
	// The renderer drops raw HTML and unsafe links, so its output is safe to embed.
	return template.HTML(ownedblog.Render(parsed.Document)), warns, parsed, raw, nil // #nosec G203
}

func actor(sess session) (content.Actor, publishing.Actor) {
	id := "oidc:" + sess.Subject
	return content.Actor{Type: "user", ID: id}, publishing.Actor{Type: "user", ID: id}
}

// onceKey makes resubmitting the same form harmless. The content is part of the
// key, so going back, changing the text and sending again is a new request.
func onceKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "admin-" + hex.EncodeToString(sum[:])
}

// explain turns a service error into words for the writer.
func explain(err error) string {
	var v *content.ValidationError
	var pv *content.ParseError
	var busy *publishing.OperationInProgressError
	switch {
	case errors.Is(err, errNoLabel):
		return "Choose at least one label, or let every member read the post."
	case errors.As(err, &v):
		return v.Field + ": " + v.Reason + "."
	case errors.As(err, &pv):
		return "The text could not be read: " + pv.Reason + "."
	case errors.As(err, &busy):
		return "This post is already being published. Check again in a moment."
	case errors.Is(err, content.ErrSlugConflict):
		return "Another post already uses that address."
	}
	return ""
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, sess session, err error, text string) {
	if errors.Is(err, content.ErrAssetNotFound) || errors.Is(err, content.ErrRevisionNotFound) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such post.", text)
		return
	}
	s.log.Error("request failed", "path", r.URL.Path, "err", err.Error())
	s.message(w, r, http.StatusInternalServerError, sess, "Something went wrong", "Nothing was changed. Try again.", text)
}

var (
	codeRe = regexp.MustCompile("`[^`\n]*`")
	tagRe  = regexp.MustCompile(`<[A-Za-z/!]`)
	// taskRe finds a numbered item with a box, which the rich editor would drop.
	taskRe = regexp.MustCompile(`(?m)^[ \t>]*\d+[.)][ \t]+\[[ xX]\][ \t]`)
	// oddNoteRe finds a footnote inside a list or quote, or one that goes on after
	// an empty line. The rich editor knows only those of one paragraph.
	oddNoteRe = regexp.MustCompile(`(?m)^[ \t>*+-]+\[\^[^\]\n]+\]:|^\[\^[^\]\n]+\]:.*(?:\n.*\S.*)*\n(?:[ \t]*\n)+(?: {4}|\t)[ \t]*\S`)
)

// plain reports whether the text holds things the rich editor cannot keep.
func plain(f form) bool {
	body := strings.ReplaceAll(f.Body, "\r\n", "\n")
	parsed, err := content.ParseMarkdown([]byte(body), content.DefaultLimits())
	if err != nil || oddNoteRe.MatchString(body) || taskRe.MatchString(body) {
		return true
	}
	return slices.ContainsFunc(parsed.Warnings, func(w content.ParseWarning) bool {
		if w.Kind != "table" {
			return true
		}
		// A table is fine, but not with HTML in its cells.
		i := slices.IndexFunc(parsed.Document.Blocks, func(b content.Block) bool { return b.ID == w.BlockID })
		return i < 0 || tagRe.MatchString(codeRe.ReplaceAllString(parsed.Document.Blocks[i].Text, ""))
	})
}

func (s *server) show(w http.ResponseWriter, sess session, status int, title, msg string, e *editorPage) {
	e.Plain = plain(e.Form)
	e.Nonce = token()
	e.CanErase = sess.Who.Role >= staff.Owner && s.svc.Data.Pool != nil
	if sess.Who.Role < staff.Editor {
		// Email goes to everybody at once, so it is for editors.
		e.Mail, e.Gift, e.Writers = nil, nil, nil
	}
	s.render(w, status, "editor", page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Message: msg, Editor: e})
}

func (s *server) list(w http.ResponseWriter, r *http.Request, sess session) {
	msg := ""
	if r.URL.Query().Get("queued") != "" {
		msg = "Sent for publishing. It usually takes a few seconds."
	}
	if r.URL.Query().Get("erased") != "" {
		msg = "Deleted for good."
	}
	s.showBoard(w, r, sess, http.StatusOK, msg)
}

func (s *server) showBoard(w http.ResponseWriter, r *http.Request, sess session, status int, msg string) {
	all, err := s.svc.Posts.Entries(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	cols, err := s.columns(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	query := r.URL.Query()
	q, show := strings.TrimSpace(query.Get("q")), query.Get("show")
	keep := map[string]func(row) bool{
		"pages":     func(x row) bool { return x.Page },
		"scheduled": func(x row) bool { return x.At != nil },
		"":          func(row) bool { return true },
		"needs":     row.needsYou,
		"drafts":    func(x row) bool { return !published(x.Entry) },
		"published": func(x row) bool { return published(x.Entry) },
	}
	if keep[show] == nil {
		show = ""
	}
	if sess.Who.Role < staff.Editor {
		all = slices.DeleteFunc(all, func(e Entry) bool { return !mine(sess.Who, e.Authors) })
		cols = slices.DeleteFunc(cols, func(c column) bool { return c.Key == emailPlace })
	}
	rows := makeRows(all, cols)
	b := &board{Columns: cols, Legend: legend, Headline: headline(rows), Nonce: token()}
	b.Filter = boardFilter(query, all)
	if err := s.choices(r.Context(), &b.Filter); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	b.Clear = boardURL(query, url.Values{"topic": nil, "by": nil, "for": nil, "order": nil})
	if s.svc.Data.Pool != nil && sess.Who.Role >= staff.Editor {
		b.Bulk = "/posts/bulk" + strings.TrimPrefix(boardURL(query, nil), "/")
	}
	p := page{Title: "Posts", Message: msg, Email: sess.Email, CSRF: sess.CSRF, Section: "posts", Query: q, Show: show, Home: &homePage{Board: b}}
	for _, t := range []struct{ key, name, url string }{{"", "All", "/"}, {"needs", "Needs you", "/?show=needs"},
		{"drafts", "Drafts", "/?show=drafts"}, {"published", "Published", "/?show=published"},
		{"scheduled", "Scheduled", "/?show=scheduled"}, {"pages", "Pages", "/?show=pages"}} {
		n := 0
		for _, x := range rows {
			if keep[t.key](x) {
				n++
			}
		}
		if n == 0 && t.key != show && (t.key == "scheduled" || t.key == "pages") {
			continue
		}
		p.Tabs = append(p.Tabs, tab{Name: t.name, URL: t.url, Count: n, Current: t.key == show})
	}
	for _, x := range rows {
		if keep[show](x) && b.Filter.keeps(x.Entry) && strings.Contains(strings.ToLower(x.Title), strings.ToLower(q)) {
			b.Rows = append(b.Rows, x)
		}
	}
	b.Filter.sort(b.Rows)
	b.Picked = pick(b.Rows, cols, query.Get("pick"), query)
	if b.Picked != nil && sess.Who.Role < staff.Editor {
		if b.Picked.Link == "/activity" {
			b.Picked.Link, b.Picked.LinkText = b.Picked.Post, "Open the post"
		}
		if sess.Who.Role < staff.Author && b.Picked.Send != "" {
			b.Picked.Send, b.Picked.Link, b.Picked.LinkText = "", b.Picked.Post, "Ask to publish it"
		}
	}
	if s.svc.Data.Pool != nil && sess.Who.Role >= staff.Editor {
		if p.Home.Todo, err = s.svc.Data.Todo(r.Context(), s.ws); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	if s.svc.Newsletter != nil && sess.Who.Role >= staff.Administrator {
		mail, err := s.letters().Health(r.Context(), s.ws.String())
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		what := "did not all go out"
		if mail.Down() {
			what = "are not going out"
		}
		if mail.Down() || mail.Stuck() > 0 {
			p.Home.Todo = append([]Todo{{Kind: "mail", Title: "Emails", What: what, URL: "/subscribers"}}, p.Home.Todo...)
		}
	}
	s.render(w, status, "home", p)
}

func (s *server) newPost(w http.ResponseWriter, r *http.Request, sess session) {
	title, page := "New post", r.URL.Query().Get("type") == content.KindPage && sess.Who.Role >= staff.Editor
	if page {
		title = "New page"
	}
	e := &editorPage{Action: "/new", Form: form{Page: page, Authors: first(sess)}}
	if err := errors.Join(s.access(r.Context(), e), s.writers(r.Context(), e)); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.show(w, sess, http.StatusOK, title, "", e)
}

func (s *server) createPost(w http.ResponseWriter, r *http.Request, sess session) {
	f := formFrom(r)
	if f.Slug == "" {
		f.Slug = slugify(f.Title)
	}
	f.Authors = authorsOf(r, sess, first(sess))
	f.Page = f.Page && sess.Who.Role >= staff.Editor // a page takes an address of the blog's own
	e := &editorPage{Action: "/new", Form: f}
	if err := errors.Join(s.access(r.Context(), e), s.writers(r.Context(), e)); err != nil {
		s.fail(w, r, sess, err, f.Body)
		return
	}
	html, warns, parsed, raw, err := preview(f, "")
	if err == nil && r.PostForm.Get("do") == "preview" {
		e.Preview, e.Warnings = html, warns
		e.lookAs(parsed.Document, r.PostForm.Get("as"))
		s.show(w, sess, http.StatusOK, "New post", "", e)
		return
	}
	if err == nil {
		msg := check(f, parsed.Document.Metadata, time.Now())
		if f.Page {
			used, err := s.taken(r.Context(), f.Slug)
			if err != nil {
				s.fail(w, r, sess, err, f.Body)
				return
			}
			if used != "" {
				msg = used
			}
		}
		if msg != "" {
			s.show(w, sess, http.StatusUnprocessableEntity, "New post", msg, e)
			return
		}
	}
	var res content.CreateAssetResult
	if err == nil {
		act, _ := actor(sess)
		res, err = s.svc.Content.CreateAsset(r.Context(), content.CreateAssetCommand{WorkspaceID: s.ws, Actor: act,
			RequestID: "admin", IdempotencyKey: onceKey("new", r.PostForm.Get("nonce"), string(raw)), ContentType: "article",
			Title: f.Title, Slug: f.Slug, Document: parsed.Document, Message: "written in the editor",
			Original: &content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: raw, Frontmatter: parsed.Frontmatter}})
	}
	if err != nil {
		if msg := explain(err); msg != "" {
			s.show(w, sess, http.StatusUnprocessableEntity, "New post", msg, e)
			return
		}
		s.fail(w, r, sess, err, f.Body)
		return
	}
	http.Redirect(w, r, "/posts/"+res.Asset.ID.String()+"?saved=1", http.StatusSeeOther)
}

// load builds the editor for a saved post, with the text of revision rev (the
// head when rev is zero).
func (s *server) load(ctx context.Context, assetID, rev identity.ID) (content.Asset, content.Revision, *editorPage, error) {
	asset, err := s.svc.Content.GetAsset(ctx, s.ws, assetID)
	if err != nil {
		return asset, content.Revision{}, nil, err
	}
	if asset.HeadRevisionID == nil {
		return asset, content.Revision{}, nil, content.ErrRevisionNotFound
	}
	head, err := s.svc.Content.GetRevision(ctx, s.ws, assetID, *asset.HeadRevisionID)
	if err != nil {
		return asset, head, nil, err
	}
	shown := head
	if !rev.IsZero() && rev != head.ID {
		if shown, err = s.svc.Content.GetRevision(ctx, s.ws, assetID, rev); err != nil {
			return asset, head, nil, err
		}
	}
	e := &editorPage{Action: "/posts/" + assetID.String(), ID: assetID.String(), Base: head.ID.String(), Form: formOf(shown, asset.Slug)}
	if shown.ID != head.ID {
		e.Restored = shown.Sequence
	}
	for cursor := ""; ; {
		p, err := s.svc.Content.ListRevisions(ctx, s.ws, assetID, cursor, content.MaxPageSize)
		if err != nil {
			return asset, head, nil, err
		}
		e.History = append(e.History, p.Items...)
		if cursor = p.NextCursor; cursor == "" {
			break
		}
	}
	for i, j := 0, len(e.History)-1; i < j; i, j = i+1, j-1 {
		e.History[i], e.History[j] = e.History[j], e.History[i] // newest first
	}
	if e.Targets, err = s.targets(ctx, assetID, head.ID); err != nil {
		return asset, head, e, err
	}
	if e.Form.Page { // a page belongs on the blog; elsewhere it would be one more post
		for i := range e.Targets {
			e.Targets[i].Offer = !e.Targets[i].Copy || e.Targets[i].Exists
		}
	} else if e.Mail, err = s.mail(ctx, e.Targets, assetID); err != nil {
		return asset, head, e, err
	}
	return asset, head, e, errors.Join(s.later(ctx, e, assetID), s.access(ctx, e), s.writers(ctx, e))
}

var destinationNames = map[string]string{ownedblog.Kind: "Blog", "devto": "DEV.to", "wordpress": "WordPress", "ghost": "Ghost", "hashnode": "Hashnode"}

func (s *server) targets(ctx context.Context, assetID, head identity.ID) ([]target, error) {
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		return nil, err
	}
	pubs, err := s.svc.Publishing.ListPublications(ctx, s.ws, assetID)
	if err != nil {
		return nil, err
	}
	var out []target
	for _, d := range dests {
		name := destinationNames[d.Kind]
		if name == "" {
			name = d.Kind
		}
		t := target{ID: d.ID, Name: name, Offer: true, Devto: d.Kind == "devto", Copy: d.Kind != ownedblog.Kind, Canonical: d.Kind == "devto" || d.Kind == "ghost", Status: publishing.StatusNotPublished}
		for _, p := range pubs {
			if p.DestinationID != d.ID {
				continue
			}
			t.Status, t.URL, t.Exists = p.Status, p.RemoteURL, p.RemoteContentID != ""
			t.Draft = t.Exists && p.Draft
			t.Behind = t.Exists && p.DeliveredRevisionID != nil && *p.DeliveredRevisionID != head
			t.Busy = p.Status == publishing.StatusPublishing
			if d.Kind == ownedblog.Kind && p.Status == publishing.StatusPublished {
				t.Post = p.RemoteContentID
				t.Readers = s.readersOf(t.URL)
			}
		}
		if !strings.HasPrefix(t.URL, "https://") && !strings.HasPrefix(t.URL, "http://") {
			t.URL = ""
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *server) pathPost(w http.ResponseWriter, r *http.Request, sess session) (identity.ID, bool) {
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, sess, content.ErrAssetNotFound, r.PostForm.Get("body"))
		return id, false
	}
	return id, true
}

func (s *server) editPost(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	rev, _ := identity.Parse(r.URL.Query().Get("rev")) // absent or bad: the latest
	asset, _, e, err := s.load(r.Context(), id, rev)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if sess.Who.Role < staff.Author {
		if e.Asked, err = s.asked(r.Context(), id); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	msg := ""
	switch q := r.URL.Query(); {
	case q.Get("asked") != "":
		msg = "Asked. An editor reads it and publishes it."
	case q.Get("saved") != "":
		msg = "Saved. Not public until you publish."
		if sess.Who.Role < staff.Author {
			msg = "Saved. Not public until an editor publishes it."
		}
	case q.Get("queued") != "":
		msg = "Sent for publishing. It usually takes a few seconds."
	case q.Get("planned") != "":
		msg = "Set. It goes out by itself at that time."
	case q.Get("cancelled") != "":
		msg = "Cancelled. The post will not go out by itself."
	case q.Get("ungifted") != "":
		msg = "The gift link no longer works."
	case q.Get("unshared") != "":
		msg = "The private link no longer works."
	}
	s.show(w, sess, http.StatusOK, asset.Title, msg, e)
}

func (s *server) savePost(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	f := formFrom(r)
	asset, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, f.Body)
		return
	}
	f.Slug, f.Page = e.Form.Slug, e.Form.Page // a post keeps its address and kind
	if r.PostForm.Get("limits") == "" {       // the choice was not on the form
		f.Access = e.Form.Access
	}
	f.Authors = authorsOf(r, sess, e.Form.Authors)
	e.Form = f
	if err := errors.Join(s.access(r.Context(), e), s.writers(r.Context(), e)); err != nil {
		s.fail(w, r, sess, err, f.Body)
		return
	}
	base, err := identity.Parse(r.PostForm.Get("base"))
	if err != nil {
		s.fail(w, r, sess, content.ErrRevisionNotFound, f.Body)
		return
	}
	old := ""
	if head.Original.Format == content.FormatMarkdown {
		old = strings.ReplaceAll(string(head.Original.RawBytes), "\r\n", "\n")
	}
	html, warns, parsed, raw, err := preview(f, old)
	if err == nil && r.PostForm.Get("do") == "preview" {
		e.Preview, e.Warnings, e.Base = html, warns, base.String()
		e.lookAs(parsed.Document, r.PostForm.Get("as"))
		s.show(w, sess, http.StatusOK, asset.Title, "", e)
		return
	}
	if err == nil {
		if msg := check(f, parsed.Document.Metadata, time.Now()); msg != "" {
			e.Base = base.String()
			s.show(w, sess, http.StatusUnprocessableEntity, asset.Title, msg, e)
			return
		}
	}
	var res content.RevisionResult
	if err == nil {
		act, _ := actor(sess)
		res, err = s.svc.Content.CreateRevision(r.Context(), content.CreateRevisionCommand{WorkspaceID: s.ws, Actor: act,
			RequestID: "admin", IdempotencyKey: onceKey("save", r.PostForm.Get("nonce"), base.String(), string(raw)), AssetID: id, BaseRevisionID: base,
			Document: parsed.Document, Message: "edited in the editor",
			Original: &content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: raw, Frontmatter: parsed.Frontmatter}})
	}
	if err != nil {
		if msg := explain(err); msg != "" {
			e.Base = base.String()
			s.show(w, sess, http.StatusUnprocessableEntity, asset.Title, msg, e)
			return
		}
		s.fail(w, r, sess, err, f.Body)
		return
	}
	if res.Outcome == content.OutcomeConflictDetect {
		// Keep the writer's text on screen. The base stays old, so saving again
		// cannot silently replace the other change.
		e.Base = base.String()
		whose := "Resolve it under Conflicts. "
		if sess.Who.Role < staff.Editor {
			whose = "An editor can put the two together. "
		}
		s.show(w, sess, http.StatusConflict, asset.Title,
			"This post was changed somewhere else after you opened it, so your version did not replace it. "+whose+
				"Your version is kept in the history. Open the latest version in a new tab and copy your changes across.", e)
		return
	}
	if err := s.follow(r.Context(), sess, id, res.Revision.ID, f, string(html)); err != nil {
		s.fail(w, r, sess, err, f.Body)
		return
	}
	http.Redirect(w, r, "/posts/"+id.String()+"?saved=1", http.StatusSeeOther)
}

// publish sends the saved head to every ticked destination. The blog goes
// first, so that other places can name it as the original.
func (s *server) publish(w http.ResponseWriter, r *http.Request, sess session) {
	s.deliver(w, r, sess, false)
}

// takedown removes the post from one destination.
func (s *server) takedown(w http.ResponseWriter, r *http.Request, sess session) {
	s.deliver(w, r, sess, true)
}

func (s *server) deliver(w http.ResponseWriter, r *http.Request, sess session, down bool) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	asset, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	refuse := func(msg string) { s.show(w, sess, http.StatusConflict, asset.Title, msg, e) }
	wanted := map[string]bool{}
	for _, d := range r.PostForm["destination"] {
		wanted[d] = true
	}
	var chosen []target
	for _, t := range e.Targets {
		if wanted[t.ID.String()] {
			chosen = append(chosen, t)
		}
	}
	if len(chosen) == 0 || len(chosen) != len(wanted) {
		refuse("Choose where to publish.")
		return
	}
	// The page the button was on may be old: publish only what the writer saw.
	if r.PostForm.Get("base") != head.ID.String() {
		refuse("The post changed after you opened this page. Check the text, then publish.")
		return
	}
	if !down {
		closed, err := s.closed(r.Context(), head.Document)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		if closed {
			refuse(accountsFirst)
			return
		}
	}
	sort.SliceStable(chosen, func(i, j int) bool { return !chosen[i].Copy && chosen[j].Copy })

	var problems []string
	for _, t := range chosen {
		msg, _, err := s.send(r.Context(), r, sess, id, head.ID, t, down)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		if msg != "" {
			problems = append(problems, t.Name+": "+msg)
		}
	}
	if len(problems) > 0 {
		if _, _, fresh, err := s.load(r.Context(), id, identity.ID{}); err == nil {
			e = fresh
		}
		refuse(strings.Join(problems, " "))
		return
	}
	if err := s.settled(r.Context(), id, chosen); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	// Sent from the board: go back to the square it was sent from.
	if back := r.PostForm.Get("back"); back != "" {
		http.Redirect(w, r, "/?"+url.Values{"pick": {back}, "queued": {"1"}}.Encode(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/posts/"+id.String()+"?queued=1", http.StatusSeeOther)
}

// send queues one operation and waits briefly for it. A non-empty message is
// something the writer can act on.
func (s *server) send(ctx context.Context, r *http.Request, sess session, id, head identity.ID, t target, down bool) (msg string, queued bool, err error) {
	msg, op, err := s.queue(ctx, sess, r.PostForm.Get("nonce"), r.PostForm.Get("draft") != "", id, head, t, down)
	if err != nil || msg != "" {
		return msg, false, err
	}
	// Give the worker a moment, so the page usually shows the outcome.
	for range 20 {
		got, err := s.svc.Publishing.GetOperation(ctx, s.ws, op)
		if err != nil {
			return "", true, err
		}
		if got.Status != publishing.OpQueued && got.Status != publishing.OpRunning {
			if got.Status == publishing.OpFailedTerminal || got.Status == publishing.OpNeedsReconcile || got.LastErrorMessage != "" && got.Status == publishing.OpRetryWait {
				return "Did not succeed: " + got.LastErrorMessage, true, nil
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "", true, nil
}

// queue leaves one operation for the worker.
func (s *server) queue(ctx context.Context, sess session, nonce string, draft bool, id, head identity.ID, t target, down bool) (msg string, op identity.ID, err error) {
	_, act := actor(sess)
	pubs, err := s.svc.Publishing.ListPublications(ctx, s.ws, id)
	if err != nil {
		return "", op, err
	}
	var pub publishing.Publication
	for _, p := range pubs {
		if p.DestinationID == t.ID {
			pub = p
		}
	}
	if pub.ID.IsZero() {
		if down {
			return "This post is not published there.", op, nil
		}
		canonical := ""
		if t.Canonical { // point readers and search engines at the blog copy
			targets, err := s.targets(ctx, id, head)
			if err != nil {
				return "", op, err
			}
			for _, other := range targets {
				if other.Name == destinationNames[ownedblog.Kind] && strings.HasPrefix(other.URL, "https://") {
					canonical = other.URL
				}
			}
		}
		pub, err = s.svc.Publishing.CreatePublication(ctx, publishing.CreatePublicationCommand{WorkspaceID: s.ws, Actor: act,
			RequestID: "admin", AssetID: id, DestinationID: t.ID, CanonicalURL: canonical})
		if err != nil {
			return "", op, err
		}
	}
	cmd := publishing.EnqueueCommand{WorkspaceID: s.ws, Actor: act, RequestID: "admin", PublicationID: pub.ID}
	switch {
	case down:
		cmd.Type = publishing.OpDelete
	case pub.RemoteContentID == "":
		cmd.Type, cmd.DesiredRevisionID = publishing.OpCreate, &head
	default:
		cmd.Type, cmd.DesiredRevisionID = publishing.OpUpdate, &head
	}
	if cmd.Type != publishing.OpDelete && t.Devto && draft && (pub.RemoteContentID == "" || pub.Draft) {
		cmd.Draft = true
	}
	cmd.IdempotencyKey = onceKey("publish", nonce, pub.ID.String(), string(cmd.Type), head.String(),
		fmt.Sprint(cmd.Draft))
	res, err := s.svc.Publishing.EnqueueOperation(ctx, cmd)
	if err != nil {
		if msg := explain(err); msg != "" {
			return msg, op, nil
		}
		switch {
		case errors.Is(err, publishing.ErrStateInvalid):
			return fmt.Sprintf("Not possible in the post's current state (%s).", t.Status), op, nil
		case errors.Is(err, publishing.ErrCapability):
			return "That is not supported there.", op, nil
		}
		return "", op, err
	}
	return "", res.Operation.ID, nil
}
