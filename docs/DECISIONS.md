# Decisions, deviations and open ambiguities (M0 + M1)

Locked decisions (ULID identity, hybrid source+AST, shared authority, immutable DAG revisions, workspace scoping,
no last-write-wins) are **unchanged**. Everything below is either an implementation choice within the spec, a
small deviation, or an ambiguity needing a ruling. Items marked **[review]** were put to the owner.

**Review outcome (2026-12-16): all defaults accepted as written** — including the static-token auth stub (item 7, to be replaced before shared deployment), canonicalisation v1 limits (item 9) and UTF-8-string raw source (item 11).

## Deviations from the spec text

1. **Migration numbering.** Kept the spec's names (`000001_core`, `000005_audit_idempotency`) and added
   `000006_immutability_and_roles`. `000002–000004` are reserved for M2–M4. The migrator tracks applied versions as
   a *set*, so adding a lower-numbered file later still applies. No `.down.sql` files (spec says append-only).
2. **Extra constraints in `000001`.** `content_revision_parents` gains `FOREIGN KEY (workspace_id, asset_id)` so a
   parent edge cannot cross tenants; all ULID primary keys of M1 tables get a `CHECK` rejecting lowercase/padded/
   overflowing values (spec flags the `CHAR(26)` padding risk).
3. **`Tx` lives in `internal/uow`**, not in the content package, so audit/idempotency/persistence ports can share it
   without importing the domain.
4. **Repository surface is the M1 subset plus the head-update primitives.** `IsAncestor`, `FindByContentHash`,
   `ConflictRepository`, `SourceRepository` are not built (M2/M3). `GetForUpdate`/`UpdateHead` exist and are tested but
   no M1 endpoint calls them. `ContentService` implements create/get/list only.
5. **Package layout.** `transport/http/handlers/` flattened to `transport/http`. `cmd/worker` not created (nothing to run before M4).
6. **Initial asset `version` is 1** (not incremented by the initial head set). Subsequent head advances increment it (M2).

## Choices inside the spec

7. **Auth is a stub [review].** Spec requires workspace/actor from authentication but defines no identity provider.
   M1 ships `HCI_STATIC_TOKENS` (hashed, constant-time compare), logged as dev-only. Workspaces are provisioned by
   `cmd/migrate create-workspace` using the owner role; the runtime role has `SELECT` only on `workspaces`.
   A real IdP/JWT adapter must replace this before any shared deployment.
8. **Idempotency protocol.** The record is claimed inside the same transaction as the effects
   (`INSERT … ON CONFLICT DO NOTHING`); a concurrent duplicate blocks on the unique index until the first commit, then
   replays. Failed/rolled-back requests do **not** consume the key (safe to retry). The stored response is a JSON
   snapshot of the domain result, so replays return the *original* asset/revision (only `request_id` differs).
   Request fingerprint = hash of {type, title, slug, format, source hash, canonicalised frontmatter/metadata,
   content hash, message}; JSON whitespace/key-order differences replay, semantic differences return
   `409 idempotency_key_reused`. TTL 24h, expiry handled lazily on next use (no sweeper yet).
9. **Canonicalisation details (version 1)** — all deterministic, all pinned by a golden test:
   sorted keys, no whitespace, no HTML escaping, **no Unicode normalisation**, tags and extensions are **ordered**
   (order is significant), absent/null/empty attributes and children are equivalent, numbers normalised through
   float64 (`1`, `1.0`, `1e0` hash equal). *Known limits:* integers beyond 2^53 lose precision; duplicate keys inside
   attribute/payload JSON resolve last-wins before hashing. Any change requires a new `canonicalization_version`.
10. **Strict request decoding.** Unknown JSON fields anywhere (including inside `document`) → `400 invalid_request`,
    because ignoring them would silently drop author data (invariant 8). Hence a body `workspace_id` is rejected, not ignored.
11. **Raw source over JSON is a UTF-8 string** (as in the spec example). The service/DB store arbitrary bytes, but the
    API cannot carry non-UTF-8 sources; add a `raw_base64` field when Git ingestion needs it.
12. **Title/slug independence.** Asset `title`/`slug` (mutable asset fields) are separate from `document.metadata.title/slug`
    (revision content). Neither is derived from the other; the asset slug is validated `^[a-z0-9]+(-[a-z0-9]+)*$`.
13. **Block IDs are required** and must be unique per document (the server never invents IDs, which would alter content).
14. **Pagination** orders by per-asset `sequence` ascending; cursor encodes the last sequence (stable under inserts).
    Lists return summaries without bodies; single-revision GET returns document + original.
15. **Additional stable error codes** beyond the spec list: `validation_failed`, `invalid_request`, `invalid_id`,
    `invalid_cursor`, `invalid_limit`, `idempotency_key_required`, `idempotency_key_invalid`, `unauthenticated`,
    `slug_conflict`, `payload_too_large`, `not_found`. Validation → 422; malformed requests → 400.
16. **Runtime role** `hci_runtime` (NOLOGIN, created by migration `000006`; the migration owner needs `CREATEROLE`,
    or pre-create the role). Grants: revisions/parents/audit = `SELECT, INSERT`; assets = no `DELETE` (soft delete only);
    idempotency = full DML (expiry). Defensive triggers also block `UPDATE/DELETE/TRUNCATE` on revisions and edges for
    the *owner*; a superuser who drops the trigger is outside this threat model.
17. **Tests use embedded PostgreSQL** (`fergusstrange/embedded-postgres`, test-only package `pgtest`) so no external
    server is required; `TEST_DATABASE_URL` overrides it (CI does).

## Known gaps / deferred (not silently dropped)

- ETag is emitted; `If-Match`/`428` enforcement has no M1 mutation to guard (arrives with PATCH/merge in M2).
- Revision proposal, branching, conflicts, merge, ancestry queries, sequence allocation under lock: **M2**. Today the
  `UNIQUE(asset_id, sequence)` constraint is the only guard.
- Raw payload encryption at rest, rate limiting: spec §13 items not yet implemented. Note the idempotency snapshot
  duplicates the source payload (base64) in `response_body` for 24h — account for this when adding encryption.
- Acyclicity of the DAG is not enforceable by FKs; in M1 only parentless initial revisions exist. Cycle protection
  must be part of the M2 revision/merge transaction.
- Performance numbers were only spot-checked (see report); no benchmark suite yet.

---

# M2 decisions (shared authority, branches, conflicts, merge)

**Review outcome (2026-12-16): defaults accepted** — items 20 (no head re-pointing), 21 (`merge_excludes_head`) and 24 (no per-actor authorization yet; must be added with the real auth provider before multi-user use / M3 real-source writes).

Items marked **[review]** need an owner ruling; they are not blocking.

18. **Rejected stale proposals are kept.** With `allow_branch=false` and a stale base the revision is still written
    as an immutable sibling and an open conflict is recorded; the API answers `409 revision_base_stale` with
    `current_head_revision_id`, `candidate_revision_id`, `conflict_id`. This follows spec §4 step 7 (insert) before step 9
    (persist conflict result) and means a refused edit is never lost. The 409 is stored and replayed under the idempotency key.
19. **Conflict model.** `competing_revision_id` is the head at arrival time; one conflict per stale proposal. A proposal
    built on a non-head sibling tip also conflicts with the head. Conflict identity columns are immutable (trigger);
    only `open → resolved|dismissed` is allowed, never reversed, never deleted.
