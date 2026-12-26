# HCI

**Write once. Live everywhere. Know what drifted.**

HCI is a self-hosted blog, editor and newsletter for one author. A post is written once and published to your own blog,
DEV.to, WordPress, Ghost and Hashnode. HCI keeps every version, notices when a copy falls behind or was changed elsewhere,
and never overwrites anything in silence. HCI is a working name. Current release line: `v0.x`, so things can still change.

## What it does

| | |
|---|---|
| **Write** | Rich editor or Markdown, blocks from a "/" menu, snippets, pages, every version kept |
| **Publish** | Several places at once, now or later; private links to drafts; a board of which copy is behind |
| **Blog** | Five themes, your colours and menu, search, series, RSS, redirects; no scripts (but for a seasonal effect) and no tracking cookies |
| **Email** | Several newsletters with their own design, groups, import and export, automations, previews and tests |
| **Know** | Visitors, sources, countries, sign-ups and email clicks, counted on your own server |
| **Members** | Sign-in by email, posts or parts for members or a label, gift links, your own fields |
| **Talk** | Comments with replies and likes, shown after your approval or at once for members |
| **Move** | Import from Ghost, WordPress, Medium and Substack; export everything in one file |
| **Connect** | Git repositories, plugins, webhooks, and AI assistants that can draft but not publish |

