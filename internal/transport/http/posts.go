package httptransport

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// The /posts routes are the short way in, for scripts and automation tools: a
// post is Markdown and a few words about it. /assets has the rest: documents,
// sources, branches and merges. Both keep the same revisions.

// postFields are what a caller may set. What is left out stays as it is.
type postFields struct {
	Markdown    *string   `json:"markdown"` // the body, without frontmatter
	Title       *string   `json:"title"`
	Slug        *string   `json:"slug"`
	Description *string   `json:"description"`
	Tags        *[]string `json:"tags"`
	Cover       *string   `json:"cover"`
	Access      *[]string `json:"access"`
}

// compose writes the fields over a post's frontmatter and body.
func (f postFields) compose(meta map[string]any, body string, lim content.Limits) ([]byte, content.ParsedMarkdown, error) {
	var none content.ParsedMarkdown
	if f.Markdown != nil {
		if body = *f.Markdown; strings.HasPrefix(strings.TrimSpace(body), "---\n") {
			return nil, none, newErr(422, "validation_failed", "markdown: send only the text. Use title, tags and the other fields instead of frontmatter.")
		}
	}
	for name, v := range map[string]*string{"title": f.Title, "slug": f.Slug, "description": f.Description, "cover": f.Cover} {
		if v != nil {
			meta[name] = strings.TrimSpace(*v)
		}
	}
	for name, v := range map[string]*[]string{"tags": f.Tags, "access": f.Access} {
		if v != nil {
			meta[name] = *v
		}
	}
	for name, v := range meta { // empty means none
		if v == "" {
			delete(meta, name)
		}
	}
	head, err := yaml.Marshal(meta)
	if err != nil {
		return nil, none, err
	}
	raw := []byte("---\n" + string(head) + "---\n\n" + body)
	parsed, err := content.ParseMarkdown(raw, lim)
	return raw, parsed, err
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(title string) string {
	s := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 80 {
		s = strings.Trim(s[:80], "-")
	}
	return s
}

// onceKey is the caller's Idempotency-Key, or one of our own: these routes do
// not insist, because few automation tools can send one.
func onceKey(r *http.Request) (string, error) {
	if r.Header.Get("Idempotency-Key") == "" {
		return "own-" + rand.Text(), nil
	}
	return idempotencyKey(r)
}

type postDTO struct {
	ID          string          `json:"id"`
	RevisionID  string          `json:"revision_id"`
	Title       string          `json:"title"`
	Slug        *string         `json:"slug"`
	Frontmatter json.RawMessage `json:"frontmatter,omitempty"`
	Markdown    *string         `json:"markdown,omitempty"`
}

// postAnswer is what each of these routes gives back.
type postAnswer struct {
	Post       postDTO                `json:"post"`
	Operations []operationDTO         `json:"operations,omitempty"` // publishing that was asked for
	Copies     []publicationDTO       `json:"publications,omitempty"`
	Warnings   []content.ParseWarning `json:"warnings,omitempty"`
	RequestID  string                 `json:"request_id"`
}

// text gives a revision's frontmatter and Markdown.
func text(rev content.Revision) (map[string]any, string, error) {
	meta := map[string]any{}
	if len(rev.Original.Frontmatter) > 0 {
		if err := json.Unmarshal(rev.Original.Frontmatter, &meta); err != nil {
			return nil, "", err
		}
	}
	if rev.Original.Format == content.FormatMarkdown && len(rev.Original.RawBytes) > 0 {
		raw := strings.ReplaceAll(strings.TrimPrefix(string(rev.Original.RawBytes), "\xef\xbb\xbf"), "\r\n", "\n")
		if after, ok := strings.CutPrefix(raw, "---\n"); ok {
			if _, body, ok := strings.Cut(after, "\n---\n"); ok {
				return meta, strings.TrimPrefix(body, "\n"), nil
			}
		}
		return meta, raw, nil
	}
	b, err := json.Marshal(rev.Document.Metadata)
	if err == nil {
		err = json.Unmarshal(b, &meta)
	}
	return meta, ownedblog.Markdown(rev.Document), err
}

func (s *server) headOf(r *http.Request) (content.Asset, content.Revision, error) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "postID")
	if err != nil {
		return content.Asset{}, content.Revision{}, err
	}
	a, err := s.Content.GetAsset(r.Context(), p.WorkspaceID, id)
	if err != nil {
		return a, content.Revision{}, err
	}
	if a.HeadRevisionID == nil {
		return a, content.Revision{}, content.ErrRevisionNotFound
	}
	rev, err := s.Content.GetRevision(r.Context(), p.WorkspaceID, id, *a.HeadRevisionID)
	return a, rev, err
}

func toPostDTO(a content.Asset, rev identity.ID) postDTO {
	d := toAssetDTO(a)
	return postDTO{ID: d.ID, RevisionID: rev.String(), Title: d.Title, Slug: d.Slug}
}

