package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/dhawalhost/hci/internal/identity"
)

// BuiltinPrefix marks a plugin that ships inside HCI. Its "address" is
// BuiltinPrefix + its name and there is no server to call. Its settings are kept
// together, as JSON, in the secret store in the place of a signing secret: they
// often hold a token.
const BuiltinPrefix = "builtin:"

// IsBuiltin says whether a plugin's base address names a bundled plugin.
func IsBuiltin(base string) bool { return strings.HasPrefix(base, BuiltinPrefix) }

// Setting types.
const (
	TypeText   = "text"
	TypeURL    = "url"
	TypeEmail  = "email"
	TypeSecret = "secret"
)

// Setting is one thing the owner fills in to add a bundled plugin.
type Setting struct {
	Name, Label, Placeholder, Help string
	Type                           string
	Optional                       bool
	// Generated settings are made by HCI, not asked for.
	Generated bool
}

// Post is what a bundled plugin may know about the post an event concerns. It is
// handed only to plugins that ship with HCI and that the owner added with their
// own settings; external plugins still receive ids only.
type Post struct {
	Title string
	URL   string // public address at the destination; empty if unknown
	Kind  string // destination kind, such as owned_blog
}

// PostLookup finds the post behind a publication event.
type PostLookup interface {
	Post(ctx context.Context, ws, publication identity.ID) (Post, bool, error)
}

// Mailer sends one plain email.
type Mailer interface {
	Send(ctx context.Context, to, subject, text string) error
}

// Exec is everything a bundled plugin gets for one delivery, or for the test
// that runs when it is added.
type Exec struct {
	Cfg      map[string]string
	Env      Envelope
	Post     Post
	HavePost bool
	Key      string // Idempotency-Key of the delivery; empty in a test
	HTTP     *Client
	Mail     Mailer
	BlogURL  string
}

// Builtin describes a plugin that ships with HCI. Bundled plugins go through the
// same install, approval, delivery, retry and audit path as any other plugin;
// only the last hop differs: HCI makes the request itself.
type Builtin struct {
	Name     string
	Title    string
	Summary  string // one line for the catalog
	Detail   string // what it sends and when
	Settings []Setting
	Events   []string
	// Suggested plugins are the ones most blogs want first.
	Suggested bool
	// OwnedOnly: act only when the post went live on your own blog. Without it a
	// post published to DEV.to as well would be announced twice.
	OwnedOnly bool
	// NeedsPost: the plugin needs the title and address of the post.
	NeedsPost bool
	// PublicKey names a generated setting that must be served by the blog so a
	// third party can check it (IndexNow).
	PublicKey string
	// Send delivers one event. A retryable failure is an *errRetry.
	Send func(ctx context.Context, x Exec) error
	// Test proves the settings work, when the plugin is added. nil: nothing to test.
	Test func(ctx context.Context, x Exec) error
}

// Builtins lists the bundled plugins, in the order the page shows them.
func Builtins() []Builtin { return builtins }

// LookupBuiltin finds a bundled plugin by name.
func LookupBuiltin(name string) (Builtin, bool) {
	for _, b := range builtins {
		if b.Name == name {
			return b, true
		}
	}
	return Builtin{}, false
}

// BuiltinOf finds the bundled plugin an installed plugin is.
func BuiltinOf(p Plugin) (Builtin, bool) {
	if !IsBuiltin(p.BaseURL) {
		return Builtin{}, false
	}
	return LookupBuiltin(strings.TrimPrefix(p.BaseURL, BuiltinPrefix))
}

// Manifest is the manifest the bundled plugin would publish, were it a server.
func (b Builtin) Manifest() Manifest {
	return Manifest{Schema: SchemaVersion, Name: b.Name, Version: "1.0.0", Description: b.Summary,
		Provides: []string{ProvidesEvents}, Events: b.Events}
}

// Address is the base address stored for the plugin.
func (b Builtin) Address() string { return BuiltinPrefix + b.Name }

// Asked lists the settings the owner is asked for.
func (b Builtin) Asked() []Setting {
	var out []Setting
	for _, s := range b.Settings {
		if !s.Generated {
			out = append(out, s)
		}
	}
	return out
}