20. **Head policy is explicit and minimal [review].** The head only moves when (a) a proposal's base equals the head, or
    (b) an explicit merge is made against the expected head. Newest-arriving revision never wins. There is no "re-point
    head to a branch" operation yet; the way to adopt a branch is to merge it.
21. **Merge must descend from the expected head [review].** The spec requires ≥2 parents and `expected_head`, but a
    merge of two *other* revisions would silently drop the head's lineage from the new head. Added `422 merge_excludes_head`
    when the expected head is neither a parent nor an ancestor of a parent. Relax if you want "reset head" semantics.
22. **Resolution = reference, not creation.** `POST /conflicts/{id}/resolutions` closes a conflict with `merged`
    (existing revision that descends from **both** candidate and competing) or `dismissed` (explicit accept-divergence,
    audited). Resolution never writes content. Merging does not auto-close conflicts; the client closes them
    (keeps "who decided what" explicit). Resolution is not idempotency-keyed: the state transition is its own guard (`409 conflict_not_open`).
23. **Missing preconditions → 428**: `base_revision_id` (proposals) and `expected_head_revision_id` (merges).
    `allow_branch` is required (422). `If-Match` is not required because the base/expected-head is the stronger, explicit precondition.
24. **Source write rules.** Registration defaults `write_enabled=false`; `read_only` + grant is rejected by API and by a DB `CHECK`.
    Proposals with a `source_id` need `shared` authority (`422 source_read_only`) and a grant (`403 source_write_not_granted`);
    a source bound to another asset reads as `404`. Proposals without `source_id` are treated as direct edits by the
    authenticated actor. **There is no per-actor permission model yet [review]**: any authenticated actor in the workspace may
    propose, merge, register sources and change grants. Needed before multi-user use (tied to replacing the auth stub).
25. **Audit events added:** `revision.created` (with outcome/base/head_after), `conflict.detected`, `revision.merged`,
    `conflict.resolved`, `conflict.dismissed`, `source.registered`, `source.authority_changed`,
    `source.write_grant_changed`, `source.location_changed`. Metadata holds IDs/hashes only, never content.
26. **Concurrency design.** Every head/sequence decision happens under `SELECT … FOR UPDATE` on the asset row; sequence =
    `MAX+1` under that lock (still backed by `UNIQUE(asset_id, sequence)`). The idempotency key is claimed *before* the
    asset lock so concurrent duplicates block on the key, concurrent distinct requests block on the asset. Source updates also
    take the asset lock so a grant change orders cleanly against in-flight proposals.
27. **Merge parents are a set.** Parent order is not stored (edges are `ORDER BY parent_id`), and the request fingerprint
    sorts parents. If first-parent semantics are ever wanted, add an ordinal column in a new migration.
28. **DAG integrity beyond FKs.** Migration `000008`: a parent edge may only be inserted in the same transaction that created
    its revision (xmin check). With "parents must already exist", cycles are impossible by construction and committed
    ancestry cannot be rewired — even by the owner role. `IsAncestor` uses a set-based recursive CTE (terminates on any graph).
    Not done: a DB-level cap on parent count, and no `FindByContentHash` (nothing needs it yet).
29. **API additions beyond the §10 table:** none besides `PATCH /sources/{id}`, which the table lists. `PATCH /assets/{id}`
    (metadata) and `POST /sources/{id}/ingestions` remain out of scope (M3).

## M2 known gaps

- No per-actor authorization (item 24) and no rate limiting.
- No endpoint to list branch tips / fetch ancestry directly; lineage is derivable from `parents` in revision lists.
  `IsAncestor` is exercised by the service and tests only.
- Conflict type is implicit ("diverged from head"); `unmergeable` status exists in the schema but nothing creates it until M3 ingestion.
- Stale-head performance under very wide fan-out (thousands of siblings) not measured; `ListRevisions` is sequence-paged.

---

# M3 decisions (Git/Markdown ingestion)

**Review outcome (2026-12-16): defaults accepted** — items 31 (renames never guessed), 34 (observed_at ordering, ties accepted), 36 (unparseable kept on the observation, no `unmergeable` conflict row).

**[review]** = needs an owner ruling; none blocks M4.

