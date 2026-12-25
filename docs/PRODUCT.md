# HCI: Hybrid Content Infrastructure

HCI is a working codename, not a cleared trademark.

## What it is
One content identity, multiple sources, multiple destinations, operated by humans and AI agents.
Content has an identity and lifecycle independent of the platform where it lives.

**Write once. Live everywhere. Know what drifted.**

## Where it stands (v0.17.0, December 2026)
A working blog, editor and newsletter for one author, self-hosted. See the [guide](GUIDE.md) for what it does and the
[Ghost comparison](GHOST_FEATURES.md) for what is missing.

- **Sources:** the editor, Git and Markdown files, imports from Ghost, WordPress, Medium and Substack, and assistants.
- **Destinations:** the owned blog, DEV.to, WordPress, Ghost, Hashnode, and any place a plugin adds. The owned blog is a
  destination of the same engine, not a second system.
- **Media:** pictures in several sizes, sound, video and downloads, in the database or an S3-compatible bucket.
- **Readers:** email newsletters, automations, comments with approval, and figures without cookies. Reader accounts
  with posts for members, off until the owner turns them on.
- **Team:** owner, administrator, editor, author and contributor, bylines with author pages, and a log of who did what.
- **Social web:** people on Mastodon and other servers can follow the blog, like, share and answer its posts. The owner reads and
  answers in the editor, writes notes and follows others. Off until it is turned on.

## Direction
- First customer: developers. India first (INR pricing), international in USD. How HCI earns is not decided; payments wait.
- The owner decided in December 2026 to build all of Ghost's features except payments, in packs. Four of five are built.
  Of the last, files, the team and the social web are built, and so are own themes and site features; next come developer features.
- AI-native: assistants (Claude, Grok or similar) research and draft, then work with HCI through a connector. A human
  approves before anything goes public. The connector works on the same computer today; sign-in for a remote one is planned.
- The service will be public one day, with managed sign-in (Google, GitHub, email and password).
- It is not a reader community like DEV or Medium.

## What is and is not the differentiator
Publishing APIs, MCP, retries and approvals already exist elsewhere. The hypothesis to test is
cross-system identity, revision lineage, drift detection and reconciliation.

## Boundaries
- Medium is user-initiated only. No unattended AI publishing and no browser automation.
- AI authoring inside HCI is out of scope; writing happens in the connected assistant. Agents operate content through the API with limited permissions.

## Validation gates (before Medium handoff and later work)
At least 8 of 18 interviewed developers report recurring pain, at least 5 show a concrete reason to
change, and at least 3 agree to a paid pilot. If a small GitHub Actions script solves their problem,
do not build the platform.

These interviews have not been reported as done. See [ROADMAP.md](ROADMAP.md) for the order of work.
