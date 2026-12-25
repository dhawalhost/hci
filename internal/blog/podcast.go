package blog

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
)

// Podcast turns the posts with sound into episodes. Podcast programs read one
// feed for everybody, and members get an address of their own that also has the
// episodes for members.
type Podcast struct {
	On       bool   `json:"on,omitempty"`
	Title    string `json:"title,omitempty"`
	About    string `json:"about,omitempty"`
	Cover    string `json:"cover,omitempty"`
	Category string `json:"category,omitempty"` // one of PodcastCategories
	Topic    string `json:"topic,omitempty"`    // only posts on it; empty: every post with sound
	Explicit bool   `json:"explicit,omitempty"`
}

// PodcastCategories are the main ones of Apple's list, which the others follow.
var PodcastCategories = []string{"Arts", "Business", "Comedy", "Education", "Fiction", "Government", "Health & Fitness", "History", "Kids & Family", "Leisure",
	"Music", "News", "Religion & Spirituality", "Science", "Society & Culture", "Sports", "Technology", "True Crime", "TV & Film"}

func (p Podcast) check() error {
	if !p.On {
		return nil
	}
	if p.Title == "" || utf8.RuneCountInString(p.Title) > 150 || p.About == "" || utf8.RuneCountInString(p.About) > 2000 {
		return errors.New("a podcast needs a title of up to 150 characters, and a text about it of up to 2,000")
	}
	if !pictureRe.MatchString(p.Cover) {
		return errors.New("a podcast needs a square picture. Podcast programs refuse one without")
	}
	if !slices.Contains(PodcastCategories, p.Category) {
		return errors.New("choose a category for the podcast from the list")
	}
	return nil
}

type podcastStore interface {
	// PodcastKey gives a signed-in reader a new address; key is a hash.
	PodcastKey(ctx context.Context, session, key string) (bool, error)
	// PodcastPosts gives the posts for members that the address opens, by id.
	PodcastPosts(ctx context.Context, key string) (map[string]string, error)
	FileSizes(ctx context.Context, ids []string) (map[string]int64, error)
}

func (s PostgresStore) PodcastKey(ctx context.Context, session, key string) (bool, error) {
	return s.yes(ctx, `SELECT blog_podcast_key($1,$2,$3)`, session, key)
}

func (s PostgresStore) PodcastPosts(ctx context.Context, key string) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT post, html, keys FROM blog_podcast($1,$2)`, s.WorkspaceID, key)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var post, body string
	var keys []string
	_, err = pgx.ForEachRow(rows, []any{&post, &body, &keys}, func() error {
		out[post] = ownedblog.Resolve(body, keys)
		return nil
	})
	if err == nil && len(out) == 0 {
		err = ErrNotFound
	}
	return out, err
}

func (s PostgresStore) FileSizes(ctx context.Context, ids []string) (map[string]int64, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, size FROM files WHERE workspace_id=$1 AND id = ANY($2)`, s.WorkspaceID, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	var id string
	var size int64
	_, err = pgx.ForEachRow(rows, []any{&id, &size}, func() error { out[id] = size; return nil })
	return out, err
}

var (
	soundRe = regexp.MustCompile(`<audio [^>]*\bsrc="([^"]+)"`)
	sounds  = map[string]string{".mp3": "audio/mpeg", ".m4a": "audio/x-m4a", ".aac": "audio/aac", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac"}
)

// sound is the first recording in a post.
func sound(body string) string {
	if m := soundRe.FindStringSubmatch(body); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}

func fileID(at string) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(at, "/files/"), "/")
	return id
}

type rssItem struct {
	Title     string `xml:"title"`
	Link      string `xml:"link"`
	GUID      rssID  `xml:"guid"`
	Date      string `xml:"pubDate"`
	About     string `xml:"description"`
	Enclosure struct {
		URL    string `xml:"url,attr"`
		Length int64  `xml:"length,attr"`
		Type   string `xml:"type,attr"`
	} `xml:"enclosure"`
	Image *hrefOnly `xml:"itunes:image,omitempty"`
}

type rssID struct {
	Permalink bool   `xml:"isPermaLink,attr"`
	ID        string `xml:",chardata"`
}

type hrefOnly struct {
	Href string `xml:"href,attr"`
}

