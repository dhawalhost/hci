# Writing an HCI plugin

Most owners never need to write one. HCI ships these, and the editor's Plugins page adds them in a minute, with
a test before anything is saved:

| Plugin | What it does | You need |
| --- | --- | --- |
| Search ping | Tells Bing, Yandex and others about a new post (IndexNow) | nothing: HCI makes the key and your blog serves it |
| Email me | Emails you when a post goes live or fails | your address; the server's mail settings |
| Cloudflare cache purge | Clears the cache for the post and home page | an API token and zone id |
| Chat notice | A Slack or Discord message | an incoming webhook address |
| Telegram notice | A Telegram message | a bot token and chat id |
| Mastodon / Bluesky announcement | Posts the title and link | an access token / an app password |
| Webhook | Every event as JSON to any address (Zapier, Make, n8n) | an address |

These run inside HCI and use the same install, delivery, retry and audit path as any plugin. Settings are kept
encrypted and never shown again. Only the announcement plugins and the notices see a post's title and public link,
and only because you added them; plugins that run elsewhere still receive ids only.

Places to publish (WordPress, Ghost, Hashnode, DEV.to) are added on the Connections page, not here.

Write a plugin only for something these do not cover.

A plugin is a small web server that you run yourself, in any language. HCI calls it over HTTPS. It can do two things:

- **Hear about events** (a revision was saved, a publication finished or failed).
- **Provide a destination**: a place HCI can publish a post to, next to your own blog and the built-in sites.

A plugin never runs inside HCI, never gets a database or API token from HCI, and does nothing until the owner approves
it on the Plugins page.

Two samples to copy from, both passing every check below:

| Sample | Language | Provides |
|---|---|---|
| [`examples/plugins/go-events`](../examples/plugins/go-events) | Go, standard library only | events |
| [`examples/plugins/node-destination`](../examples/plugins/node-destination) | Node, no packages | a destination |

## The shortest path

1. Serve a manifest at `/.well-known/hci-plugin.json` (below).
2. In the editor open More, then Plugins, and paste your plugin's `https://` address. HCI shows a signing secret once.
   Give it to your plugin as `HCI_PLUGIN_SECRET` (or however you keep secrets).
3. Check your plugin before you approve it:

   ```bash
   HCI_PLUGIN_SECRET=<the secret> hci plugin test https://plugin.example.com
   ```

   While building on your own machine, add `--local` to allow `http://127.0.0.1:...`. The secret is read from the
   environment only, never from a flag.
4. Approve it on the Plugins page. For a destination, add an account or site name; it then shows up when you publish.

`hci plugin test` exits with 0 when every check passes, 1 when any fails and 2 when it was used wrongly.

## The manifest

```json
{
  "schema": 1,
  "name": "event-log",
  "version": "1.0.0",
  "description": "Writes a line for every event HCI sends.",
  "provides": ["events"],
  "events": ["revision.created", "publication.published"],
  "scopes": ["read"]
}
```

The schema is [`hci-plugin.schema.json`](hci-plugin.schema.json); a test keeps it in step with HCI's own checks. HCI
refuses a manifest the schema refuses, a manifest over 16 KiB, and any field it does not know. Highlights:

- `name`: 3 to 32 lowercase letters, digits or dashes. It identifies the plugin, so a different name at the same address
  is refused as a different plugin.
- `provides`: `events`, `destination` or both. List `events` exactly when you provide events, and `destination` exactly
  when you provide a destination.
- `destination.kind`: lowercase letters, digits and underscores, 3 to 32. It cannot be `owned_blog`, `ownedblog`,
  `devto`, `wordpress`, `ghost` or `hashnode`. `config_fields` are labels for the owner; only the account or site name is sent to the plugin.
- `scopes`: `read`, `draft`, `request_publish`. The owner sees what you ask for in plain words. Asking for more in a later
  version puts the plugin back to waiting for approval.

## Every request is signed

HCI sends `X-Webhook-Timestamp` (Unix seconds) and `X-Webhook-Signature`: the lowercase hex HMAC-SHA256, keyed with the
signing secret, of `timestamp + "." + body`. Your plugin must:

1. Compute the same value over the raw body and compare in constant time.
2. Refuse timestamps more than five minutes from now, so a copied request cannot be played back.
3. Answer 401 or 403 and do nothing when either check fails.

`hci plugin test` sends a wrong signature, no signature and an old, correctly signed request, and fails a plugin that does
not refuse all three. Test vector: body `{"id":"x"}`, timestamp `1766048400`, secret `s3cret` gives
`b5aeaf002cb7f9aa074925f630358d90efba37be41169044f1c7691c3a8e67dc`. The format matches the `webhook` package of
gokit, so its helpers verify HCI's requests.

## Events

`POST /hci/events` with `X-Webhook-Event` and `Idempotency-Key` (the delivery id). The body:

```json
{ "id": "01J...", "type": "revision.created", "workspace_id": "01J...", "occurred_at": "2026-12-18T09:00:00Z",
  "aggregate_id": "01J...", "data": { "asset_id": "01J...", "revision_id": "01J...", "sequence": 3, "content_hash": "sha256:..." } }
```

