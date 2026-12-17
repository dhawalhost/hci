---
title: Publishing once, without publishing twice
description: A sample post that shows how text, code and tables look. Replace it with your own.
tags: [go, postgres]
---

This is **sample text** for reviewing the design. A network call can fail *after* the other side has already saved your
article, so retrying blindly creates a second copy. See the [PostgreSQL manual](https://www.postgresql.org/docs/) or
use `SELECT ... FOR UPDATE SKIP LOCKED` to claim work.

## Claim one job

```go
// claim returns the next due operation, or nothing.
func claim(ctx context.Context, tx pgx.Tx) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM operations LIMIT 1`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}
```

## What can go wrong

| Failure | What we know | Next step |
|---|---|---|
| Connection refused | Nothing was sent | Retry |
| Timeout after send | Unknown | Look before sending again |
| HTTP 422 | Rejected | Stop and tell the author |

> An unknown outcome is not a failure. It is a question to answer.

- Record the intent first
- Send once
- Read it back
  - compare the content
  - then mark it delivered

Footnotes work too.[^1]

[^1]: This one is only an example.
