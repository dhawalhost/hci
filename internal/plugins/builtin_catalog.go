package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// ErrSettings: a bundled plugin was given settings it cannot use.
var ErrSettings = errors.New("a setting is missing or not valid")

var allEvents = []string{"revision.created", "publication.requested", "publication.published", "publication.failed"}
var liveEvents = []string{"publication.published", "publication.failed"}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// status words for the plugins that tell the owner what happened.
func outcome(x Exec) (subject, text string, err error) {
	switch x.Env.Type {
	case "publication.published":
		if x.HavePost && x.Post.Title != "" {
			return "Published: " + x.Post.Title, "New post: " + announcement(x), nil
		}
		return "A post was published", "A post was published.", nil
	case "publication.failed":
		what := "Publishing a post failed"
		if x.HavePost && x.Post.Title != "" {
			what = "Publishing failed: " + x.Post.Title
		}
		return what, what + ". Open the editor to see why.", nil
	}
	return "", "", fmt.Errorf("%w: this plugin does not handle %s", ErrBuiltinRefused, x.Env.Type)
}

var builtins = []Builtin{
	{
		Name:    "chat-notice",
		Title:   "Chat notice",
		Summary: "Posts a short message to a Slack or Discord channel when a post goes live or fails to publish.",
		Detail:  "One message per event, with the post's title and link. Nothing else from the post leaves HCI.",
		Settings: []Setting{{Name: "url", Label: "Incoming webhook address", Type: TypeURL,
			Placeholder: "https://hooks.slack.com/services/… or https://discord.com/api/webhooks/…",
			Help:        "In Slack: Apps, Incoming Webhooks, add one to a channel. In Discord: channel settings, Integrations, Webhooks."}},
		Events: liveEvents,
		Send: func(ctx context.Context, x Exec) error {
			_, text, err := outcome(x)
			if err != nil {
				return err
			}
			// Slack reads "text", Discord reads "content"; each ignores the other.
			_, err = postJSON(ctx, x.HTTP, x.Cfg["url"], map[string]string{"text": text, "content": text}, nil)
			return err
		},
		Test: func(ctx context.Context, x Exec) error {
			msg := "HCI is connected. You will hear here when a post is published or fails."
			_, err := postJSON(ctx, x.HTTP, x.Cfg["url"], map[string]string{"text": msg, "content": msg}, nil)
			return err
		},
	},
	{
		Name:      "email-me",
		Suggested: true,
		Title:     "Email me",
		Summary:   "Emails you when a post goes live or fails to publish.",
		Detail:    "One email per event, with the post's title and link. It is sent from the same mail account as your newsletter.",
		Settings: []Setting{{Name: "to", Label: "Your email address", Type: TypeEmail, Placeholder: "you@example.com",
			Help: "Mail is sent through the server's mail settings (HCI_SMTP_*). If those are not set, nothing can be sent."}},
		Events: liveEvents,
		Send: func(ctx context.Context, x Exec) error {
			if x.Mail == nil {
				return fmt.Errorf("%w: the server has no mail settings", ErrBuiltinRefused)
			}
			subject, text, err := outcome(x)
			if err != nil {
				return err
			}
			if err := x.Mail.Send(ctx, x.Cfg["to"], "HCI: "+subject, text); err != nil {
				return &errRetry{msg: truncate("mail failed: " + err.Error())}
			}
			return nil
		},
		Test: func(ctx context.Context, x Exec) error {
			if x.Mail == nil {
				return nil
			}
			return x.Mail.Send(ctx, x.Cfg["to"], "HCI is connected", "You will get an email here when a post is published or fails.")
		},
	},
	{
		Name:    "telegram-notice",
		Title:   "Telegram notice",
		Summary: "Sends a Telegram message when a post goes live or fails to publish.",
		Detail:  "One message per event, with the post's title and link, from a bot you create.",
		Settings: []Setting{
			{Name: "token", Label: "Bot token", Type: TypeSecret, Placeholder: "123456:ABC…",
				Help: "Talk to @BotFather on Telegram, send /newbot, and copy the token it gives you."},
			{Name: "chat", Label: "Chat id", Type: TypeText, Placeholder: "123456789",
				Help: "Send your bot a message, then open https://api.telegram.org/bot<token>/getUpdates and copy the chat id."},
		},
		Events: liveEvents,
		Send: func(ctx context.Context, x Exec) error {
			_, text, err := outcome(x)
			if err != nil {
				return err
			}
			return telegram(ctx, x, text)
		},
		Test: func(ctx context.Context, x Exec) error {
			return telegram(ctx, x, "HCI is connected. You will hear here when a post is published or fails.")
		},
	},
	{
		Name:      "indexnow",
		Title:     "Search ping",
		Summary:   "Tells Bing, Yandex and other search engines about a new post the moment it goes live (IndexNow).",
		Detail:    "Sends the post's address only, once, when it goes live on your blog. HCI makes up the key and your blog serves it, so there is nothing to set up.",
		Settings:  []Setting{{Name: "key", Generated: true}},
		Events:    []string{"publication.published"},
		OwnedOnly: true,
		PublicKey: "key",
		Send: func(ctx context.Context, x Exec) error {
			u, err := url.Parse(x.Post.URL)
			if err != nil || u.Host == "" {
				return fmt.Errorf("%w: the post has no public address", ErrBuiltinRefused)
			}
			return indexNow(ctx, x, u.Scheme+"://"+u.Host, []string{x.Post.URL})
		},
		Test: func(ctx context.Context, x Exec) error {
			if x.BlogURL == "" {
				return nil
			}
			// The blog must serve the key, or search engines will refuse the ping.
			body, err := get(ctx, x.HTTP, strings.TrimRight(x.BlogURL, "/")+"/indexnow/"+x.Cfg["key"]+".txt", nil)
			if err != nil || strings.TrimSpace(string(body)) != x.Cfg["key"] {
				return fmt.Errorf("%w: your blog does not serve the key yet. Deploy the latest version and try again", ErrBuiltinRefused)
			}
			return nil
		},
	},
	{
		Name:      "cache-purge",
		Suggested: true,
		Title:     "Cloudflare cache purge",
		Summary:   "Clears Cloudflare's cache for a post and the blog home page when the post goes live.",
		Detail:    "So readers see the new post at once instead of an old copy. Only the addresses of the post and the home page are sent.",
		Settings: []Setting{
			{Name: "token", Label: "API token", Type: TypeSecret, Placeholder: "Cloudflare API token",
				Help: "Cloudflare dashboard, My Profile, API Tokens, create one with the permission Zone, Cache Purge, Purge, for your zone only."},
			{Name: "zone", Label: "Zone id", Type: TypeText, Placeholder: "32 characters",
				Help: "On your domain's Overview page in Cloudflare, lower right."},
		},
		Events:    []string{"publication.published"},
		OwnedOnly: true,
		Send: func(ctx context.Context, x Exec) error {
			u, err := url.Parse(x.Post.URL)
			if err != nil || u.Host == "" {
				return fmt.Errorf("%w: the post has no public address", ErrBuiltinRefused)
			}
			_, err = postJSON(ctx, x.HTTP, cloudflareAPI+"/zones/"+url.PathEscape(x.Cfg["zone"])+"/purge_cache",
				map[string][]string{"files": {x.Post.URL, u.Scheme + "://" + u.Host + "/", u.Scheme + "://" + u.Host + "/feed.xml"}},
				map[string]string{"Authorization": "Bearer " + x.Cfg["token"]})
			return err
		},
		Test: func(ctx context.Context, x Exec) error {
			// Verifying the token needs no permission, so a purge-only token passes.
			_, err := get(ctx, x.HTTP, cloudflareAPI+"/user/tokens/verify",
				map[string]string{"Authorization": "Bearer " + x.Cfg["token"]})
			return err
		},
	},
	{
		Name:    "mastodon-post",
		Title:   "Mastodon announcement",
		Summary: "Posts a new blog post's title and link to your Mastodon account when it goes live.",
		Detail:  "This one shares the post's title and public link, because that is what a public announcement is.",
		Settings: []Setting{
			{Name: "instance", Label: "Your server", Type: TypeURL, Placeholder: "https://mastodon.social",
				Help: "The address of the Mastodon server your account is on."},
			{Name: "token", Label: "Access token", Type: TypeSecret, Placeholder: "token",
				Help: "On your server: Preferences, Development, New application. Allow only write:statuses and read:accounts, and copy “Your access token”."},
		},
		Events:    []string{"publication.published"},
		OwnedOnly: true,
		Send: func(ctx context.Context, x Exec) error {
			status := clip(x.Post.Title, 400) + "\n" + x.Post.URL
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.Cfg["instance"]+"/api/v1/statuses",
				strings.NewReader(url.Values{"status": {status}, "visibility": {"public"}}.Encode()))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Authorization", "Bearer "+x.Cfg["token"])
			if x.Key != "" {
				req.Header.Set("Idempotency-Key", x.Key)
			}
			_, err = call(ctx, x.HTTP, req)
			return err
		},
		Test: func(ctx context.Context, x Exec) error {
			_, err := get(ctx, x.HTTP, x.Cfg["instance"]+"/api/v1/accounts/verify_credentials",
				map[string]string{"Authorization": "Bearer " + x.Cfg["token"]})
			return err
		},
	},
	{
		Name:    "bluesky-post",
		Title:   "Bluesky announcement",
		Summary: "Posts a new blog post's title and link to your Bluesky account when it goes live.",
		Detail:  "This one shares the post's title and public link, because that is what a public announcement is.",
		Settings: []Setting{
			{Name: "handle", Label: "Your handle", Type: TypeText, Placeholder: "you.bsky.social"},
			{Name: "password", Label: "App password", Type: TypeSecret, Placeholder: "xxxx-xxxx-xxxx-xxxx",
				Help: "Bluesky, Settings, Privacy and security, App passwords. Never use your real password."},
		},
		Events:    []string{"publication.published"},
		OwnedOnly: true,
		Send: func(ctx context.Context, x Exec) error {
			sess, err := bskySession(ctx, x)
			if err != nil {
				return err
			}
			title := clip(x.Post.Title, 240)
			text := title + "\n" + x.Post.URL
			start := len(title) + 1
			rec := map[string]any{"$type": "app.bsky.feed.post", "text": text, "createdAt": x.Env.OccurredAt.UTC().Format("2006-01-02T15:04:05.000Z"),
				"facets": []any{map[string]any{
					"index":    map[string]int{"byteStart": start, "byteEnd": start + len(x.Post.URL)},
					"features": []any{map[string]string{"$type": "app.bsky.richtext.facet#link", "uri": x.Post.URL}},
				}}}
			_, err = postJSON(ctx, x.HTTP, bskyHost+"/xrpc/com.atproto.repo.createRecord",
				map[string]any{"repo": sess.DID, "collection": "app.bsky.feed.post", "record": rec},
				map[string]string{"Authorization": "Bearer " + sess.Token})
			return err
		},
		Test: func(ctx context.Context, x Exec) error {
			_, err := bskySession(ctx, x)
			return err
		},
	},
	{
		Name:    "webhook",
		Title:   "Webhook",
		Summary: "Sends every event as JSON to an address you choose, so Zapier, Make, n8n or your own server can react.",
		Detail:  "The body is the event itself: its id, type, time and the ids it concerns. Retries reuse the Idempotency-Key header, so a receiver can ignore repeats.",
		Settings: []Setting{{Name: "url", Label: "Address to send events to", Type: TypeURL, Placeholder: "https://hooks.zapier.com/hooks/catch/…",
			Help: "Anything that accepts a JSON POST works. Treat the address as a password: anyone who has it can send you events."}},
		Events: allEvents,
		Send: func(ctx context.Context, x Exec) error {
			headers := map[string]string{"X-Webhook-Event": x.Env.Type}
			if x.Key != "" {
				headers["Idempotency-Key"] = x.Key
			}
			_, err := postJSON(ctx, x.HTTP, x.Cfg["url"], x.Env, headers)
			return err
		},
		Test: func(ctx context.Context, x Exec) error {
			_, err := postJSON(ctx, x.HTTP, x.Cfg["url"], map[string]any{"type": "hci.connected", "data": map[string]any{}}, nil)
			return err
		},
	},
}

