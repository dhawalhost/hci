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
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// form is what the writer types.
type form struct {
	Title, Slug, Description, Tags, Cover, Body string
}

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
	Post      string // the live post on the owned blog, for emailing it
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
}

func formFrom(r *http.Request) form {
	f := func(k string) string { return strings.TrimSpace(r.PostForm.Get(k)) }
	// The title and summary are one line each, however they were typed.
	line := func(k string) string { return strings.Join(strings.Fields(f(k)), " ") }
	return form{Title: line("title"), Slug: f("slug"), Description: line("description"), Tags: f("tags"), Cover: f("cover"),
		Body: strings.ReplaceAll(r.PostForm.Get("body"), "\r\n", "\n")}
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
	body := ""
	if rev.Original.Format == content.FormatMarkdown && len(rev.Original.RawBytes) > 0 {
		_, body = splitFrontmatter(strings.ReplaceAll(string(rev.Original.RawBytes), "\r\n", "\n"))
	} else {
		body = ownedblog.Markdown(rev.Document)
	}
	if slug == "" {
		slug = m.Slug
	}
	return form{Title: m.Title, Slug: slug, Description: m.Description, Tags: strings.Join(m.Tags, ", "), Cover: m.Cover, Body: body}
}

func preview(f form, old string) (template.HTML, []string, content.ParsedMarkdown, []byte, error) {
	raw, err := compose(f, old)
	if err != nil {
		return "", nil, content.ParsedMarkdown{}, nil, err
	}
	parsed, err := content.ParseMarkdown(raw, content.DefaultLimits())
	if err != nil {
		return "", nil, parsed, raw, err
	}
	var warns []string
	if len(parsed.Warnings) > 0 {
		warns = append(warns, "Some parts, such as tables or HTML, are not supported yet and will appear as plain source.")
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

// plain reports whether the text holds things the rich editor cannot keep.
func plain(f form) bool {
	parsed, err := content.ParseMarkdown([]byte(f.Body), content.DefaultLimits())
	return err != nil || len(parsed.Warnings) > 0
}

func (s *server) show(w http.ResponseWriter, sess session, status int, title, msg string, e *editorPage) {
	e.Plain = plain(e.Form)
	e.Nonce = token()
	s.render(w, status, "editor", page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Message: msg, Editor: e})
}

func (s *server) list(w http.ResponseWriter, r *http.Request, sess session) {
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
		"":          func(row) bool { return true },
		"needs":     row.needsYou,
		"drafts":    func(x row) bool { return !published(x.Entry) },
		"published": func(x row) bool { return published(x.Entry) },
	}
	if keep[show] == nil {
		show = ""
	}
	rows := makeRows(all, cols)
	b := &board{Columns: cols, Legend: legend, Headline: headline(rows), Nonce: token()}
	p := page{Title: "Posts", Email: sess.Email, CSRF: sess.CSRF, Section: "posts", Query: q, Show: show, Home: &homePage{Board: b}}
	for _, t := range []struct{ key, name, url string }{{"", "All", "/"}, {"needs", "Needs you", "/?show=needs"},
		{"drafts", "Drafts", "/?show=drafts"}, {"published", "Published", "/?show=published"}} {
		n := 0
		for _, x := range rows {
			if keep[t.key](x) {
				n++
			}
		}
		p.Tabs = append(p.Tabs, tab{Name: t.name, URL: t.url, Count: n, Current: t.key == show})
	}
	for _, x := range rows {
		if keep[show](x) && strings.Contains(strings.ToLower(x.Title), strings.ToLower(q)) {
			b.Rows = append(b.Rows, x)
		}
	}
	b.Picked = pick(b.Rows, cols, query.Get("pick"), query)
	if s.svc.Data.Pool != nil {
		if p.Home.Todo, err = s.svc.Data.Todo(r.Context(), s.ws); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	if query.Get("queued") != "" {
		p.Message = "Sent for publishing. It usually takes a few seconds."
	}
	s.render(w, http.StatusOK, "home", p)
}

func (s *server) newPost(w http.ResponseWriter, _ *http.Request, sess session) {
	s.show(w, sess, http.StatusOK, "New post", "", &editorPage{Action: "/new"})
}

func (s *server) createPost(w http.ResponseWriter, r *http.Request, sess session) {
	f := formFrom(r)
	if f.Slug == "" {
		f.Slug = slugify(f.Title)
	}
	e := &editorPage{Action: "/new", Form: f}
	html, warns, parsed, raw, err := preview(f, "")
	if err == nil && r.PostForm.Get("do") == "preview" {
		e.Preview, e.Warnings = html, warns
		s.show(w, sess, http.StatusOK, "New post", "", e)
		return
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
	e.Mail, err = s.mail(ctx, e.Targets)
	return asset, head, e, err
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
		t := target{ID: d.ID, Name: name, Devto: d.Kind == "devto", Copy: d.Kind != ownedblog.Kind, Canonical: d.Kind == "devto" || d.Kind == "ghost", Status: publishing.StatusNotPublished}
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
	msg := ""
	switch q := r.URL.Query(); {
	case q.Get("saved") != "":
		msg = "Saved. Not public until you publish."
	case q.Get("emailed") != "":
		msg = "Email queued. It goes out in the next few minutes."
	case q.Get("queued") != "":
		msg = "Sent for publishing. It usually takes a few seconds."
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
	f.Slug = e.Form.Slug // a post keeps its address
	e.Form = f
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
		s.show(w, sess, http.StatusOK, asset.Title, "", e)
		return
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
		s.show(w, sess, http.StatusConflict, asset.Title,
			"This post was changed somewhere else after you opened it, so your version did not replace it. "+
				"Resolve it under Conflicts. "+
				"Your version is kept in the history. Open the latest version in a new tab and copy your changes across.", e)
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
	_, act := actor(sess)
	pubs, err := s.svc.Publishing.ListPublications(ctx, s.ws, id)
	if err != nil {
		return "", queued, err
	}
	var pub publishing.Publication
	for _, p := range pubs {
		if p.DestinationID == t.ID {
			pub = p
		}
	}
	if pub.ID.IsZero() {
		if down {
			return "This post is not published there.", false, nil
		}
		canonical := ""
		if t.Canonical { // point readers and search engines at the blog copy
			targets, err := s.targets(ctx, id, head)
			if err != nil {
				return "", queued, err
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
			return "", queued, err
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
	if cmd.Type != publishing.OpDelete && t.Devto && r.PostForm.Get("draft") != "" && (pub.RemoteContentID == "" || pub.Draft) {
		cmd.Draft = true
	}
	cmd.IdempotencyKey = onceKey("publish", r.PostForm.Get("nonce"), pub.ID.String(), string(cmd.Type), head.String(),
		fmt.Sprint(cmd.Draft))
	res, err := s.svc.Publishing.EnqueueOperation(ctx, cmd)
	if err != nil {
		if msg := explain(err); msg != "" {
			return msg, false, nil
		}
		switch {
		case errors.Is(err, publishing.ErrStateInvalid):
			return fmt.Sprintf("Not possible in the post's current state (%s).", t.Status), false, nil
		case errors.Is(err, publishing.ErrCapability):
			return "That is not supported there.", false, nil
		}
		return "", queued, err
	}
	queued = true
	// Give the worker a moment, so the page usually shows the outcome.
	for range 20 {
		op, err := s.svc.Publishing.GetOperation(ctx, s.ws, res.Operation.ID)
		if err != nil {
			return "", queued, err
		}
		if op.Status != publishing.OpQueued && op.Status != publishing.OpRunning {
			if op.Status == publishing.OpFailedTerminal || op.Status == publishing.OpNeedsReconcile || op.LastErrorMessage != "" && op.Status == publishing.OpRetryWait {
				return "Did not succeed: " + op.LastErrorMessage, true, nil
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "", true, nil
}
