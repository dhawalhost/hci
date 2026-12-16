# M4 report — publication, owned blog, outbox, reconciliation

## Delivered
- Migrations `000011_publication` (destinations, publications, operations, outbox + guards/grants), `000012_owned_blog`.
- `internal/publishing`: domain, Store port, Service (destinations, publications, enqueue), Worker (claim/lease/fence, classify, verify, reconcile, outbox drain), Adapter contract.
- `internal/adapters/ownedblog`: renderer + adapter (idempotent by operation reference, optimistic version token).
- Postgres `PublishingStore`; HTTP endpoints; `cmd/worker`; config `HCI_BLOG_BASE_URL`, `HCI_WORKER_POLL`.

## Acceptance evidence (internal/app/m4_test.go, real PostgreSQL, -race)
| Scenario | Test |
|---|---|
| create → update → delete → republish; delivered revision only after verification | `TestPublishCreateThenUpdateDeliversOnlyAfterVerification` |
| idempotent enqueue, key reuse, one active op, state/foreign-revision validation | `TestEnqueueIdempotencyAndSingleActiveOperation`, `TestConcurrentEnqueueYieldsOneActiveOperation` |
| no double claim across workers | `TestConcurrentWorkersNeverDoubleClaim` |
| 5xx backoff, 429 Retry-After, auth pause | `TestRetryableBackoffRateLimitAndAuthPause` |
| terminal failure, max attempts | `TestTerminalFailureAndMaxAttempts` |
| **E**: remote committed, response lost → reconcile, no duplicate | `TestAmbiguousCreateReconcilesWithoutDuplicate` |
| ambiguous but never landed → resend | `TestAmbiguousCreateThatNeverLandedIsResent` |
| adapter without dedupe → manual recovery, no resend | `TestAmbiguousCreateWithoutDedupeNeedsManualRecovery` |
| crashed worker lease expiry, fencing of stale result | `TestLeaseExpiryReclaimAndFencing` |
| write ok but verify read fails → no resend | `TestVerifyUnavailableDoesNotResend` |
| verification mismatch keeps delivered revision | `TestVerificationMismatchFailsAndKeepsDeliveredRevision` |
| **D**: out-of-band edit/removal detected, history untouched, overwrite flow | `TestReconcileDetectsOutOfBandEditAndMissingRemote` |
| outbox at-least-once, deferral | `TestOutboxDrainAtLeastOnce` |
| atomic enqueue (audit failure rolls back op+outbox+status) | `TestEnqueueIsAtomicWithAudit` |
| tenant isolation; DB guards (no DELETE, immutable ops) | `TestPublishingTenantIsolation`, `TestPublishingDBGuards` |
| renderer escaping | `TestOwnedBlogRendererEscapesEverything` |
| HTTP flow end-to-end | `internal/transport/http/m4_api_test.go` |

## Decisions (accepted 2026-12-16)
Items 43 (any revision publishable), 45 (auth = long retry, not terminal), 46 (create not resent without reference lookup), 47 (no reverse ingest), 50 (migration numbering). See docs/DECISIONS.md 41–51.
