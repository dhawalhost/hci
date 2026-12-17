---
title: Leases, not locks
slug: leases-not-locks
description: What to do when a worker crashes halfway through a job.
tags: [go]
---

A lock assumes the holder will come back. A lease assumes it might not.

## Claim with an expiry

Store who holds the job and until when.
