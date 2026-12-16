# M2 completion report — shared authority and explicit merge

Evidence (this repository, final run): `go test -race -count=1 ./...` passes in every package; 113 test cases, 0 failed/skipped;
`go vet` and `staticcheck` clean; statement coverage 83.6% of `internal/` (cross-package). M1 tests still pass unchanged
except where a test legitimately had to follow a stricter rule (see "Behaviour changes to M1"). Decisions/deviations:
`docs/DECISIONS.md` items 18–29.

## M2 "Done" criterion (spec §16)

> concurrent changes never silently overwrite and merged lineage is queryable

| Claim | Evidence |
|---|---|
| Concurrent changes never silently overwrite | `TestConcurrentProposalsFromSameHeadNeverOverwrite`: 10 goroutines, independent connections, same base. Exactly one `head_advanced`; the other 9 are `branch_created` (or `conflict_detected` with branching off). All 11 revisions persist with distinct content hashes, sequences 1..11 unique and gapless, 9 open conflicts, head = the single winner, asset version 2. Passes under `-race`. |
| Rejected edits are not lost | `TestStaleBaseWithoutBranchRecordsConflictAndNeverMovesHead`, `TestSharedAuthorityOverHTTP`: a 409'd proposal is still a readable immutable sibling. |
| Idempotent retries | same-key concurrent proposals → 1 revision (`TestConcurrentSameKeyProposalCreatesOneRevision`); a 409 outcome replays as 409 with the same conflict id; merge replay returns the same merge regardless of parent order. |
| Merged lineage is queryable | merge revision lists both parents in `GET …/revisions` and `GET …/revisions/{id}`; `IsAncestor` verified against an in-memory transitive closure on random DAGs (3 seeds × 30 nodes × all pairs) and in the critical-proof test. |
| Explicit-merge only | head only moves via base==head or merge against `expected_head`; stale merge → `409 head_moved`; merge that would drop head lineage → `422 merge_excludes_head`. |

## Spec §19 critical proof — `TestCriticalProofCausalityPreserved` (service) and `TestSharedAuthorityOverHTTP` (API)

one asset · two independently writable sources (git, cms) · common base R1 · two concurrent children R2A (advances) and R2B
(sibling + conflict naming the cms source and R2A as competing) · explicit merge R3 with both parents, becoming head ·
conflict closed by reference to R3 · all four revisions queryable with correct parent edges · stored hashes recompute
identically · audit shows `revision.created`×3, `conflict.detected`, `revision.merged`, `conflict.resolved`, `source.registered`×2.

## Traceability to the M2 scope

- **Multiple writable sources:** `content_sources` (migration `000002`, spec schema + `read_only ⇒ no grant` CHECK + same-asset unique index); register/list/patch endpoints; write grant explicit (default off); read-only → `422 source_read_only`, ungranted → `403 source_write_not_granted`, foreign-asset source → 404.
- **Explicit base revisions:** missing base → `428`; base from another asset/tenant/unknown → `422 revision_parent_invalid`; never inferred from the head.
- **Sibling branches / conflicts:** `content_conflicts` (`000003`), outcomes `head_advanced | branch_created | conflict_detected`, typed 409 envelope with details.
- **Explicit multi-parent merge:** `POST /assets/{id}/merges`; parents ≥2, distinct, same asset; `expected_head` required (`428`) and checked under the asset lock (`409 head_moved`).
- **Ancestry queries:** `RevisionRepository.IsAncestor` (recursive CTE) + `ExistsAll`, `NextSequence`.
- **Hardening:** runtime grants for new tables (`000007`; no DELETE anywhere), conflict identity columns immutable + undeletable by trigger, parent edges attachable only at revision creation (`000008`) so cycles/rewiring are impossible even for the owner.
- **Audit (invariant 13):** creation, merge, conflict detection/resolution, source registration, authority and write-grant changes.

## Behaviour changes to M1 (intentional)

- `000008` forbids adding parent edges after the revision's creation transaction. Two M1 tests relied on that (an owner-side
  fixture inserting edges later; a "self parent" check that now hits the stronger rule first) and were rewritten to create the
  revision and edge together, plus new assertions for the late-edge rejection. No production code path was affected.
- `schema_migrations` now holds 7 versions (`000001`–`000003`, `000005`–`000008`); `000004` (publication) is still reserved for M4.

## What M2 deliberately does not do

No automatic merge, no Git/CMS ingestion (`source_observations` table exists, unused), no publication, no head re-pointing,
no per-actor authorization. Rulings wanted on decisions 20, 21 and 24 before M3 (Git ingestion will call this write path from
real sources, so the authorization model matters then).
