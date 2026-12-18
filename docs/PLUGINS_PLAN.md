# Plugin system plan

Status: approved 2026-12-18. All five slices built. Author guide: [PLUGINS.md](PLUGINS.md).

## Goal

Let the owner add destinations, automations and (later) editor actions without changing or redeploying the HCI
binary, while keeping every locked decision: workspace scoping, immutable revisions, no silent publish, explicit
merge, audit of every action.

## Where it plugs in today

- `publishing.Registry` maps a destination `Kind` to a `publishing.Adapter`. `devto` and `ownedblog` are compiled in.
  The `Adapter` contract already carries idempotency (`OperationRef`), optimistic concurrency and capability flags,
  so a remote plugin can implement it unchanged.
- `auth.Principal` already has an agent actor with scopes (`read`, `draft`, `request_publish`). A plugin that calls
  back into HCI is an agent with a token.
- `audit.Recorder` appends events in the caller's transaction. Plugin calls and installs use it.
- `internal/secrets` holds credentials. Plugin signing secrets go there, never in ordinary tables.

## Shape: out-of-process plugins over HTTPS

A plugin is a small web service plus a manifest. HCI never loads foreign code. A crashing or slow plugin cannot
take down the editor, the worker or the blog.

### Manifest (`GET {base_url}/.well-known/hci-plugin.json`)

```json
{
  "schema": 1,
  "name": "hashnode",
  "version": "0.1.0",
  "description": "Publish to Hashnode",
  "provides": ["destination", "events"],
  "events": ["publication.published", "revision.created"],
  "scopes": ["read"],
  "destination": { "kind": "hashnode", "config_fields": [{"name": "publication_id", "label": "Publication"}] }
}
```

`provides` is any of `destination`, `events`. `action` (editor-side transforms) is reserved for the AI slice.

### Three mechanisms, built in this order

1. **Signed webhooks (events).** Outbound `POST` signed the way gokit's `webhook` package signs: `X-Webhook-Signature` is the hex HMAC-SHA256 of
   `timestamp + "." + body` and `X-Webhook-Timestamp` is Unix seconds, so a Go plugin can verify with
   `webhook.InboundMiddleware` unchanged. Events:
   `revision.created`, `publication.requested`, `publication.published`, `publication.failed`,
   (`subscriber.confirmed` is deferred: sign-up confirms inside the public blog, which cannot queue deliveries). Payload carries ids, revision id, content hash and URL only, never bodies or addresses.
   The plugin reads content through the public API with its own scoped token. Delivery goes through an outbox
   table drained by the existing worker, with retry and backoff, so it respects Neon sleeping (wake on enqueue).
2. **Remote destinations.** A `plugin` adapter implements `publishing.Adapter` by calling the plugin:
   `POST /capabilities`, `/fingerprint`, `/create`, `/update`, `/delete`, `/get`, `/find`. Same request and response
   shapes as the Go structs, JSON encoded, same `OperationRef`. Registered at runtime as kind `plugin:<id>`. The
   worker already retries and reconciles, so a plugin that cannot dedupe says so in `capabilities`.
3. **Plugin tokens.** Installing a plugin issues an agent token limited to the scopes the owner approved. New
   scopes are added only when a feature needs them, for example `read_subscribers` (counts only, never addresses).

### Editor surface

A Plugins page next to Connections: install by URL, show the fetched manifest and requested scopes, owner approves,
enable or disable, see last delivery status and recent failures, rotate secret, remove. Adding a destination from a
plugin reuses the existing destination flow.

## What comes from gokit, and what does not

gokit (`github.com/dhawalhost/gokit`) is the owner's shared library. Checked against its source on 2026-12-18.

| gokit package | Use | Why |
|---|---|---|
| `circuitbreaker` | Yes, from slice 2 | No dependencies beyond the standard library. Wraps each plugin's calls. |
| `webhook` signing scheme | Yes, as a wire format | Same headers and HMAC, so plugin authors can verify with gokit. We do not import the package: it pulls zap, OpenTelemetry and uuid into every binary for two small functions. |
| `webhook` Dispatcher, `client` | No | They retry inside one call and make a new `Idempotency-Key` each `Dispatch`. Our deliveries are rows retried across worker runs and must keep one key. The client also builds its own logger. |
| `outbox` | No | It is GORM based. HCI uses pgx and its own unit of work, and already has a transactional outbox (`outbox_events`) that slice 2 drains. |
| `audit`, `idempotency`, `secrets`, `crypto/kms` | No | HCI has in-transaction audit, idempotency and an encrypted secret store (decision 77) that are bound to its workspace model. |
| `ratelimit`, `bulkhead` | Maybe later | Per-plugin concurrency caps in slice 2 or 3 if the breaker is not enough. |
| SSRF-safe client | Missing in gokit | No package guards outbound calls against private and metadata addresses. Built in `internal/plugins/safehttp.go`; a good candidate to move into gokit later so every service gets it. |

