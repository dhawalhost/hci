// Package gitpush sends the Markdown files of a Git repository to HCI, and
// publishes them when asked. It only calls the public API.
package gitpush

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/content"
)

type Options struct {
	Dir     string   // inside the repository
	Paths   []string // files or folders, relative to Dir
	Repo    string   // owner/name; empty means read the origin remote
	API     string
	Token   string
	Publish []string // destination kinds or ids
	DryRun  bool
	Wait    time.Duration // for one publication to finish
	Out     io.Writer
}

// ErrFailed means at least one file was not sent or not published. The reason
// has already been written to Out.
var ErrFailed = errors.New("some files were not pushed")

type client struct {
	base, token string
	http        *http.Client
}

type apiError struct{ code, message string }

func (e *apiError) Error() string { return e.code + ": " + e.message }

// newClient refuses to send the token in clear text to another machine.
func newClient(base, token string) (*client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("HCI_API_URL must be an http or https URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("HCI_API_URL must use https for %q", u.Hostname())
	}
	if token == "" {
		return nil, errors.New("HCI_TOKEN is required")
	}
	return &client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// do reports whether the server answered with a stored result of an earlier call.
func (c *client) do(ctx context.Context, method, path string, body, out any) (replayed bool, err error) {
	var payload []byte
	if body != nil {
		if payload, err = json.Marshal(body); err != nil {
			return false, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		// A new key each time: the server already recognises a file it has seen
		// at a commit, and a stored answer could show an old head.
		var key [16]byte
		if _, err := rand.Read(key[:]); err != nil {
			return false, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "push-"+hex.EncodeToString(key[:]))
	}
	res, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("HCI is not reachable at %s: %w", c.base, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return false, err
	}
	if res.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error.Code != "" {
			return false, &apiError{e.Error.Code, e.Error.Message}
		}
		return false, fmt.Errorf("HCI answered %s", res.Status)
	}
	return res.Header.Get("Idempotent-Replayed") == "true", json.Unmarshal(data, out)
}

type ingested struct {
	Source struct {
		Synced string `json:"last_synced_revision_id"`
	} `json:"source"`
	Asset struct {
		ID   string `json:"id"`
		Head string `json:"head_revision_id"`
	} `json:"asset"`
	Result   string    `json:"result"`
	Conflict *struct{} `json:"conflict"`
	Warnings []struct {
		Kind string `json:"kind"`
	} `json:"warnings"`
}

type destination struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// Push sends every Markdown file under the given paths.
func Push(ctx context.Context, o Options) error {
	if len(o.Paths) == 0 {
		return errors.New("name the folders or files to push, for example: hci push posts")
	}
	files, uncommitted, err := repository(ctx, o.Dir, o.Paths)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("no committed Markdown files there")
	}
	provider, account := "github", o.Repo
	if account == "" {
		if provider, account, err = origin(ctx, o.Dir); err != nil {
			return err
		}
	}
	if uncommitted {
		fmt.Fprintln(o.Out, "note: uncommitted changes are not pushed")
	}
	if o.DryRun {
		for _, f := range files {
			fmt.Fprintf(o.Out, "%s  would push %s from %s/%s\n", f.Path, f.Commit[:12], provider, account)
		}
		return nil
	}
	c, err := newClient(o.API, o.Token)
	if err != nil {
		return err
	}
	var dests []destination
	if len(o.Publish) > 0 {
		if dests, err = c.destinations(ctx, o.Publish); err != nil {
			return err
		}
	}
	failed := false
	for _, f := range files {
		var res ingested
		replayed, err := c.do(ctx, "POST", "/v1/imports", map[string]any{
			"provider": provider, "external_account": account, "external_id": f.Key, "location": f.Path,
			"observed_token": f.Commit, "observed_at": f.Time, "content_base64": base64.StdEncoding.EncodeToString(f.Body),
			"write_enabled": true,
		}, &res)
		if err != nil {
			fmt.Fprintf(o.Out, "%s  failed: %v\n", f.Path, err)
			failed = true
			var api *apiError
			if !errors.As(err, &api) || api.code == "unauthenticated" || api.code == "not_allowed_for_agent" {
				return ErrFailed // the other files would fail the same way
			}
			continue
		}
		state := map[string]string{"imported": "new post", "revision_created": "new version", "unchanged": "unchanged",
			"observed_only": "seen, but this file may not change the post"}[res.Result]
		if replayed || state == "" {
			state = "unchanged"
		}
		fmt.Fprintf(o.Out, "%s  %s\n", f.Path, state)
		for _, w := range res.Warnings {
			fmt.Fprintf(o.Out, "%s  warning: %s\n", f.Path, w.Kind)
		}
		if res.Conflict != nil {
			fmt.Fprintf(o.Out, "%s  conflict: the post was also changed elsewhere; resolve it in the editor\n", f.Path)
			failed = true
			continue
		}
		if len(dests) == 0 {
			continue
		}
		if isDraft(f.Body) {
			fmt.Fprintf(o.Out, "%s  not published: the file says it is a draft\n", f.Path)
			continue
		}
		// Publishing anything but the head would undo a change made elsewhere.
		if res.Source.Synced == "" || res.Source.Synced != res.Asset.Head {
			fmt.Fprintf(o.Out, "%s  not published: the post has a newer version than this file; publish it from the editor\n", f.Path)
			failed = true
			continue
		}
		for _, d := range dests {
			msg, err := c.publish(ctx, res.Asset.ID, res.Asset.Head, d, o.Wait)
			if err != nil {
				fmt.Fprintf(o.Out, "%s  %s failed: %v\n", f.Path, d.Kind, err)
				failed = true
				continue
			}
			fmt.Fprintf(o.Out, "%s  %s\n", f.Path, msg)
		}
	}
	if failed {
		return ErrFailed
	}
	return nil
}

