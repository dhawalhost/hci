// Package importer reads the export files of other blogs.
package importer

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Post is one post or page from another blog, with its text as Markdown.
type Post struct {
	ID                             string // the other blog's own id: importing twice makes one post
	Title, Slug, Description, Body string
	SearchTitle, SearchDescription string
	Cover, Canonical               string
	Tags                           []string
	Date                           time.Time // zero: it was a draft
	Page                           bool
	OldPath                        string // where it lived, such as /2024/05/hello/
}

// Export is what was found in a file.
type Export struct {
	From  string // "Ghost", "WordPress", "Medium" or "Substack"
	Posts []Post
}

// ErrUnknown means the file is not an export this package reads.
var ErrUnknown = errors.New("that is not an export from Ghost, WordPress, Medium or Substack")

var errTooBig = errors.New("the files inside are too large to read together")

const (
	maxPosts    = 5000
	maxUnpacked = 64 << 20
)

// Read works out which blog made the file from what is in it. site is the old
// blog's address, used for pictures and links written without one.
func Read(data []byte, site string) (Export, error) {
	site = strings.TrimRight(strings.TrimSpace(site), "/")
	head := bytes.TrimSpace(bytes.TrimPrefix(data[:min(len(data), 4096)], []byte("\xef\xbb\xbf")))
	var e Export
	var err error
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		e, err = readZip(data)
	case bytes.HasPrefix(head, []byte("{")):
		e, err = readGhost(data, site)
	case bytes.HasPrefix(head, []byte("<")) && bytes.Contains(head, []byte("wordpress")):
		e, err = readWordPress(data)
	default:
		return e, ErrUnknown
	}
	if err != nil {
		return e, err
	}
	if len(e.Posts) == 0 {
		return e, errors.New("there are no posts in that file")
	}
	if len(e.Posts) > maxPosts {
		return e, errors.New("that is more posts than can be read at once")
	}
	return e, nil
}

// ---- Ghost ----------------------------------------------------------------

