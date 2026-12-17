# HCI plan after M5

Status: P0 and P1 done (docs/M6_REPORT.md; live DEV.to run passed 2026-12-16).
Date: 2026-12-16.
Inputs: the shared ChatGPT conversation "Build Medium Automation Service", engineering spec v0.2.0, research package v0.1.0, and the current code.

## 1. Product direction (from the conversation)

- Name: **HCI, Hybrid Content Infrastructure** (codename, not a cleared trademark).
- One content identity, multiple sources, multiple destinations, operated by humans and AI agents.
- Sources: Git/Markdown first, then a native editor, then an existing CMS (Ghost, then WordPress).
- First customer: developers. India first (INR prices), international in USD.
- Owned blog is a destination of the same engine, not a second system. It is our own engine and website (no Ghost,
  WordPress or static-site generator), at blog.dhawalhost.com (see P2_PLAN.md).
- AI-native (2026-12-16): research and drafting happen in an assistant such as Claude or Grok, connected to HCI.
  Flow: assistant -> HCI -> AI review -> human approval -> own blog -> other platforms.
- The service will be public one day. It is a content control platform, not a reader community like DEV or Medium.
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
| DEV.to | Built; live run passed 2026-12-16 |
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

### Images (added 2026-12-16; after P2, before P4)
Upload images, keep them in object storage and serve them from the blog. Send absolute image URLs to other
destinations. Limit type and size, and check file contents, not only the name.

**Done:** an article with an uploaded image shows it on the blog and on DEV.to.

### P4. Agent interface
Scoped tokens per agent, approval required for externally visible actions, validate and preview endpoints,
then a thin MCP server over the same services. This connects assistants such as Claude or Grok, where
research and drafting happen.

The service will be public (owner, 2026-12-16), so the MCP server is remote from the start. Before the API or MCP
server is exposed, real authentication (OAuth) replaces the development-only static tokens (ADR 0003), and
approval uses a credential the agent does not hold.

Through the connector an agent can create and edit drafts, preview, run the review, request publication and check
status. Start with Claude; what Grok supports is not checked. A Claude plugin that packages the connector with
writing and review instructions can follow.

Local testing (required, 2026-12-16): the same MCP server also runs on the developer's machine against a local
HCI, over stdio, with a development token. Development tokens are accepted only when HCI listens on a loopback
address, so a public deployment cannot enable them. Approval still uses a credential the agent does not hold.
The remote login flow is tested separately against a development tenant of the identity provider.

Connect flow (decided 2026-12-16), as other connectors do it:
1. The user adds the connector URL in the assistant.
2. A browser opens the sign-in page.
3. The user signs in and sees the requested permissions (draft, preview, request publication).
4. The assistant gets a limited, expiring token. The user can revoke it at any time.

HCI does not implement login itself. Identity provider: managed (owner, 2026-12-16), with "Sign in with Google",
"Sign in with GitHub" and email with password (email verification and two-factor login on). The provider stores
and resets passwords; HCI never sees them. Product not chosen; candidates include Auth0, Okta and WorkOS. Google and GitHub are sign-in
options inside that provider, not the token issuer for HCI. Before choosing, check how it supports MCP client
registration, that it can issue tokens with HCI's scopes, and its price. HCI adds token validation, user-to-workspace mapping, per-scope permissions, a
connected-apps page and an approval screen. Public signup and per-user destination accounts come later.

A review step before publication (decided 2026-12-16): an AI review of facts, sources, tone and originality,
shown to the human who approves. No external plagiarism service (owner decision).

Approval alerts: when a draft waits for approval, the owner gets an email or chat message (channel not chosen).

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

### Before others sign up (not scheduled)
- Each user connects their own DEV.to account; keys held in a secret manager.
- Terms, privacy policy, account deletion and takedown of abusive posts. Get India's IT Rules obligations checked
  by someone qualified.
- Rate limits and usage caps.
- Billing.

## 4. Validation track (runs alongside, mostly yours)

- Hands-on teardown of FoPost first, then Postiz and PostDelegate.
- 18 interviews: 8 technical bloggers, 5 open-source maintainers, 5 developer advocates.
- Gates: at least 8 report recurring pain, at least 5 show a concrete reason to change, at least 3 agree to
  a paid pilot. If a small GitHub Actions script solves their problem, do not build the platform.
- Founding prices to test: Free, Solo ₹149, Creator ₹399, Studio ₹999, Business by pilot.
  International: $4, $10, $25, $59+.

Claude can draft the interview guide, scorecard and a desk comparison. Accounts and interviews are yours.

## 5. Recommended order

P0, P1, P2, images, P4, P3, then stop and check the validation gates before P5 and P6. On 2026-12-16 the owner moved
P4 to directly after P2, ahead of validation, for use with their own blog.

## 6. Not adding

Redis and Kafka. Kubernetes is used for hosting (owner, 2026-12-16) and object storage arrives with the images
phase. Still not adding: an AI writing assistant, social
scheduling, analytics, and Medium API publishing. The PostgreSQL worker already covers queueing.

## Repository (agreed 2026-12-16, not done)
- Private GitHub repository `dhawalhost/hci`; push when the owner shares the URL.
- Push with the `dhawalhost` account: `gh auth switch --user dhawalhost` (another account is active by default).
- Before pushing: commit pending work, scan for secrets, and rename the Go module from `hci` to
  `github.com/dhawalhost/hci`.

## 7. Unverified external claims

- Medium's official API docs repository is archived (2023-03-02) and says no new integrations are allowed.
  Checked directly.
- Medium's API terms, rules, import behaviour and canonical URL handling: **not checked**. The help and
  policy pages refused automated access (HTTP 403). Read them yourself before P5.
- Competitor features, competitor prices, and the Hashnode paid-API claim come from the conversation and
  were not re-checked.
