package admin

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/importer"
	"github.com/dhawalhost/hci/internal/newsletter"
)

const (
	maxImport = 32 << 20
	// The proxy in front gives up on an answer after 100 seconds. What is left
	// then is picked up by sending the same file again.
	importTime = 75 * time.Second
	exportTime = 10 * time.Minute
)

type transferPage struct {
	Done *transferred
}

// transferred says what an import did.
type transferred struct {
	From               string
	Added, Known, Left int
	Redirects          int
	Skipped            []string // titles, with the reason
}

func (s *server) showTransfer(w http.ResponseWriter, sess session, status int, msg string, done *transferred) {
	s.render(w, status, "transfer", page{Title: "Import and export", Email: sess.Email, CSRF: sess.CSRF, Section: "transfer", Message: msg,
		Transfer: &transferPage{Done: done}})
}

func (s *server) transfer(w http.ResponseWriter, _ *http.Request, sess session) {
	s.showTransfer(w, sess, http.StatusOK, "", nil)
}

// importBlog makes a draft of every post in another blog's export. Nothing
// becomes public, and a post brought over before is left alone.
func (s *server) importBlog(w http.ResponseWriter, r *http.Request, sess session) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(importTime + 30*time.Second))
	refuse := func(msg string) { s.showTransfer(w, sess, http.StatusUnprocessableEntity, msg, nil) }
	site := strings.TrimSpace(r.PostForm.Get("site"))
	if u, err := url.Parse(site); site != "" && (err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "") {
		refuse("The old blog's address must start with https://.")
		return
	}
	_, data, err := uploaded(r, maxImport)
	if err != nil {
		refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		return
	}
	found, err := importer.Read(data, site)
	if err != nil {
		refuse("Nothing was imported: " + err.Error() + ".")
		return
	}
	done, err := s.bring(r.Context(), sess, found)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.showTransfer(w, sess, http.StatusOK, "", done)
}

func (s *server) bring(ctx context.Context, sess session, found importer.Export) (*transferred, error) {
	provider, done := strings.ToLower(found.From), &transferred{From: found.From}
	rows, err := s.svc.Data.Pool.Query(ctx, `SELECT external_id FROM content_sources WHERE workspace_id=$1 AND provider=$2 AND external_account=$3`,
		s.ws.String(), provider, uploadAccount)
	if err != nil {
		return nil, err
	}
	known, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	act, _ := actor(sess)
	settings, err := s.svc.Data.SiteSettings(ctx, s.ws)
	if err != nil {
		return nil, err
	}
	before := len(settings.Redirects)
	start := time.Now()
	for i, p := range found.Posts {
		if slices.Contains(known, p.ID) {
			done.Known++
			continue
		}
		if time.Since(start) > importTime {
			done.Left = len(found.Posts) - i
			break
		}
		slug, err := s.bringOne(ctx, act, provider, p)
		if err != nil {
			msg := explain(err)
			if msg == "" {
				return nil, err
			}
			done.Skipped = append(done.Skipped, p.Title+": "+msg)
			continue
		}
		done.Added++
		to := blog.Post{Slug: slug, Page: p.Page}.Path()
		// The blog already sends /slug and /slug/ on to the post.
		if old := strings.TrimRight(p.OldPath, "/"); old != "" && old != "/"+slug && old != to && len(settings.Redirects) < 2000 {
			next := settings
			next.Redirects = append(slices.Clone(settings.Redirects), blog.Redirect{From: old, To: to})
			if next.Check() == nil && !slices.ContainsFunc(settings.Redirects, func(d blog.Redirect) bool { return d.From == old }) {
				settings = next
			}
		}
	}
	if done.Redirects = len(settings.Redirects) - before; done.Redirects > 0 {
		return done, s.svc.Data.SetSiteSettings(ctx, s.ws, settings)
	}
	return done, nil
}

