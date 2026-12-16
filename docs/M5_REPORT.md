# M5 report — DEV.to experiment

## Delivered
- `internal/adapters/devto` (renderer, Forem v1 client, adapter), `internal/secrets` (workspace-scoped references).
- Contract: `Adapter.Fingerprint`, `Target.ConfigRef`, optional `ConfigValidator`; ambiguous delay honours adapter `RetryAfter`.
- Config `HCI_DEVTO_BASE_URL`; wired into API and worker. No migration needed.

## Evidence (fake DEV.to server + real PostgreSQL, `-race`)
| Scenario | Test |
|---|---|
| create (paginated lookup), update, reconcile, unpublish | `TestDevToPublishUpdateUnpublish` |
| response dropped / 500 after commit → marker found, one article | `TestDevToAmbiguousCreateFindsMarkerAndNeverDuplicates` |
| lost response on update and unpublish → no second write | `TestDevToAmbiguousUpdateAndUnpublishDoNotRepeatTheWrite` |
| 429 Retry-After, 401 pause, 422 terminal | `TestDevToRateLimitAuthAndValidation` |
| remote edit detected, not overwritten | `TestDevToRemoteEditIsDetectedAndNotOverwritten` |
| raw key rejected as `config_ref` | `TestDevToDestinationNeedsSecretReference` |
| secret scoping, no redirect key leak, renderer, tags | unit tests in `secrets`, `adapters/devto` |

## Not verified
**Never run against real dev.to.** API behaviour was taken from the public API docs and the Forem `main` source; the fake server
encodes that reading. Unchecked against the live service: title character rewriting, per-tag rules, rate-limit response body,
`per_page` cap, and whether `body_markdown` round-trips byte-for-byte. First live test should use a throwaway article.

## Decisions (accepted 2026-12-16)
53 (hidden marker), 54 (publishes live, no drafts), 55 (tags not verified), 56 (no canonical_url). See docs/DECISIONS.md 52–60.
