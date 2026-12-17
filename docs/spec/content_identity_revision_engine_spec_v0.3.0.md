# Content Identity & Revision Engine, v0.3.0 (amendment)

Date: 2026-12-16. Amends [v0.2.0](content_identity_revision_engine_spec_v0.2.0.md), which stays
authoritative for everything not listed here. Milestones M0 to M5 of v0.2.0 are complete.

## Unchanged
ULID identity; hybrid source plus canonical AST; shared revision authority; immutable revisions;
revision DAG; no silent last-write-wins; explicit merge; workspace scoping; PostgreSQL only
(no Redis or Kafka); no exactly-once claim for third-party APIs.

## Changed non-goal
v0.2.0 excludes "AI authoring or agent autonomy". AI authoring stays excluded. Agents **operating**
content through the API is now in scope, with least privilege and approval for externally visible
actions.

## New milestones
| Milestone | Scope | Done when |
|---|---|---|
| M6 | DEV.to draft mode, canonical URL, fidelity and partial-failure tests, live run | One article created, updated and unpublished on real DEV.to with no duplicate |
| M7 | Public owned blog with canonical link, RSS, sitemap | A published article is readable at its URL and in the feed |
| M8 | Git client (`hci push`, GitHub Action) | Commit then publish with no hand-written API calls |
| M9 | Scoped agent tokens, approvals, validate and preview, thin MCP server | An agent cannot publish without approval |
| M10 | Assisted Medium handoff (`awaiting_external_action`) | Handoff audited; HCI never calls Medium |
| M11 | Import a remote edit as a sibling revision | A DEV.to edit can be accepted, rejected or merged without loss |

M10 and M11 wait for the validation gates in [PRODUCT.md](../PRODUCT.md). M9 no longer does (owner decision,
2026-12-16): it follows M7, ahead of M8, and includes an AI review shown to the approver.
Publication by an agent needs a human approval. No external plagiarism service (owner decision).

## M6 contract additions
- A publication may carry a requested canonical URL (absolute HTTPS), fixed when it is created.
  Delivery and reconciliation verify it.
- `create` and `update` operations may ask for a draft. Publication status `draft` means the remote
  object exists and is not public. A published article cannot be turned into a draft by `update`;
  use `delete`.