Not yet: more than one author, payments. See [the build order](docs/GHOST_FEATURES.md#build-order).

## Documents

| For | Read |
|---|---|
| Using the editor, blog and newsletters | [docs/GUIDE.md](docs/GUIDE.md) |
| Every Ghost feature, and whether HCI has it | [docs/GHOST_FEATURES.md](docs/GHOST_FEATURES.md) |
| What the product is, and where it goes | [docs/PRODUCT.md](docs/PRODUCT.md), [docs/ROADMAP.md](docs/ROADMAP.md) |
| Installing with Docker, Portainer or CasaOS | [deploy/compose/README.md](deploy/compose/README.md) |
| Installing on Kubernetes with Helm and Argo CD | [deploy/README.md](deploy/README.md) |
| Versions and releases | [docs/RELEASING.md](docs/RELEASING.md) |
| Publishing from Git | [docs/GIT.md](docs/GIT.md) |
| Writing a plugin | [docs/PLUGINS.md](docs/PLUGINS.md) |
| Connecting Claude, Grok, Gemini and other AI apps | [docs/GUIDE.md](docs/GUIDE.md#assistants) |
| The API, webhooks and JavaScript client | [docs/API.md](docs/API.md), [api/openapi.yaml](api/openapi.yaml) |
| Why things are the way they are | [docs/DECISIONS.md](docs/DECISIONS.md) |

The plans and `M*_REPORT` files in `docs/` are records of finished stages and are not kept up to date.

## Install

The quickest way is one Docker stack with the database, API, worker, blog and editor: follow
[deploy/compose/README.md](deploy/compose/README.md). **Set up backups before it holds the only copy of your writing**;
both install guides say how.

### Email

Sign-up and newsletters need an SMTP account. Set `HCI_SMTP_HOST`, `HCI_SMTP_PORT` (587, or 465), `HCI_SMTP_USERNAME`,
`HCI_SMTP_PASSWORD` and `HCI_MAIL_FROM` for the worker, then restart. In Compose they go in `deploy/compose/.env`; in Helm
use `mail.enabled` and a secret. Your provider will ask you to verify the sending domain (SPF and DKIM records); without
that, mail lands in spam. Only the worker sends mail, so without it nothing goes out.

---

# For developers

A Go modular monolith on PostgreSQL. The spec is in [docs/spec](docs/spec).

## Layout

```
cmd/api            REST API                       cmd/worker    publishes, sends email, runs schedules and plugins
cmd/admin          the editor                     cmd/blog      the public blog
cmd/migrate        migrations and setup           cmd/mcp       connector for an assistant
cmd/hci            CLI: push from Git, test a plugin
cmd/blogpreview    the blog's design, from local files
migrations/        append-only *.up.sql, embedded into the binary
internal/content   posts: document model, versions, merges, conflicts (no HTTP or SQL)
internal/publishing, adapters      operations, leases, and one adapter per place
internal/newsletter, schedule      emails, automations, timed posts
internal/admin, blog               the two web programs, server-rendered
internal/staff     who may sign in and do what
internal/social    the blog on the social web (ActivityPub)
internal/plugins, media, files, importer, gitpush, mcp, secrets, auth
internal/persistence/postgres      pgx adapters, transactions, migrator
internal/transport/http            REST handlers
internal/app       puts it together
web/editor         source of the editor script    e2e/          browser tests
```

Dependency direction: transport → content service → ports ← postgres adapters.

Each program has its own database role. The public blog uses `hci_blog`: it cannot read drafts, subscribers or figures, and
does the few things it needs through database functions.

## Prerequisites

Go 1.26+, PostgreSQL 14+ (16 tested). `docker compose up -d postgres` gives you one; any server works.
**Tests need neither**: they start an embedded PostgreSQL (first run downloads ~30 MB, cached) unless
`TEST_DATABASE_URL` points at a superuser connection.

## Local setup

```bash
docker compose up -d postgres
```

Create the migration owner (once, as superuser), run migrations, then create the least-privilege login:

```bash
psql postgres://postgres:postgres@localhost:5432/hci -f scripts/dev-roles.sql
```

```bash
export HCI_MIGRATE_DATABASE_URL='postgres://hci_owner:hci_owner_pw@localhost:5432/hci?sslmode=disable'
go run ./cmd/migrate up
```

```bash
psql postgres://postgres:postgres@localhost:5432/hci -f scripts/dev-runtime-login.sql
```

Provision a workspace (prints its ULID) and start the API with a dev token bound to it:

```bash
WS=$(go run ./cmd/migrate create-workspace "Demo")
export HCI_DATABASE_URL='postgres://hci_app:hci_app_pw@localhost:5432/hci?sslmode=disable'
export HCI_STATIC_TOKENS="dev-token-0123456789=$WS:alice"
go run ./cmd/api
```

Try it:

```bash
curl -s -X POST localhost:8080/v1/assets \
  -H 'Authorization: Bearer dev-token-0123456789' -H 'Idempotency-Key: demo-key-0001' \
  -d '{"content_type":"article","title":"Hello","slug":"hello",
       "initial_source":{"format":"markdown","raw":"# Hello\n"},
       "document":{"schema_version":1,"metadata":{"title":"Hello"},
                   "blocks":[{"id":"b1","type":"heading","text":"Hello"}]}}'
```

Repeat the exact request: same asset and revision come back with `Idempotent-Replayed: true`.

### Configuration (environment)

| Variable | Default | Meaning |
|---|---|---|
| `HCI_DATABASE_URL` | required | API and worker; a login that has role `hci_runtime` |
| `HCI_MIGRATE_DATABASE_URL` | required for `cmd/migrate` | migration owner connection |
| `HCI_HTTP_ADDR` | `:8080` | API listen address |
| `HCI_STATIC_TOKENS` | empty | API tokens: `token=WORKSPACE_ULID:actor[:user\|service\|agent[:scopes]],...` |
| `HCI_MAX_BODY_BYTES` | 4 MiB | API request body cap |
| `HCI_LOG_LEVEL` / `HCI_LOG_FORMAT` | `info` / `json` | `text` for humans |
| `HCI_SHUTDOWN_TIMEOUT` | `15s` | graceful shutdown (API) |
| `HCI_READY_CHECK_DB` | `1` | `0` keeps `/readyz` from waking a database that sleeps when idle |
| `HCI_SECRETS_KEY` | empty | encrypts keys saved in the editor; 32 or more random characters, the same for the API, editor and worker |
| `HCI_SECRET_<WORKSPACE_ULID>_<NAME>` | none | a key from the environment, for `config_ref` `env:NAME` |
| `HCI_WORKER_POLL` | `2s` | how often the worker looks for work |
| `HCI_WORKER_WAKE_ADDR` / `HCI_WORKER_WAKE_URL` | empty | the worker listens here; the other programs call it to start work at once |
| `HCI_SMTP_*`, `HCI_MAIL_FROM` | empty | see [Email](#email) |
| `HCI_DEVTO_BASE_URL` | `https://dev.to` | DEV.to API origin |
| `HCI_BLOG_BASE_URL` | `http://localhost:8080` | public address of the blog, used in links and emails |
| `HCI_BLOG_DATABASE_URL` | required for the blog | a login that has role `hci_blog` |
| `HCI_BLOG_WORKSPACE_ID`, `HCI_BLOG_DESTINATION_ID` | required for the blog | which blog to serve |
| `HCI_BLOG_HTTP_ADDR` | `:8080` | blog listen address |
| `HCI_BLOG_TITLE`, `_TAGLINE`, `_AUTHOR`, `_ABOUT` | `Blog` / empty | words on the blog |
| `HCI_BLOG_NEWSLETTER` | empty | `1` shows sign-up on the blog and subscribers in the editor. Compose and Helm set it when mail is on |
| `HCI_ADMIN_BASE_URL`, `_DATABASE_URL`, `_WORKSPACE_ID` | required for the editor | its public address, a `hci_runtime` login, and the workspace |
| `HCI_ADMIN_OIDC_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET` | required for the editor | sign-in provider |
| `HCI_ADMIN_ALLOWED_EMAILS`, `HCI_ADMIN_SESSION_KEY` | required for the editor | who may sign in, and the key for sessions |
| `HCI_ADMIN_HTTP_ADDR` | `:8080` | editor listen address |

### API

The editor serves this API at `/api/v1` with keys made on its Developers page, and more routes for posts, readers and settings:
see [docs/API.md](docs/API.md). `cmd/api` is the same API as a program of its own, for tokens from `HCI_STATIC_TOKENS` too.

Endpoints: `GET /healthz`, `GET /readyz` (pings DB), then under `/v1`:

| | |
|---|---|
| `POST /assets`, `GET /assets/{id}` | create asset + initial revision; read asset/head (ETag) |
| `GET /assets/{id}/revisions[?limit&cursor]`, `GET …/revisions/{rid}` | DAG nodes with `parents`; one immutable revision |
| `POST /assets/{id}/revisions` | propose against explicit `base_revision_id` → `head_advanced` / `branch_created` / 409 `revision_base_stale` |
| `POST /assets/{id}/merges` | explicit merge: ≥2 parents + `expected_head_revision_id` → 201 or 409 `head_moved` |
| `GET/POST /assets/{id}/sources`, `PATCH /sources/{id}` | bind origins; write grants are explicit and audited |
| `GET /assets/{id}/conflicts[?status]`, `POST /conflicts/{id}/resolutions` | list; close with `merged` (existing descendant revision) or `dismissed` |
| `POST /imports` | first sight of a Markdown file: creates asset + source + revision; unknown-but-identical content → 409 `identity_ambiguous` |
| `POST /sources/{id}/ingestions`, `GET /sources/{id}`, `GET /sources/{id}/observations` | submit a snapshot (commit token + time + path + bytes); rename = path change on the same source; append-only observation log |
| `POST/GET /destinations` | register / list destinations |
| `GET/POST /assets/{id}/publications`, `GET /publications/{id}` | bind asset to destination; read state (`delivered_revision_id`, `last_observation`) |
| `POST /publications/{id}/operations`, `GET /operations/{id}` | enqueue create/update/delete/reconcile (202, Idempotency-Key required); poll status |
| `POST /validate`, `POST /preview` | check Markdown; see it as HTML. Nothing is saved |
| `GET/POST /publication-requests` | an assistant asks for a post to be published; only the owner approves, in the editor |

Publishing: run the API and, separately, `go run ./cmd/worker` (same `HCI_DATABASE_URL`). The worker claims operations with leases,
calls the destination, verifies by reading back, then advances `delivered_revision_id`. Reports: [docs/M4_REPORT.md](docs/M4_REPORT.md).

DEV.to: easiest is the editor's Connections page (needs `HCI_SECRETS_KEY`). Or give the **worker** `HCI_SECRET_<WORKSPACE_ULID>_DEVTO=<your DEV API key>`, then register
`{"kind":"devto","account_id":"<username>","config_ref":"env:DEVTO"}`. A `create` publishes a **public** article unless the
operation has `"draft": true`; a later `update` without it publishes the draft. Set `canonical_url` when creating the
publication to point DEV at your original. `delete` unpublishes to a draft. Never put the key in `config_ref`.
See [docs/M5_REPORT.md](docs/M5_REPORT.md) and [docs/M6_REPORT.md](docs/M6_REPORT.md).

Live check against real dev.to (opt-in; the key stays in your shell):

```bash
read -rs "HCI_LIVE_DEVTO_KEY?DEV API key: " && export HCI_LIVE_DEVTO_KEY
```

```bash
make live-devto                              # creates and updates a draft
```

```bash
HCI_LIVE_DEVTO_PUBLISH=1 make live-devto     # also publishes briefly, then unpublishes
```

Ingestion example: `POST /v1/imports` `{provider, external_account, external_id, location, observed_token, observed_at, content, write_enabled:true}`
→ then per commit `POST /v1/sources/$S/ingestions` `{observed_token, observed_at, location, content}`. Unchanged bytes → `unchanged`;
changed bytes → a proposal against the source's last synced revision (head advances, or a sibling + conflict if the platform diverged);
unparseable → 422 and the bytes are kept in the observation log. Reports: [docs/M3_REPORT.md](docs/M3_REPORT.md).

Two-source example (after creating an asset `$A` with head `$R1`, and sources registered with `"write_enabled":true`):
propose `R2A` and `R2B` both with `"base_revision_id":"$R1","allow_branch":true` → second returns `branch_created` + a conflict;
then `POST /assets/$A/merges` with both as `parent_revision_ids` and `expected_head_revision_id` = `R2A`.

## Testing

```bash
go test ./...            # unit + PostgreSQL integration + API (embedded PostgreSQL)
go test -race -count=1 ./...
go vet ./... && go run honnef.co/go/tools/cmd/staticcheck@latest ./...
TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable' go test ./...  # use your own server
```

Each test gets its own database cloned from a migrated template, and the app pool runs as `hci_runtime`
(`SET ROLE`), so the tests also prove the application works with least-privilege grants.

Browser tests of the blog and editor, including screenshots: see [e2e/README.md](e2e/README.md).

## Changing the editor or the blog

After changing `web/editor/main.js`: `cd web/editor && npm ci && npm run build`, then commit
`internal/admin/static/editor.js`. To see the blog's design with local Markdown files and no database
(<http://127.0.0.1:8090>):

```bash
go run ./cmd/blogpreview
```

## Migrations

Files in `migrations/` are applied in version order, each in its own transaction under an advisory lock;
applied versions are tracked as a set in `schema_migrations`. Never edit a migration that was released: add a new one.
Numbers `000002–000004` are left out on purpose.
