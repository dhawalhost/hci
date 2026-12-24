# HCI roadmap (proposal, December 2026)

Status: proposal. Since it was written, v0.2.0 shipped the sync board, blog themes, series, comments and a Markdown
view. The full comparison with Ghost, and a build order, is in [GHOST_FEATURES.md](GHOST_FEATURES.md). It widens the scope in [PRODUCT.md](PRODUCT.md), which also asks for
developer interviews before large work (8 of 18 report the pain, 5 show a reason to change, 3 agree to pay).

## Position

Do not rebuild Ghost. Ghost is a good home for one site. HCI should be the place a developer writes once,
publishes everywhere, and can see what happened in each place, with their own blog as the home copy.

**Write once. Live everywhere. Know what drifted.**

## What the others offer

**Ghost** (self-hosted or Ghost(Pro), $18 to $199 a month billed yearly)
- Editor with cards, image editing, embeds; editor presence (December 2026).
- Newsletters, segments, automations, lead magnets.
- Members, paid tiers, offers, tips through Stripe; comments and comment analytics.
- Built-in web and email analytics, signup attribution.
- ActivityPub, recommendations, a directory, themes, custom domains, Admin and Content APIs.

**Hashnode**
- Free API access ended on 13 May 2026. API, webhooks, GitHub backup, custom domains and scheduling are in Pro
  (June 2026).
- Markdown view of any article, an MCP connection for assistants, a CLI, answer-engine visibility tools.

**beehiiv and Substack**: referral programmes, automations, paid subscriptions, discovery networks.

## Where HCI stands

| Area | Has | Missing |
| --- | --- | --- |
| Writing | Editor, Markdown, covers, topics, full version history, merge, blocks, snippets, scheduling, pages | Command palette, tables in the rich editor |
| Blog | Posts, topics, series, search, RSS, sitemap, code highlighting, four themes, branding, menu, redirects, comments, Markdown view | Custom themes |
| Audience | Signup, confirm, send a post by email | Segments, automations, import of subscribers |
| Analytics | Visitors, sources, countries, growth, email clicks, sign-up credit | Figures from other places |
| Money | None | All of it |
| Distribution | Blog, DEV.to, WordPress, Ghost, Hashnode; plugins | Per-place variants, social posts, ActivityPub |
| Developer | Git sources, MCP, approvals, webhooks | CLI for authors, public API docs |

## The interface

Why it feels repetitive: nearly every page is a heading, a list and a rule. Nothing shows where a post lives,
which is the one thing this product knows that others do not.

1. **Sync board as Home.** Posts down, places across. Each cell is live, behind, changed there, failed or not
   sent. Act on a cell or a whole row. This is the signature screen.
2. **Post page as a route.** One source on the left, its places on the right, with what each copy says.
3. **Calendar.** Scheduled and published posts and emails; drag to move.
4. **Command palette and keyboard shortcuts.** New post, find, publish, jump.
5. **Writing screen.** Focus mode, slash menu, outline, side-by-side preview per place.
6. **Connections as a catalogue.** Cards with state and last success, not stacked forms.
7. **Each page its own shape.** Subscribers as a growth chart and table, Activity as a timeline.

## Ideas the others do not lead with

| Idea | What it does | Size |
| --- | --- | --- |
| Drift watch | Notices a copy edited elsewhere; show the difference, keep one, or merge | M (engine exists) |
| Variants | Own title, intro, tags and canonical rules per place, from one source | M |
| Living code | A code block points at a file and lines in a repository; HCI flags it when the code changes | M |
| Public changelog | Readers see what changed in a post and when | S |
| Echoes | Replies and mentions from DEV, Mastodon, Bluesky and webmentions in one inbox | L |
| Assistant kit | Over MCP, the connected assistant drafts social posts and variants; you approve | S |
| Move in | Import from Ghost, WordPress, Medium and Substack exports with redirects | M |
| Rupee memberships | Paid subscriptions by UPI AutoPay and cards through Razorpay. Ghost offers Stripe, which is invite-only in India | L |

## Order

| Phase | Contents | Why first |
| --- | --- | --- |
| 1. See it | New design, sync board, scheduling, command palette | Fixes what feels dull; uses data we already have |
| 2. Know it | Privacy-friendly analytics, per-place figures where an API gives them, email figures, series | No decision is possible without figures |
| 3. Stand out | Drift watch, variants, living code, public changelog | The reason to choose HCI over Ghost |
| 4. Grow | Import, social posts, ActivityPub, comments or echoes | Audience |
| 5. Earn | Memberships with Razorpay, referrals | Only once there are readers to charge |

Left out: a reader community like DEV or Medium, AI writing inside HCI (the connected assistant does that), and a
theme marketplace.

## Needs checking

- Our Hashnode destination needs a Hashnode Pro plan since May 2026. The Connections page does not say so yet.
- Razorpay's terms for recurring creator payments, and tax duties, before phase 5.
- Ghost's plan limits above come from one reading of its pricing table; check before quoting them.

## Sources

- https://ghost.org/ , https://ghost.org/pricing/ , https://ghost.org/changelog/
- https://hashnode.com/changelog
- https://www.worklancio.in/blog/razorpay-vs-stripe (third-party, on Stripe in India)