func telegram(ctx context.Context, x Exec, text string) error {
	_, err := postJSON(ctx, x.HTTP, telegramAPI+"/bot"+x.Cfg["token"]+"/sendMessage",
		map[string]any{"chat_id": x.Cfg["chat"], "text": text}, nil)
	return err
}

func indexNow(ctx context.Context, x Exec, site string, urls []string) error {
	u, _ := url.Parse(site)
	_, err := postJSON(ctx, x.HTTP, indexNowAPI, map[string]any{
		"host": u.Host, "key": x.Cfg["key"], "keyLocation": site + "/indexnow/" + x.Cfg["key"] + ".txt", "urlList": urls}, nil)
	return err
}

// Where the services live. Variables so tests can point them at a local server.
var (
	telegramAPI   = "https://api.telegram.org"
	cloudflareAPI = "https://api.cloudflare.com/client/v4"
	indexNowAPI   = "https://api.indexnow.org/IndexNow"
	bskyHost      = "https://bsky.social"
)

type bskySess struct{ DID, Token string }

func bskySession(ctx context.Context, x Exec) (bskySess, error) {
	body, err := postJSON(ctx, x.HTTP, bskyHost+"/xrpc/com.atproto.server.createSession",
		map[string]string{"identifier": x.Cfg["handle"], "password": x.Cfg["password"]}, nil)
	if err != nil {
		return bskySess{}, err
	}
	var out struct {
		DID string `json:"did"`
		JWT string `json:"accessJwt"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.DID == "" || out.JWT == "" {
		return bskySess{}, fmt.Errorf("%w: Bluesky did not return a session", ErrBuiltinRefused)
	}
	return bskySess{DID: out.DID, Token: out.JWT}, nil
}
