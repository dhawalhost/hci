# M3 completion report — Git ingestion

Evidence (final run): `go test -race -count=1 ./...` passes in every package; 151 test cases, 0 failed/skipped (plus a 30 s parser fuzz run); `go vet` and `staticcheck` clean; statement coverage 85.6% of `internal/`. Decisions/deviations: `docs/DECISIONS.md` items 30–40.

## Spec §16 M3 scope → implementation

| Scope item | Where |
|---|---|
| Repository/source registration | M2 `content_sources` + `POST /v1/imports` (creates asset+source+revision atomically) |
| Markdown/frontmatter parser | `internal/content/markdown.go` (pure, deterministic, versioned; fuzzed) |
| Commit/path tracking | `last_observed_token`, `location`, append-only `source_observations` (migration `000009`) |
| Rename detection | path change on a known source = rename; unknown id + identical bytes = `identity_ambiguous`, resolved explicitly |
| Observation cursor | `(last_observed_token, last_observed_at, last_observed_hash, last_synced_revision_id)`; stale observations rejected |
| Idempotent re-ingestion | Idempotency-Key replay + natural `(source, token)` uniqueness + hash-unchanged short-circuit |

**Done criteria:** *rename preserves asset identity* — `TestAcceptanceA_RenamePreservesAssetIdentity` (+ HTTP `TestGitIngestionOverHTTP`);
*repeat ingestion does not create duplicate revisions* — `TestRepeatIngestionNeverDuplicates`, `TestConcurrentSameCommitCreatesOneRevision`,
`TestConcurrentFirstImportsCreateOneAsset`.

## Spec §19 tests covered

- Acceptance **A** (git move) and **C** (frontmatter + unsupported block preserved and flagged): service and HTTP.
- Concurrency test 5 "stale token cannot overwrite newer observation": `TestStaleObservationCannotOverwriteNewer`, `TestConcurrentObservationRaceKeepsNewestCursor`.
- Spec §3.5 "unparseable snapshot preserved, marked unmergeable": `TestUnparseableSnapshotIsPreservedAndNotMerged` (bytes verified in DB).
- Shared authority through ingestion: `TestIngestionRespectsSharedAuthority` (platform edit + git edit → sibling + conflict → merge; read-only/ungranted observed only).
- Fault injection: failure at each audit step leaves no partial state and the retry succeeds (`TestIngestionIsAtomicUnderFailure`).
- Tenant isolation, append-only observation log (owner and runtime), input validation, pagination.
- Parser: golden structure, determinism across CRLF/BOM, unsupported-block preservation, rejection cases, edge cases, fuzzing.

## Not in M3

Acceptance B/D/E (B was covered in M2; D/E need publication, M4/M5). No Git protocol, webhooks, polling, similarity-based rename matching, `unmergeable` conflict rows, or per-actor authorization.
