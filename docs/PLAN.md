# HCI plan after M5

Status: **draft for review**. Nothing here is implemented.
Date: 2026-12-16.
Inputs: the shared ChatGPT conversation "Build Medium Automation Service", engineering spec v0.2.0, research package v0.1.0, and the current code.

## 1. Product direction (from the conversation)

- Name: **HCI, Hybrid Content Infrastructure** (codename, not a cleared trademark).
- One content identity, multiple sources, multiple destinations, operated by humans and AI agents.
- Sources: Git/Markdown first, then a native editor, then an existing CMS (Ghost, then WordPress).
- First customer: developers. India first (INR prices), international in USD.
- Owned blog is a destination of the same engine, not a second system.
- Publishing APIs, MCP, retries and approvals are **not** differentiators. The hypothesis to test is
  cross-system identity, revision lineage, drift detection and reconciliation.
- Medium: user-initiated only. No unattended AI publishing and no browser automation.

The first answer in the conversation (PublishBridge, Redis Streams, Medium-centred API) is superseded by
the later ones. The locked decisions stay as they are: ULID, hybrid source plus AST, shared authority,
immutable revision DAG, explicit merge, workspace scoping.

## 2. Where the code stands

| Capability | State |
|---|---|
| Identity, immutable revisions, DAG, conflicts, merge | Built |
| Git ingestion | Parser, rename and idempotency built. A client must send the observations: no Git protocol, webhook or polling |
| Owned blog | Stores rendered posts. **Serves no public page**, so its URLs do not resolve |
| DEV.to | Built, tested against a fake server only |
| Drift detection | Detects remote edits. Cannot import one as a revision |
| Agent access | REST with static development tokens. No scopes, approvals or MCP |
| Validate / preview | No endpoints |
| Medium, Hashnode, Ghost, WordPress | Not built |
| Native editor, dashboard, billing | Not built |
| Interviews, competitor testing, pricing tests | Not started in this repository |

## 3. Proposed phases

Each phase ends with a review, as before.

### P0. Record the direction
Git repository and first commit (needs your go-ahead), `docs/PRODUCT.md` from section 1, spec v0.3.0 covering
the new scope. v0.2.0 lists agent autonomy as a non-goal, so agent features need this change written down.

### P1. Prove publishing for real
- Live DEV.to run with a throwaway article (you supply the key on your machine).
- Draft mode and `canonical_url` for DEV.to. This changes accepted M5 decisions 54 and 56.
- Fidelity corpus: headings, code, tables, images, relative links, footnotes.
- Partial-failure test: one destination fails, worker restarts, no duplicate anywhere.

**Done:** one article created, updated and unpublished on real DEV.to with no duplicate.

### P2. Public owned blog
Serve posts over HTTP with canonical link, RSS and sitemap. Needs a domain and somewhere to host it.
Comes before DEV.to canonical URLs can be real and before Medium import can work.

**Done:** a published article is readable at its public URL and in the feed.

### P3. Git connector
A small `hci push` command and GitHub Action that send commits to the existing ingestion API.
Webhooks later, if users need them.

**Done:** commit, then publish, with no hand-written API calls.

### P4. Agent interface
Scoped tokens per agent, approval required for externally visible actions, validate and preview endpoints,
then a thin MCP server over the same services.

**Done:** an agent can draft and request publication, and cannot publish without approval.

### P5. Assisted Medium
A handoff destination: HCI gives the public URL, the operation waits for external action, the user imports
and publishes on Medium, then records the Medium URL. HCI marks it user-confirmed, not verified.

**Done:** the full handoff is audited and HCI never calls Medium.

### P6. Reconcile remote edits
Turn a detected remote edit into a sibling revision and resolve it with the existing merge.

**Done:** an edit made on DEV.to can be accepted, rejected or merged without loss.

### Later, only if validation passes
Ghost, WordPress, Hashnode, native editor, dashboard, teams, billing (UPI AutoPay and cards).

## 4. Validation track (runs alongside, mostly yours)

- Hands-on teardown of FoPost first, then Postiz and PostDelegate.
- 18 interviews: 8 technical bloggers, 5 open-source maintainers, 5 developer advocates.
- Gates: at least 8 report recurring pain, at least 5 show a concrete reason to change, at least 3 agree to
  a paid pilot. If a small GitHub Actions script solves their problem, do not build the platform.
- Founding prices to test: Free, Solo ₹149, Creator ₹399, Studio ₹999, Business by pilot.
  International: $4, $10, $25, $59+.

Claude can draft the interview guide, scorecard and a desk comparison. Accounts and interviews are yours.

## 5. Recommended order

P0, P1, P2, P3, then stop and check the validation gates before P4 to P6. P1 to P3 give a pilot user a
working Git to blog to DEV.to path, which is the workflow the interviews are about.

## 6. Not adding

Redis, Kafka, Kubernetes, object storage (until images are handled), an AI writing assistant, social
scheduling, analytics, and Medium API publishing. The PostgreSQL worker already covers queueing.

## 7. Unverified external claims

- Medium's official API docs repository is archived (2023-03-02) and says no new integrations are allowed.
  Checked directly.
- Medium's API terms, rules, import behaviour and canonical URL handling: **not checked**. The help and
  policy pages refused automated access (HTTP 403). Read them yourself before P5.
- Competitor features, competitor prices, and the Hashnode paid-API claim come from the conversation and
  were not re-checked.
