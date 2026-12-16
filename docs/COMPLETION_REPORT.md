# M0 + M1 completion report

Scope: spec §16 M0 and M1, handoff "Current Objective". Stopped before M2 for architectural review.
Evidence below was produced in this repository: `go test -race -count=1 ./...` → all 7 packages pass (84 test
cases, 0 failed/skipped), `go vet` and `staticcheck` clean, statement coverage 79.1% across `internal/` and `cmd/`
(cmd/ binaries are covered only by the manual smoke run). The README flow was also run end to end with the real
binaries against a scratch PostgreSQL 16 (migrate up ×2, create-workspace, API as the least-privilege login,
create, graceful SIGTERM).

## Completion criteria from the handoff

| Criterion | How it is demonstrated | Tests |
|---|---|---|
| Stable ULID identity | `identity.ID` strict parse/format, lowercase→uppercase normalisation, injected clock+entropy, monotonic and concurrent-unique; DB `CHECK` rejects non-canonical IDs; asset ID is never derived from slug/title/source | `identity_test.go`, `TestStableULIDIdentityAcrossReads`, `TestULIDStorageRejectsNonCanonicalIDs` |
| Immutable revision behaviour | `hci_runtime` has `SELECT, INSERT` only on revisions and parent edges (`42501` on UPDATE/DELETE/TRUNCATE); defensive triggers block even the owner (`23001`); FKs reject cross-asset and cross-tenant parents/heads; soft delete keeps history | `TestRuntimeRoleCannotMutateHistory`, `TestForeignKeysRejectCrossAssetAndCrossTenant`, `TestSoftDeletePreservesRevisionHistory`, `TestUniquenessConstraints` |
| Deterministic canonical hashing | Golden canonical JSON and independently computed golden SHA-256; key order/whitespace/`1`≡`1.0` invariance; sensitivity to every semantic field; version domain separation; hash recomputed after the JSONB round trip equals stored hash | `canonical_test.go`, `TestRevisionRoundTripPreservesEverything`, `TestCreateAsset…Atomically` |
| Correct transaction behaviour | One transaction covers asset, revision, head pointer, audit, idempotency; injected failure after the asset/revision rows leaves **zero** rows in all five tables and the key stays reusable; panic rolls back | `TestFailureAtAnyStepRollsBackEverything`, `TestSlugConflictIsTypedAndLeavesNoPartialState`, `TestTransactionRollsBackOnError` |
| Idempotent request handling | Replay returns the original resources without new rows/audit; different payload → `409 idempotency_key_reused`; 12 concurrent same-key requests → exactly 1 execution; scope is workspace+actor; expiry; formatting-only JSON differences replay | `TestIdempotent…`, `TestConcurrentSameKeyCreatesOneLogicalAsset`, `TestIdempotencyScopedToWorkspaceAndActor`, `TestExpiredIdempotencyKeyCanBeReused`, `TestIdempotencyOverHTTP` |
| Workspace isolation | Workspace/actor come only from credentials; body `workspace_id` is rejected; every repository query filters by workspace; cross-tenant GET asset/list/revision → 404; same key and slug independent per tenant; composite FKs at the DB | `TestWorkspaceIsolation`, `TestTenantIsolationOverHTTP`, `TestAssetReadsAreWorkspaceScoped` |
| Successful test execution | See header | — |

## Spec traceability

**M0 (§16):** Go module and layout (§7) ✔ · env config ✔ `internal/config` · pgx pool + embedded migrator ✔ ·
slog JSON/text logging ✔ · request IDs (accepted if well-formed, minted otherwise, echoed in header and every body) ✔ ·
`/healthz`, `/readyz` (DB ping, 503 when down) ✔ · CI (`vet`, `staticcheck`, tests, race job) ✔ `.github/workflows/ci.yml` ·
local dev instructions ✔ README.

**Invariants (§2):** 1 asset ULID independent of title/slug ✔ · 2 immutability ✔ (DB-enforced) · 3 DAG: initial revision parentless,
`ValidateParents` rules for normal/merge implemented and tested, separate `content_revision_parents` table ✔ (cycle protection is M2) ·
7 raw bytes + frontmatter + source metadata preserved byte-for-byte ✔ · 8 unknown constructs preserved as opaque extensions,
unknown JSON fields rejected rather than dropped ✔ · 9 deterministic, versioned hashes ✔ · 10 workspace scoping ✔ ·
12 idempotent retries ✔ · 13 audit events `asset.created` and `revision.created` (no content in metadata) ✔ ·
4/5/6/11 shared-authority, siblings, merge, publication → **M2+**, not implemented.

**API (§10):** `POST /v1/assets` (201, ETag, Location, Idempotency-Key required) · `GET /v1/assets/{id}` (ETag
`"asset-v{n}-head-{ULID}"`) · `GET …/revisions` (stable cursor pagination, no bodies) · `GET …/revisions/{id}` ·
error envelope with stable codes and `request_id` ✔. OpenAPI for these four in `api/openapi.yaml`.

**DB (§6):** `000001`, `000005` as specified plus `000006` (hardening). `000002–000004` deferred with their milestones.

**Test plan (§14), M1-relevant rows:** ULID, canonical JSON/hash, source-vs-content hash independence, volatile exclusion,
extension round trip, duplicate IDs/nesting/schema rejection, parent-count rules ✔ · atomicity/rollback, runtime role
immutability, cross-asset FKs, sequence uniqueness, tenant constraints, soft delete ✔ · concurrent same-key and
cross-workspace requests ✔ · API: create/read, missing key, replay, conflicting replay, pagination, error envelope ✔.
Not applicable yet: base-revision/branch/merge/ETag-428 tests, outbox, property-based DAG tests, fault injection (M2+).

## Informal performance check (not a benchmark)

Local laptop, PostgreSQL 16, 100 sequential requests, ~125 KB document: create median 4.0 ms / p95 4.9 ms,
read p95 0.7 ms — far inside the §15 targets (150 ms / 50 ms). No concurrency or large-history measurement yet.

## Issues found while building (all fixed)

- `TRUNCATE` on revisions is stopped by the FK before the trigger unless `CASCADE` is used; the test now asserts the
  trigger via `CASCADE` (the FK still blocks the plain form).
- Staticcheck flagged two tautological assertions in tests; replaced.

## Review requests

Rulings wanted on the **[review]** items in `docs/DECISIONS.md` — chiefly: (7) auth approach before M2 exposes
multi-source writes, (9) canonicalisation limits (float64 numbers, ordered tags), (11) JSON-string-only raw source.
Then proceed to M2 (revision proposal with explicit base, branching, conflicts, explicit merge, DAG cycle checks).
