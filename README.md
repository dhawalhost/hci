# Content Identity & Revision Engine — M0 – M3

Go modular monolith on PostgreSQL implementing the foundation (M0) and content core (M1) of
`content_identity_revision_engine_spec_v0.2.0`, plus M2 shared authority (explicit-base proposals, sibling branches,
conflicts, explicit multi-parent merge, ancestry). Out of scope until later milestones: Git/CMS ingestion, publishing, MCP, UI.

- Design decisions and deviations: [docs/DECISIONS.md](docs/DECISIONS.md)
- Spec-to-implementation mapping and evidence: [docs/COMPLETION_REPORT.md](docs/COMPLETION_REPORT.md) (M1), [docs/M2_REPORT.md](docs/M2_REPORT.md)
- API contract: [api/openapi.yaml](api/openapi.yaml)
- Connecting an assistant (MCP, approval before publishing): [docs/P4_PLAN.md](docs/P4_PLAN.md)
- Versions and releases (`v0.x.x` tags): [docs/RELEASING.md](docs/RELEASING.md)
- Writing a plugin (events, extra destinations, `hci plugin test`): [docs/PLUGINS.md](docs/PLUGINS.md)

## Layout

```
cmd/api            HTTP server
cmd/migrate        `up` and `create-workspace` (runs as the migration OWNER role)
migrations/        append-only *.up.sql, embedded into the binary
internal/identity  ULID type + injectable clock/entropy generator
internal/content   domain: document model, canonical JSON + hashing, validation, service, repository ports
internal/audit, idempotency, uow   ports (no SQL types)
internal/persistence/postgres      pgx adapters, transaction wrapper, migrator
internal/transport/http            REST adapter, middleware, error envelope
internal/auth, config, platform/logging, app (composition root)
internal/testutil/pgtest           isolated migrated databases for tests
```

Dependency direction: transport → content service → ports ← postgres adapters. `internal/content` imports no HTTP or SQL packages.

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
| `HCI_DATABASE_URL` | required | runtime connection; must be a login that has role `hci_runtime` |
| `HCI_MIGRATE_DATABASE_URL` | required for `cmd/migrate` | migration owner connection |
| `HCI_HTTP_ADDR` | `:8080` | listen address |
| `HCI_STATIC_TOKENS` | empty | **dev only** `token=WORKSPACE_ULID:actor[:user\|service\|agent],...` |
| `HCI_MAX_BODY_BYTES` | 4 MiB | request body cap |
| `HCI_LOG_LEVEL` / `HCI_LOG_FORMAT` | `info` / `json` | `text` for humans |
| `HCI_SHUTDOWN_TIMEOUT` | 15s | graceful shutdown |
| `HCI_BLOG_BASE_URL` | `http://localhost:8080` | public base URL used to build owned-blog post URLs |
| `HCI_WORKER_POLL` | `2s` | worker poll interval (`cmd/worker`) |
| `HCI_DEVTO_BASE_URL` | `https://dev.to` | DEV.to API origin (https; http only for localhost) |
| `HCI_SECRET_<WORKSPACE_ULID>_<NAME>` | none | secret referenced by a destination's `config_ref` `env:NAME` (worker process) |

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

| `POST/GET /destinations` | register / list destinations (`owned_blog` in M4) |
| `GET/POST /assets/{id}/publications`, `GET /publications/{id}` | bind asset to destination; read state (`delivered_revision_id`, `last_observation`) |
| `POST /publications/{id}/operations`, `GET /operations/{id}` | enqueue create/update/delete/reconcile (202, Idempotency-Key required); poll status |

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

## Email sign-up

Set `HCI_SMTP_HOST`, `HCI_SMTP_PORT` (587, or 465), `HCI_SMTP_USERNAME`, `HCI_SMTP_PASSWORD` and `HCI_MAIL_FROM` for the
worker (in Compose: `deploy/compose/.env`; in Helm: `mail.enabled` and a secret), then restart. The blog then offers
sign-up, the editor lists subscribers, and each post has a page to preview, test and send it by email. Your provider will
ask you to verify the sending domain (SPF and DKIM records); without that, mail lands in spam.

## Migrations

Files in `migrations/` are applied in version order, each in its own transaction under an advisory lock;
applied versions are tracked as a set in `schema_migrations`. Never edit an applied migration. Numbers
`000002–000004` are reserved for the sources/conflicts/publication migrations of M2–M4 (spec numbering).

## Public blog (M7, in progress)

Preview the design with local Markdown files, no database (<http://127.0.0.1:8090>):

```bash
go run ./cmd/blogpreview
```

`cmd/blog` serves the published posts of one owned-blog destination. It needs `HCI_BLOG_DATABASE_URL` (a login in the
read-only role `hci_blog`), `HCI_BLOG_BASE_URL`, `HCI_BLOG_WORKSPACE_ID` and `HCI_BLOG_DESTINATION_ID`; see
`.env.example`. Plan: `docs/P2_PLAN.md`.

## Deployment

- Docker, Portainer, CasaOS: [deploy/compose/README.md](deploy/compose/README.md)
- Kubernetes (Helm, Argo CD): [deploy/README.md](deploy/README.md)
- Editor (`cmd/admin`): after sign-in, write, preview and publish to the blog and DEV.to; publishing activity
  and retry; merge conflicts; import Markdown files and manage sources. Setup in the two guides above.
  Rich text with pictures and a cover image (JPEG, PNG, GIF, 5 MB each), stored in the database.
  After changing the editor script: `cd web/editor && npm ci && npm run build`, then commit
  `internal/admin/static/editor.js`.

## Publishing from Git

`hci push` and a GitHub Action send Markdown files from a repository: see [docs/GIT.md](docs/GIT.md).
