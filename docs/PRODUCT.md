# HCI: Hybrid Content Infrastructure

HCI is a working codename, not a cleared trademark.

## What it is
One content identity, multiple sources, multiple destinations, operated by humans and AI agents.
Content has an identity and lifecycle independent of the platform where it lives.

## Direction
- Sources: Git/Markdown first, then a native editor, then an existing CMS (Ghost, then WordPress).
- Destinations: the owned blog and external platforms. The owned blog is a destination of the same
  engine, not a second system.
- First customer: developers. India first (INR pricing), international in USD.

## What is and is not the differentiator
Publishing APIs, MCP, retries and approvals already exist elsewhere. The hypothesis to test is
cross-system identity, revision lineage, drift detection and reconciliation.

## Boundaries
- Medium is user-initiated only. No unattended AI publishing and no browser automation.
- AI authoring is out of scope. Agents operate content through the API with limited permissions.

## Validation gates (before agent interface, Medium handoff and later work)
At least 8 of 18 interviewed developers report recurring pain, at least 5 show a concrete reason to
change, and at least 3 agree to a paid pilot. If a small GitHub Actions script solves their problem,
do not build the platform.

See [PLAN.md](PLAN.md) for phases.