// Check validates what the owner typed and fills in generated settings. check
// validates web addresses, so the same rules apply as for any plugin address.
func (b Builtin) Check(values map[string]string, check func(string) (*url.URL, error)) (map[string]string, error) {
	cfg := map[string]string{}
	for _, s := range b.Settings {
		v := strings.TrimSpace(values[s.Name])
		switch {
		case s.Generated:
			buf := make([]byte, 16)
			if _, err := rand.Read(buf); err != nil {
				return nil, err
			}
			v = hex.EncodeToString(buf)
		case v == "" && s.Optional:
			continue
		case v == "":
			return nil, fmt.Errorf("%w: %s is needed", ErrSettings, s.Label)
		case len(v) > 2048:
			return nil, fmt.Errorf("%w: %s is too long", ErrSettings, s.Label)
		case s.Type == TypeURL:
			u, err := check(v)
			if err != nil {
				return nil, errors.Join(ErrBaseURLInvalid, err)
			}
			v = strings.TrimRight(u.String(), "/")
			if s.Name == "url" { // a webhook address may end in a slash that matters
				v = u.String()
			}
		case s.Type == TypeEmail:
			if !strings.Contains(v, "@") || strings.ContainsAny(v, " \r\n,;<>") {
				return nil, fmt.Errorf("%w: %s must be one email address", ErrSettings, s.Label)
			}
		}
		cfg[s.Name] = v
	}
	return cfg, nil
}

// ParseConfig reads the settings kept in the secret store. A bare address, as
// an early version stored it, reads as the "url" setting.
func ParseConfig(s string) map[string]string {
	cfg := map[string]string{}
	if strings.HasPrefix(strings.TrimSpace(s), "{") {
		_ = json.Unmarshal([]byte(s), &cfg)
		return cfg
	}
	cfg["url"] = s
	return cfg
}

// run sends one delivery of a bundled plugin and says whether it went through.
// skipped is true when the plugin deliberately did nothing for this event.
func (b Builtin) run(ctx context.Context, x Exec) (skipped bool, err error) {
	if b.NeedsPost || b.OwnedOnly {
		if !x.HavePost {
			return false, errors.New("the post could not be found")
		}
		if b.OwnedOnly && x.Post.Kind != "owned_blog" {
			return true, nil
		}
	}
	return false, b.Send(ctx, x)
}

// ---- helpers shared by the bundled plugins ----

// scrub removes the address from a network error: the address of a webhook, or
// the path of a bot token, must not end up in a log or on the page.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s failed: %w", strings.ToLower(ue.Op), ue.Err)
	}
	return err
}

// call makes one request and sorts the outcome the way the dispatcher expects:
// nil for 2xx, *errRetry for something worth another try, a plain error for a
// refusal. The body, up to 1 MiB, is returned.
func call(ctx context.Context, c *Client, req *http.Request) ([]byte, error) {
	req = req.WithContext(ctx)
	req.Header.Set("User-Agent", "hci-plugin-host")
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, ErrBlockedAddress) {
			return nil, scrub(err)
		}
		return nil, &errRetry{msg: truncate("request failed: " + scrub(err).Error())}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch s := resp.StatusCode; {
	case s >= 200 && s < 300:
		return body, nil
	case s == http.StatusRequestTimeout || s == http.StatusTooManyRequests || s >= 500:
		return body, &errRetry{status: s, msg: fmt.Sprintf("the service answered %d", s)}
	default:
		return body, fmt.Errorf("%w: the service answered %d", ErrBuiltinRefused, s)
	}
}

func postJSON(ctx context.Context, c *Client, target string, v any, headers map[string]string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return call(ctx, c, req)
}

func get(ctx context.Context, c *Client, target string, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return call(ctx, c, req)
}

// announcement is the line that tells people about a post.
func announcement(x Exec) string {
	if x.HavePost && x.Post.Title != "" {
		if x.Post.URL != "" {
			return x.Post.Title + "\n" + x.Post.URL
		}
		return x.Post.Title
	}
	return "A new post is live."
}

func str(v any) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return "unknown"
}
