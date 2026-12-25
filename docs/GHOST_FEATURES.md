# Ghost, feature by feature, against HCI

Read on 24 December 2026, for Ghost 6.x. The owner approved every phase except 5 (money), which waits. Phases 1 to 4
are built; the HCI column includes them. How to use what is there: [GUIDE.md](GUIDE.md).

## How Ghost works

Ghost is one Node.js program with a MySQL database and three parts:

1. **Core**: a JSON API. The Content API is public and read-only. The Admin API writes, and needs a login or key.
2. **Ghost Admin**: the app where people write and manage. It is only a client of the Admin API.
3. **Theme**: Handlebars templates that turn posts into pages. Any other front end can use the Content API instead.

How a post travels: write it in blocks ("cards") → choose who may read it → publish it to the site, send it as a
newsletter, or both, now or later → readers sign up through a pop-up called Portal, with a link by email and no password
→ some pay through Stripe → analytics show which post brought them.

Around that sit outside services: Stripe for money, Mailgun for bulk email, Tinybird for analytics. Ghost(Pro) is the
hosted version ($18 to $199 a month, billed yearly). The code is MIT licensed and can be self-hosted.

**The main difference.** Ghost has one site and one copy of each post. HCI has one post with many copies, and knows
when they stop matching. Ghost's business rests on members; HCI has the same reader accounts since
phase 4, but takes no payments.

## Reading the tables

- **Have**: works in HCI today. **Part**: some of it works. **No**: missing.
- **Size**: S is a small change, M is a feature of its own, L is several features.
- **Phase**: see "Build order". A dash means nothing to build; "Skip" is explained at the end.

## 1. Writing

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Rich editor, Markdown typed or pasted | Have | – | – | |
| Images by upload, drag or paste, with alt text | Have | – | – | JPEG, PNG and GIF up to 5 MB |
| Dividers, quotes, code blocks | Have | – | – | |
| Version history with restore | Have | – | – | HCI goes further: branches and merge |
| Post preview | Have | – | – | As a visitor, a member or a member with a label |
| Private preview link to share a draft | Have | – | – | Works for 14 days; can be stopped |
| "/" menu to add a block | Have | – | – | |
| Tables, footnotes | Have | – | – | Both can be made in the rich editor and stay plain Markdown |
| Task lists | Have | – | – | Boxes to tick in the rich editor; emails and feeds show ☐ and ☑ |
| Image captions and wide images | Have | – | – | |
| WebP, image compression, responsive sizes | Have | – | – | Up to three smaller copies, chosen by the reader's browser. Pictures from before need uploading again |
| Image crop, resize, filters | Have | – | – | Crop, turn, black and white. The original stays |
| Callout | Have | – | – | Written as `> [!TIP] Title`, so it stays readable elsewhere |
| Toggle (open and close) | Have | – | – | Works without scripts |
| Button | Have | – | – | |
| Bookmark (link preview) | Have | – | – | Title and summary, no picture |
| Gallery, up to 9 images | Have | – | – | |
| Embeds: YouTube, Spotify and others | Have | – | – | YouTube, Vimeo, Spotify, SoundCloud and CodePen |
| Audio, video and file | Have | – | – | 25 MB each in the database, 95 MB with a bucket |
| GIF search | No | S | 6 | Needs an outside service key |
| Unsplash photos | No | S | 6 | Needs an outside service key |
| Product card | Have | – | – | Name, stars, picture, text and button. Written as `> [!PRODUCT] Name ★★★★☆` |
| Header card for landing pages | Have | – | – | Large words, over a picture if you add one. No choice of colours or sizes |
| HTML card | No | M | Skip | |
| Sign-up form inside a post | Have | – | – | Can give a label |
| Call to action, aimed at a group of readers | Have | – | – | A button inside a block for members, visitors or a label |
| Email-only block, with the reader's name | Have | – | – | Left out of the blog, feeds and copies |
| Public preview line in a paid post | Have | – | – | “End of the public part”; works for members-only posts |
| Show or hide any block by reader type | Have | – | – | Members, people not signed in, or a label |
| Snippets (saved blocks) | Have | – | – | |
| Keyboard shortcuts | Have | – | – | Listed beside the text. Ctrl or ⌘ K jumps to any post or page |
| Who is editing now | Have | – | – | Says who else has the post open and if there is a newer version |

Custom blocks must survive as Markdown, or posts stop syncing with DEV.to, WordPress and git. Each block needs a plain
form for places that cannot show it.