func isDraft(body []byte) bool {
	parsed, err := content.ParseMarkdown(body, content.DefaultLimits())
	if err != nil {
		return false
	}
	var fm struct {
		Draft     *bool `json:"draft"`
		Published *bool `json:"published"`
	}
	_ = json.Unmarshal(parsed.Frontmatter, &fm)
	return fm.Draft != nil && *fm.Draft || fm.Published != nil && !*fm.Published
}

func (c *client) destinations(ctx context.Context, want []string) ([]destination, error) {
	var list struct {
		Items []destination `json:"items"`
	}
	if _, err := c.do(ctx, "GET", "/v1/destinations", nil, &list); err != nil {
		return nil, err
	}
	var out []destination
	for _, w := range want {
		var found []destination
		for _, d := range list.Items {
			if d.ID == w || d.Kind == w {
				found = append(found, d)
			}
		}
		if len(found) != 1 {
			return nil, fmt.Errorf("--publish %s matches %d destinations; use a destination id", w, len(found))
		}
		out = append(out, found[0])
	}
	return out, nil
}

type publication struct {
	ID          string  `json:"id"`
	Destination string  `json:"destination_id"`
	Status      string  `json:"status"`
	RemoteID    *string `json:"remote_content_id"`
	RemoteURL   *string `json:"remote_url"`
	Delivered   *string `json:"delivered_revision_id"`
}

type operation struct {
	ID      string  `json:"id"`
	Status  string  `json:"status"`
	Error   *string `json:"last_error_code"`
	Message *string `json:"last_error_message"`
}

func (c *client) publish(ctx context.Context, asset, revision string, d destination, wait time.Duration) (string, error) {
	var list struct {
		Items []publication `json:"items"`
	}
	if _, err := c.do(ctx, "GET", "/v1/assets/"+asset+"/publications", nil, &list); err != nil {
		return "", err
	}
	var pub publication
	for _, p := range list.Items {
		if p.Destination == d.ID {
			pub = p
		}
	}
	if pub.ID == "" {
		var created struct {
			Publication publication `json:"publication"`
		}
		if _, err := c.do(ctx, "POST", "/v1/assets/"+asset+"/publications", map[string]any{"destination_id": d.ID}, &created); err != nil {
			return "", err
		}
		pub = created.Publication
	}
	kind := "create"
	if pub.RemoteID != nil {
		if pub.Delivered != nil && *pub.Delivered == revision && pub.Status == "published" {
			return "already on " + d.Kind + at(pub.RemoteURL), nil
		}
		kind = "update"
	}
	var queued struct {
		Operation operation `json:"operation"`
	}
	if _, err := c.do(ctx, "POST", "/v1/publications/"+pub.ID+"/operations",
		map[string]any{"type": kind, "desired_revision_id": revision}, &queued); err != nil {
		return "", err
	}
	op := queued.Operation
	for deadline := time.Now().Add(wait); ; {
		switch op.Status {
		case "succeeded":
			var got struct {
				Publication publication `json:"publication"`
			}
			if _, err := c.do(ctx, "GET", "/v1/publications/"+pub.ID, nil, &got); err != nil {
				return "", err
			}
			return "published to " + d.Kind + at(got.Publication.RemoteURL), nil
		case "queued", "running", "retry_scheduled":
		default:
			return "", fmt.Errorf("publication %s: %s %s", op.Status, deref(op.Error), deref(op.Message))
		}
		if !time.Now().Before(deadline) {
			return "queued for " + d.Kind + "; not finished yet, check the editor", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		var got struct {
			Operation operation `json:"operation"`
		}
		if _, err := c.do(ctx, "GET", "/v1/operations/"+op.ID, nil, &got); err != nil {
			return "", err
		}
		op = got.Operation
	}
}

func at(u *string) string {
	if u == nil || *u == "" {
		return ""
	}
	return " at " + *u
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
