package admin

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
)

// Setting reads one of the owner's choices the blog acts on; empty: never made.
func (q Queries) Setting(ctx context.Context, ws identity.ID, name string) (v string, err error) {
	err = q.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, ws.String(), name).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return v, err
}

func (q Queries) Set(ctx context.Context, ws identity.ID, name, value string) error {
	_, err := q.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws.String(), name, value)
	return err
}

// Limited counts the live posts that are not for everybody.
func (q Queries) Limited(ctx context.Context, ws identity.ID) (n int, err error) {
	err = q.Pool.QueryRow(ctx, `SELECT count(*) FROM owned_blog_members m JOIN owned_blog_posts p ON p.workspace_id=m.workspace_id AND p.id=m.post_id
		WHERE m.workspace_id=$1 AND m.access<>'{}' AND p.removed_at IS NULL`, ws.String()).Scan(&n)
	return n, err
}

func (s *server) accountsOn(ctx context.Context) (bool, error) {
	if s.svc.Data.Pool == nil || s.svc.Newsletter == nil {
		return false, nil
	}
	v, err := s.svc.Data.Setting(ctx, s.ws, blog.AccountsSetting)
	return v == "on", err
}

// audience is one choice of who something is for.
type audience struct {
	Key, Name string
	On        bool
}

// audiences lists the choices: visitors where that makes sense, members, and
// each label. chosen stays in the list even if its label is gone.
func (s *server) audiences(ctx context.Context, first []audience, chosen ...string) ([]audience, error) {
	out := append(slices.Clone(first), audience{Key: content.AccessMembers, Name: "Members"})
	if s.svc.Newsletter != nil {
		labels, err := s.letters().Labels(ctx, s.ws.String())
		if err != nil {
			return nil, err
		}
		for _, l := range labels {
			out = append(out, audience{Key: content.AccessLabel + l.Name, Name: "Members with the label " + l.Name})
		}
	}
	for _, c := range chosen {
		i := slices.IndexFunc(out, func(a audience) bool { return strings.EqualFold(a.Key, c) })
		if i < 0 {
			out = append(out, audience{Key: c, Name: "Members with the label " + strings.TrimPrefix(c, content.AccessLabel) + " (no such label now)"})
			i = len(out) - 1
		}
		out[i].On = true
	}
	return out, nil
}

type accountsPage struct {
	On             bool
	Count, Limited int
	Fields         []newsletter.Field
}

func (s *server) memberRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /accounts", s.signedIn(s.accounts))
	mux.HandleFunc("POST /accounts", s.signedIn(s.switchAccounts))
	mux.HandleFunc("POST /accounts/fields", s.signedIn(s.saveField))
	mux.HandleFunc("POST /subscribers/{id}/look", s.signedIn(s.lookAs))
	mux.HandleFunc("POST /posts/{id}/gift", s.signedIn(s.makeGift))
	mux.HandleFunc("POST /posts/{id}/ungift", s.signedIn(s.stopGift))
}

func (s *server) accounts(w http.ResponseWriter, r *http.Request, sess session) {
	ctx, ws := r.Context(), s.ws.String()
	a := &accountsPage{}
	var err1, err2, err3, err4 error
	a.On, err1 = s.accountsOn(ctx)
	a.Count, err2 = s.letters().Accounts(ctx, ws)
	a.Limited, err3 = s.svc.Data.Limited(ctx, s.ws)
	a.Fields, err4 = s.letters().Fields(ctx, ws, 0)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	p := s.mailPage("Accounts", "accounts", sess, told(r, map[string]string{"on": "Readers can sign in now.", "off": "Nobody can sign in now.", "saved": "Saved.", "deleted": "Deleted."}))
	p.Accounts = a
	s.render(w, http.StatusOK, "accounts", p)
}

func (s *server) switchAccounts(w http.ResponseWriter, r *http.Request, sess session) {
	v := "off"
	if r.PostForm.Get("on") == "1" {
		v = "on"
	}
	s.done(w, r, sess, s.svc.Data.Set(r.Context(), s.ws, blog.AccountsSetting, v), "/accounts?did="+v)
}

func (s *server) saveField(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	if r.PostForm.Get("do") == "delete" {
		s.done(w, r, sess, s.letters().RemoveField(r.Context(), s.ws.String(), id), "/accounts?did=deleted")
		return
	}
	s.done(w, r, sess, s.letters().SaveField(r.Context(), s.ws.String(),
		newsletter.Field{ID: id, Name: r.PostForm.Get("name"), Kind: r.PostForm.Get("kind"), Asked: r.PostForm.Get("asked") != ""}), "/accounts?did=saved")
}

