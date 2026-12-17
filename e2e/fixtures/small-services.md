---
title: Keep it one service until it hurts
slug: small-services
description: Splitting early costs more than splitting late. Here is how to tell when the time has come.
tags: [architecture]
---

A second service is not free. It brings a network between two things that used to share memory, and every call across it can be slow, fail, or succeed without telling you.

## What you pay for a split

You pay in deployments, dashboards, version skew and on-call pages. None of these show up in the diagram that made the split look clean.

## When it is worth it

Split when two parts must scale differently, ship on different days, or fail separately. A tidy folder structure is not one of those reasons.

> A module boundary you can change in an afternoon is worth more than a service boundary you cannot change at all.

## What to do instead

Draw the boundary inside one program. Give each part its own package, its own tables, and an interface that another team could implement.

- One repository, one build, one deploy.
- No package reads another package's tables.
- Cross-module calls go through a small interface.

```go
type Publisher interface {
	Publish(ctx context.Context, post Post) (RemoteID, error)
}
```

When the day comes, the interface is already there.