type rssFeed struct {
	XMLName xml.Name `xml:"rss"`
	Version string   `xml:"version,attr"`
	Itunes  string   `xml:"xmlns:itunes,attr"`
	Atom    string   `xml:"xmlns:atom,attr"`
	Channel struct {
		Title    string   `xml:"title"`
		Link     string   `xml:"link"`
		Self     atomLink `xml:"atom:link"`
		About    string   `xml:"description"`
		Language string   `xml:"language"`
		Author   string   `xml:"itunes:author"`
		Image    hrefOnly `xml:"itunes:image"`
		Category struct {
			Text string `xml:"text,attr"`
		} `xml:"itunes:category"`
		Explicit string    `xml:"itunes:explicit"`
		Block    string    `xml:"itunes:block,omitempty"` // "Yes" keeps it out of directories
		Items    []rssItem `xml:"item"`
	} `xml:"channel"`
}

func (s *server) podcast(w http.ResponseWriter, r *http.Request) {
	s.writePodcast(w, r, "/podcast.xml", nil)
}

func (s *server) ownPodcast(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(podcastStore)
	key, isFeed := strings.CutSuffix(r.PathValue("key"), ".xml")
	if !ok || !isFeed || len(key) > 200 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	more, err := store.PodcastPosts(r.Context(), HashSecret(key))
	if err != nil {
		s.gone(w, r, err)
		return
	}
	s.writePodcast(w, r, r.URL.Path, more)
}

// writePodcast lists the episodes. more has the posts for members this address opens; nil: the feed for everybody.
func (s *server) writePodcast(w http.ResponseWriter, r *http.Request, self string, more map[string]string) {
	ctx := r.Context()
	v := s.settings(ctx).Podcast
	if !v.On {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	posts, err := s.store.List(ctx, listLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := rssFeed{Version: "2.0", Itunes: "http://www.itunes.com/dtds/podcast-1.0.dtd", Atom: "http://www.w3.org/2005/Atom"}
	c := &f.Channel
	c.Title, c.Link, c.About, c.Author, c.Language = v.Title, s.site.BaseURL+"/", v.About, s.site.Author, s.words(ctx).Tag()
	c.Self, c.Image.Href, c.Category.Text, c.Explicit = atomLink{Href: s.site.BaseURL + self, Rel: "self"}, s.absolute(v.Cover), v.Category, fmt.Sprint(v.Explicit)
	if more != nil {
		c.Block = "Yes"
	}
	var ids []string
	for _, p := range posts {
		if all, ok := more[p.ID]; ok {
			p.HTML = all
		}
		at := sound(p.HTML)
		kind := sounds[strings.ToLower(path.Ext(at))]
		if at == "" || kind == "" || v.Topic != "" && !slices.Contains(labels(p.Tags), v.Topic) {
			continue
		}
		about := p.Description
		if about == "" {
			about = p.Title
		}
		one := rssItem{Title: p.Title, Link: s.at(p), GUID: rssID{ID: p.ID}, Date: p.Published.UTC().Format(time.RFC1123Z), About: about}
		one.Enclosure.URL, one.Enclosure.Type = s.absolute(at), kind
		if p.Cover != "" {
			one.Image = &hrefOnly{s.absolute(p.Cover)}
		}
		c.Items = append(c.Items, one)
		ids = append(ids, fileID(at))
	}
	if store, ok := s.store.(podcastStore); ok && len(ids) > 0 {
		sizes, err := store.FileSizes(ctx, ids)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for i := range c.Items {
			c.Items[i].Enclosure.Length = sizes[ids[i]]
		}
	}
	writeXML(w, "application/rss+xml; charset=utf-8", f)
}

// makePodcast gives a member an address of their own, once.
func (s *server) makePodcast(w http.ResponseWriter, r *http.Request) {
	store, who := s.member(w, r)
	if who == nil {
		return
	}
	p, ok := s.store.(podcastStore)
	if !ok || !s.settings(r.Context()).Podcast.On {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	key := newSecret()
	made, err := p.PodcastKey(r.Context(), s.session(r), HashSecret(key))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !made {
		http.Redirect(w, r, "/sign-in?back=/account", http.StatusSeeOther)
		return
	}
	s.showAccount(w, r, store, who, http.StatusOK, accountPage{PodcastURL: s.site.BaseURL + "/podcast/" + key + ".xml",
		Said: "Your podcast address is ready. It is shown only now, and an older one has stopped."})
}