func readGhost(data []byte, site string) (Export, error) {
	type body struct {
		Posts []struct {
			ID              string  `json:"id"`
			Title           string  `json:"title"`
			Slug            string  `json:"slug"`
			HTML            string  `json:"html"`
			Type            string  `json:"type"`
			Status          string  `json:"status"`
			Excerpt         string  `json:"custom_excerpt"`
			FeatureImage    string  `json:"feature_image"`
			Canonical       string  `json:"canonical_url"`
			MetaTitle       string  `json:"meta_title"`
			MetaDescription string  `json:"meta_description"`
			PublishedAt     *string `json:"published_at"`
			Featured        flag    `json:"featured"`
		} `json:"posts"`
		Meta []struct {
			PostID          string `json:"post_id"`
			MetaTitle       string `json:"meta_title"`
			MetaDescription string `json:"meta_description"`
		} `json:"posts_meta"`
		Tags []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"tags"`
		PostTags []struct {
			PostID string `json:"post_id"`
			TagID  string `json:"tag_id"`
			Order  int    `json:"sort_order"`
		} `json:"posts_tags"`
	}
	var file struct {
		DB []struct {
			Data body `json:"data"`
		} `json:"db"`
	}
	e := Export{From: "Ghost"}
	if err := json.Unmarshal(data, &file); err != nil || len(file.DB) == 0 {
		return e, ErrUnknown
	}
	d := file.DB[0].Data
	names, tags := map[string]string{}, map[string][]string{}
	for _, t := range d.Tags {
		names[t.ID] = t.Name
	}
	slices.SortStableFunc(d.PostTags, func(a, b struct {
		PostID string `json:"post_id"`
		TagID  string `json:"tag_id"`
		Order  int    `json:"sort_order"`
	}) int {
		return cmp.Compare(a.Order, b.Order)
	})
	for _, t := range d.PostTags {
		// Names starting with # are Ghost's private tags.
		if n := names[t.TagID]; n != "" && !strings.HasPrefix(n, "#") {
			tags[t.PostID] = append(tags[t.PostID], n)
		}
	}
	at := func(s string) string { return strings.ReplaceAll(s, "__GHOST_URL__", site) }
	for _, p := range d.Posts {
		out := Post{ID: p.ID, Title: p.Title, Slug: p.Slug, Description: p.Excerpt, Body: Markdown(at(p.HTML)), Cover: at(p.FeatureImage),
			Canonical: at(p.Canonical), SearchTitle: p.MetaTitle, SearchDescription: p.MetaDescription, Tags: tags[p.ID], Page: p.Type == "page",
			OldPath: "/" + p.Slug + "/"}
		for _, m := range d.Meta {
			if m.PostID == p.ID {
				out.SearchTitle, out.SearchDescription = cmp.Or(out.SearchTitle, m.MetaTitle), cmp.Or(out.SearchDescription, m.MetaDescription)
			}
		}
		if p.Featured {
			out.Tags = append(out.Tags, "featured")
		}
		if p.PublishedAt != nil && p.Status == "published" {
			out.Date = when(*p.PublishedAt)
		}
		e.Posts = append(e.Posts, out)
	}
	return e, nil
}

// flag reads true, 1 and "1" alike: Ghost's exports have used each.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = s == "true" || s == "1"
	return nil
}

func when(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// ---- WordPress --------------------------------------------------------------

func readWordPress(data []byte) (Export, error) {
	type item struct {
		Title   string `xml:"title"`
		Link    string `xml:"link"`
		ID      string `xml:"post_id"`
		Name    string `xml:"post_name"`
		Type    string `xml:"post_type"`
		Status  string `xml:"status"`
		Date    string `xml:"post_date_gmt"`
		Content string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
		// The excerpt's namespace carries a version, so any other "encoded" is it.
		Encoded []struct {
			XMLName xml.Name
			Text    string `xml:",chardata"`
		} `xml:"encoded"`
		Attachment string `xml:"attachment_url"`
		Categories []struct {
			Domain string `xml:"domain,attr"`
			Name   string `xml:",chardata"`
		} `xml:"category"`
		Meta []struct {
			Key   string `xml:"meta_key"`
			Value string `xml:"meta_value"`
		} `xml:"postmeta"`
	}
	e := Export{From: "WordPress"}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	pictures := map[string]string{} // attachment id to address
	covers := map[int]string{}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return e, errors.New("the WordPress file is damaged")
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "item" {
			continue
		}
		var it item
		if err := dec.DecodeElement(&it, &start); err != nil {
			return e, errors.New("the WordPress file is damaged")
		}
		if it.Type == "attachment" {
			pictures[it.ID] = it.Attachment
			continue
		}
		if (it.Type != "post" && it.Type != "page") || it.Status == "trash" || it.Status == "auto-draft" {
			continue
		}
		p := Post{ID: it.ID, Title: strings.TrimSpace(it.Title), Slug: it.Name, Page: it.Type == "page"}
		text := it.Content
		for _, x := range it.Encoded {
			if strings.Contains(x.XMLName.Space, "excerpt") {
				p.Description = plainOf(x.Text)
			} else if text == "" {
				text = x.Text
			}
		}
		p.Body = Markdown(text)
		for _, c := range it.Categories {
			n := strings.TrimSpace(c.Name)
			if (c.Domain == "category" || c.Domain == "post_tag") && n != "" && n != "Uncategorized" && !slices.Contains(p.Tags, n) {
				p.Tags = append(p.Tags, n)
			}
		}
		if it.Status == "publish" {
			p.Date = when(it.Date)
			if u, err := url.Parse(strings.TrimSpace(it.Link)); err == nil && u.RawQuery == "" {
				p.OldPath = u.Path
			}
		}
		for _, m := range it.Meta {
			if m.Key == "_thumbnail_id" {
				covers[len(e.Posts)] = m.Value
			}
		}
		e.Posts = append(e.Posts, p)
	}
	for i, id := range covers {
		e.Posts[i].Cover = pictures[id]
	}
	return e, nil
}

func plainOf(fragment string) string {
	doc, err := html.Parse(strings.NewReader(fragment))
	if err != nil {
		return ""
	}
	return plainText(doc)
}

// ---- Medium and Substack ------------------------------------------------------

func readZip(data []byte) (Export, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Export{}, errors.New("the zip file is damaged")
	}
	left := int64(maxUnpacked)
	read := func(f *zip.File) ([]byte, error) {
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer func() { _ = r.Close() }()
		b, err := io.ReadAll(io.LimitReader(r, left+1))
		if int64(len(b)) > left {
			return nil, errTooBig
		}
		left -= int64(len(b))
		return b, err
	}
	var index *zip.File
	pages := map[string]*zip.File{}
	var names []string
	for _, f := range z.File {
		base := path.Base(f.Name)
		switch {
		case base == "posts.csv":
			index = f
		case path.Base(path.Dir(f.Name)) == "posts" && strings.HasSuffix(base, ".html"):
			pages[base] = f
			names = append(names, base)
		case strings.HasSuffix(base, ".json") && index == nil && len(pages) == 0 && strings.Contains(base, "ghost"):
			b, err := read(f)
			if err != nil {
				return Export{}, err
			}
			return readGhost(b, "")
		}
	}
	slices.Sort(names)
	if index != nil {
		return readSubstack(index, names, pages, read)
	}
	if len(names) == 0 {
		return Export{}, ErrUnknown
	}
	e := Export{From: "Medium"}
	for _, n := range names {
		b, err := read(pages[n])
		if err != nil {
			return e, err
		}
		if p, ok := mediumPost(n, b); ok {
			e.Posts = append(e.Posts, p)
		}
	}
	return e, nil
}

var mediumIDRe = regexp.MustCompile(`-?([0-9a-f]{8,14})\.html$`)

func mediumPost(name string, data []byte) (Post, bool) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return Post{}, false
	}
	p := Post{ID: strings.TrimSuffix(name, ".html")}
	if m := mediumIDRe.FindStringSubmatch(name); m != nil {
		p.ID = m[1]
	}
	title := byTag(doc, atom.H1)
	p.Title = plainText(title)
	if sub := find(doc, func(n *html.Node) bool { return attr(n, "data-field") == "subtitle" }); sub != nil {
		p.Description = plainText(sub)
	}
	body := find(doc, func(n *html.Node) bool { return attr(n, "data-field") == "body" })
	if p.Title == "" || body == nil {
		return p, false
	}
	// Medium repeats the title and summary at the top of the text.
	for x := range body.Descendants() {
		if hasClass(x, "graf--title") || hasClass(x, "graf--subtitle") {
			for c := x.FirstChild; c != nil; c = x.FirstChild {
				x.RemoveChild(c)
			}
		}
	}
	var text strings.Builder
	_ = html.Render(&text, body)
	p.Body = Markdown(text.String())
	if link := byClass(doc, "p-canonical"); link != nil {
		if u, err := url.Parse(attr(link, "href")); err == nil {
			p.Slug = strings.TrimSuffix(path.Base(u.Path), "-"+p.ID)
		}
	}
	if t := byClass(doc, "dt-published"); t != nil && !strings.HasPrefix(name, "draft_") {
		p.Date = when(attr(t, "datetime"))
	}
	return p, true
}

func readSubstack(index *zip.File, names []string, pages map[string]*zip.File, read func(*zip.File) ([]byte, error)) (Export, error) {
	e := Export{From: "Substack"}
	b, err := read(index)
	if err != nil {
		return e, err
	}
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		return e, errors.New("the list of posts in the Substack file is damaged")
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[h] = i
	}
	for _, row := range rows[1:] {
		get := func(k string) string {
			if i, ok := col[k]; ok && i < len(row) {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		id, slug, _ := strings.Cut(get("post_id"), ".")
		if id == "" || get("title") == "" {
			continue
		}
		p := Post{ID: id, Title: get("title"), Slug: slug, Description: get("subtitle")}
		if get("is_published") == "true" {
			p.Date = when(get("post_date"))
			p.OldPath = "/p/" + slug
		}
		for _, n := range names {
			if n == id+".html" || strings.HasPrefix(n, id+".") {
				text, err := read(pages[n])
				if err != nil {
					return e, err
				}
				p.Body = Markdown(string(text))
				break
			}
		}
		e.Posts = append(e.Posts, p)
	}
	return e, nil
}
