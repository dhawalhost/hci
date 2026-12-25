package admin

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/social"
)

// bridge is the account that copies whoever it is followed by to Bluesky. It
// belongs to Bridgy Fed, a free service by other people.
const bridge = "@bsky.brid.gy@bsky.brid.gy"

func (s *server) socialRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /sites", s.signedIn(s.sites))
	mux.HandleFunc("POST /sites", s.signedIn(s.saveSites))
	if s.svc.Social == nil {
		return
	}
	mux.HandleFunc("GET /social", s.signedIn(s.showSocial))
	mux.HandleFunc("GET /social/{part}", s.signedIn(s.showSocial))
	mux.HandleFunc("POST /social/setup", s.signedIn(s.saveSocial))
	mux.HandleFunc("POST /social/servers", s.signedIn(s.blockServer))
	mux.HandleFunc("POST /social/notes", s.signedIn(s.writeNote))
	mux.HandleFunc("POST /social/notes/{id}/remove", s.signedIn(s.removeNote))
	mux.HandleFunc("POST /social/items/{id}", s.signedIn(s.socialItem))
	mux.HandleFunc("POST /social/people", s.signedIn(s.findPerson))
	mux.HandleFunc("POST /social/people/{id}", s.signedIn(s.socialPerson))
}

type socialPage struct {
	Part    string // reader, notices, notes, people or setup
	Account social.Account
	Handle  string // in full
	Suggest string // a name, before there is one
	Items   []social.Item
	Notices []social.Notice
	Older   string

	Followers, Following, Blocked []social.Person
	Found                         *social.Person
	Servers                       []string
	Bridge                        *social.Person
	HasIcon                       bool
	Typed                         string // a note handed back
	Asked                         string // who was looked for
	Max                           int

	Sites []blog.Recommended
}

// HTML is safe: it was cleaned, or written by us, before it was stored.
func (socialPage) HTML(i social.Item) template.HTML { return template.HTML(i.HTML) } // #nosec G203 -- see social.clean

var socialSaid = map[string]string{
	"note": "Sent to your followers.", "reply": "Answer sent.", "removed": "Deleted here. Other servers were asked to delete it too.", "saved": "Saved.",
	"like": "Liked.", "unlike": "No longer liked.", "boost": "Shared with your followers.", "unboost": "No longer shared.",
	"follow": "Asked to follow. It counts once their server says yes.", "unfollow": "You no longer follow them.", "block": "Blocked.", "unblock": "No longer blocked.",
}

func (s *server) showSocial(w http.ResponseWriter, r *http.Request, sess session) {
	part := r.PathValue("part")
	if part == "" {
		part = "reader"
	}
	s.social(w, r, sess, http.StatusOK, told(r, socialSaid), &socialPage{Part: part})
}

// social shows a page of the section. p may hold what somebody typed.
func (s *server) social(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, p *socialPage) {
	ctx, svc := r.Context(), s.svc.Social
	var err error
	if p.Account, err = svc.Account(ctx); err != nil {
		s.fail(w, r, sess, err, p.Typed)
		return
	}
	p.Handle, p.Max = "@"+p.Account.Handle+"@"+social.Host(svc.Base), social.MaxNote
	if !p.Account.On {
		p.Part = "setup"
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	at := time.Time{}
	if before > 0 {
		at = time.UnixMicro(before)
	}
	switch p.Part {
	case "reader":
		p.Items, err = svc.Feed(ctx, at)
	case "notes":
		p.Items, err = svc.Notes(ctx, at)
	case "notices":
		p.Notices, err = svc.Notices(ctx, before)
		if n := len(p.Notices); n > 0 {
			if n == social.Page {
				p.Older = strconv.FormatInt(p.Notices[n-1].ID, 10)
			}
			if err == nil && before == 0 {
				err = svc.Seen(ctx, p.Notices[0].ID)
			}
		}
	case "people":
		var all []social.Person
		if all, err = svc.People(ctx); err == nil {
			for _, one := range all {
				if one.Blocked {
					p.Blocked = append(p.Blocked, one)
					continue
				}
				if one.Follower {
					p.Followers = append(p.Followers, one)
				}
				if one.Followed != "" {
					p.Following = append(p.Following, one)
				}
			}
		}
	case "setup":
		var v blog.Settings
		v, err = s.svc.Data.SiteSettings(ctx, s.ws)
		p.HasIcon = v.Icon != ""
		if err == nil {
			p.Servers, err = svc.BlockedServers(ctx)
		}
		if err == nil {
			var all []social.Person
			all, err = svc.People(ctx)
			for _, one := range all {
				if "@"+one.Handle == bridge {
					p.Bridge = &one
				}
			}
		}
		p.Suggest = suggest(s.svc.BlogTitle)
	default:
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such page.", "")
		return
	}
	if err != nil {
		s.fail(w, r, sess, err, p.Typed)
		return
	}
	if n := len(p.Items); n == social.Page {
		p.Older = strconv.FormatInt(p.Items[n-1].At.UnixMicro(), 10)
	}
	s.render(w, status, "social", page{Title: "Social web", Email: sess.Email, CSRF: sess.CSRF, Section: "social", Message: msg, Social: p})
}

// suggest makes a name out of the blog's title.
func suggest(title string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(title))
	if name = name[:min(len(name), 30)]; !social.ValidHandle(name) {
		return "blog"
	}
	return name
}