// lookAs shows a link to the blog as one subscriber sees it.
func (s *server) lookAs(w http.ResponseWriter, r *http.Request, sess session) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	on, err := s.accountsOn(r.Context())
	if err == nil && !on {
		s.message(w, r, http.StatusConflict, sess, "Accounts are off", "Turn on accounts under Subscribers, Accounts. Then you can see the blog as a member.", "")
		return
	}
	token := ""
	if err == nil {
		token, err = s.letters().ViewAs(r.Context(), s.ws.String(), id)
	}
	if err != nil {
		s.done(w, r, sess, err, "")
		return
	}
	s.showPerson(w, r, sess, id, s.mailSite().Base+"/sign-in/link?token="+token)
}

// giftFor finds the live blog post a gift link is for, or answers.
func (s *server) giftFor(w http.ResponseWriter, r *http.Request, sess session) (post, title string, e *editorPage) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return "", "", nil
	}
	asset, _, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return "", "", nil
	}
	for _, t := range e.Targets {
		if t.Post != "" {
			return t.Post, asset.Title, e
		}
	}
	s.show(w, sess, http.StatusConflict, asset.Title, "Publish the post on your blog first.", e)
	return "", "", nil
}

func (s *server) makeGift(w http.ResponseWriter, r *http.Request, sess session) {
	post, title, e := s.giftFor(w, r, sess)
	if e == nil || post == "" {
		return
	}
	token, err := s.letters().MakeGift(r.Context(), s.ws.String(), post)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	e.GiftURL, e.Gift = s.mailSite().Base+"/gift/"+token, &newsletter.Gift{}
	s.show(w, sess, http.StatusOK, title, "The gift link is ready. Copy it now: it is not shown again.", e)
}

func (s *server) stopGift(w http.ResponseWriter, r *http.Request, sess session) {
	post, _, e := s.giftFor(w, r, sess)
	if e == nil || post == "" {
		return
	}
	s.done(w, r, sess, s.letters().StopGift(r.Context(), s.ws.String(), post), "/posts/"+r.PathValue("id")+"?ungifted=1")
}

// CanGift reports whether a gift link would be of use.
func (e *editorPage) CanGift() bool {
	return len(e.Form.Access) > 0 && slices.ContainsFunc(e.Targets, func(t target) bool { return t.Post != "" })
}

// access fills in who the editor offers as readers of a post.
func (s *server) access(ctx context.Context, e *editorPage) error {
	if s.svc.Data.Pool == nil || s.svc.Newsletter == nil && len(e.Form.Access) == 0 {
		return nil
	}
	chosen := slices.DeleteFunc(slices.Clone(e.Form.Access), func(k string) bool { return k == content.AccessLabel })
	all, err := s.audiences(ctx, nil, chosen...)
	if err != nil {
		return err
	}
	e.Labels = all[1:]
	for i := range e.Labels {
		e.Labels[i].Name = strings.TrimPrefix(e.Labels[i].Name, "Members with the label ")
	}
	e.CanLimit = true
	if e.AccountsOn, err = s.accountsOn(ctx); err != nil {
		return err
	}
	for _, t := range e.Targets {
		if t.Post != "" && e.Gift == nil && s.svc.Newsletter != nil {
			if e.Gift, err = s.letters().Gift(ctx, s.ws.String(), t.Post); err != nil {
				return err
			}
		}
	}
	return nil
}

// lookAs shows the preview as one kind of reader gets it. The writer's own view
// has every part, with a note of who it is for.
func (e *editorPage) lookAs(doc content.CanonicalDocument, as string) {
	if !doc.ForSome() {
		return
	}
	e.Views = []audience{{Name: "You, with every part"}, {Key: blog.AudienceVisitors, Name: "Somebody not signed in"}, {Key: content.AccessMembers, Name: "A member"}}
	for _, l := range e.Labels {
		e.Views = append(e.Views, audience{Key: l.Key, Name: "A member with the label " + l.Name})
	}
	for i, v := range e.Views {
		if v.Key != as {
			continue
		}
		e.Views[i].On, e.As = true, as
		var keys []string
		switch as {
		case "":
			return
		case blog.AudienceVisitors:
		case content.AccessMembers:
			keys = []string{content.AccessMembers}
		default:
			keys = []string{content.AccessMembers, as}
		}
		e.Preview = template.HTML(ownedblog.RenderAs(doc, keys)) // #nosec G203 -- the renderer escapes, as in preview
		if !ownedblog.Opens(doc.Metadata.Access, keys) {
			e.Warnings = append(e.Warnings, "This reader stops here. The blog says how to read on.")
		}
	}
}

const accountsFirst = "This post is not for everybody, but readers cannot sign in yet. Turn on accounts under Subscribers, Accounts. Then publish."

// closed reports that nobody could read all of this post.
func (s *server) closed(ctx context.Context, doc content.CanonicalDocument) (bool, error) {
	if len(doc.Metadata.Access) == 0 {
		return false, nil
	}
	on, err := s.accountsOn(ctx)
	return !on, err
}
