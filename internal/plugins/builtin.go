package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// BuiltinPrefix marks a plugin that ships inside HCI. Its "address" is
// BuiltinPrefix + its name, there is no server to call, and the one setting it
// needs (a webhook address) is kept in the secret store like a signing secret.
const BuiltinPrefix = "builtin:"

// IsBuiltin says whether a plugin's base address names a bundled plugin.
func IsBuiltin(base string) bool { return strings.HasPrefix(base, BuiltinPrefix) }

// Builtin describes a plugin that ships with HCI. Bundled plugins go through the
// same install, approval, delivery, retry and audit path as any other plugin;
// only the last hop differs: HCI makes the request itself.
type Builtin struct {
	Name        string
	Title       string
	Summary     string // one line for the catalog
	Detail      string // what it sends and when
	Field       string // label of the one setting
	Placeholder string
	Help        string
	Events      []string
	// body is what is POSTed for an event, given the event's envelope.
	body func(env Envelope) (contentType string, payload []byte, err error)
	// hello is sent once when the plugin is added, to prove the address works.
	hello func() (contentType string, payload []byte)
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

var builtins = []Builtin{
	{
		Name:        "chat-notice",
		Title:       "Chat notice",
		Summary:     "Posts a short message to a Slack or Discord channel when a post goes live or fails to publish.",
		Detail:      "One line per event: that a revision was published, or that publishing failed. It carries no titles or text from your posts.",
		Field:       "Incoming webhook address",
		Placeholder: "https://hooks.slack.com/services/… or https://discord.com/api/webhooks/…",
		Help:        "In Slack: Apps, Incoming Webhooks, add one to a channel. In Discord: channel settings, Integrations, Webhooks.",
		Events:      []string{"publication.published", "publication.failed"},
		body: func(env Envelope) (string, []byte, error) {
			var msg string
			switch env.Type {
			case "publication.published":
				msg = "HCI: a post was published. Revision " + str(env.Data["revision_id"]) + "."
			case "publication.failed":
				msg = "HCI: publishing failed (" + str(env.Data["publication_status"]) + "). Open the editor to see why."
			default:
				return "", nil, fmt.Errorf("chat notice does not handle %s", env.Type)
			}
			return chat(msg)
		},
		hello: func() (string, []byte) {
			ct, b, _ := chat("HCI is connected. You will hear here when a post is published or fails.")
			return ct, b
		},
	},
	{
		Name:        "webhook",
		Title:       "Webhook",
		Summary:     "Sends every event as JSON to an address you choose, so Zapier, Make, n8n or your own server can react.",
		Detail:      "The body is the event itself: its id, type, time and the ids it concerns. Retries reuse the Idempotency-Key header, so a receiver can ignore repeats.",
		Field:       "Address to send events to",
		Placeholder: "https://hooks.zapier.com/hooks/catch/…",
		Help:        "Anything that accepts a JSON POST works. Treat the address as a password: anyone who has it can send you events.",
		Events:      []string{"revision.created", "publication.requested", "publication.published", "publication.failed"},
		body: func(env Envelope) (string, []byte, error) {
			b, err := json.Marshal(env)
			return "application/json", b, err
		},
		hello: func() (string, []byte) {
			return "application/json", []byte(`{"type":"hci.connected","data":{}}`)
		},
	},
}

func str(v any) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return "unknown"
}

// chat builds a message both Slack ("text") and Discord ("content") understand;
// each ignores the other's field.
func chat(msg string) (string, []byte, error) {
	b, err := json.Marshal(map[string]string{"text": msg, "content": msg})
	return "application/json", b, err
}

// request builds the POST for one delivery of a bundled plugin.
func (b Builtin) request(ctx context.Context, target string, dl Delivery) (*http.Request, error) {
	var env Envelope
	if err := json.Unmarshal(dl.Payload, &env); err != nil {
		return nil, err
	}
	ct, body, err := b.body(env)
	if err != nil {
		return nil, err
	}
	return b.post(ctx, target, ct, body, dl)
}

func (b Builtin) post(ctx context.Context, target, contentType string, body []byte, dl Delivery) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "hci-plugin-host")
	if dl.Event != "" {
		req.Header.Set("Idempotency-Key", dl.ID.String())
		req.Header.Set(HeaderEvent, dl.Event)
	}
	return req, nil
}

// Hello sends the one-off message that proves an address works. It runs when
// the plugin is added, so a wrong address is caught then and not on the day a
// post fails to publish.
func (b Builtin) Hello(ctx context.Context, c *Client, target string) error {
	ct, body := b.hello()
	req, err := b.post(ctx, target, ct, body, Delivery{})
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%w: it answered %d", ErrBuiltinRefused, resp.StatusCode)
	}
	return nil
}
