# The API

Programs can work with HCI in three ways:

| You want to | Use | Needs a key |
|---|---|---|
| Show published posts somewhere else | the [read API](#read-published-posts) of your blog | no |
| Write, publish, or manage readers and settings | the [editor's API](#work-with-the-editor) | yes |
| Hear that something happened | a [webhook](#hear-what-happens) | no |

Below, `blog.example` is your blog and `write.example` is your editor. The Developers page of the editor (under More)
shows both addresses as they are for you. Every address of the editor's API is in [openapi.yaml](../api/openapi.yaml).

## Read published posts

`GET https://blog.example/api/v1/…` gives what everybody may read, as JSON. Pages of other sites may call it too.

| Address | Gives |
|---|---|
| `/posts` | posts, newest first, without their text |
| `/posts/{slug}`, `/pages/{slug}` | one, with its text as `html` |
| `/pages`, `/topics`, `/authors`, `/site` | the other pages, the topics with counts, the authors, and the blog's name and menu |

`/posts` takes `limit` (1 to 100, 15 when left out), `page`, `topic`, `author`, `q` to search, and `include=html` to add the
texts. The answer has `total` and `next_page`, which is empty on the last page.

A post that is not for everybody has `access` set to `some`, and gives only its open part. A post that was taken down
answers 410. Answers may be up to a minute old, and carry an `ETag`: send it back as `If-None-Match` to get a 304 when
nothing changed.

## Work with the editor

### Keys

On the Developers page choose a name and what the key may do, then copy it. It is shown once; HCI keeps only a hash.
Send it with every request:

```bash
curl -H "Authorization: Bearer $HCI_KEY" https://write.example/api/v1/me
```

| Permission | Opens |
|---|---|
| `read` | posts and their versions, drafts too |
| `write` | saving drafts, and asking for them to be published |
| `publish` | publishing posts and taking them down |
| `readers` | subscribers, labels, newsletters and comments |
| `settings` | how the blog is set up |
| `webhooks` | adding and removing webhooks |

- Give a key only what its program needs, and use one key for each program. You can stop one without touching the others.
- Keep keys on servers. Anybody can read a key that is in a web page.
- A key for an AI assistant can only read and write drafts. A person approves what goes public. It also opens the
  connector for AI apps at `https://write.example/mcp`, which speaks MCP over HTTP. Apps that can sign in need no key.
- What a key does is in the activity log under the key's name.
- No key can add destinations, connect accounts, change the team or make other keys. Those stay in the editor.

### Posts

| Request | Does |
|---|---|
| `POST /posts` | saves a draft: `title`, `markdown`, and if you like `slug`, `description`, `tags`, `cover`, `access` |
| `GET /posts/{id}` | the latest version and where it is published |
| `PATCH /posts/{id}` | saves a new version. Send the `revision_id` you read and only what changes |
| `POST /posts/{id}/publish` | sends the latest version to your blog, or to the `destinations` you name |
| `POST /posts/{id}/unpublish` | takes it down |
| `GET /assets`, `GET /destinations` | lists posts, and the places you can publish to |

```bash
curl -X POST https://write.example/api/v1/posts \
  -H "Authorization: Bearer $HCI_KEY" -H "Content-Type: application/json" -H "Idempotency-Key: release-1.4" \
  -d '{"title": "Version 1.4", "markdown": "What is new…", "tags": ["releases"]}'
```

- `Idempotency-Key` makes a repeat harmless: the same key with the same body gives the first answer again.
- If somebody saved after you read the post, `PATCH` answers 409 `revision_base_stale`. Your version is kept and waits as
  a conflict in the editor; nothing is overwritten.
- Publishing answers 202: it is on its way. Follow it with `GET /operations/{id}`, or with a webhook.
- `access` holds `members` or labels. Left out, the post is for everybody.

### Readers

| Request | Does |
|---|---|
| `GET /subscribers` | a page of them; `q`, `status`, `label`, `since` (a date) and `before` (the last id you got) |
| `POST /subscribers` | adds `email`, with `name` and `labels`. `consent` is required: how the person agreed |
| `GET`, `PATCH`, `DELETE /subscribers/{id}` | reads one; changes `name` or `labels`, or sets `status` to `unsubscribed`; deletes one |
| `GET /labels`, `GET /newsletters` | with the number of readers in each |
| `GET /comments` | `approved=false` for the ones that wait |
| `PATCH`, `DELETE /comments/{id}` | `approved: true`, or a `reply`; deletes one |

The API cannot bring back somebody who unsubscribed. Only that person can.

### Settings

`GET /settings` gives them all. `PATCH /settings` replaces the ones you send and leaves the rest: colour, logo, fonts, menu,
announcement, topics, recommended sites, redirects, theme options, collections, the home page, the podcast and the effect. A list is
replaced whole, so read it, change it, and send it back. The same checks run as in the editor.

### When something is wrong

Errors look like `{"error": {"code": "…", "message": "…"}, "request_id": "…"}`. 401: no key, or a stopped one. 403: the key may
not do this. 409: somebody was faster. 422: the message says what to change.

## Hear what happens

A webhook sends a small JSON message to your address when something you chose happens. Add one on the Developers page.
HCI sends a test (`hci.connected`) first and adds nothing if your address refuses it.

```json
{ "id": "01J…", "type": "subscriber.confirmed", "workspace_id": "01J…", "aggregate_id": "01J…",
  "occurred_at": "2026-12-25T09:00:00Z", "data": { "subscriber_id": 42 } }
```

Messages hold ids, never names, email addresses or text. Ask the API for the rest with a key. The 25 events and what each
carries are in [PLUGINS.md](PLUGINS.md#events).

**Check that a message is from your blog.** You see a signing secret once, when you add the webhook. The header
`X-Webhook-Signature` is the hex HMAC-SHA256, with that secret, of `X-Webhook-Timestamp`, a dot, and the body exactly as
it arrived. Refuse messages older than five minutes. The JavaScript client does all of this in `verifyWebhook`.

Answer with any 2xx within 10 seconds. Otherwise HCI tries again, up to 8 times over about an hour. The same message
can come twice; its `id` stays the same. The webhook's own page shows what was delivered and what failed.

## The JavaScript client

One file without dependencies, served by your blog, for browsers, Node 18 or later, Deno and Bun:

```js
import { Blog } from "https://blog.example/api/client.js";

const blog = new Blog("https://blog.example");
const { posts } = await blog.posts({ topic: "go", limit: 5 });
```

Node does not load modules from an address, so save the file in your project there. On a server you can also use a key:

```js
import { Editor, verifyWebhook } from "./client.js";

const editor = new Editor("https://write.example", process.env.HCI_KEY);
const { post } = await editor.createPost({ title: "Hello", markdown: "From a script." });
await editor.publish(post.id);
```

## n8n and Zapier

There is no app in their catalogues. Their general steps are enough. These steps were not
tried with real accounts, and names in the two products may differ.

**When something happens in HCI, do something elsewhere**

1. n8n: add a *Webhook* node, method POST, and copy its production URL. Zapier: choose *Webhooks by Zapier*, *Catch Hook*, and copy its
   address. Zapier may ask for a paid plan for this step.
2. In the editor open More, Developers, *Add a webhook*. Paste the address, choose the events, and add it. The test message
   gives the tool an example to work with. In n8n the workflow must be active for its production URL to answer.
3. If you need more than ids, add a request to the API with a key, such as `GET /subscribers/{{ subscriber_id }}`.

**When something happens elsewhere, do something in HCI**

1. Make a key that may do only this one thing.
2. n8n: an *HTTP Request* node with *Header Auth*, name `Authorization`, value `Bearer ` and the key. Zapier: *Webhooks by Zapier*,
   *Custom Request*, with the same header.
3. For example, `POST https://write.example/api/v1/subscribers` with `{"email": "…", "consent": "bought in our shop and ticked the
   box"}`.

A tool that adds webhooks by itself needs the `webhooks` permission: `POST /webhooks` with `url` and `events`, and
`DELETE /webhooks/{id}` when it is switched off. These get no test message.

## Storage, cache and sign-in

These are chosen by whoever installs HCI, not through the API:

- **Files** are kept in the database, or in any S3-compatible bucket: see [deploy/README.md](../deploy/README.md#files).
- **Sign-in** to the editor works with any OpenID Connect provider: `HCI_ADMIN_OIDC_ISSUER` and its client id and secret.
- **Cache**: pages carry ordinary HTTP cache headers, so any CDN works. The Cloudflare plugin clears its cache when a post
  changes.
