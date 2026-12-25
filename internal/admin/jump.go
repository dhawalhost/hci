package admin

import (
	"encoding/json"
	"net/http"

	"github.com/dhawalhost/hci/internal/staff"
)

// place is somewhere the command palette can go.
type place struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Kind  string `json:"kind,omitempty"`  // Draft, Page...; empty: a page of the editor
	Words string `json:"words,omitempty"` // other words that find it
	Out   bool   `json:"out,omitempty"`   // outside the editor
}

// places lists the pages this person may open. The role of each comes from needed.
func (s *server) places(role staff.Role) []place {
	data := s.svc.Data.Pool != nil
	var out []place
	for _, p := range []struct {
		name, url, words string
		on               bool
	}{
		{"New post", "/new", "write create", true},
		{"New page", "/new?type=page", "write create", role >= staff.Editor},
		{"Posts", "/", "home board list", true},
		{"Drafts", "/?show=drafts", "unfinished unpublished", true},
		{"Scheduled posts", "/?show=scheduled", "calendar later", data},
		{"Readers", "/readers", "visits analytics statistics figures", data},
		{"Subscribers", "/subscribers", "people email members labels", s.svc.Newsletter != nil},
		{"Newsletters", "/newsletters", "email design", s.svc.Newsletter != nil},
		{"Automations", "/automations", "welcome email", s.svc.Newsletter != nil},
		{"Reader accounts", "/accounts", "members sign in", s.svc.Newsletter != nil},
		{"Approvals", "/approvals", "requests", true},
		{"Conflicts", "/conflicts", "merge", true},
		{"Comments", "/comments", "moderate", data},
		{"Social web", "/social", "activitypub mastodon followers notes", s.svc.Social != nil},
		{"Recommended sites", "/sites", "links blogroll", data},
		{"Appearance", "/appearance", "theme design colours menu logo redirects announcement settings effects snow christmas", data},
		{"Collections", "/collections", "home page lists settings", data},
		{"Podcast", "/podcast", "audio episodes settings", data},
		{"Language", "/language", "words translate settings", data},
		{"Snippets", "/snippets", "reuse", data},
		{"Files", "/files", "audio video downloads uploads", s.svc.Files != nil},
		{"Pictures", "/pictures", "images uploads media", s.svc.Media != nil && data},
		{"Activity", "/activity", "publishing history", true},
		{"What people did", "/log", "activity log audit", data},
		{"Sources", "/sources", "git repository markdown files", true},
		{"Import and export", "/transfer", "backup ghost wordpress medium substack", data},
		{"Connections", "/connections", "dev.to hashnode ghost wordpress keys", true},
		{"Plugins", "/plugins", "extend", s.svc.Plugins != nil},
		{"AI apps", "/assistants", "assistants claude grok gemini chatgpt mcp connector", data},
		{"Developers", "/developers", "api keys webhooks", data},
		{"Team", "/team", "people roles invite", data},
		{"Your profile", "/me", "name picture alerts account", data},
	} {
		pattern := "GET " + p.url
		switch p.url {
		case "/new?type=page":
			pattern = "GET /new"
		case "/", "/?show=drafts", "/?show=scheduled":
			pattern = "GET /{$}"
		}
		if p.on && role >= needs(pattern) {
			out = append(out, place{Name: p.name, URL: p.url, Words: p.words})
		}
	}
	if s.svc.BlogURL != "" {
		out = append(out, place{Name: "View blog", URL: s.svc.BlogURL, Words: "site open", Out: true})
	}
	return out
}

// jumps answers the command palette: the pages, and the posts on the board.
func (s *server) jumps(w http.ResponseWriter, r *http.Request, sess session) {
	posts, err := s.svc.Posts.Entries(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	found := []place{}
	for _, e := range posts {
		if !mine(sess.Who, e.Authors) {
			continue
		}
		kind := "Post"
		if e.Page {
			kind = "Page"
		}
		if !published(e) {
			kind = "Draft"
		}
		p := place{Name: e.Title, URL: "/posts/" + e.ID.String(), Kind: kind, Words: e.Slug}
		for _, t := range e.Tags {
			p.Words += " " + t
		}
		found = append(found, p)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"places": s.places(sess.Who.Role), "posts": found})
}