// GET /v1/posts/{postID}
func (s *server) getPost(w http.ResponseWriter, r *http.Request) {
	a, rev, err := s.headOf(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	meta, body, err := text(rev)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	pubs, err := s.Publishing.ListPublications(r.Context(), a.WorkspaceID, a.ID)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	out := postAnswer{Post: toPostDTO(a, rev.ID), RequestID: RequestIDFrom(r.Context())}
	out.Post.Markdown = &body
	out.Post.Frontmatter, _ = json.Marshal(meta)
	for _, p := range pubs {
		out.Copies = append(out.Copies, toPublicationDTO(p))
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /v1/posts
func (s *server) createPost(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	key, err := onceKey(r)
	var req postFields
	if err == nil {
		err = decodeBody(w, r, s.MaxBodyBytes, &req)
	}
	if err == nil && (req.Title == nil || strings.TrimSpace(*req.Title) == "" || req.Markdown == nil) {
		err = newErr(422, "validation_failed", "title and markdown are needed.")
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if req.Slug == nil {
		if slug := slugify(*req.Title); slug != "" {
			req.Slug = &slug
		}
	}
	raw, parsed, err := req.compose(map[string]any{}, "", s.Content.Limits)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := content.CreateAssetCommand{WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()), IdempotencyKey: key,
		ContentType: "article", Title: strings.TrimSpace(*req.Title), Document: parsed.Document, Message: "sent through the API",
		Original: &content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: raw, Frontmatter: parsed.Frontmatter}}
	if req.Slug != nil {
		cmd.Slug = strings.TrimSpace(*req.Slug)
	}
	res, err := s.Content.CreateAsset(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.Header().Set("Location", s.Prefix+"/v1/posts/"+res.Asset.ID.String())
	writeJSON(w, http.StatusCreated, postAnswer{Post: toPostDTO(res.Asset, res.Revision.ID), Warnings: parsed.Warnings, RequestID: RequestIDFrom(r.Context())})
}

// PATCH /v1/posts/{postID}. revision_id is the version the caller read: a change
// to an older one is refused, so nothing written meanwhile is lost.
func (s *server) changePost(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	key, err := onceKey(r)
	var req struct {
		RevisionID string `json:"revision_id"`
		postFields
	}
	if err == nil {
		err = decodeBody(w, r, s.MaxBodyBytes, &req)
	}
	if err == nil && req.RevisionID == "" {
		err = newErr(428, "precondition_required", "revision_id is needed: the version you read, from GET /v1/posts/{id}.")
	}
	var base identity.ID
	if err == nil {
		base, err = parseID(req.RevisionID, "revision_id")
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	a, _, err := s.headOf(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	// Built on the version the caller read, so a repeated request is the same request.
	rev, err := s.Content.GetRevision(r.Context(), p.WorkspaceID, a.ID, base)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	meta, body, err := text(rev)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	// A page takes an address of the blog's own, which only the editor checks.
	if req.Slug != nil && meta["kind"] == content.KindPage && meta["slug"] != strings.TrimSpace(*req.Slug) {
		writeError(w, r, s.Log, newErr(422, "validation_failed", "slug: change the address of a page in the editor."))
		return
	}
	raw, parsed, err := req.compose(meta, body, s.Content.Limits)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	res, err := s.Content.CreateRevision(r.Context(), content.CreateRevisionCommand{WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()),
		IdempotencyKey: key, AssetID: a.ID, BaseRevisionID: base, Document: parsed.Document, Message: "changed through the API",
		Original: &content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: raw, Frontmatter: parsed.Frontmatter}})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if res.Outcome == content.OutcomeConflictDetect { // kept beside the newer one, for a person to settle
		s.writeRevisionResult(w, r, res)
		return
	}
	writeJSON(w, http.StatusOK, postAnswer{Post: toPostDTO(res.Asset, res.Revision.ID), Warnings: parsed.Warnings, RequestID: RequestIDFrom(r.Context())})
}

// POST /v1/posts/{postID}/publish and /unpublish
func (s *server) deliverPost(down bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principalFrom(r.Context())
		key, err := onceKey(r)
		var req struct {
			RevisionID   string   `json:"revision_id"`  // left out: the latest
			Destinations []string `json:"destinations"` // ids; left out: your own blog
		}
		if err == nil && r.ContentLength != 0 {
			err = decodeBody(w, r, s.MaxBodyBytes, &req)
		}
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		a, rev, err := s.headOf(r)
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		if req.RevisionID != "" && req.RevisionID != rev.ID.String() {
			writeError(w, r, s.Log, publishing.ErrRequestStale)
			return
		}
		if s.Site != nil && !down {
			why, err := s.Site.Closed(r.Context(), rev.Document)
			if err == nil && why != "" {
				err = newErr(422, "not_ready", why)
			}
			if err != nil {
				writeError(w, r, s.Log, err)
				return
			}
		}
		all, err := s.Publishing.ListDestinations(r.Context(), p.WorkspaceID)
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		var to []identity.ID
		for _, d := range all {
			if len(req.Destinations) == 0 && d.Kind == ownedblog.Kind {
				to = append(to, d.ID)
			}
		}
		for _, d := range req.Destinations {
			id, err := parseID(d, "destinations")
			if err != nil {
				writeError(w, r, s.Log, err)
				return
			}
			to = append(to, id)
		}
		if len(to) == 0 {
			writeError(w, r, s.Log, publishing.ErrDestinationNotFound)
			return
		}
		out := postAnswer{Post: toPostDTO(a, rev.ID), RequestID: RequestIDFrom(r.Context())}
		for _, d := range to {
			k := key
			if len(to) > 1 { // one key each, the same ones when the request is repeated
				k = key[:min(len(key), 100)] + "-" + d.String()
			}
			res, err := s.Publishing.Deliver(r.Context(), publishing.DeliverCommand{WorkspaceID: p.WorkspaceID, Actor: pubActor(p), RequestID: RequestIDFrom(r.Context()),
				IdempotencyKey: k, AssetID: a.ID, RevisionID: rev.ID, DestinationID: d, Down: down})
			if err != nil {
				writeError(w, r, s.Log, err)
				return
			}
			out.Operations = append(out.Operations, toOperationDTO(res.Operation))
		}
		writeJSON(w, http.StatusAccepted, out)
	}
}