Importing gokit's core module raises the `go` directive to 1.26.11, so `Dockerfile` and CI move with it. That is why
slice 1 imports nothing from gokit; the bump lands with slice 2.

## How events travel (slice 2)

1. The thing happens inside a transaction that also writes an `outbox_events` row: the publishing service and worker
   already did this; a trigger on `content_revisions` now does it for every new revision, whichever path made it.
2. The worker drains the outbox. Its sink, `plugins.Fanout`, writes one `webhook_deliveries` row per enabled plugin that
   listens for the event. The row is unique per plugin and event, so a repeated outbox hand-over queues nothing twice.
3. `plugins.Dispatcher` claims due rows (a lease, so a crash leaves them to be found again), signs and POSTs to
   `{base_url}/hci/events`, and records the outcome. 2xx is delivered. 408, 429, 5xx and network errors retry with
   doubling backoff (30 s to 1 h, 8 attempts). Any other 4xx, or an address that is not allowed, fails at once.
4. Each plugin has its own gokit circuit breaker (5 failures, 30 s). While it is open no call is made and no attempt is
   counted.
5. Headers: `X-Webhook-Signature`, `X-Webhook-Timestamp`, `X-Webhook-Event`, and `Idempotency-Key` (the delivery id,
   the same on every retry). Delivery is at least once; a plugin dedupes on the key.
6. A plugin that is disabled when its turn comes has the delivery cancelled; events that happen while it is disabled are
   not queued. They are not replayed on re-enable.
7. After a commit the content service pokes the worker's wake address, so a revision reaches plugins in seconds even
   though the worker polls every 15 minutes.

Event names a plugin sees: `revision.created`, `publication.requested`, `publication.published`, `publication.failed`.
Each carries only the fields listed in `internal/plugins/events.go`.

Signing secret: 32 random bytes, hex, made at install and shown once. It lives in the encrypted secret store as
`PLUGIN_<id>`. Rotating replaces it at once; there is no grace period in which both work, so give the plugin the new
value before relying on the next delivery.

## Destination protocol (slice 3)

HCI calls `POST {base_url}/hci/destination/{method}` with a JSON body, signed like an event (`X-Webhook-Signature`,
`X-Webhook-Timestamp`). Writes also carry `Idempotency-Key`, the operation reference. The body types are `Wire*` in
`internal/plugins/adapter.go`; `internal/plugins/pluginstub` is a working reference.

| Method | Body | Answer |
|---|---|---|
| `capabilities` | `{}` | `update`, `delete`, `idempotency_reference`, `optimistic_concurrency`, `draft`, `canonical_url`, `unsupported_blocks` |
| `fingerprint` | publish request | `{"content_hash"}`: what `get` will report once this request is delivered |
| `create`, `update` | publish request, with the article's canonical document | remote (`remote_id`, `url`, `version_token`, `content_hash`, ...) |
| `delete` | `remote_id`, `operation_ref` | 2xx |
| `get`, `get_draft` | `remote_id` | remote; 404 when it does not exist (a draft is hidden from `get`) |
| `find` | `reference` | `{"found": bool, "remote": ...}`: what an earlier attempt with that operation reference wrote |

Errors: a plugin may answer `{"error":{"class","code","message","retry_after_seconds"}}` naming one of `retryable`,
`rate_limited`, `ambiguous`, `terminal`, `auth`, `unsupported`, `not_found`, `remote_changed`. Without a class the status
decides: 401/403 auth, 404 not found, 409/412 remote changed, 429 rate limited, 501 unsupported, 5xx ambiguous, any
other 4xx terminal. A failure to connect is retryable (nothing was sent); a timeout or cut connection is ambiguous, so
the worker reconciles with `find` before sending again. An open circuit is retryable and makes no call.

What a plugin must keep: `fingerprint` and `get` agree after a delivery; the same `operation_ref` never makes two
articles; `update` with a stale `expected_version_token` answers `remote_changed`. `conformance.Run` checks these
against any adapter; `hci plugin test` runs it, plus the host-side checks in `conformance.CheckPlugin`.