// socialErr words a problem for the person at the desk. Ones of our own making are logged.
func (s *server) socialErr(err error) string {
	switch {
	case errors.Is(err, social.ErrNobody):
		s.log.Info("social account not found", "err", err.Error())
		return "No account was found there. Check the spelling. Their server may also be down."
	case errors.Is(err, social.ErrOff):
		return "The account is off."
	}
	msg := err.Error()
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}

func (s *server) saveSocial(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(r.PostForm.Get("handle")), "@"))
	switch r.PostForm.Get("do") {
	case "bridge":
		p, err := s.svc.Social.Find(ctx, bridge)
		if err == nil && p.Blocked {
			err = s.svc.Social.Unblock(ctx, p.ID)
		}
		if err == nil {
			err = s.svc.Social.Follow(ctx, p.ID)
		}
		if err != nil {
			s.social(w, r, sess, http.StatusUnprocessableEntity, s.socialErr(err), &socialPage{Part: "setup"})
			return
		}
	default:
		if _, err := s.svc.Social.Save(ctx, handle, strings.TrimSpace(r.PostForm.Get("about")), r.PostForm.Get("on") == "1"); err != nil {
			s.social(w, r, sess, http.StatusUnprocessableEntity, s.socialErr(err), &socialPage{Part: "setup"})
			return
		}
		s.socialChanged(ctx)
	}
	s.wake()
	http.Redirect(w, r, "/social/setup?did=saved", http.StatusSeeOther)
}

// socialChanged tells followers how the account looks now.
func (s *server) socialChanged(ctx context.Context) {
	if s.svc.Social == nil {
		return
	}
	v, err := s.svc.Data.SiteSettings(ctx, s.ws)
	if err == nil {
		whole := func(at string) string {
			if strings.HasPrefix(at, "/") {
				return s.svc.Social.Base + at
			}
			return at
		}
		err = s.svc.Social.Changed(ctx, s.svc.BlogTitle, whole(v.Icon), whole(v.SocialImage))
	}
	if err != nil {
		s.log.Warn("followers not told of the new look", "err", err.Error())
	}
}

func (s *server) blockServer(w http.ResponseWriter, r *http.Request, sess session) {
	host := r.PostForm.Get("server")
	if err := s.svc.Social.BlockServer(r.Context(), host, r.PostForm.Get("do") != "unblock"); err != nil {
		s.social(w, r, sess, http.StatusUnprocessableEntity, s.socialErr(err), &socialPage{Part: "setup"})
		return
	}
	http.Redirect(w, r, "/social/setup?did=saved", http.StatusSeeOther)
}

func (s *server) writeNote(w http.ResponseWriter, r *http.Request, sess session) {
	typed := r.PostForm.Get("note")
	if err := s.svc.Social.Write(r.Context(), typed, 0); err != nil {
		s.social(w, r, sess, http.StatusUnprocessableEntity, s.socialErr(err), &socialPage{Part: "notes", Typed: typed})
		return
	}
	s.wake()
	http.Redirect(w, r, "/social/notes?did=note", http.StatusSeeOther)
}