30. **The server never derives file identity from a path.** `external_id` is a client-stable tracking key (e.g. the
    integration's own file id). Identity = (asset, source); the path is mutable `location`. A path change on a known source
    is a **rename**: same asset, same source, audited `source.location_changed`, no revision.
31. **Renames are not guessed [review].** The server is not a git client, so it cannot run `git diff -M`. An import of an
    unknown `external_id` whose bytes equal another tracked file's last-observed bytes returns `409 identity_ambiguous` with
    candidates; the caller resolves with `replaces_source_id` (same file) or `force_new` (new file). Similarity (fuzzy)
    matching is deliberately not implemented: spec §17.3 says uncertain matches need user resolution, and exact-hash is the
    only signal that is cheap to explain. A renamed *and* edited file whose id the client cannot supply is therefore treated as new.
32. **Ingestion is a proposal through the M2 write path.** Changed content is proposed with `allow_branch=true` against the
    source's `last_synced_revision_id` (the revision that source last matched), never the head. If the platform edited meanwhile,
    the result is a sibling + open conflict; the head never moves onto a diverged line. After any ingestion the source is synced
    to its own newest revision, so consecutive commits chain linearly.
33. **Authority applies to ingestion.** A source that is `read_only` or has no write grant is **observed only**
    (`observed_only`, no revision). The hash cursor deliberately does not advance in that case, so granting write later still
    imports the pending change. Renames are metadata and are always recorded.
34. **Observation cursor & ordering [review].** One observation per `(source, observed_token)` (unique index). Order is by the
    caller-reported `observed_at` (commit/fetch time), because git SHAs are not ordered. An observation older than the source's
    latest is recorded as `stale` and changes nothing. Equal timestamps are accepted (ties are not detected); callers that need
    strict ordering should send a monotonic time. All cursor/head decisions run under the asset row lock, so concurrent
    ingestions serialise (tested with 8 racing observations).
35. **Idempotency is two-layered.** `Idempotency-Key` (replays the stored response) and the natural `(source, token)` key
    (a retry that lost its key returns the original observation/revision). Same token with different bytes → `409 observation_token_reused`.
36. **Unparseable snapshots (spec §3.5).** For a known source the raw bytes are stored verbatim in `source_observations.payload`
    (`parse_status=unparseable`, append-only), the response is `422 snapshot_unparseable` with `observation_id`, the token/time
    cursor advances but the content-hash cursor does not, and no revision/conflict is created. **Deviation:** the spec's
    `unmergeable` *conflict* is not created, because a conflict row requires a candidate revision and an unparseable snapshot has
    none; the unmergeable state lives on the observation. For an unknown file there is nothing to attach it to, so the import is refused and nothing is stored.
37. **Parser scope (conservative CommonMark subset).** ATX headings, paragraphs, fenced code, flat lists, blockquotes,
    thematic breaks; inline markup stays verbatim in block text. HTML blocks, tables and `{% %}`/`{{ }}`/`:::`/`[[` embeds
    become `unsupported` blocks holding the verbatim source, plus a returned/stored warning (acceptance C: preserved *and* flagged).
    Nested lists are kept as verbatim item text with a `nested_list` warning. The raw file is also kept byte-for-byte in `original_raw`.
    Block IDs are positional (`b1`, `b1.1`); block identity across edits is not tracked in M3. YAML frontmatter is parsed with
    `yaml.v3`; modelled keys (title, description, slug, locale, tags) feed metadata, everything else stays only in
    `original_frontmatter`. Wrong-typed values are flagged, not coerced. Parser version is recorded per observation (`parser_version=1`).
38. **Security bound found by fuzzing/measurement.** `yaml.v3` reports duplicate keys in quadratic time (20 000 duplicate lines ≈ 30 s),
    so frontmatter is capped at 1000 lines (≈0.1 s worst case) as well as 256 KiB. A fuzz-found panic (`---` alone) is pinned as a regression corpus file.
39. **Title.** frontmatter `title` → first H1 → file name stem; the fallback is applied identically on import and on later ingestion
    so the same file always yields the same canonical document.
40. **Gaps.** No `unmergeable` conflict rows (36); `POST /imports` first-import race on the same `external_id` with *different*
    Idempotency-Keys returns `409 source_already_bound` for the loser (retrying ingests normally); no repository-level object
    (a "repository" is `provider` + `external_account`); no webhook/poller — the caller pushes snapshots; per-actor authorization still missing (item 24).

## M4 — Publication, owned blog, outbox, reconciliation

41. **Operations table is the work queue; outbox is the event log.** Workers claim `publication_operations` directly
    (`FOR UPDATE SKIP LOCKED`, lease owner/expiry, `attempt_count` as fencing token). `outbox_events` records state changes
    (enqueued, delivered, out_of_sync, failed…) transactionally with them, delivered at-least-once via `DrainOutbox`. Not a second queue.
42. **One active operation per publication** (partial unique index + publication row lock). A second enqueue returns
    `409 operation_in_progress` naming the active operation. **Idempotency key is stored on the operation and kept permanently**
    (not the 24h table): same key+same request → same operation (`Idempotent-Replayed`); same key+different request → `idempotency_key_reused`.
43. **Any revision of the asset may be published** (not only head); `desired_revision_id` is mandatory for create/update and never inferred.
    *Needs review:* whether publishing a non-head or conflicted-branch revision should require a flag.
44. **delivered_revision_id advances only after read-after-write verification**: adapter `Get` must return a content hash equal to the
    revision's `content_hash` (owned blog recomputes it from the stored document and also checks the stored HTML equals the render).
    Mismatch → `failed_terminal verification_failed`, publication `out_of_sync`, delivered revision unchanged.
45. **Failure classes drive state.** retryable/rate_limited → `retry_wait` (exp. backoff w/ jitter, capped; `Retry-After` honoured);
    auth → `retry_wait` with long pause (`credentials_expired`) — *not* terminal so credential rotation self-heals;
    ambiguous or **unclassified** → `needs_reconciliation` + publication `unknown`; terminal/unsupported → `failed_terminal`;
    over `MaxAttempts` → `failed_terminal` (`max_attempts_exceeded` / `reconciliation_exhausted`, publication `unknown` = manual recovery).
46. **Reconcile before resend.** After an ambiguous failure or an expired lease the worker asks the remote first: lookup by operation
    reference (`idempotency_reference` capability). Found → verify, no resend. Not found → create is resent only if the adapter can
    answer reference lookups; otherwise `reconciliation_unsupported` (manual recovery) because a resend might duplicate.
    Update resends only if the remote still carries the baseline version token; else `remote_changed`. Delete treats "gone" as success.
47. **Remote edits are detected, not ingested.** `reconcile` operation compares remote hash/token with the delivered revision →
    `published` + `last_verified_at`, or `out_of_sync` with `last_observation` and an `publication.out_of_sync` event. Remote content is
    not turned into revisions (no reverse sync in M4). `update` is refused with `remote_changed` unless `overwrite_remote=true`.
48. **Fencing.** Results are written with `WHERE status='running' AND lease_owner=$ AND attempt_count=$`; a worker that lost its lease
    gets `ErrLeaseLost` and its result is discarded. Lease (2m) must exceed `CallTimeout` (30s).
49. **Owned blog is a real adapter over its own tables** (`owned_blog_posts`, `owned_blog_applied_ops`), so the worker exercises the same
    contract as an external destination. All text is HTML-escaped; unsupported blocks render escaped in `<pre class="unsupported">`.
    No public read API/frontend in M4. Slug from asset slug (`p-<ulid>` fallback); live slug collision → terminal `slug_taken`.
50. **Migration numbering:** publication tables are `000011`, owned blog `000012` (the spec's reserved `000004` slot depends on
    `forbid_history_mutation` created later). Runtime role: INSERT/UPDATE on operations/publications, no DELETE anywhere; operation
    identity columns immutable and final states frozen by trigger; outbox only `processed_at/attempts/available_at` updatable.
51. **Gaps.** No operation cancel endpoint; no per-destination rate limiting; no per-actor authorization (item 24); one destination
    kind; secrets are references only (`config_ref`), nothing resolves them yet; operation history list endpoint not provided.

**Review (2026-12-16):** M4 reviewed; defaults accepted for items 43, 45, 46, 47 and 50.

## M5 — DEV.to experiment

52. **Adapter `Fingerprint`.** DEV stores a Markdown rendering, not the canonical document, so each adapter states the hash `Get`
    must report for a request. Owned blog returns the revision's `content_hash`; DEV returns hash(normalised title, body).
53. **Hidden marker for lookup.** DEV has no idempotency key, so every write appends `<!-- hci:op=ULID -->` to `body_markdown`.
    Reconciliation finds earlier attempts by it (`GET /api/articles/me/all`). It is visible to the author in the editor; if the
    author removes it *during* an ambiguous window a create could be resent (DEV's 5-minute same-title rule then refuses it).
    *Needs review.*
54. **Publishes live.** `create` sends `published: true`; no draft mode. `delete` = `published: false` (unpublish; DEV has no
    delete). A draft counts as "not published": reconcile reports `remote_missing`. *Needs review.*
55. **Tags are not verified.** Lowercased, alphanumeric, max 4 (extras dropped silently). DEV aliases/moderators may rewrite
    them, so they are outside the content hash but inside the version token (later tag edits show as drift). *Needs review.*
56. **No canonical_url sent.** Cross-posts do not point back to the owned blog. *Needs review* (SEO).
57. **Weak concurrency.** No conditional write: update compares the token by reading first; a remote edit between read and write
    is overwritten. Capability `optimistic_concurrency=false`.
58. **Ambiguity rules.** Writes: transport errors after connect, 5xx, unreadable 2xx, missing id, "same title in last five
    minutes" → ambiguous, and reconciliation waits 60s. Dial failure → retry. 429 → `Retry-After`. 401/403 → auth pause.
    Other 4xx → terminal. Writes are spaced 1.1s per key (per process).
59. **Secrets.** `config_ref` = `env:NAME` → `HCI_SECRET_<workspace>_<NAME>`. The prefix and workspace segment stop an API client
    from naming arbitrary process variables or another tenant's secret. Redirects are not followed (would forward `api-key`).
    A secret-manager backend can replace `secrets.Env` later.
60. **Rendering is lossy** where DEV differs: leading H1 equal to the title is dropped; Liquid tags (`{% %}`) are interpreted by
    DEV; a change to the renderer would make `reconcile` report drift for old publications until republished.

**Review (2026-12-16):** M5 reviewed; defaults accepted for items 53, 54, 55 and 56.

## M6 (2026-12-16)

61. **Draft mode** (replaces the "no drafts" part of item 54). `create` and `update` take `draft`; the default is still public.
    New publication status `draft`. A published article cannot become a draft through `update`, and `draft` cannot be
    combined with `overwrite_remote`, so a draft update never unpublishes something a person made public.
62. **Canonical URL** (replaces item 56). Optional per publication, absolute HTTPS, fixed at creation. Sent to the
    destination and verified on delivery and on `reconcile`. It is not part of the content hash.
63. **Capabilities** `draft` and `canonical_url` are required to use either. The owned blog has neither. A destination
    registered before M6 has neither stored and would need registering under a new account id.
64. **Live test** is opt-in (`make live-devto`), reads the key from the environment and leaves a draft unless
    `HCI_LIVE_DEVTO_PUBLISH=1`.

## M7 (public blog)
65. **Drift check for the owned blog** compares the stored HTML with a hash taken when it was written, instead of
    re-rendering. This replaces the "renderer version" idea in the P2 plan: no old renderers need to be kept.
66. **Renderer:** goldmark with the raw-HTML parsers removed, so HTML appears as text. Links allow `http`, `https`,
    `mailto` and relative URLs; images `https` and relative. Code is highlighted when published (chroma, CSS classes).
67. **Public surface:** `cmd/blog` is separate from the API, connects as the read-only role `hci_blog`, serves no
    JavaScript and sends a `default-src 'none'` Content-Security-Policy.
68. **Reader features** (owner asked for a more engaging design): magazine layout, cover art generated from the slug
    as `/covers/{slug}.svg`, topic pages, contents list, reading time, related posts and a CSS progress bar. Still no
    JavaScript or analytics, so whether readers stay longer is not measured.
69. **Third design round** (owner: cover art, colours, layout, motion): every post has one of six colours derived from
    its slug; covers are generated shape mosaics; the large cover animates with CSS only and respects reduced motion.
    Replaces the revision-graph covers of item 68. Headlines use Bricolage Grotesque (OFL), served by the blog
    itself; body text uses system serifs.
70. **Deployment:** one distroless image with four programs; Helm chart in `deploy/helm/hci`. Migrations run as an
    Argo CD Sync hook between the database and the programs. The blog is created only once its workspace and
    destination ids are set. Migrations are tested as a non-superuser owner. Backups and monitoring are not set up.
71. **Compose self-hosting** (owner: Docker, CasaOS, Portainer): `deploy/compose` runs PostgreSQL, a repeatable
    `migrate setup` step (migrations, two least-privilege logins, workspace, blog destination), API, worker and blog.
    The API is bound to loopback by default. The blog's destination id is optional; unset means the whole workspace.
72. **Editor** (owner: public access): `cmd/admin`, separate from the read-only blog. OpenID Connect code flow with
    PKCE, state and nonce; an allow list of verified emails; signed, HttpOnly cookies (12 h, not revocable one by one);
    CSRF token plus Origin check; no JavaScript. It calls the same content and publishing services as the API.
73. **Title precedence:** a publication now takes its title from the revision being published, falling back to the
    asset's. Before, an edited title never reached a destination. The slug still comes from the asset.
74. Uploaded pictures (JPEG, PNG, GIF, at most 5 MB) are stored in PostgreSQL, named by the hash of their bytes: one backup covers everything and self-hosting needs no object store. Location and other metadata are removed on upload. A picture stays at its address after a post is taken down.
75. A post's cover is `metadata.cover` in the canonical document (frontmatter `cover`). It is hashed only when set, so earlier revision hashes stay valid. Without one the blog keeps drawing its own cover art.
76. The editor uses one bundled script (TipTap, MIT) from `web/editor`; the built file is committed, so Go builds and images need no Node. The public blog still sends no script. The textarea remains the data: without scripting the editor works as plain Markdown, and posts with tables or HTML open that way so nothing is lost.
77. Provider keys may be entered in the editor (owner's choice, 2026-12-16). This narrows the spec §13 rule "never provider tokens in ordinary tables": they are stored only as AES-256-GCM ciphertext in a dedicated `secrets` table, under a master key that is not in the database (`HCI_SECRETS_KEY`), bound to workspace and name, unreadable by the blog role, never displayed or logged. Destinations still hold only a reference (`db:NAME` or `env:NAME`). The runtime role may update `destinations.config_ref` and nothing else there.
78. One Publish action delivers the saved head to every ticked destination, the blog first so others can name it as canonical. Saving never publishes.
79. **Agent tokens** (P4): actor type `agent` with scopes `read`, `draft`, `request_publish`. Agents may call only the
    routes on an allow list, so new routes start closed; the publishing service refuses them as well. Before this, a
    token typed `agent` had the same access as a person.
80. **Approval:** a publication request pins one revision and destination. Only the editor's signed-in session decides
    it; the API has no approve route. A request for anything but the latest revision cannot be made or approved.
81. Agents cannot write on behalf of a source (`source_id`), merge, resolve conflicts or change settings.
82. **MCP** (`cmd/mcp`): a small stdio server written here instead of an SDK dependency; it is a client of the REST API.
83. **Deviation from the plan:** "development tokens only on a loopback address" is enforced by the MCP client, not by the
    API, because the API inside a container must listen on all interfaces. Compose publishes it on loopback only.
84. Validate and preview take Markdown and save nothing.

## Reading-first design (2026-12-17)

85. The owner found the colourful "magazine" design unprofessional next to Medium and Ghost. It is replaced by a
    reading-first layout: white page, one 680px column, a list of posts, pictures only where the writer chose one.
    Generated mosaic covers are no longer shown on any page; `/covers/{slug}.svg` still serves them.
86. **End-to-end and visual tests** use Playwright (`e2e/`) against the real editor, worker and blog with a stand-in
    sign-in provider. Reference pictures are per operating system; only macOS ones exist, so CI does not run them.

## Search and email (2026-12-17)

87. **Search** is a plain page, no script: every word must appear in a post's title, summary, topics or text. It scans
    the newest 500 posts, which is enough for one author.
88. **Subscribers are ours**, not a third party's. Mail goes through any SMTP provider. Sign-up is offered only when
    mail is configured.
89. **The public blog is no longer strictly read-only:** it may call three database functions (sign up, confirm,
    unsubscribe). It still cannot read an address. Forms are allowed to post to the blog itself (`form-action 'self'`).
90. **Consent:** double opt-in; one confirmation per address per hour; at most 100 new addresses an hour; opening a
    link changes nothing until the button is pressed; one-click unsubscribe headers on every post.
91. **Only the owner sends.** Publishing never mails. The editor's button emails one post once, to those confirmed at
    that moment. A delivery is marked before sending, so a crash can lose one email but not send it twice.
92. **Editor layout:** a manuscript desk, not a dashboard. One page holds what waits on the owner, the draft in hand
    and a ledger of all posts by month with each post's revision number; red marks only what readers do not have yet.
    A slim top line replaces the sidebar. No view counts: the blog tracks no visits.

# P3 decisions (Git connector)

93. **A client, not a server feature.** `hci push` uses only the public API. A file's tracking key is the path it
    was added at plus that commit's author time, read from first-parent history, so renames keep identity without
    writing anything into the repository. It publishes only when the file's version is the post's newest one.

94. **Backups use the CloudNativePG Barman Cloud plugin**, not the deprecated in-tree `barmanObjectStore`. Off by
    default because they need a bucket. A restored database must write to a new folder; the chart refuses otherwise.
    The compose stack uses `pg_dump`; that dump and restore was tried on 2026-12-17. The cluster path was run on
    2026-12-17 against SeaweedFS: backup, restore drill and restore after deleting the database.
95. **Two deploy faults that run found.** CloudNativePG does not let every login connect to a new database, so
    migration 000019 grants it. The chart now pins PostgreSQL 16; unpinned it installed 19, and a restore needs the
    major version of its backup.

# Plugins (2026-12-18)

96. **Plugins are out-of-process HTTPS services** described by a manifest at `/.well-known/hci-plugin.json`. HCI loads
    no foreign code: no Go plugins, no WASM, no scripts.
97. **A plugin acts only through a scoped agent token** and the same services as everyone else. It may draft and
    request publication; it never publishes without the owner's approval.
98. **Webhook payloads carry identifiers and hashes**, never article bodies or subscriber addresses. They are signed
    like gokit's `webhook` package (HMAC-SHA256 of `timestamp.body`) so plugin authors can verify with it.
99. **Destination plugins implement the existing `publishing.Adapter` contract** as JSON, including idempotency by
    `OperationRef`.
100. **Only a person installs, approves or removes a plugin**, and every one of those is audited. A plugin is inert
     until the owner approves every scope it asks for. A refreshed manifest that asks for more scopes puts it back to
     pending; asking for less changes nothing. A plugin may not change its destination kind.
101. **Outbound plugin calls are HTTPS only**, with no redirects or proxies, a 10 second limit, a response size cap and
     a check on the address actually connected to (loopback, private, link-local, metadata, carrier-grade NAT and
     other non-public ranges are refused, also when a name resolves to them). Private-network plugins are a later,
     per-plugin opt-in.
102. **gokit is used where it fits and not otherwise** (`docs/PLUGINS_PLAN.md`): its circuit breaker is used; its
     webhook dispatcher, HTTP client and GORM outbox are not, because HCI retries from stored rows, uses pgx and keeps
     its dependency list short.
103. **Plugin events come from the transactional outbox.** A trigger on `content_revisions` writes `revision.created`
     (its id is the revision's id, its time the revision's own); publication events were already there. The worker's
     sink queues deliveries; nothing is sent from inside a request.
104. **Deliveries are at least once, with one `Idempotency-Key` per delivery for all its retries.** A plugin that is
     disabled loses events that happen meanwhile; they are not replayed.
105. **Rotating a plugin's signing secret takes effect at once.** Plugin authors are told in `PLUGINS.md` (slice 5).
106. **`subscriber.confirmed` is not offered yet.** Confirmation happens in the public blog, which has no way to queue a
     delivery. It returns when the blog can do so without gaining more database rights.
107. **HCI now depends on gokit** (`circuitbreaker` only), which sets `go 1.26.11` and the build image to match.

108. **Destination plugins are called with `POST {base_url}/hci/destination/{method}`**, signed like events, with the
     operation reference as `Idempotency-Key` on writes. The article's canonical document is sent, because a
     destination cannot publish what it has not seen. The credentials for the remote service stay inside the plugin;
     HCI stores no key for a plugin destination and refuses one.
109. **Plugin failures are classified by what may have happened.** A plugin may name the class; otherwise the status
     decides. A failure before connecting is retryable; a 5xx, timeout or cut connection is ambiguous, so the worker
     reconciles with `find` before sending again; a blocked address is terminal. A gokit circuit breaker per plugin
     stops calls to one that keeps failing, and an answer such as 404 does not count against it.
110. **Built-in destination kinds are looked up first** and reserved in manifests (`owned_blog`, `ownedblog`, `devto`);
     a plugin can never replace one. A test ties the reserved list to the kind constants.
111. **A plugin that has destinations cannot be removed**, because destinations are never deleted; it can be disabled,
     and publishing to its destinations then fails with `adapter_missing` until it is enabled again. A destination
     kind is lowercase letters, digits and underscores, as in publishing; the manifest rule was changed to match.
112. **The Plugins page answers install and new-secret requests directly instead of redirecting.** The signing secret
     is shown once and must not travel in a URL or session; the cost is that reloading that page re-posts, which is
     refused as a duplicate install and is harmless.
113. **Approving from the page approves exactly what the manifest asks for.** The owner sees every requested scope in
     words first; there is no partial approval from the page. A refresh that asks for more puts the plugin back to
     waiting, as in the service.
114. **Plugins are installed only from the editor, by the signed-in owner**, never through the API or MCP, so an
     assistant cannot add a plugin that receives events or article text.
115. **`hci plugin test` needs no database and takes the signing secret from `HCI_PLUGIN_SECRET` only.** A flag would end
     up in shell history and process lists. It checks the manifest, that forged, unsigned and replayed requests are
     refused, that every declared event is accepted (twice, since delivery is at least once), and runs the destination
     adapter checks through the same code the worker uses.
116. **The manifest has a published JSON Schema, and a test compares it with the code's lists and patterns.** The two
     cannot drift without a failing test. The schema is not used to validate at runtime; `ParseManifest` is.
117. **The samples are tested like any plugin.** The Go sample runs the checks in its own test; the Node sample is
     started by a Go test when `node` is installed. Documentation that shows code failing the checks would be worse than
     none.
118. **One version for every program, as git tags `v0.MINOR.PATCH`.** The five programs share one image and one schema,
     so a per-program version would only create combinations nobody tests. CI refuses a tag that is not `v0.x.x`, builds
     the image under both the commit and the version, builds the version into the binaries, and creates the GitHub
     release. Deploying stays a visible commit that changes `image.tag`; CI does not push to `main`. `v1.0.0` waits for
     the API and plugin protocol to be stable.
119. **Plugins ship with HCI, and the plugins page explains itself.** A page of "install a plugin by address" is empty
     for anyone who does not host one. Two bundled plugins (Chat notice for Slack or Discord, and Webhook for Zapier,
     Make, n8n or any server) run inside HCI and need nothing hosted. They use the same install, enable, delivery,
     retry, audit and removal path as any plugin, so they are tested and behave the same. Only the last hop differs: HCI
     makes the POST itself. Their address is the one setting and often carries a token, so it is kept in the encrypted
     secret store (in the signing secret's place) and never shown again. Adding one sends a test message first and
     stores nothing if it is refused. Messages carry ids and statuses only, as for every plugin (#108 onward).
120. **Bundled plugins that announce a post may see its title and public link.** Plugins that run elsewhere still
     receive ids only (#108 onward). A bundled plugin runs inside HCI, is added by the owner with their own
     credentials, and an announcement is public by nature, so it is handed the title and address, and nothing else.
     Only a post that went live on the owner's own blog is announced or pinged, so a copy on DEV.to is not announced
     twice.
121. **A bundled plugin's settings are stored as one encrypted JSON value, in the place of a signing secret.** Tokens
     are never in the plugins table, a network error is scrubbed of the address before it is stored or shown, and
     adding a plugin runs its test first and stores nothing if the test fails.
122. **Search ping's key is published through a small public table, `site_keys`.** IndexNow needs the site to serve a
     key. The blog's database role may read that table and nothing else new; the editor's role writes it. The blog
     serves it under `/indexnow/<key>.txt` and answers 404 for any other name.
123. **WordPress, Ghost and Hashnode are built-in destinations, kept with the same care as DEV.to.** Credentials are
     one encrypted JSON value per account, referenced by `config_ref`. None of the three has idempotency keys, so
     their capabilities say so and the worker will not resend a create it cannot prove failed. Verification compares
     the words, not the markup, because a site may rewrite markup. Hashnode offers no delete: it can only remove a
     post for good, and that is not undoable. Canonical links are sent only where the site records them (DEV.to, Ghost).
     They are tested against fake sites; trying each against a real account is still to do.
124. **The blog has themes, chosen in the editor.** A theme is a home page layout and a set of colours over the same
     posts and addresses. The choice is one row in `site_keys`; `?theme=` previews another without choosing it. The
     blog still sends no scripts: a reader's light or dark and text size are a cookie the server reads.
125. **Comments are held until the owner approves them, and are closed until opened.** The blog's role cannot read or
     write the table. It may call two functions: one returns approved comments, one queues a new one, within limits.
     Only the name the reader gives and their words are kept: no email, address or account. Comments are plain text.
126. **A page is a post with `type: page`.** It has the same versions, approvals and destinations, and lives at `/name`
     instead of `/posts/name`. Addresses the blog uses itself are refused.
127. **Blocks are plain Markdown with a marker**, such as `> [!TIP] Title` or a link titled "button". Only our blog
     draws them; feeds, emails and other places get the plain form. Players may come only from a short list of sites,
     which is also the blog's `frame-src`.
128. **A scheduled post is pinned to one version.** The owner's own save moves the plan to the new version; a change by
     an assistant or a sync does not, and the page says so. The worker publishes to the blog first and emails only
     after that worked. It tries five times, then tells the owner on Home.
129. **A draft link shows a stored copy through one function**, `blog_draft`, which needs the hash of a random token.
     The blog's role still cannot read drafts. Links last 14 days and are neither cached nor indexed.
130. **Site settings and redirects are two rows in `site_keys`**, like the theme. The accent colour is checked for
     contrast and written to `/site.css`, so no style is ever inline. A redirect never hides a page that exists.
131. **Imports arrive as drafts with a source identity**, so reading the same file twice adds nothing twice. Files are
     limited to 32 MB because they are read in memory. Pictures keep their old addresses for now.
132. **Two new libraries from the Go project**: `x/net/html` to read imported pages and `x/image/webp` to check WebP.
133. **Readers are counted on the server, when a page is served.** The blog still has no scripts and no counting
     cookies, and the referring site is known, which a counting picture could not see. Robots that name themselves and
     pages fetched in advance are left out; robots that pretend to be browsers are not.
134. **A visitor is a keyed hash of address and browser, and the key lasts one day.** It is random and destroyed when
     the next day's first page is served, so a reader cannot be recognised on another day. Figures therefore count a
     person once a day. The hash is stored; the address and browser name are not. The owner can stop the counting.
135. **The blog's role may add figures but not read them**, through functions, at most 50,000 rows a day. Figures older
     than two years are deleted.
136. **Email links go through `/l/<code>`.** The code is the same for every subscriber, so it does not say who clicked.
     It leads only to an address stored from the owner's own post. Opens are not counted, because mail programs load
     pictures by themselves.
137. **A sign-up keeps the page and the site that brought it**, taken from the same day's visits.
138. **Emailing keeps a snapshot.** The subject, title and text are stored when an email is queued, so a later edit does
     not change what half the list gets. A post goes out by email once, to one newsletter or a group of its readers. A
     post on the blog is emailed as it is there; one that is only an email never appears on the blog.
139. **Everybody who signs up gets the main newsletter unless they choose otherwise.** The unsubscribe button of an email
     leaves that newsletter; leaving the last one unsubscribes the address. A link in each email opens a page to choose.
     The owner can take somebody out of a newsletter but not put one person in. A new newsletter may start with
     everybody who gets the main one, if the owner ticks it.
140. **A form can give a label only if the owner allowed that label**, because anybody can post anything to a public
     form. For the same reason a form never changes somebody already subscribed.
141. **An import needs the owner's word that these people agreed, and where.** That is stored with each person. An
     import sends nothing, starts no automation, and never brings back who unsubscribed.
142. **An automation starts only for what happens after it is turned on.** Each step is marked before it is sent, so a
     crash loses an email rather than sending it twice. Unsubscribing stops the rest. The welcome email is made off.
143. **Alerts to the owner carry no subscriber's address**, and come at most every ten minutes. Test emails go only to
     the signed-in owner. Both are sent by the worker, because only it holds the mail account.
144. **Previews of emails are pages of their own**, in a sandboxed frame with their own policy, because emails need styles
     written into them and the editor allows none.
145. **A reader's name is refused if it looks like a web address**, so a sign-up cannot be used to send somebody a link.
146. **A member is a subscriber who can sign in**, not a second list. One address has one row, one set of labels and one page
     for the owner. Somebody may have an account and get no emails.
147. **Readers sign in with a link or an eight-digit code, both made by the worker** when it sends the email, so neither
     the blog nor a queue ever holds them. Only hashes are stored. Both work once and end after 20 minutes; guesses at a
     code are limited. The page says the same whether or not the address is known.
148. **What only some readers may see is stored apart, in `owned_blog_members`**, which the blog's role cannot read. The
     table it can read holds the public part, so search, feeds, the Markdown view and social previews cannot leak the
     rest by mistake. One function gives the rest, after checking the reader's session itself.
149. **Who may read a post is part of the post** (`access` in its frontmatter), so it has versions, merges and travels with
     Git. A value HCI cannot read is an error, not "everybody". Copies in other places get the public part only.
150. **A label does the work of a paid tier** until there are payments.
151. **Accounts are off by default, and a post for members cannot be published while they are off**, because nobody could
     read it. If they are turned off later, the post shows its public part.
152. **Seeing the blog as a member is a session that can only look.** It cannot comment or change the account, is not
     counted as a visit, and starts from a link that works once.
153. **A deleted comment that was answered keeps its place without its words**, so the answers still make sense.
154. **Pages for a signed-in reader are never cached** (`private, no-store`). Everybody else's pages are as before.

## The Line theme (2026-12-24)

155. **Line is the default theme**, in the design of the owner's portfolio: one line with a stop for each post, and a fine
     strand for each of the five most used topics that bends into the posts about it. The server draws it from the posts
     (`internal/blog/line.go`), so it fits any subject. A theme already chosen in the editor stays. The home page shows
     24 posts, then a link to the archive.
156. **Its typeface, Switzer, comes from Fontshare**, because the licence does not allow passing the files on. This
     narrows "no third-party fonts" to the other themes: `font-src` also allows `cdn.fontshare.com`, which can send
     fonts but no styles or scripts. A reader of a Line page therefore contacts that server; if it is down, the
     reader's own font is used.
157. **Motion is CSS only**, so the blog still sends no scripts. The line draws as the reader scrolls, and a title carries
     over from the list to the post, in browsers that can; elsewhere, and for readers who ask for less motion, the
     drawing is simply there.
158. **The editor wears the Line look whatever theme the blog uses.** Its colours are set once on `.admin`, so every
     page follows them. On the board each post is a line with a stop for each place, orange where it is live; shapes
     still say the same thing without colour. The editor's `font-src` allows `cdn.fontshare.com` too, as in 156.
159. **Pushing a release tag deploys it.** The tag used to stop at an image, and a person then edited the chart. CI now
     makes that commit itself once the tests, race checks, image and GitHub release have succeeded, so the chart in Git
     still says what runs. The tag is therefore the decision to deploy, migrations included.

## Files and media (2026-12-25)

160. **Files live in the database unless the owner sets up a bucket.** It needs no setup and one backup covers all. They
     are stored in 1 MB pieces, so neither upload nor playback holds a whole file in memory. Limits of 25 MB a file and
     250 MB together keep the database small; a bucket allows 95 MB, just under Cloudflare's limit of 100 MB.
161. **The blog passes bucket files through itself** instead of linking to the bucket, so the bucket stays private and
     addresses do not change if storage does. Requests are signed by about 100 lines of our own code, not a new library.
162. **A file's address is its only key.** It is random and marked `noindex`, but anyone who has it can open the file,
     also one from a members-only post. The Files page and the guide say so.
163. **Only sound and video open in the browser.** Everything else is a download with `nosniff` and an empty content
     policy, so an uploaded HTML or SVG file never runs as a page of the blog.
164. **Smaller copies of a picture are made once, on upload**, one picture at a time and only up to 24 megapixels, because
     the editor has 256 MB of memory. GIFs keep only their original, since a copy would not move. Cropping happens in the
     browser and saves a new picture; the old one stays for earlier versions of the post.
165. **WordPress, Ghost and Hashnode now get whole addresses for uploaded pictures and files.** They got `/media/…`
     before, which is broken anywhere but on the blog. Only DEV.to had this right.

## Team (2026-12-25)

166. **Owners stay in the configuration, everybody else is in the database.** `HCI_ADMIN_ALLOWED_EMAILS` names the owners, as
     before, so nobody can lock them out or make themselves one from the editor. The rest are rows an administrator adds.
     People are looked up on every request, so a new role or a removal works at once, without signing out.
167. **What a route needs is one list, and what is not listed is for administrators.** A page somebody forgets to add is then
     closed, not open. A test checks that the lists name real routes. Contributors and authors reach only posts that name
     them as an author; only an editor can change who the authors are.
168. **Authors are part of a version, as short names (`authors` in the metadata).** The names, texts and pictures come from the
     profile when the page is drawn, so a changed name shows on old posts. The short name never changes. Posts without the
     field keep the blog's own name, and their hashes do not change. People who leave are marked, never deleted, so a
     byline keeps its name.
169. **A contributor asks through the same approvals as an assistant.** A set time and a private link follow only versions
     saved by somebody who may publish, so an edit nobody has read never goes out by itself. If the plan includes an email,
     only an editor's version moves it.
170. **The activity log says who, what and when.** It holds no text, no keys and no network addresses, and leaves out what the
     programs do by themselves. An action still succeeds if its line cannot be written; that failure goes to the program's log.
171. **The public blog's database role can read six columns of `staff`**: workspace, short name, name, text, picture and
     website. It cannot read email addresses or roles.
172. **The blog is one account on the social web, over ActivityPub.** Not one for each author: followers follow the blog. Its name
     is fixed once chosen, because other servers know it by that name. Posts have an address by id, so a changed slug does not
     make a new post elsewhere.
173. **The public process keeps messages unread; the worker believes them.** Checking a signature needs a request to a server
     a stranger names, and the public process makes no such requests. It takes signed messages only, up to 256 KB each and 2,000
     waiting. The worker reaches public HTTPS addresses only, and drops whatever its named sender did not sign.
174. **Older draft-cavage signatures, not RFC 9421.** That is what Mastodon and others send and accept today.
175. **Followers are told of a post by comparing versions, not by the publisher.** However a post was published, changed or
     removed, the worker sees that its version differs from the one followers know. Nothing that was live before the account
     was turned on, or is dated over a week back, is sent.
176. **Other people's HTML is rewritten from a short list of tags before it is stored.** Their pictures load from their own
     servers in the editor, without saying where from; that server still sees the network address of whoever reads.
177. **Answers from the social web are not shown under posts.** They are other people's words, written elsewhere, and showing
     them would need the same moderation as comments. The number of likes and shares is shown.
178. **The account's private key is in the encrypted store (#77)** as `SOCIAL_KEY`. If `HCI_SECRETS_KEY` is lost, the account
     cannot speak any more, and its followers have to follow a new one.
179. **An own theme is a stylesheet, not HTML.** It sits on one of the blog's five layouts. The pages hold sign-in, comment and
     member forms, so HTML from outside could break or misuse them. The text is checked before readers get it: no `@import`, no
     address on another site, no escapes that would hide one, nothing left open. A draft is kept even when it is wrong.
180. **A draft theme is seen only with its own fingerprint in the address.** Anybody may preview the five built-in themes; a
     draft needs the hash of its text, so it cannot be guessed, and an old link stops working after the next save.
181. **Collections list posts and do not move them.** A post keeps `/posts/name`, so links, feeds and the copies' canonical
     addresses do not change with the way the blog is arranged. A page and a collection cannot share an address.
182. **English phrases are the keys of a translation.** A phrase nobody translated shows in English, so a page is never empty.
     A test reads the code and the templates and fails if a phrase is missing from the list. Emails stay in English for now.
183. **The bar for the team opens nothing.** The blog and the editor are separate programs on separate hosts. A link that works
     once, for ten minutes, puts a random value in one browser; the blog then draws links to the editor, which still asks who
     is there. The bar goes when the person leaves the team. Pages with it are never cached, and visits with it are not counted.
184. **A member's podcast address is their key.** Podcast apps cannot sign in. The address is random, only its hash is
     stored, a new one ends the old one, and it stops with the account. Sound files keep their own unguessable addresses, so
     somebody who shares a file's address shares the file.
185. **A friend counts once they confirm their address, and the reward is a label.** Nothing is counted for one's own address.
     Labels already decide who reads what, so no second system of rights is needed. A label is not taken back.
186. **A change to several posts is an ordinary new version of each.** It goes through the same checks, and one that fails does
     not stop the others. Sending after it reaches only places that already have the post, are behind, and need no decision,
     and never turns a draft into a public post.
187. **Keys are made in the editor and only their hash is kept.** They are random and long, so a plain SHA-256 is enough. A key
     opens the routes it was given and no others; a route that nobody listed is closed. An assistant's key can hold only
     reading and drafts, and the database refuses anything more.
188. **The editor serves the API; the browser session does not open it.** One more public host is not needed. Only a key counts, so
     another site cannot use the owner's sign-in.
189. **With a key there is one way to publish: `/posts/{id}/publish`.** It makes the checks the editor makes, such as not
     publishing a post for members while nobody can sign in. The lower-level route for operations stays closed to keys.
190. **The public read API gives what a visitor sees and nothing more.** It reads through the same role and queries as the pages,
     so a post for members gives its open part. It is open to every origin because it holds nothing private.
191. **Events hold ids, and are written only while something listens.** Database triggers write them, so no path that changes a
     reader or a comment can forget to. An import sends none: one message for each of a thousand rows helps nobody.
192. **The worker wakes the sender after the outbox is committed.** It did so before, so the sender could look too early, find
     nothing, and leave a message until the next poll, 15 minutes later in production.
193. **A subscriber added through the API is an import.** The caller says how the person agreed, that is kept, and somebody who
     left is not brought back.
194. **A product's rating is typed as stars, and copies get the card's name in bold instead of its marker.** Both read well in
     a place that knows nothing of the card. The older markers stay as they are in copies: changing them would make every
     copy already sent look out of date.
195. **An owner can delete a post for good.** *Approved by the owner of the project on 2026-12-25; it narrows spec invariant 2 and
     "Do not cascade-delete revision history".* A version still never changes and cannot be deleted alone. The whole post goes at
     once, through the database function `erase_asset`. The runtime role still has no `DELETE` on history, and the triggers
     still refuse everybody else, the table owner included. Only the editor offers it: the API and assistants cannot.
196. **Deleting waits until the post is down everywhere and followers were told.** Otherwise copies would be left that HCI no
     longer knows about. For a place without delete, the owner confirms they removed it by hand.
197. **The log line for a deleted post does not hold its title**, because the title may be what had to go. It is written in the
     same transaction. Pictures stay: they are shared between posts by the hash of their bytes.
198. **An uploaded picture can be deleted, also while it is in use.** The page names every place that shows it and asks for a tick.
     Refusing would keep a picture that has to go at once. Older versions are not searched: they are said to lose it. The
     picture is found in what is saved, so one in text not saved yet counts as not used.
199. **Pictures are cached for a day, no longer for a year.** The year was safe while a picture could never go. After a day a
     browser asks again and gets a short "not changed". This changes decision 74: a picture stays at its address only until
     it is deleted. Copies cached under the old rule stay until Cloudflare's cache is cleared.
200. **The rich editor makes only tables that Markdown can keep:** one header row, one line in a cell, one alignment for a column,
     no merged cells. What is pasted is made to fit. HTML in a cell still opens the post as Markdown. The parser still stores
     a table word for word, so no saved version changes.
201. **A footnote belongs to the text that mentions it.** They are printed at the end of a post, so one mentioned only in a part
     for members was shown to everybody. Now it has the marks of that part, and copies and the public Markdown leave it out.
     One that text for everybody also mentions stays public. The page of a post published before this changes when the post
     is published again.
202. **Boxes of a task list become ☐ and ☑ outside the blog:** in emails, feeds, the content API's HTML and copies on Ghost and
     WordPress. Mail programs and other sites often drop form fields, and then done and not done look the same. Places that
     take Markdown get it as it was written.
203. **A topic that begins with # is hidden**, as in Ghost. The blog keeps hidden topics apart from the others when it reads a
     post, so no page, feed, search or public API answer can show them by mistake. Copies on other sites and plugins do not get
     them either. They can still choose posts for a collection or the podcast. Importing from Ghost keeps them.
204. **The command palette has a list of its own** (`/go.json`), made for the person signed in from the same table of roles that
     guards the pages. It finds the 200 posts changed last, like the Posts page. It can save and preview, but it only moves to
     the Publish button: making something public takes a press on the button itself. On a Mac it opens with ⌘ K only, because
     Ctrl K deletes text there.
205. **AI apps connect at `/mcp` on the editor and sign in with OAuth 2.1**, as MCP asks for. The editor is its own authorization
     server, with the sign-in people already use in front. That keeps a managed identity service out (P4 had left the choice
     open) and adds no dependency. It speaks MCP 2026-07-28 and the versions before it that begin with a handshake.
206. **An app is a limited agent.** Its calls go through the same API and the same list of routes as an assistant's key, inside
     the program. Its token works only at `/mcp`, not at `/api`. No scope to publish exists, so none can be asked for.
207. **Only owners and administrators let an app in**, because it reads every draft. This is checked again on each request: the
     app stops when that person leaves or gets a lower role.
208. **Access tokens last an hour. Refresh tokens change with each use and end after 90 days without one.** A code used twice, or
     a refresh token used again more than a minute later, stops the app, because somebody has a copy. Only hashes are stored.
209. **An app registers without being stored.** Its id is its own registration, signed with the session key, so strangers cannot
     fill the database. Changing the session key makes such apps register again. Newer apps use the https address of a page
     about them, which is read only after somebody signed in, and never from inside our network. If anything about a request
     is wrong the person is told here and sent nowhere, so the address cannot be used to send people to other sites.
210. **An effect, such as snow, is one stylesheet over any theme.** No script, so the blog's rule against scripts stands, and only
     transforms move, so it costs little. It lies behind the words. A new effect is a file and a line in the list of effects.
     Readers can stop it, because anything that moves for longer than five seconds needs a way to stop it (WCAG 2.2.2).
211. **`/effect` on the blog gives the effect in use, or an empty stylesheet.** The portfolio links to it, so one switch in the
     editor serves every site and the portfolio needs no release to turn snow on or off. It loads after the page, so the
     portfolio does not wait for the blog. The address has no `.css`, because Cloudflare keeps those for four hours.
212. **A page of the blog reads each thing once, and what it can at the same time.** The database may be far from the server, so
     what counts is the number of trips made one after another. The first setting asked for brings all of them, and the posts
     and authors are read alongside. Nothing is kept after the request, so a change still shows on the next one, with any
     number of copies of the blog running. A test counts the trips.
213. **Whether email works is one row for the whole installation**, because all workspaces share one mail server. It holds a
     reason, the server's answer without addresses, and times. It is written with each email, so it never says more than the
     last try showed. A refusal of one reader's address is not trouble with the server, and is neither shown nor sent again.
214. **What was given up on waits for a person.** When email works again the owner presses a button. HCI does not send days-old
     posts by itself, and does not offer an email whose last answer was that the reader's address is wrong.
215. **Snow settles without a script.** Each pile is a drawing that rises slowly from the moment a page opens, so the blog keeps
     its rule against scripts and other sites get it from the same stylesheet. The cost: piles do not grow flake by flake, and
     start again on the next page. The drift lies over the page, not behind it, because words on top of white snow could not
     be read in dark mode. The page gets room below, so the drift hides no last line.
216. **A release does not repeat tests that passed.** A tag points at a commit already on `main`, so its run looks for a finished,
     successful CI run of a push to `main` with the same commit, and skips the tests and race checks if there is one. Runs from
     pull requests never count, and any doubt (main still running or failed, GitHub not answering) means the tests run.
     The image is still built again, because it carries the version. The cost: a release no longer gives a flaky test a second
     chance to show itself.
217. **The pointer sweeps settled snow away, with the one script the blog has.** This narrows 210 and 215: a stylesheet cannot
     remember where a pointer went. The script stands in the page and the security policy names its fingerprint, so only exactly
     that text can run, and only on pages that show the effect; without one, or for a reader who turned it off, the policy
     allows no scripts as before. It loads nothing, sends nothing and stores nothing, and the snow still falls and settles
     without it. The editor serves it as a file. Other sites load `/effect/script`, so they run what the blog gives them.
218. **Snow is drawn by its script, not by the stylesheet.** This replaces 215 and what 210 and 217 say about a sheet that is whole
     without a script. Snow that is ploughed, rolls into balls and can be thrown has to be drawn as it changes. Falling chips
     are one canvas behind the page; each pile is a small canvas inside the thing it lies on, so it scrolls with it. The
     drift along the bottom of the window is gone. Where scripts are off there is no snow, and nothing else changes. The rest of 217
     stands: the script is let in by its fingerprint, only while the effect shows, and loads, sends and stores nothing.
219. **An email shows the opening of a post and leads to the blog.** This narrows 138: the snapshot is still the whole text, but what
     is sent is the summary, about 80 words and a button, so that posts are read on the blog. Each newsletter can send whole
     posts instead. A post that is only an email is always whole, since there is nowhere to read on. The email is cut when it is
     sent, after the marks for members, so nothing more is shown to anybody than before.
