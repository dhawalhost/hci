# M6 report: prove DEV.to publishing

Status: **done** (live run passed 2026-12-16).

## Delivered
- Draft delivery and publishing a draft; `draft` publication status; migration `000013`.
- Requested canonical URL per publication, verified on delivery and reconcile.
- Fidelity corpus: `internal/adapters/devto/fidelity_test.go`, `internal/adapters/ownedblog/fidelity_test.go`.
- Partial failure across the owned blog and DEV.to with a new worker instance: no duplicates.
- Opt-in live test: `make live-devto` (commands in the README).

## Fidelity results
- DEV.to renderer: headings, code (including nested fences), tables, images, links, footnotes, lists, quotes, inline
  styles, raw HTML, task lists and Liquid tags reach the request body unchanged. This checks what we send, not how
  DEV renders it.
- Relative links and images are sent as written. They are likely to break on DEV; not handled.
- Owned blog: inline Markdown (links, images, emphasis) and tables appear as literal text. Must be fixed before
  public pages (M7).

## Found in the first live run (2026-12-16)
- DEV answers create and update with `tag_list` as a string; the list endpoint returns an array. The adapter failed
  to parse every write reply, marked the operation `needs_reconciliation`, then found the article by its marker.
  No duplicate was created, but each write cost an extra attempt. Fixed: only `id` and `url` are read from a write
  reply, and the fake server now answers in DEV's shape.
- Confirmed on real dev.to: drafts appear in `/api/articles/me/all`, the marker is found, and the article body
  round-trips well enough for draft create to verify.
- A draft has a temporary URL (`...-temp-slug-...`); publishing replaces it and the stored URL follows.
- `GET /api/articles/me/all` sometimes exceeds the 30s call timeout, several times in a row. The engine waited and
  retried without resending a write. Cause unknown. The live test now allows 8 attempts per step.
- The article was taken down by hand during the run. The next delivery ended `failed_terminal` / `out_of_sync` with
  `remote_missing`, and did not recreate it.

A later draft-only run on the fixed adapter passed: create, draft update and reconcile each succeeded on the
first attempt, in 16s.

The full run with `HCI_LIVE_DEVTO_PUBLISH=1` then passed on article `5284769`: draft create and update, reconcile,
publish, update while public, reconcile, unpublish. Every operation succeeded on the first attempt, in 16s.

## Not verified
Against real dev.to: whether `canonical_url` is returned as sent (the live test sets none), and how DEV renders the
body.

## Done criterion
"One article created, updated and unpublished on real DEV.to with no duplicate": **met** (2026-12-16).
