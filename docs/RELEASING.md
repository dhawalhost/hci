# Releasing

HCI is versioned as one: a git tag `v0.MINOR.PATCH`. The api, worker, blog, admin and migrate programs ship in one
image and share one database schema, so they move together; a version per program would only invite combinations
nobody tested. While HCI is `v0`, the API and the plugin protocol can still change.

- **Minor** (`v0.3.0`): a feature, a migration, a change to the API or plugin protocol.
- **Patch** (`v0.3.1`): a fix with no new migration and no protocol change.
- Never edit a migration that has been released. Add a new one.

## Tagging strategy

| Tag | Where | Moves? | Used for |
|---|---|---|---|
| `v0.MINOR.PATCH` (git, annotated) | a commit on `main` | never | the release; the only tag the cluster should run |
| `ghcr.io/dhawalhost/hci:v0.MINOR.PATCH` | image | never | what `image.tag` points at in production |
| `ghcr.io/dhawalhost/hci:<commit sha>` | image, every push to `main` | never | trying any commit before it is released |

Rules:

1. **Tags are immutable.** A wrong release is never retagged or deleted: ship the next patch. Moving a tag would make
   "v0.2.1" mean two things in logs, backups and Argo's history.
2. **No floating tags.** There is no `latest` and no `v0.2`. A deploy names one exact version, so what runs is what the
   chart says, and a rollback is a revert.
3. **Releases come only from `main`.** The script refuses a dirty or unpushed tree, and CI refuses a tag that is not on
   `main`, a tag that is not `v0.x.x` (no `-rc`, no `v1`), and a build whose tests or race checks fail.
4. **Versions only go up.** `scripts/release.sh` refuses a version that is not newer than the latest tag.
5. **Fixes go forward.** There are no release branches while HCI is `v0`: a fix lands on `main` and ships as the next
   patch (or minor, if it needs a migration).
6. **Other versions are separate.** The manifest `schema` (plugins), the numbered migrations and the API are not the
   release version. A release that changes one says so in its notes, and a plugin author reads the manifest schema, not
   the release number.
7. **`v1.0.0` is a promise,** not a date: the API, plugin protocol and migrations stay compatible after it. Until then
   a minor release may break them, and the notes say how.

The image also carries the standard OCI labels (`org.opencontainers.image.version`, `.revision`, `.source`), so
`docker inspect` says what a running container is. The GitHub release lists the commits since the previous tag, grouped
by `.github/release.yml`.

## Cut a release

```bash
scripts/release.sh tag v0.2.0       # checks main is clean, pushed and newer; creates the tag locally
git push origin v0.2.0              # puts it live, if the tests and race checks pass
```

Wait for CI on `main` to pass before pushing the tag: the release then uses that result and does not run the same tests
again. A tag pushed earlier still works; it runs them itself.

Pushing the tag is the whole release. CI makes sure the commit is tested, builds `ghcr.io/dhawalhost/hci:v0.2.0`, creates the GitHub release,
then `.github/workflows/rollout.yml` runs `scripts/release.sh deploy` and commits `chore(deploy): release v0.2.0` to
`main`. Argo CD rolls that out and runs the migrations. Run `git pull` afterwards. If any step fails, the cluster keeps
running the version it has.

Every push to `main` still builds an image tagged with the commit SHA, so any commit can be tried. A release is a
deliberate tag; the cluster runs what `image.tag` in `deploy/helm/hci/values.yaml` says, so every deploy is still a commit
you can read and revert.

Programs log their version when they start (`version=v0.2.0 (a1b2c3d)`), and `hci version` prints the CLI's.
A build outside CI reports `dev`; CI builds from `main` report `main-<sha>`.

## Rolling back

On GitHub, open Actions, choose **rollout** and run it with the earlier version. Migrations are not undone: a release that added one needs a
forward fix, not a rollback of the schema.