func (s *server) bringOne(ctx context.Context, act content.Actor, provider string, p importer.Post) (string, error) {
	f := form{Title: strings.Join(strings.Fields(p.Title), " "), Description: strings.Join(strings.Fields(p.Description), " "), Tags: "", Body: p.Body, Page: p.Page,
		SearchTitle: p.SearchTitle, SearchDescription: p.SearchDescription}
	var tags []string
	for _, t := range p.Tags {
		tags = append(tags, strings.ToLower(strings.ReplaceAll(t, ",", " ")))
	}
	f.Tags = strings.Join(tags, ", ")
	if strings.HasPrefix(p.Cover, "https://") {
		f.Cover = p.Cover
	}
	if strings.HasPrefix(p.Canonical, "https://") {
		f.Canonical = p.Canonical
	}
	old := ""
	if !p.Date.IsZero() && !p.Date.After(time.Now()) {
		stored := p.Date.UTC().Format(time.RFC3339)
		old, f.Date = "---\ndate: \""+stored+"\"\n---\n", day(stored)
	}
	base := slugify(p.Slug)
	if base == "" {
		base = slugify(p.Title)
	}
	if base == "" {
		base = "imported-" + slugify(p.ID)
	}
	if f.Title == "" {
		f.Title = "Untitled"
	}
	for n := 1; ; n++ {
		f.Slug = base
		if n > 1 {
			f.Slug = base + "-" + strconv.Itoa(n)
		}
		if p.Page && blog.Taken(f.Slug) {
			continue
		}
		raw, err := compose(f, old)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(raw)
		token := hex.EncodeToString(sum[:16])
		res, err := s.svc.Content.ImportSnapshot(ctx, content.ImportCommand{WorkspaceID: s.ws, Actor: act, RequestID: request,
			IdempotencyKey: onceKey("bring", provider, p.ID, token), Provider: provider, ExternalAccount: uploadAccount, ExternalID: p.ID,
			Location: provider + "/" + p.ID + ".md", ObservedToken: token, ObservedAt: time.Now().UTC(), Content: raw, ForceNew: true})
		if errors.Is(err, content.ErrSlugConflict) && n < 20 {
			continue
		}
		if err != nil {
			return "", err
		}
		return res.Asset.Slug, nil
	}
}