## 2. Posts, pages and publishing

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Publish, update, take down | Have | – | – | To several places at once; Ghost does one |
| Schedule, reschedule, unschedule | Have | – | – | To several places at once, and by email |
| Pages beside posts | Have | – | – | |
| Tags with their own page | Have | – | – | Called topics |
| Tag cover, description and feed | Have | – | – | |
| Hidden tags | Have | – | – | A topic that begins with `#`; `featured` and `series:` are hidden too |
| Featured post | Have | – | – | Through the `featured` tag |
| Excerpt, address, cover | Have | – | – | The address is fixed after the first save |
| Change the publish date | Have | – | – | The date readers see; not in the future |
| Choose a page template | Have | – | – | Usual, wide, or only the text |
| Several authors on a post, author pages | Have | – | – | `/authors/name`, with picture, text and website |
| Post access: public, members, paid, chosen tiers | Have | – | – | Everybody, members, or members with chosen labels. Paid waits for phase 5 |
| Delete a post for good | Have | – | – | By an owner, once it is taken down everywhere. Pictures and files are deleted apart from it |
| Delete uploaded pictures and files | Have | – | – | The page shows where each is used |
| Content filters, bulk edit | Have | – | – | Topic, author, readers and order. Up to 100 posts at once: topics, readers, author, send new versions |

## 3. Design and site

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Themes | Have | – | – | Five: Line, Studio, Journal, Notebook, Dispatch |
| Site search | Have | – | – | |
| Accent colour, logo, icon, site cover | Have | – | – | A colour too pale to read is refused |
| Heading and body fonts | Have | – | – | Fonts readers already have; the Line theme loads its own, Switzer, from Fontshare |
| Navigation menu editor | Have | – | – | |
| Announcement bar | Have | – | – | For everybody, visitors, members or a label |
| Redirects | Have | – | – | |
| Share buttons | Have | – | – | Plain links, no scripts |
| Theme settings | Have | – | – | Each theme has its own, such as pictures, width or strands |
| Upload a theme, edit theme code, theme checks | Part | – | – | A theme is one stylesheet over one of the five layouts, written or uploaded in the editor, checked and previewed first. The HTML of the pages cannot be changed |
| Custom routes and collections | Part | – | – | Pages that list some posts, with their own feed; any page as the home page. Posts stay at `/posts/name` |
| Code injection | No | S | Skip | |
| Toolbar for staff on the live site | Have | – | – | Turned on for one browser, from your profile |
| Site in any language | Have | – | – | Spanish, French and German come with it, not yet read by native speakers; any other by translating the phrases. Right to left too. Emails stay in English |

## 4. Search engines and AI search

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Sitemap, RSS, robots, canonical link | Have | – | – | |
| Social preview tags | Have | – | – | |
| IndexNow ping | Have | – | – | As a bundled plugin |
| Help for AI search | Have | – | – | `llms.txt` and a Markdown view of each post |
| Structured data (schema.org) | Have | – | – | |
| Own search title and description, own social cards | Have | – | – | |
| Own canonical address per post | Have | – | – | |

## 5. Newsletters

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Send a post by email, unsubscribe link | Have | – | – | |
| Subscribers confirm their address | Have | – | – | |
| Test email to yourself, email preview | Have | – | – | Computer and phone; at most 30 tests an hour |
| Email without publishing, or publish and email together | Have | – | – | |
| Schedule an email | Have | – | – | With the post, or alone |
| Newsletter design: header, colours, fonts, footer | Have | – | – | Three typefaces; a colour too pale to read is refused |
| Sender name and reply-to in the editor | Have | – | – | Per newsletter. The sending address is still set on the server |
| Several newsletters | Have | – | – | Readers choose; leaving one keeps the others |
| Labels on subscribers | Have | – | – | |
| Segments and saved views | Have | – | – | Called groups |
| Open and click figures | Part | M | 2 | Clicks per link. Opens are left out on purpose: mail apps preload images |
| "More like this / less like this" feedback | Have | – | – | One answer per reader; the last counts |
| Warning when an email will be cut short | Have | – | – | At 102 KB, about where Gmail cuts |
| Fix links after sending | Have | – | – | |
| Import and export subscribers | Have | – | – | CSV, with where they agreed. Who unsubscribed stays out |
| Sign-up form to put on other sites | Have | – | – | Plain HTML, no script |
| Sign-up spam protection | Have | – | – | Limits, confirmation, a hidden field and blocked domains |
| Welcome email | Have | – | – | |
| Automations: trigger, wait, send | Have | – | – | Starts with a sign-up or label; steps wait, email or label. No branches |
| Lead magnets (a file for signing up) | Have | – | – | Choose a file in a step of an automation |
| Automation figures | Have | – | – | Started, finished, sent, clicked |

