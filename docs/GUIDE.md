# Using HCI

What you can do in the editor and what readers see on the blog. It describes the current version. To install HCI, see the
[README](../README.md#install). To compare with Ghost row by row, see [GHOST_FEATURES.md](GHOST_FEATURES.md).

- [Writing](#writing)
- [Publishing](#publishing)
- [Versions and conflicts](#versions-and-conflicts)
- [Your blog](#your-blog)
- [Newsletters](#newsletters)
- [Automations](#automations)
- [Readers and comments](#readers-and-comments)
- [Team](#team)
- [Import and export](#import-and-export)
- [Plugins](#plugins)
- [Assistants](#assistants)
- [What HCI does not do yet](#what-hci-does-not-do-yet)

## Finding your way

**Posts** is the home page: posts down the side, places across the top, and a cell for each copy that says whether it is
live, behind, failed or not sent. **Readers** has the figures, **Subscribers** the mailing list. Everything else is under
**More**.

Press Ctrl/⌘ K on any page to jump: type part of a post's title, a topic or the name of a page, and press Enter. While you
write it can also save, preview, or take you to the Publish button. On a phone it is **Jump to…** under **More**.

## Writing

Press **Write**. Type in the rich editor, or switch to Markdown. A post with something the rich editor would change, such
as HTML or a numbered task list, opens as Markdown so nothing is lost.

Type `/` on an empty line to add a block:

| Block | As Markdown | In other places it becomes |
| --- | --- | --- |
| Callout (note, tip, important, warning, caution) | `> [!TIP] Title` | a quote |
| Toggle | `> [!TOGGLE] Question` | a quote |
| Product, with stars from one to five | `> [!PRODUCT] Name ★★★★☆` | a quote |
| Header, a large opening | `> [!HEADER] Title` | a quote |
| Text only in emails | `> [!EMAIL]` | nothing; the blog leaves it out too |
| Only for members | `> [!MEMBERS]` | nothing |
| Only for members with a label | `> [!LABEL] Name, Other name` | nothing |
| Only for people not signed in | `> [!VISITORS]` | nothing |
| End of the public part | `> [!PREVIEWEND]` | the post stops here, with a line that says so |
| Sign-up form | `[Subscribe](/subscribe "signup")` | nothing |
| Button | `[Text](https://… "button")` | a link |
| Link preview | `[Title](https://… "bookmark: about it")` | a link |
| Player (YouTube, Vimeo, Spotify, SoundCloud, CodePen) | `[Title](https://… "embed")` | a link |
| Picture with a caption | `![alt](address "caption")` | a picture |
| Wide picture | `![alt](address#wide)` | a picture |
| Gallery, up to 9 | several pictures together | the pictures |
| Sound or video with a player | `[Title](address "audio")` or `"video"` | a link |
| File to download | `[Title](address "file: PDF, 2 MB")` | a link |
| Table | `\| a \| b \|` | a table |
| Footnote (**a¹** in the toolbar) | `[^1]`, and `[^1]: The note` on a line of its own | what that place makes of it |

The menu also has headings, lists, quotes, code blocks, dividers and your **snippets**: text you use again and again,
kept under More, Snippets.

- **Product and header:** what you write inside belongs to the card. The first picture on a line of its own becomes the
  product's picture, or goes behind the header's words. Add a button inside the same way as anywhere else. For a landing
  page, make a page, start it with a header, and choose the layout under Layout.
- **Tables:** inside one, the toolbar adds and deletes rows and columns and aligns a column. Tab goes to the next cell and
  makes a row at the end; Enter goes down, and out of the table from the last row. The first row is the header. A cell holds
  one line. Tables pasted from a web page or a spreadsheet work, without merged cells.
- **Task lists:** type `[ ] ` or `[x] ` on an empty line, or choose Task list under `/`. In Markdown that is `- [ ] to do`
  and `- [x] done`. Click a box to tick it. Readers see the boxes but cannot change them; emails and feeds show ☐ and ☑.
- **Footnotes:** press **a¹** or Ctrl/⌘ Alt F after the word, write the note, and press Enter to go back. Typing `[^1]` works
  too. Readers see numbers in the order of the text. Clicking a number opens its note, and Backspace in an empty note
  removes it. A note mentioned only in a part for some readers is for those readers only. In a post for members, readers of
  the public part see the numbers but not the notes. A note of several paragraphs, or inside a list or quote, opens as
  Markdown.
- **Pictures:** upload, drag or paste JPEG, PNG, GIF or WebP, up to 5 MB each. The browser makes larger photos smaller
  first. Select a picture and choose **Crop** to cut it, turn it or make it black and white. Phones get smaller copies;
  pictures uploaded before December 2026 need uploading again for that.
- **Delete a picture:** More → Files and pictures → Pictures shows every uploaded picture and where it is used; **Not used**
  shows the ones you can let go. Deleting cannot be undone and leaves a gap where the picture was, older versions and
  emails already sent included. Readers' browsers and Cloudflare may keep a copy for a day. For pictures seen before
  v0.16.0 that can be up to a year, so also clear the cache in Cloudflare (Caching, Configuration, Purge Everything).
  Copies other sites have made, and database backups, stay.
- **Sound, video and files:** type `/` and choose Sound, Video or File, or drop the file in the text. **More → Files
  and pictures** lists them all, shows where each is used, and deletes them. A file can be 25 MB, or 95 MB if you
  [set up a bucket](../deploy/README.md#files). Whoever has a file's address can open it, so do not rely on
  members-only posts to keep one private.
- **Topics:** separated by commas. Two are special: `featured` puts the post first on the home page, and `series: Name`
  makes it a part of a series. A topic that begins with `#`, such as `#later`, is hidden from readers and from copies elsewhere.
  Use it to sort your posts, or to choose what a collection or the podcast holds. In a Markdown file, write it in quotes:
  `tags: [go, "#later"]`.
- **Pages:** More, New page. A page lives at `/name` instead of `/posts/name` and stays out of the list of posts.
- **Date, search and social:** the date readers see, a title and summary for search engines, a picture for shared links,
  and the address of the original if the post first appeared elsewhere.

In a Markdown file the same settings are frontmatter: `title`, `slug`, `description`, `tags`, `cover`, `date`,
`type: page`, `access` (`members`, or a list such as `["label:Friends"]`),
`authors` (short names from the team, such as `["ada-lovelace"]`), `search_title`, `search_description`, `social_image` and `canonical_url`.

## Publishing

Tick the places and press **Publish**. HCI sends the last saved version to each, reads it back, and only then calls it
published. A failed place does not hold up the others; Activity shows why and lets you try again.

| Place | Connect it with | Worth knowing |
| --- | --- | --- |
| Your blog | nothing to do | Always there |
| DEV.to | an API key | Can be sent as a draft first |
| WordPress | site address and an application password | Tested against a stand-in site only |
| Ghost | site address and an Admin API key | Tested against a stand-in site only |
| Hashnode | a token | Needs a Hashnode Pro plan; cannot delete a post from here. Tested against a stand-in site only |
| A plugin's place | the plugin | See [Plugins](#plugins) |

Add places under More, Connections. Keys are encrypted and never shown again.

- **Publish later:** choose a day and time, in your own time zone, for any set of places and for the email. The plan holds
  one version. Saving in the editor moves it to the new one; a change by a contributor, an assistant or a sync does not,
  and the page says so. HCI tries five times, then tells you on the home page.
- **Private link:** lets anyone with the link read the last saved version for 14 days, before it is public. You can stop it
  sooner.
- **Take down** removes a post from a place. The post and its versions stay in HCI.
- **Delete for good**, under History, is for owners. Take the post down everywhere first. It deletes the text, every version,
  the comments, the email made from it and its links, and cannot be undone. Emails already sent stay with their readers.
  Pictures and files stay until you delete them too, and database backups until they expire. The activity log keeps who
  did it and when, not the title. Hashnode does not let HCI remove posts: remove the post there and tick the box. If the post is synced with a file,
  remove that file too, or a change to it can bring the post back.

**Several posts at once.** On the Posts page, **Filter and sort** narrows the list by topic, author and readers; the address
keeps the choice, so you can bookmark it. Editors also have **Change several posts** under the list: tick up to 100, then add
or remove a topic, choose who can read them, set the author, or send the new versions. Each post gets a new version, and
readers see it once it is sent. Sending reaches only places that already have the post.

## Versions and conflicts

Every save is a version, and no version is ever changed. They go only when an owner deletes the whole post. Open an old one from History and save it to bring it back.

If a post changes in two places at once, for example in the editor and in Git, HCI keeps both and lists a **conflict**.
Nothing is overwritten until you choose. If a copy was edited on the other site, HCI will not write over it unless you say
so in Activity.

## Your blog

Under More, Appearance:

- **Effects** adds something seasonal, such as snow, on top of whatever theme you use. It can come back every year on its own
  days (1 December to 6 January for snow) or stay until you turn it off, and it can show in the editor too, except while you
  write. **Preview** shows it to you alone. Readers turn it off with the Aa button, and nobody sees it who asked their device
  for less motion. Snow settles, little by little, on buttons, cards and cover pictures. Move the pointer through it and it
  rolls into a ball, which you can pick up and throw; it snows in again after a while.
  Your other sites can follow the same switch. Load the stylesheet `https://your-blog/effect` and the script
  `https://your-blog/effect/script`, both empty when there is no effect, and add `<div class="effect" aria-hidden="true"></div>`.
  Snow lies there on `.button` and on anything you give `class="ledge"`.

- **Theme:** Line (posts as stops on one flowing line, with a strand for each main topic; the default), Studio (a lead story over a grid), Journal (a quiet contents page by year), Notebook (dates, topics and series
  at a glance) or Dispatch (sign-up first). Preview one without choosing it. The theme in use has settings of its own, such
  as pictures in lists, the width of the text or the strands of Line.
- **Your own theme:** **Add your own theme** starts one from a small example, or from a `.css` file. It is one stylesheet over
  one of the five layouts; **How a theme works** on its page explains the first lines, colours and settings. Save it as a
  draft, preview it, then put it live. A theme that would fetch from another site, or has a mistake that breaks it, stays a
  draft and says why. Hard-to-read colours give a warning. The HTML of the pages cannot be changed.
- **Brand:** colour, fonts, logo, a second logo for dark colours, icon and cover. A colour too pale to read is refused.
- **Menu, announcement line (for everybody or some readers), share links, topic pages and redirects.** A redirect works only where no page exists.

Beside it, on the same page:

- **Collections:** a page that lists posts with topics you choose, or all of them, with its own feed. It can start with the
  oldest, and keep its posts off the home page. Posts keep their addresses. Here you also choose a page to be the home page.
- **Podcast:** every post with a sound file becomes an episode. Give `/podcast.xml` to Apple Podcasts, Spotify and others. It
  needs a title, a few words, a category and a square picture of 1400 to 3000 pixels. A member can make an address of their
  own in their account, which also has the episodes for members. A new address ends the old one.
- **Language:** English, Spanish, French or German, or any other by its code. You can change every phrase; what you do not
  translate shows in English. Languages written from right to left turn the page around. Have a native speaker read the
  three translations before you rely on them. Your posts are not translated, and emails stay in English.

**Layout of one post or page.** In the editor, under **Layout**: usual, wide without a list of contents, or only the text.

**A bar on the blog.** Under More, your profile, **Show it in this browser** gives a link that works once. After it, your
browser shows a thin bar on the blog with links to edit what you are looking at. Readers never see it, and your visits from
that browser are not counted. It lasts 30 days, or until you hide it.

Readers get search, an archive, topic and series pages, light and dark colours and a larger text size (the Aa button at the top), RSS for the whole blog
and for each topic, and a Markdown view of each post. Search engines get a sitemap, structured data and social previews;
AI tools get `llms.txt`. The blog sends no scripts, except a small one of its own while an effect such as snow is on, and sets no counting cookies.
Only a reader who signs in gets a cookie, to stay signed in.

## Newsletters

This needs an email account: see [Email](../README.md#email). Until then the blog offers its feed instead.

**Signing up.** Readers type their address, get one email and confirm. Only confirmed addresses get posts. There is a page
at `/subscribe`, a form you can put in a post, and plain HTML for another site under Subscribers, Newsletters. You can ask
for a name and refuse whole email domains.

**Several newsletters.** Everybody who signs up gets the first one unless they choose otherwise. Each newsletter has its
own name, sender's name, reply address, typeface, colour, picture and closing text. Every email has a link to choose what
to get and one to unsubscribe. Leaving one newsletter keeps the others; leaving the last unsubscribes the address.

**Emailing a post.** Open the post and press **Prepare the email**:

1. Choose the subject, the newsletter, and everybody or a saved group.
2. Look at the computer and phone previews, and send a test to yourself.
3. Send now or at a time. If the post is not on the blog yet, publish it and email it together, or send it only by email.

**What the email holds.** The summary, about the first 80 words and a **Continue reading** button that leads to the post, so
that it is read on your blog. The report counts how many pressed it. Headings, pictures and code are left out of the
opening; blocks for emails only are always in. To send whole posts instead, open the newsletter under Subscribers,
Newsletters and choose **The whole post**. A post sent only by email is always whole.

A post goes out by email once and cannot be called back. If it is on the blog, the version there is what is emailed. A
wrong link can still be fixed afterwards: emails already sent lead to the new address. `{name}` becomes the reader's name,
and `{name, "friend"}` says "friend" when there is none.

**People.** Under Subscribers you can search and filter by status, label, newsletter, where they came from and when. Give
labels to everybody found, or save the filter as a **group** you can email. A group is worked out again each time.

**Importing** takes a CSV with an `email` column, and reads `name`, `status` and `labels` too. You must say where these
people agreed to get your emails; that is kept with each of them. An import sends nothing and starts no automation, and
whoever unsubscribed here stays out.

**When emails fail.** The Posts page says so, and Subscribers shows since when, why, what the mail server answered and how
many emails are stuck. After three tries HCI gives up on an email. Once the mail server works again, press **Send them
again** there. An address that does not exist is not counted. Emails of automations that failed are skipped, not kept.

**Alerts.** HCI can email you about new comments and subscribers, at most every ten minutes and without anybody's address.

## Automations

Emails that go out by themselves, under Subscribers, Automations. One starts when somebody confirms a subscription or gets
a label. Each step can wait some hours or days, then send an email or give a label. **Add a welcome email** makes a first
one to edit.

An automation is off until you turn it on, and then only reaches people who come after that. Unsubscribing stops the rest.
The page shows how many started, finished, left and clicked. To hand out a file, such as
a checklist for signing up, add it under **More → Files and pictures**, then choose it in the step: the email gets a download button.

## Members

A member is a reader who can sign in. Accounts are off until you turn them on under Subscribers, Accounts, and they need the
email account. Before you do, write a page that says what you keep about readers and why.

**Signing in.** Readers type their address and get a link and a code by email. Both work once, for 20 minutes. There are no
passwords. Whoever already gets your emails is a member with the same address. On their account page readers choose their
name, their newsletters and whether to hear of answers to their comments, sign out everywhere, or delete everything.

**A post for members.** In the editor, under **Who can read it**, choose members, or members with one of your labels. Put
**End of the public part** where everybody should stop. Without it, others see only the title and summary. Search, feeds, the
Markdown view and copies in other places get the public part only. Publish again after changing who can read a post.
The email shows members its opening like any other, and the button asks them to sign in. If the newsletter sends whole
posts, members get the whole post by email.

**A part for some readers.** The blocks in the table above show or hide a part in any post. To aim a call to action at a
group, put a button in one. **Preview** can show the post as a visitor, a member or a member with a label.

**A gift link** opens one post in full for anyone. Make it beside the text of a published post for members. It is shown once,
counts how often it was opened, and works until you stop it.

**About each person.** Add up to 10 fields, such as a city, and choose whether readers fill them in or only you do. Filter by
them, find who has an account, and import and export them. **See the blog as this person** opens the blog with their rights,
to look only.

**Bring a friend.** Under Subscribers, Newsletters, **Sign-ups and alerts**, give members a link of their own. A friend counts
once they confirm their address. After as many friends as you say, the member gets a label, and a post for that label is
their reward. Changing the number does not go back over earlier friends. Each person's page shows who brought them.

If you turn accounts off, posts for members show only their public part.

## Readers and comments

**Readers** shows visitors, page views, pages, sources, countries, devices, who is reading now, growth of subscribers, which
page and site brought each sign-up, and clicks in emails. Choose the days and filter by any row, or by who is
signed in.

How it counts: on your own server, when a page is served. A person counts once a day, because the key that recognises them
is destroyed daily. Addresses are not stored. Robots that name themselves are left out. Opened emails are not counted, since
mail programs load pictures by themselves. Days are in UTC and figures are kept for two years. You can turn counting off.

**Comments** are closed until you open them. Then readers can comment under posts without an account, and nothing shows until
you approve it. You can reply, and pin a comment to the top.

With accounts on, members can also answer each other, like, report, and edit or delete what they wrote. You can keep comments
for members or a label, and let what members write show at once. A member gets an email when you or somebody else answers.
Reported comments are listed on their own. Deleting a comment that was answered removes its words and keeps the answers.

## Team

More, Team lists who can sign in. Add a person by name, email and role. They get an email with the address of the editor and
sign in with that email, through the same service as you. That service must let them in too; with a Google client still in
testing, add them there as a test user.

| Role | Can |
| --- | --- |
| Contributor | Write drafts and ask for them to be published |
| Author | Write, publish and schedule their own posts |
| Editor | Change and publish every post, send it by email, approve requests, answer comments, see the readers |
| Administrator | Everything else: subscribers, newsletters, appearance, connections, plugins, export and the team |
| Owner | The same, and delete posts for good. Nobody can change or remove them here. Owners are set where HCI is installed |

A change of role works at once. Contributors and authors see only posts that name them as an author.

- **Written by:** on a post, an editor ticks one or more authors. Tick nobody to keep it in the blog's own name. Each author
  gets a page at `/authors/name` once a post of theirs is live.
- **Your profile:** your name, a few words, a website and a picture, as readers see them. Also which emails you want: comments,
  requests to publish, answers to your requests, new subscribers. The address of the author page does not change with the name.
- **Asking to publish:** a contributor presses **Ask to publish** and can leave a note. It waits under Approvals.
- **Two people in one post:** the page says who else has it open, and if a newer version was saved. If both save, nothing is
  lost; see [Versions and conflicts](#versions-and-conflicts).
- **What people did:** under Activity, for administrators. Who did what and when, without the text.
- **When somebody leaves:** remove them and they are out at once. Their posts and their name on them stay.

## The social web

People on Mastodon and other servers can follow your blog without leaving their own app. Under More, **Social web**:

- **Turn it on:** an administrator chooses a name once; it cannot be changed later. Your blog becomes `@name@your-blog`,
  shown at the foot of every page. Give the blog an icon under Appearance: it is the picture others see.
- **Posts** go to followers when they are published, changed or removed. Posts that were live before you turned it on, or dated
  more than a week back, are not sent. Of a post for members only the open part goes out.
- **Notifications:** who follows, likes, shares, answers or mentions you. You can like, share and answer from there. A message
  only to you is marked, and your answer goes only to them.
- **Reader:** what the people you follow write. Things nobody touched are forgotten after 60 days.
- **Notes:** up to 500 characters to your followers. Deleting one asks other servers to delete it too; they may not.
- **People:** find somebody by `@name@server`, follow, or block. Under Settings an administrator can block a whole server.
- **Bluesky:** the button under Settings follows Bridgy Fed, a free service by other people, which copies your public posts
  there. It needs an icon, and a new account may have to wait.
- **Turn it off** and nothing goes in or out. Your followers are kept for when you turn it on again.

Editors can read, answer, write notes and follow. **Recommended sites**, also under More, lists other sites you like on a page
of your blog.

## Import and export

Under More, Import and export:

- **Bring posts** from Ghost, WordPress, Medium or Substack, from their own export file of up to 32 MB. Posts arrive as drafts
  with their old dates, and old addresses lead to the new ones. Sending a file twice adds nothing twice. Pictures stay on
  the old site, so keep it online until you have moved them.
- **Take everything with you:** one zip with posts as Markdown, pictures, files, subscribers, comments, snippets, redirects and
  settings. It has the latest version of each post only, and no keys. It does not replace a database backup.

One Markdown file can be added under Sources. To publish a whole folder from Git, see [GIT.md](GIT.md).

## Plugins

More, Plugins has ready-made ones: a search engine ping, email, chat and Telegram notices, Cloudflare cache purge,
and Mastodon and Bluesky announcements. Each is tested before it is saved. To write your own, see
[PLUGINS.md](PLUGINS.md).

## Developers

More, Developers is for programs of your own, and for tools such as n8n and Zapier.

- **Keys** let a program in. You choose what each may do, and see when it was last used. A key is shown once. Stop it when you
  no longer need it. A key for an AI assistant can never publish.
- **Webhooks** tell a program that something happened: a post went live, a reader confirmed, a comment came in, and
  22 more. The messages hold ids, never names or text.
- Anybody can read your published posts as JSON. Posts for members give only their open part.

Addresses, examples and the JavaScript client are in [API.md](API.md).

## Assistants

Claude, Grok, Gemini and other AI apps can read your posts, save drafts and new versions, and ask for a post to be
published. They cannot publish, delete, see your readers or change settings. A request to publish waits under **Approvals**
with the app's own review notes, and you approve or refuse.

To connect one, open **More**, then **AI apps**. Copy the address there (`https://your-editor/mcp`) and add it in the app as a
custom connector. The app opens a page of your editor. Sign in if it asks, check which app it is, and press **Allow**. Only
owners and administrators can do that.

- The page names the site your answer goes to. The app chose its own name, so trust the site, not the name.
- Go on only if you just asked the app to connect.
- **Stop this app** on the same page ends its access at once. It also ends when the person who let it in is no longer an
  administrator, and after 90 days without use.
- What an app does is in the activity log, under its name.
- A program that cannot open a sign-in page can use the same address with a key for an AI assistant, made under
  **Developers**.

An assistant on the same computer as HCI can also connect without the network: see
[P4_PLAN.md](P4_PLAN.md#connecting-an-assistant-local-compose).

## What HCI does not do yet

- Changing the HTML of a theme.
- Emails in another language than English.
- Showing answers from the social web under a post. You read them in the editor.
- Payments of any kind.
- Deleting a single version of a post.

The order is in [GHOST_FEATURES.md](GHOST_FEATURES.md#build-order).