| Event | `data` carries |
|---|---|
| `revision.created` | `asset_id`, `revision_id`, `sequence`, `content_hash` |
| `post.scheduled` | `asset_id`, `revision_id`, `publish_at` |
| `post.unscheduled` | `asset_id` |
| `publication.requested` | `asset_id`, `revision_id`, `destination_id` |
| `publication.approved` | `request_id`, `asset_id`, `revision_id`, `destination_id` |
| `publication.rejected` | `request_id`, `asset_id`, `revision_id`, `destination_id` |
| `publication.published` | `revision_id`, `content_hash`, `publication_status`, `remote_content_id` |
| `publication.failed` | `publication_status` |
| `publication.unpublished` | `publication_status`, `remote_content_id` |
| `publication.out_of_sync` | `publication_status`, `reason` |
| `conflict.opened` | `conflict_id`, `asset_id` |
| `conflict.closed` | `conflict_id`, `asset_id`, `status` |
| `subscriber.confirmed` | `subscriber_id` |
| `subscriber.left` | `subscriber_id` |
| `subscriber.deleted` | `subscriber_id` |
| `subscriber.labelled` | `subscriber_id`, `label_id` |
| `subscriber.unlabelled` | `subscriber_id`, `label_id` |
| `member.joined` | `subscriber_id` |
| `comment.created` | `comment_id`, `post_id`, `approved` |
| `comment.approved` | `comment_id`, `post_id` |
| `comment.deleted` | `comment_id`, `post_id` |
| `newsletter.started` | `post_id` |
| `file.added` | `file_id` |
| `site.changed` | `part` |
| `staff.joined` | `staff_id` |

Events carry identifiers and hashes, never article text, titles, subscriber addresses or error text. A plugin that needs
more asks the [API](API.md) with a key the owner gave it. The events about readers, comments, files, settings and the team
are written down only while something listens for them, and importing a list sends none.

If you only want the messages, you need no plugin: add a [webhook](API.md#hear-what-happens). It gets the same body and signature
at an address of your choice.

Answer any 2xx once you have taken the event. Delivery is **at least once**: the same event can arrive again, so
remember `id` (or the `Idempotency-Key`) and do the work once. A 408, 429, 5xx or no answer within 10 seconds is retried
after 30 seconds, doubling up to an hour, up to 8 attempts. Any other 4xx is final. A plugin that keeps failing is
paused for a moment by a circuit breaker, and events are not dropped meanwhile. Events that happen while a plugin is off
are not sent later.

## A destination

HCI calls `POST /hci/destination/{method}` with a JSON body, signed as above. Writes also carry `Idempotency-Key`, the
operation reference. Bodies and answers are the `Wire*` types in
[`internal/plugins/adapter.go`](../internal/plugins/adapter.go); the Node sample is a complete worked example.

| Method | Body | Answer |
|---|---|---|
| `capabilities` | `{}` | `update`, `delete`, `idempotency_reference`, `optimistic_concurrency`, `draft`, `canonical_url`, `unsupported_blocks` |
| `fingerprint` | publish request | `{"content_hash"}`: what `get` reports once this request is delivered |
| `create`, `update` | publish request with the article's canonical `document` | `remote_id`, `url`, `version_token`, `content_hash`, `slug`, `draft` |
| `delete` | `remote_id`, `operation_ref` | 2xx |
| `get`, `get_draft` | `remote_id` | the same shape; 404 when absent (a draft is hidden from `get`) |
| `find` | `reference` | `{"found": bool, "remote": ...}`: what an earlier attempt with that operation reference wrote |

The promises HCI relies on, each checked by `hci plugin test`:

- `fingerprint` and `get` agree after a delivery, so HCI can tell that the remote has the version it sent.
- The same `operation_ref` never makes two articles. A reply can be lost, so HCI may repeat a create; `find` lets it ask
  what landed.
- `update` with a stale `expected_version_token` is refused (409), never overwritten. Someone may have edited the post
  there.
- A draft is not public: `get` says 404, `get_draft` finds it.
- Deleting removes it, and an unknown id is a 404.

### Saying what went wrong

Answer with an HTTP status and, optionally, `{"error": {"class", "code", "message", "retry_after_seconds"}}`. HCI acts on
what *may have happened*:

| Class | Use it when | HCI |
|---|---|---|
| `retryable` | nothing was done | tries again later |
| `rate_limited` | you are being limited (send `Retry-After` or `retry_after_seconds`) | waits, then tries again |
| `ambiguous` | the change may have been applied | asks `find` before sending again |
| `terminal` | the request can never work | stops and shows the owner |
| `auth` | your credentials for the remote service are bad | stops and shows the owner |
| `unsupported` | you cannot do this | stops |
| `not_found`, `remote_changed` | the article is gone, or changed there | reconciles with the owner |

Without a class the status decides: 401 and 403 auth, 404 not found, 409 and 412 remote changed, 429 rate limited,
501 unsupported, other 5xx ambiguous, any other 4xx terminal. Cannot connect: retryable (nothing was sent). A timeout or
cut connection after the request went out: ambiguous.

The credentials for the remote service (an API key for your CMS) stay inside your plugin. HCI stores none for a plugin
destination and refuses to save one.

## Limits and good manners

- Answers over 1 MiB are refused. Calls time out after 10 seconds (destination calls: 30 seconds).
- HCI calls only public `https://` addresses: no redirects, no proxies, no private or loopback addresses (checked again
  at connection time, so a changed DNS record cannot slip through). `--local` relaxes this for `hci plugin test` only.
- Keep the signing secret out of logs. You can make a new one on the plugin's page; the old one stops at once.
- Do not log article bodies.
- A plugin with destinations cannot be removed while posts may be published through it; turn it off instead.

## Changing a plugin

Bump `version` when you release. HCI reads the manifest again when the owner asks; a change of `name` or destination
`kind` is refused (install it as a new plugin), and new scopes need approval again.