The destination kind in the manifest is the destination's kind in HCI (lowercase letters, digits, underscores), so a
plugin that provides `stub_pages` is what registering a destination of kind `stub_pages` reaches. Built-in kinds are
looked up first and reserved. The destination's `account_id` is passed to the plugin; credentials for the remote service
stay inside the plugin, so HCI stores no key for a plugin destination.

## The Plugins page (slice 4)

More, then Plugins (shown only where the server can keep secrets). The owner pastes a plugin's https address; HCI reads
`/.well-known/hci-plugin.json` and shows what the plugin asks for in plain words. Nothing is on until the owner
approves. Then: turn on or off, add the destination a plugin provides (the account or site name goes to the plugin),
see how many events were delivered, are waiting or failed, read the manifest again (a change that asks for more
approval puts the plugin back to waiting), make a new signing secret, remove.

The signing secret is shown once, in the page that answers the install (or the new-secret) request. It is not in a
redirect, a URL or a log, and cannot be shown again. Because that page answers a POST, reloading it would install
again and be refused as a duplicate; the page links back to the list instead. Removal needs a ticked box and is refused
while destinations of the plugin exist.

## Safety rules

- Owner approval to install and to widen scopes. Manifest changes that add scopes disable the plugin until approved.
- HTTPS only. Block loopback, private, link-local and metadata addresses after DNS resolution and again on connect
  (SSRF). An explicit per-plugin allow for private addresses is off by default.
- Per call timeout (10 s), response size cap (1 MiB), per-plugin concurrency and rate caps, circuit breaker after
  repeated failures.
- Signing secret stored in the encrypted secret store; rotation supported; old secret accepted for 10 minutes.
- Replay protection: timestamp within 5 minutes plus a delivery id the plugin can dedupe on.
- Plugins never receive credentials of other destinations or the owner's session.
- Every install, enable, scope change, delivery failure and destination call writes an audit event, metadata without
  bodies or secrets.
- Workspace scoped: a plugin belongs to one workspace; its token and deliveries cannot cross workspaces.

## Data model (migration 000020)

- `plugins(id, workspace_id, name, version, base_url, manifest jsonb, scopes text[], enabled, secret_ref, created_at, updated_at)`
- (slice 2, migration 000021) `webhook_deliveries(id, workspace_id, plugin_id, event, payload jsonb, attempt, next_attempt_at, status, last_error, created_at)`
- Destination rows keep `kind = 'plugin:<plugin id>'`; no change to publishing tables.

## Slices

| Slice | Content | Verified by |
|---|---|---|
| 1 | Migration, plugin model and store, manifest fetch and validate, SSRF-safe HTTP client, audit events | unit tests, SSRF table tests |
| 2 | Webhook outbox, signer, worker drain, wake on enqueue, retry and breaker, event hooks in content and publishing | tests with a fake plugin server, crash and retry tests |
| 3 | Remote destination adapter, runtime registry, conformance run of the existing adapter fidelity tests against a stub plugin | adapter contract tests |
| 4 | Plugins page, install and approve flow, status view, Playwright path | e2e |
| 5 | Plugin author kit: `docs/PLUGINS.md`, JSON schema, Go and Node sample plugin, `hci plugin test` command that runs the conformance checks | sample plugin passes |

Slices 1 and 2 give webhooks, which already unlock Zapier, n8n and Slack. Slice 3 is the first real plugin. Each
slice is its own commit; pushes to `main` deploy through Argo, so each push is approved separately.

## Decisions to add to DECISIONS.md once approved

96. Plugins are out-of-process HTTPS services described by a manifest. HCI loads no foreign code (no Go plugins,
    no WASM, no scripts).
97. A plugin acts only through a scoped agent token and the same service layer as everyone else; it can draft and
    request publication but never publish without the owner's approval.
98. Webhook payloads carry identifiers and hashes, never content bodies or subscriber addresses.
99. Destination plugins implement the existing `Adapter` contract over JSON, including idempotency by `OperationRef`.
100. Installing a plugin or widening its scopes needs the owner's explicit approval, and is audited.
101. Outbound plugin calls are HTTPS only with SSRF protection, size and time caps, and a circuit breaker.

## Open questions for the owner

- Plugin signing secret: generated by HCI and shown once at install, or entered by the plugin author?
  Recommendation: generated by HCI, shown once.
- Should a plugin ever see article text in the webhook itself? Recommendation: no, fetch by API.
- Allow private-network plugins (a service in the same cluster) from day one? Recommendation: off by default,
  per-plugin opt-in, because the chart's network policy would also need a rule.