// export streams everything the owner put in: posts, pictures, readers, comments
// and settings. Keys to other sites stay out of it.
func (s *server) export(w http.ResponseWriter, r *http.Request, sess session) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(exportTime))
	ctx, cancel := context.WithTimeout(r.Context(), exportTime)
	defer cancel()
	entries, err := s.allPosts(ctx)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="blog-`+time.Now().UTC().Format(time.DateOnly)+`.zip"`)
	z := zip.NewWriter(w)
	if err := s.writeExport(ctx, z, entries); err != nil {
		// The answer has begun, so the only honest signal left is a broken file.
		s.log.Error("export stopped", "err", err.Error())
		panic(http.ErrAbortHandler)
	}
	if err := z.Close(); err != nil {
		s.log.Warn("export not finished", "err", err.Error())
	}
}

type exported struct{ ID, Slug string }

func (s *server) allPosts(ctx context.Context) ([]exported, error) {
	rows, err := s.svc.Data.Pool.Query(ctx, `SELECT id, COALESCE(slug,'') FROM content_assets
		WHERE workspace_id=$1 AND deleted_at IS NULL AND head_revision_id IS NOT NULL ORDER BY id`, s.ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[exported])
}

func (s *server) writeExport(ctx context.Context, z *zip.Writer, posts []exported) error {
	for _, p := range posts {
		id, err := identity.Parse(p.ID)
		if err != nil {
			return err
		}
		asset, err := s.svc.Content.GetAsset(ctx, s.ws, id)
		if err != nil {
			return err
		}
		rev, err := s.svc.Content.GetRevision(ctx, s.ws, id, *asset.HeadRevisionID)
		if err != nil {
			return err
		}
		raw := rev.Original.RawBytes
		if rev.Original.Format != content.FormatMarkdown || len(raw) == 0 {
			f := formOf(rev, p.Slug)
			f.Body = ownedblog.Markdown(rev.Document)
			if raw, err = compose(f, ""); err != nil {
				return err
			}
		}
		if raw, err = withSlug(raw, p.Slug); err != nil {
			return err
		}
		name := p.Slug
		if name == "" {
			name = p.ID
		}
		if err := put(z, "posts/"+name+".md", raw); err != nil {
			return err
		}
	}
	rows, err := s.svc.Data.Pool.Query(ctx, `SELECT name FROM media WHERE workspace_id=$1 ORDER BY name`, s.ws.String())
	if err != nil {
		return err
	}
	pictures, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range pictures { // one at a time: together they may not fit in memory
		var data []byte
		if err := s.svc.Data.Pool.QueryRow(ctx, `SELECT data FROM media WHERE workspace_id=$1 AND name=$2`, s.ws.String(), name).Scan(&data); errors.Is(err, pgx.ErrNoRows) {
			continue // deleted meanwhile
		} else if err != nil {
			return err
		}
		if err := put(z, "media/"+name, data); err != nil {
			return err
		}
	}
	f, err := z.Create("subscribers.csv")
	if err != nil {
		return err
	}
	people := csv.NewWriter(f)
	list := newsletter.List{Pool: s.svc.Data.Pool}
	if err := list.Export(ctx, s.ws.String(), newsletter.Filter{}, func(row []string) error {
		for i := range row {
			row[i] = cellText(row[i])
		}
		return people.Write(row)
	}); err != nil {
		return err
	}
	if people.Flush(); people.Error() != nil {
		return people.Error()
	}
	if s.svc.Files != nil {
		list, err := s.svc.Files.List(ctx)
		if err != nil {
			return err
		}
		for _, f := range list {
			if err := s.putFile(ctx, z, f); err != nil {
				return err
			}
		}
	}
	if err := s.table(ctx, z, "comments.csv", []string{"id", "answers", "post", "name", "comment", "reply", "approved", "written"},
		`SELECT c.id::text, COALESCE(c.answers_id::text,''), p.slug, c.name, c.body, c.reply, c.approved::text, c.created_at::text FROM comments c
		 JOIN owned_blog_posts p ON p.workspace_id=c.workspace_id AND p.id=c.post_id WHERE c.workspace_id=$1 AND NOT c.gone ORDER BY c.id`); err != nil {
		return err
	}
	snippets, err := s.savedSnippets(ctx)
	if err != nil {
		return err
	}
	settings, err := s.svc.Data.SiteSettings(ctx, s.ws)
	if err != nil {
		return err
	}
	theme, err := s.svc.Data.Theme(ctx, s.ws)
	if err != nil {
		return err
	}
	site, err := json.MarshalIndent(map[string]any{"theme": theme, "settings": settings, "snippets": snippets}, "", "  ")
	if err != nil {
		return err
	}
	if err := put(z, "site.json", site); err != nil {
		return err
	}
	return put(z, "redirects.txt", []byte(blog.FormatRedirects(settings.Redirects)))
}

// withSlug writes the post's address into its text if the text does not say it.
func withSlug(raw []byte, slug string) ([]byte, error) {
	meta, body := splitFrontmatter(strings.ReplaceAll(string(raw), "\r\n", "\n"))
	if slug == "" || meta["slug"] == slug {
		return raw, nil
	}
	meta["slug"] = slug
	head, err := yaml.Marshal(meta)
	return []byte("---\n" + string(head) + "---\n\n" + body), err
}

func put(z *zip.Writer, name string, data []byte) error {
	w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now().UTC()})
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// putFile copies one uploaded file, a piece at a time.
func (s *server) putFile(ctx context.Context, z *zip.Writer, f files.File) error {
	in := s.svc.Files.Open(ctx, f)
	defer in.Close()
	out, err := z.Create("files/" + f.ID + "/" + f.Name)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return err
}

func (s *server) table(ctx context.Context, z *zip.Writer, name string, head []string, query string) error {
	rows, err := s.svc.Data.Pool.Query(ctx, query, s.ws.String())
	if err != nil {
		return err
	}
	defer rows.Close()
	f, err := z.Create(name)
	if err != nil {
		return err
	}
	c := csv.NewWriter(f)
	if err := c.Write(head); err != nil {
		return err
	}
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			return err
		}
		line := make([]string, len(v))
		for i := range v {
			line[i] = cellText(fmt.Sprint(v[i]))
		}
		if err := c.Write(line); err != nil {
			return err
		}
	}
	c.Flush()
	return errors.Join(rows.Err(), c.Error())
}

// cellText stops a spreadsheet from running a reader's words as a formula.
func cellText(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