## 6. Members and money

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Reader accounts, login by email link or code | Have | – | – | Off until the owner turns it on. No passwords |
| Sign-up and account window (Portal) | Have | – | – | As normal pages, since the blog runs no scripts |
| Custom fields on members | Have | – | – | Up to 10: text, or yes or no; filled in by readers or only by the owner |
| Member list, search, filters, activity | Have | – | – | Under Subscribers: account, answers, last visit, comments, emails |
| See the site as a member | Have | – | – | As one person, to look only; or in the preview of a post |
| Link that opens one paid post for anyone | Have | – | – | Called a gift link; counts how often it was opened |
| Paid tiers, monthly and yearly | No | L | 5 | |
| Free trials, complimentary plans | No | M | 5 | |
| Offers and discounts | No | M | 5 | |
| Offers when someone cancels | No | S | 5 | |
| Tips | No | M | 5 | The simplest first payment feature |
| Gift subscriptions | No | M | 5 | |
| Apple Pay, Google Pay, checkout branding | No | S | 5 | From the payment provider |
| Shipping address at checkout | No | S | 5 | |
| Members-only podcasts (Transistor) | Have | – | – | No outside service: a public feed, and an address for each member |
| Referral programme (First Promoter) | Have | – | – | A link for each member; a label as the reward. No money |

## 7. Comments, community and social

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Comments with moderation | Have | – | – | Held until approved; the owner can reply |
| Reader replies, likes, pins, sorting | Have | – | – | One level of replies |
| Report, edit or delete own comment | Have | – | – | Reports go to the owner |
| Comments for members or paid members only | Have | – | – | Anyone, members or a label. Members’ comments can show at once |
| Email on a new comment or reply | Have | – | – | The owner at most every ten minutes; members when somebody answers them |
| Comment figures | Have | – | – | Per post, for the days chosen |
| Recommend other sites | Have | – | – | A page at `/recommendations`, linked at the foot of the blog |
| Ghost Explore directory | No | – | Skip | |
| Social web: follow, like, reply from Mastodon and others | Have | – | – | ActivityPub. Tested between two HCI blogs; not yet tried with a real Mastodon server. Answers are read in the editor, not shown under posts |
| Notes, reader and notifications for the social web | Have | – | – | Text notes of up to 500 characters; private messages can be answered |
| Bluesky and Threads through the social web | Partly | – | – | Bluesky through Bridgy Fed, one button. Threads speaks ActivityPub too. Neither is tried yet |

## 8. Analytics

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Visitors, views, top posts, sources, without cookies | Have | – | – | Counted on our server; no script |
| Filters by date and reader type | Have | – | – | By date, page, source, country, device and signed in or not |
| Countries | Have | – | – | From Cloudflare |
| Live visitor count | Have | – | – | Last five minutes |
| Growth of subscribers | Have | – | – | |
| Which post brought each sign-up | Have | – | – | And which site |
| Newsletter figures | Have | – | – | Sent, failed, clicked and the rate |
| Figures for each post | Have | – | – | On our blog; figures from other places are not read yet |
| Income per month and what drives it | No | M | 5 | |
| Outside analytics tools | No | S | Skip | |

Pages are counted where they are served. Browsers keep a page for a minute, so opening it again within that minute is
not counted. If Cloudflare is ever told to cache whole pages, those views would be missed too.

## 9. Team, security and data

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Login | Have | – | – | Through a sign-in provider, for one owner |
| Second factor, new-device check | Part | – | – | Belongs to the sign-in provider |
| Activity log | Have | – | – | Under Activity, What people did |
| Roles: owner, administrator, editor, author, contributor | Have | – | – | A contributor asks, an editor approves |
| Invite people, staff profiles, email alerts per person | Have | – | – | They sign in with the same provider as the owner |
| Import from Ghost, Substack, Medium, WordPress and others | Have | – | – | Arrives as drafts. Pictures stay on the old site |
| Export everything | Have | – | – | Latest version of each post; older versions are not in the file |

## 10. For developers

