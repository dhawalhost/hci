# Publishing from Git

`hci push` sends the committed Markdown files of a repository to HCI. Each file is one post.

```bash
go install ./cmd/hci
```

In your content repository (the token is your `HCI_API_TOKEN`; type it yourself, do not commit it):

```bash
export HCI_TOKEN=...
```
```bash
hci push posts
```
```bash
hci push --publish owned_blog posts
```

`HCI_API_URL` defaults to `http://127.0.0.1:8081`. `--dry-run` lists what would be sent. `--publish` takes
`owned_blog`, `devto` or a destination id, and can be repeated.

## What happens to a file

| You do | HCI does |
|---|---|
| Add a file | Creates a post |
| Change and commit it | Adds a version |
| Rename it (`git mv`) | Keeps the same post |
| Delete it | Nothing. Take the post down in the editor |
| Set `draft: true` or `published: false` in its frontmatter | Stores it, never publishes it |
| Also edit the post in the editor | Reports a conflict, or refuses to publish over the newer version |

Only committed content is sent. A file is recognised by the path it was first added at and when, read from the
history of the current branch, so the clone must be complete. Rewriting that history, or renaming a file and
rewriting most of it in one commit, makes it look like a new file.

Relative image links are not uploaded. Use full URLs, or add images in the editor.

## GitHub Actions

In your content repository, `.github/workflows/publish.yml`:

```yaml
name: publish
on:
  push:
    branches: [main]
concurrency: publish
jobs:
  push:
    runs-on: self-hosted
    steps:
      - uses: actions/checkout@v4
        with: { fetch-depth: 0 }
      - uses: dhawalhost/hci/actions/push@main
        with:
          api-url: ${{ vars.HCI_API_URL }}
          token: ${{ secrets.HCI_TOKEN }}
          paths: posts
          publish: owned_blog
```

Before this works:

- **The runner must reach the API.** The API is not exposed to the internet, so use a self-hosted runner next to
  it. Exposing it instead means anyone can try tokens against it; there is no rate limit yet.
- **Give CI its own token**, added to `HCI_STATIC_TOKENS` as `<token>=<workspace id>:ci:service`. It can do
  everything a user can, including publishing without approval. Agent tokens cannot push.
- `dhawalhost/hci` is private. Allow other repositories to use its actions: Settings, Actions, General, Access.
