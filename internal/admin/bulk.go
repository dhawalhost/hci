package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// Filters narrow the board. They are in the address, so a list can be kept as a bookmark.

type filter struct {
	Topic, By, For, Order string
	Topics                []string
	Writers               []writer
	Everyone              []audience
	Orders                []audience
}

// On reports whether any of them is set.
func (f filter) On() bool { return f.Topic+f.By+f.For+f.Order != "" }

var filterKeys = []string{"show", "q", "topic", "by", "for", "order"}

// boardURL is the board as it is filtered now, with changes.
func boardURL(query url.Values, set url.Values) string {
	q := url.Values{}
	for _, k := range filterKeys {
		if v := query.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	for k, v := range set {
		if q.Del(k); len(v) > 0 && v[0] != "" {
			q[k] = v
		}
	}
	if len(q) == 0 {
		return "/"
	}
	return "/?" + q.Encode()
}

const unsigned = "-" // the filter for posts in the blog's own name

func boardFilter(query url.Values, all []Entry) filter {
	f := filter{Topic: query.Get("topic"), By: query.Get("by"), For: query.Get("for"), Order: query.Get("order"),
		Orders: []audience{{Name: "Last changed"}, {Key: "oldest", Name: "Longest untouched"}, {Key: "title", Name: "Title"}}}
	for _, e := range all {
		for _, t := range e.Tags {
			if !slices.Contains(f.Topics, t) {
				f.Topics = append(f.Topics, t)
			}
		}
	}
	slices.SortFunc(f.Topics, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return f
}

func (f filter) keeps(e Entry) bool {
	if f.Topic != "" && !slices.Contains(e.Tags, f.Topic) {
		return false
	}
	if f.By == unsigned && len(e.Authors) > 0 || f.By != "" && f.By != unsigned && !slices.Contains(e.Authors, f.By) {
		return false
	}
	switch f.For {
	case "":
	case "everybody":
		return len(e.Access) == 0
	default:
		return slices.Contains(e.Access, f.For)
	}
	return true
}

func (f filter) sort(rows []row) {
	switch f.Order {
	case "oldest":
		slices.Reverse(rows)
	case "title":
		slices.SortStableFunc(rows, func(a, b row) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	}
}

// choices fills in what the lists offer besides topics.
func (s *server) choices(ctx context.Context, f *filter) error {
	e := &editorPage{}
	if err := errors.Join(s.access(ctx, e), s.writers(ctx, e)); err != nil {
		return err
	}
	f.Writers = e.Writers
	if e.CanLimit {
		f.Everyone = append([]audience{{Key: "everybody", Name: "Everybody"}, {Key: content.AccessMembers, Name: "Members"}}, e.Labels...)
	}
	return nil
}

const maxBulk = 100

// amend saves a new version of a post with one thing different. problem says why
// it was left alone.
func (s *server) amend(ctx context.Context, sess session, id identity.ID, nonce string, edit func(*form) bool) (title, problem string, changed bool, err error) {
	asset, err := s.svc.Content.GetAsset(ctx, s.ws, id)
	if err != nil {
		return "", "", false, err
	}
	rev, err := s.head(ctx, id)
	if err != nil {
		return asset.Title, "", false, err
	}
	title = rev.Document.Metadata.Title
	if rev.Original.Format != content.FormatMarkdown || len(rev.Original.RawBytes) == 0 {
		return title, "was not written as Markdown, so open it and save it once", false, nil
	}
	f := formOf(rev, asset.Slug)
	if !edit(&f) {
		return title, "", false, nil
	}
	html, _, parsed, raw, err := preview(f, strings.ReplaceAll(string(rev.Original.RawBytes), "\r\n", "\n"))
	var res content.RevisionResult
	if err == nil {
		act, _ := actor(sess)
		res, err = s.svc.Content.CreateRevision(ctx, content.CreateRevisionCommand{WorkspaceID: s.ws, Actor: act,
			RequestID: "admin", IdempotencyKey: onceKey("bulk", nonce, rev.ID.String(), string(raw)), AssetID: id, BaseRevisionID: rev.ID,
			Document: parsed.Document, Message: "changed with others",
			Original: &content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: raw, Frontmatter: parsed.Frontmatter}})
	}
	if err != nil {
		if msg := explain(err); msg != "" {
			return title, strings.TrimSuffix(msg, "."), false, nil
		}
		return title, "", false, err
	}
	if res.Outcome == content.OutcomeConflictDetect {
		return title, "was changed by somebody at the same moment. Look under Conflicts", false, nil
	}
	return title, "", true, s.follow(ctx, sess, id, res.Revision.ID, f, string(html))
}

// resend queues the latest version for every place that has an older one. It
// never makes something public that is not, and leaves alone what needs a person.
func (s *server) resend(ctx context.Context, sess session, id identity.ID, nonce string) (title, problem string, sent bool, err error) {
	rev, err := s.head(ctx, id)
	if err != nil {
		return "", "", false, err
	}
	title = rev.Document.Metadata.Title
	if closed, err := s.closed(ctx, rev.Document); err != nil || closed {
		return title, "is for members, and accounts are off", false, err
	}
	targets, err := s.targets(ctx, id, rev.ID)
	if err != nil {
		return title, "", false, err
	}
	for _, t := range targets {
		if !t.Exists || !t.Behind {
			continue
		}
		if t.Status != publishing.StatusPublished && t.Status != publishing.StatusDraft {
			problem = "needs a look at " + t.Name
			continue
		}
		msg, _, err := s.queue(ctx, sess, nonce, t.Draft, id, rev.ID, t, false)
		if err != nil {
			return title, "", sent, err
		}
		if msg != "" {
			problem = t.Name + ": " + strings.TrimSuffix(msg, ".")
			continue
		}
		sent = true
	}
	return title, problem, sent, nil
}

// bulk does one thing to several posts.
func (s *server) bulk(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	say := func(status int, msg string) { s.showBoard(w, r, sess, status, msg) }
	chosen := r.PostForm["post"]
	if r.PostForm.Get("all") != "" {
		chosen = r.PostForm["listed"]
	}
	slices.Sort(chosen)
	chosen = slices.Compact(chosen)
	if len(chosen) == 0 {
		say(http.StatusUnprocessableEntity, "Nothing changed. Tick the posts first.")
		return
	}
	if len(chosen) > maxBulk {
		say(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing changed. At most %d posts at once.", maxBulk))
		return
	}
	var edit func(*form) bool
	done := "changed"
	topic := strings.Join(strings.Fields(strings.ReplaceAll(r.PostForm.Get("topic"), ",", " ")), " ")
	switch do := r.PostForm.Get("do"); do {
	case "add", "drop":
		if topic == "" {
			say(http.StatusUnprocessableEntity, "Nothing changed. Write a topic.")
			return
		}
		edit = func(f *form) bool { return retag(f, topic, do == "add") }
	case "access":
		var access []string
		switch v := r.PostForm.Get("access"); {
		case v == "everybody":
		case v == content.AccessMembers, strings.HasPrefix(v, content.AccessLabel) && v != content.AccessLabel:
			access = []string{v}
		default:
			say(http.StatusUnprocessableEntity, "Nothing changed. Choose who can read them.")
			return
		}
		edit = func(f *form) bool {
			same := slices.Equal(f.Access, access)
			f.Access = access
			return !same
		}
	case "author":
		var by []string
		if v := r.PostForm.Get("author"); v != "" {
			by = []string{v}
		}
		edit = func(f *form) bool {
			same := slices.Equal(f.Authors, by)
			f.Authors = by
			return !same
		}
	case "send":
		done = "sent"
	default:
		say(http.StatusUnprocessableEntity, "Nothing changed. Choose what to do.")
		return
	}
	n, already := 0, 0
	var problems []string
	for _, v := range chosen {
		id, err := identity.Parse(v)
		var title, problem string
		var ok bool
		if err == nil && edit != nil {
			title, problem, ok, err = s.amend(ctx, sess, id, r.PostForm.Get("nonce"), edit)
		} else if err == nil {
			title, problem, ok, err = s.resend(ctx, sess, id, r.PostForm.Get("nonce"))
		}
		if err != nil {
			s.log.Error("bulk change failed", "post", v, "err", err.Error())
			problem = "could not be changed"
		}
		switch {
		case problem != "":
			problems = append(problems, "“"+title+"” "+problem+".")
		case !ok:
			already++
		}
		if ok {
			n++
		}
	}
	msg := fmt.Sprintf("%s %s.", count(n, "post"), done)
	if n > 0 && edit != nil {
		msg += " Readers see it once you send the new versions."
	}
	if already > 0 {
		msg += fmt.Sprintf(" %s had nothing to change.", count(already, "post"))
	}
	status := http.StatusOK
	if len(problems) > 0 {
		status = http.StatusConflict
		msg += " " + strings.Join(problems, " ")
	}
	say(status, msg)
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// retag adds or drops one topic, whatever its capitals.
func retag(f *form, topic string, add bool) bool {
	var tags []string
	found := false
	for _, t := range strings.Split(f.Tags, ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if strings.EqualFold(t, topic) {
			found = true
			if !add {
				continue
			}
		}
		tags = append(tags, t)
	}
	if found == add {
		return false
	}
	if add {
		tags = append(tags, topic)
	}
	f.Tags = strings.Join(tags, ", ")
	return true
}

// taken says why a page cannot have this address; empty: it can.
func (s *server) taken(ctx context.Context, slug string) (string, error) {
	used := blog.Taken(slug)
	if !used && s.svc.Data.Pool != nil {
		v, err := s.svc.Data.SiteSettings(ctx, s.ws)
		if err != nil {
			return "", err
		}
		used = slices.ContainsFunc(v.Collections, func(c blog.Collection) bool { return c.Path == slug })
	}
	if used {
		return "The blog itself uses /" + slug + ". Choose another address for this page.", nil
	}
	return "", nil
}