func number(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (s *server) removeNote(w http.ResponseWriter, r *http.Request, sess session) {
	if err := s.svc.Social.RemoveNote(r.Context(), number(r)); err != nil {
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Not deleted", s.socialErr(err), "")
		return
	}
	s.wake()
	http.Redirect(w, r, "/social/notes?did=removed", http.StatusSeeOther)
}

// socialItem answers, likes or shares what somebody wrote.
func (s *server) socialItem(w http.ResponseWriter, r *http.Request, sess session) {
	ctx, id, svc := r.Context(), number(r), s.svc.Social
	do, typed := r.PostForm.Get("do"), r.PostForm.Get("reply")
	var err error
	switch do {
	case "like", "unlike":
		err = svc.Like(ctx, id, do == "like")
	case "boost", "unboost":
		err = svc.Boost(ctx, id, do == "boost")
	case "reply":
		err = svc.Write(ctx, typed, id)
	default:
		err = errors.New("choose what to do")
	}
	if err != nil {
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Not done", s.socialErr(err), typed)
		return
	}
	s.wake()
	part := "/social"
	if r.PostForm.Get("from") == "notices" {
		part = "/social/notices"
	}
	http.Redirect(w, r, part+"?did="+do+"#item-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (s *server) findPerson(w http.ResponseWriter, r *http.Request, sess session) {
	asked := r.PostForm.Get("who")
	p, err := s.svc.Social.Find(r.Context(), asked)
	if err != nil {
		s.social(w, r, sess, http.StatusUnprocessableEntity, s.socialErr(err), &socialPage{Part: "people", Asked: asked})
		return
	}
	s.social(w, r, sess, http.StatusOK, "", &socialPage{Part: "people", Found: &p, Asked: asked})
}

func (s *server) socialPerson(w http.ResponseWriter, r *http.Request, sess session) {
	ctx, id, svc := r.Context(), number(r), s.svc.Social
	do := r.PostForm.Get("do")
	fn := map[string]func(context.Context, int64) error{"follow": svc.Follow, "unfollow": svc.Unfollow, "block": svc.Block, "unblock": svc.Unblock}[do]
	if fn == nil {
		s.message(w, r, http.StatusBadRequest, sess, "Not done", "Choose what to do.", "")
		return
	}
	if err := fn(ctx, id); err != nil {
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Not done", s.socialErr(err), "")
		return
	}
	about(w, do)
	s.wake()
	back := "/social/people"
	if r.PostForm.Get("from") == "setup" {
		back = "/social/setup"
	}
	http.Redirect(w, r, back+"?"+url.Values{"did": {do}}.Encode(), http.StatusSeeOther)
}

func (s *server) sites(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.SiteSettings(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.showSites(w, sess, http.StatusOK, told(r, map[string]string{"saved": "Saved. The blog changes within a minute."}), v.Sites)
}

func (s *server) showSites(w http.ResponseWriter, sess session, status int, msg string, list []blog.Recommended) {
	list = append(append([]blog.Recommended{}, list...), make([]blog.Recommended, 2)...) // empty rows to fill in
	s.render(w, status, "sites", page{Title: "Recommended sites", Email: sess.Email, CSRF: sess.CSRF, Section: "sites", Message: msg, Social: &socialPage{Sites: list}})
}

func (s *server) saveSites(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.SiteSettings(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	names, urls, whys := r.PostForm["name"], r.PostForm["url"], r.PostForm["why"]
	v.Sites = nil
	for i := range min(len(names), len(urls), len(whys)) {
		one := blog.Recommended{Name: strings.Join(strings.Fields(names[i]), " "), URL: strings.TrimSpace(urls[i]), Why: strings.Join(strings.Fields(whys[i]), " ")}
		if one != (blog.Recommended{}) {
			v.Sites = append(v.Sites, one)
		}
	}
	if err := v.Check(); err != nil {
		s.showSites(w, sess, http.StatusUnprocessableEntity, "Not saved: "+err.Error()+".", v.Sites)
		return
	}
	if err := s.svc.Data.SetSiteSettings(r.Context(), s.ws, v); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/sites?did=saved", http.StatusSeeOther)
}
