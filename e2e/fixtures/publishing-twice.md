---
title: Publishing once, without publishing twice
slug: publishing-twice
description: A network call can fail after the other side has already saved your article.
tags: [go, postgres]
---

Retrying blindly creates a second copy. Record what you are about to do before you do it.

## Claim one job

Use `SELECT ... FOR UPDATE SKIP LOCKED` so two workers never take the same row.

| Outcome | What to do |
|---|---|
| Clear success | Store the remote id |
| Clear failure | Retry later |
| Unknown | Look before retrying |

## Check before you retry

Ask the destination whether the article is there.