| Ghost feature | HCI | Size | Phase | Note |
| --- | --- | --- | --- | --- |
| Admin API | Have | – | – | Posts, publishing, readers, comments, settings and webhooks, with a key that opens only what you choose |
| Public read API | Have | – | – | `/api/v1` on the blog, no key needed |
| Webhooks | Have | – | – | 25 events, signed and tried again |
| Custom integrations | Have | – | – | Plugins, with approval and signing |
| Slack notice | Have | – | – | The bundled chat notice |
| Zapier and n8n | Part | – | – | Through webhooks and keys, with steps in [API.md](API.md). No app in their catalogues; not tried with real accounts |
| JavaScript client | Have | – | – | One file at `/api/client.js` |
| Storage, cache and login adapters | Have | – | – | Files: database or any S3-compatible bucket. Cache: any CDN. Sign-in: any OpenID Connect provider. No adapters written in code |
| Home Assistant | No | – | Skip | |

## What HCI has and these Ghost pages do not mention

- The same post on DEV.to, WordPress, Ghost and Hashnode, with a board that shows which copies fell behind.
- Edits from two places merged by choice, never overwritten in silence.
- Posts kept in a git repository.
- A connection for AI assistants, with your approval before anything goes public.

Do not lose these while catching up. Every feature above should work with them.

## Build order

| Phase | What you get | Depends on |
| --- | --- | --- |
| **1. Write and publish** | Scheduling, blocks and "/" menu, pages, branding, menu, announcement bar, redirects, import and export, search settings | Nothing |
| **2. Know your readers** | Visits, sources, growth and newsletter figures on one page | A choice on how to count |
| **3. A real newsletter** | Design, test sends, segments, several newsletters, welcome emails, automations | Phase 1 scheduling, phase 2 click counting |
| **4. Members** | Reader accounts, members-only posts, better comments | Phase 3 labels |
| **5. Money** | Tips first, then paid tiers, offers and gifts | Phase 4, and a payment provider |
| **6. Team, social web, developers** | Roles, ActivityPub, custom themes, wider API, media | Mostly independent; pull forward what you need |

Phase 1 is built.
Phase 3 is built.
Phase 4 is built. Left over from it: everything about paying, which is phase 5. A label does the work of a tier until then.
Phase 6 is built in five slices: files and media, the team, the social web, own themes and site features, and developer APIs.
Left over from it: GIF search and Unsplash, which wait for outside keys.

## Decisions needed before some phases

1. **Payments.** Ghost uses Stripe. A third-party article says Stripe is invite-only in India, so the roadmap suggests
   Razorpay with UPI. Its terms for recurring payments, and the tax duties, are not checked.
2. **Position.** The [roadmap](ROADMAP.md) said "Do not rebuild Ghost". Building all of this changes that. The
   suggestion is to catch up in the order above while keeping the sync board as the reason to choose HCI.
3. **Reader accounts** mean holding more personal data. Readers can delete their account themselves. Before turning
   accounts on, write a page that says what you keep and why.
4. **Email cost.** Large lists and automations may need a paid plan with our email provider. Not checked.

## Skip, and why

- **HTML card and code injection**: they let any script run on the blog, which its security policy forbids. Safe
  blocks and named embeds cover most uses.
- **Outside analytics tools**: they need scripts and often cookies. Phase 2 replaces them.
- **Ghost Explore**: it is Ghost's own directory of Ghost sites.
- **Home Assistant**: a niche link, and a plugin could do it.
- **Hosting features** (plans, uptime promises, free domains, support): these belong to a hosting business.

## Sources and limits

- Help: https://ghost.org/help/manual/ and its pages on cards, post settings, publishing, tags, access, snippets,
  redirects, design, announcement bar, Portal, sign-up forms, email design, feedback, comments, recommendations,
  offers, tips, gifts, automations, analytics, imports, exports, team, history and the social web.
- Developer documents: https://docs.ghost.org/ (architecture, configuration, themes, routing, Admin API, webhooks,
  newsletters).
- Releases: https://ghost.org/changelog/ from January 2025 to December 2026, https://ghost.org/changelog/6/ and
  https://ghost.org/pricing/ .
- Stripe in India: https://www.worklancio.in/blog/razorpay-vs-stripe (third party).

Changelog features were read from the one-line summaries, not each full entry. Some help pages were seen only by name:
free trials, complimentary plans, seeing the site as a member, and Apple and Google Pay. Theme helper lists were not
read. Ghost was not installed or tried. The HCI column comes from reading the code, not from testing each row.
