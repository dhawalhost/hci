# End-to-end and visual tests

Playwright drives the real editor, worker and blog over a throwaway database, with a stand-in sign-in provider
(`internal/admin/e2e_test.go`). Nothing here touches your own data or the Docker stack.

    npm ci && npx playwright install chromium   # once
    npx playwright test                         # or `make e2e`

After an intended design change, look at the report (`npx playwright show-report`), then accept the new pictures with
`npx playwright test --update-snapshots`.

The reference pictures are per operating system, because fonts render differently. Only macOS ones are committed, so
these tests are not part of CI yet.
