# Deploying on Kubernetes

For the API, worker, blog and editor. Upgrades are releases: see [docs/RELEASING.md](../docs/RELEASING.md).

Needs in the cluster: Argo CD, CloudNativePG operator, ingress-nginx, and cert-manager with a ClusterIssuer named
`letsencrypt-prod`. Backups also need the Barman Cloud plugin. Change names in `helm/hci/values.yaml` if yours differ.

**Turn on [backups](#backups) and run one restore before this holds the only copy of your writing.** Monitoring is
not set up.

## 1. Repository and image
Push this repository to GitHub. The `ci` workflow tests and, on `main`, pushes `ghcr.io/dhawalhost/hci:<commit sha>`.
The chart, `argocd/application.yaml` and `ops/create-workspace-job.yaml` point at `dhawalhost/hci`; change them
if you fork. Set `image.tag` (and `TAG` in the job) to a release such as `v0.5.0`, or to a pushed SHA to try a commit. Commit and push. If the package is private, create a pull secret and set
`image.pullSecret`. If the repository is private, give Argo CD access to it.

## Secrets from Vault

With `externalSecrets.enabled: true` (the default) you create no Secrets by hand.
The chart adds a `SecretStore` and `ExternalSecret`s, and the External Secrets
operator, which must be installed, copies the values from Vault.

```bash
scripts/setup-database.sh   # creates the schema, writes hci-db-secrets.yaml
scripts/vault-load.py       # puts those values into Vault
rm hci-db-secrets.yaml
```

`vault-load.py` asks at hidden prompts for a Vault token and for a GitHub token
with `read:packages`, used to pull the private image. It turns on Vault's
Kubernetes sign-in if it is off, and lets only the `hci-vault` account in the
`hci` namespace read `secret/hci/*`. Set `VAULT_ADDR` for another Vault. More
secrets (for example `hci-admin`) go under `secret/hci/<name>` in Vault, with the
name added to `externalSecrets.extra`.

For the editor, add the redirect `https://write.dhawalhost.com/auth/callback` to your Google OAuth client, then run
`scripts/vault-load.py editor`. It stores the Google client ID and secret (it offers to take them from
`deploy/compose/.env`) and makes the session key and `HCI_SECRETS_KEY` once; a rerun keeps those two. Then set
`admin.enabled`, `admin.allowedEmails` and `externalSecrets.extra: [hci-admin, hci-keys]`, and add a DNS record for
`write`. Load the secrets before syncing: an `ExternalSecret` whose Vault path is empty stops the sync.

## 2. Secrets
Run these yourself. They generate passwords and never write them to disk or Git.

```bash
kubectl create namespace hci
```

```bash
OWNER_PW=$(openssl rand -hex 24); APP_PW=$(openssl rand -hex 24); BLOG_PW=$(openssl rand -hex 24)
for r in owner:hci_owner:$OWNER_PW app:hci_app:$APP_PW blog:hci_blog_app:$BLOG_PW; do
  IFS=: read -r name user pw <<<"$r"
  kubectl -n hci create secret generic hci-db-$name --type=kubernetes.io/basic-auth \
    --from-literal=username=$user --from-literal=password=$pw
done
kubectl -n hci create secret generic hci-migrate \
  --from-literal=HCI_MIGRATE_DATABASE_URL="postgres://hci_owner:$OWNER_PW@hci-db-rw:5432/hci?sslmode=require"
kubectl -n hci create secret generic hci-app \
  --from-literal=HCI_DATABASE_URL="postgres://hci_app:$APP_PW@hci-db-rw:5432/hci?sslmode=require"
kubectl -n hci create secret generic hci-blog \
  --from-literal=HCI_BLOG_DATABASE_URL="postgres://hci_blog_app:$BLOG_PW@hci-db-rw:5432/hci?sslmode=require"
```

## 3. First sync
```bash
kubectl apply -f deploy/argocd/application.yaml
```
This starts the database, runs migrations, then the API and worker. The blog waits for step 4.

## 4. Workspace and blog destination
```bash
kubectl -n hci apply -f deploy/ops/create-workspace-job.yaml
```
```bash
kubectl -n hci logs job/hci-create-workspace
```
Give yourself an API token. Replace `WORKSPACE_ID` with the id just printed:

```bash
TOKEN=$(openssl rand -hex 24)
kubectl -n hci patch secret hci-app -p "{\"stringData\":{\"HCI_STATIC_TOKENS\":\"$TOKEN=WORKSPACE_ID:me\"}}"
kubectl -n hci rollout restart deploy/hci-api
```
```bash
kubectl -n hci port-forward svc/hci-api 8080:80
```
In a second terminal with the same `TOKEN`:

```bash
curl -s -X POST http://localhost:8080/v1/destinations -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"kind":"owned_blog","account_id":"main"}'
```
Put the workspace id and the returned destination id into `blog.workspaceId` and `blog.destinationId`, set the title,
tagline, author and about text, commit and push.

## 5. DNS
In Cloudflare, add an `A` (or `CNAME`) record `blog` pointing to the ingress controller's external address. Leave it
"DNS only" until the certificate is issued.

If you use the [social web](../docs/GUIDE.md#the-social-web), other servers, not browsers, send `POST /ap/inbox` and read
`/.well-known/webfinger` and `/ap/`. Bot rules, challenges and page caching in Cloudflare must leave these paths alone. The editor and
the worker need `HCI_SECRETS_KEY`, and must reach other servers over HTTPS.

## Publishing
Write and publish in the [editor](#editor). Without it, with the port-forward running, use the API (`api/openapi.yaml`): create an asset, create a publication for the blog
destination, then create a `create` operation.

## External database
This is the default (`postgres.enabled: false`). Use an empty database of its own, on PostgreSQL 16 or later, with a
user that owns it and may create roles. Connect directly, not through a transaction pooler. If your provider serves
the `public` schema over its own web API (Supabase does), turn that off: it would expose subscriber addresses.

On your own machine, this creates the schema, logins, workspace and blog, and writes the database secrets:

```bash
scripts/setup-database.sh
```

It prints `blog.workspaceId` and `blog.destinationId` for `values.yaml`. Apply the file it wrote and delete it; steps 2
and 4 are then not needed, except `HCI_STATIC_TOKENS` if you want API access. Each deploy applies new migrations
before the programs start. Backups are your provider's: turn them on and restore one. The CloudNativePG operator and
the [backups](#backups) section are only for `postgres.enabled: true`.

## Editor
Create a web client at your sign-in provider with redirect URI `https://write.dhawalhost.com/auth/callback`, then
create the secret yourself:

```bash
read -rp "Client ID: " ID; read -rsp "Client secret: " SECRET; echo
kubectl -n hci create secret generic hci-admin --from-literal=HCI_ADMIN_OIDC_CLIENT_ID="$ID" \
  --from-literal=HCI_ADMIN_OIDC_CLIENT_SECRET="$SECRET" --from-literal=HCI_ADMIN_SESSION_KEY="$(openssl rand -hex 32)"
```
Set `admin.enabled: true` and `admin.allowedEmails` in `values.yaml`, add the `write` DNS record, and sync.

`admin.allowedEmails` names the owners only. Add everybody else in the editor, under More, Team. Your sign-in provider must
also let them in: a Google client whose consent screen is in testing admits only the test users listed there.

To connect DEV.to from the editor, create the key that encrypts stored provider keys:

```bash
kubectl -n hci create secret generic hci-keys --from-literal=HCI_SECRETS_KEY="$(openssl rand -hex 32)"
```

## Email
Create a secret with `HCI_SMTP_HOST`, `HCI_SMTP_PORT`, `HCI_SMTP_USERNAME`, `HCI_SMTP_PASSWORD` and `HCI_MAIL_FROM`, then set
`mail.enabled: true` in `values.yaml`, where the name of the secret is. Sign-up and newsletters then appear.

## Files
Sound, video and downloads are kept in the database, up to 25 MB each and 250 MB together. For files up to 95 MB
(Cloudflare refuses larger uploads), use a bucket: Cloudflare R2, AWS S3, Backblaze B2, MinIO or similar.

1. Make a **private** bucket and a key that can only read, write and delete objects in it. Do not share it with backups.
2. Create a secret, for example `hci-files`, with `HCI_FILES_ENDPOINT` (`https://host`, without the bucket's name),
   `HCI_FILES_BUCKET`, `HCI_FILES_KEY_ID`, `HCI_FILES_SECRET_KEY` and, unless you use R2, `HCI_FILES_REGION`.
3. Set `files.secret: hci-files` in `values.yaml` and sync.

New files then go to the bucket; earlier ones stay in the database and keep working. Do not take the bucket's settings
away while files are in it. Database backups do not include the bucket; **Take everything with you** does.

## Backups
The database holds posts, versions, images, files (unless they are in a bucket), subscribers and stored provider keys. With backups on, a full copy is
taken daily and changes are copied continuously, so you can restore to within minutes.

Needs CloudNativePG 1.30 or newer, cert-manager, and the Barman Cloud plugin beside the operator:

```bash
helm repo add cnpg https://cloudnative-pg.github.io/charts --force-update
```
```bash
helm upgrade --install plugin-barman-cloud --namespace cnpg-system cnpg/plugin-barman-cloud
```

Make a private bucket outside this cluster (AWS S3, Cloudflare R2, Backblaze B2 or similar) and a key that can
only use that bucket. Create the secret yourself:

```bash
read -rp "Access key id: " ID; read -rsp "Secret access key: " KEY; echo
kubectl -n hci create secret generic hci-backup --from-literal=ACCESS_KEY_ID="$ID" \
  --from-literal=ACCESS_SECRET_KEY="$KEY"
```

In `values.yaml` set `backup.enabled: true`, `backup.destinationPath` and, unless you use AWS,
`backup.endpointURL`. Commit and sync. Then check that a backup says `completed`:

```bash
kubectl -n hci get backups
```

**Not in the database, keep a copy in a password manager:** `HCI_SECRETS_KEY` (without it stored provider keys
cannot be read), and the values in the other secrets above.

### Prove a restore
Do this once now, and again now and then. It builds a second database from the backup and leaves the live one alone.

```bash
kubectl -n hci apply -f deploy/ops/restore-drill.yaml
```
```bash
kubectl -n hci wait --for=condition=Ready cluster/hci-restore-drill --timeout=15m
```
```bash
kubectl -n hci exec hci-restore-drill-1 -c postgres -- psql -d hci -c "select count(*) as posts, max(updated_at) as latest from content_assets"
```
Compare with what the editor shows, then remove the copy:

```bash
kubectl -n hci delete cluster hci-restore-drill
```

### Restore after a loss
The live database is never deleted by Argo CD. If it is gone or damaged beyond use:

1. In `values.yaml` set `backup.restoreFrom: hci-db` and `backup.serverName: hci-db-2`. The new database must write
   to a new folder. Commit.
2. If the broken cluster still exists, delete it. **This destroys its disk**, so be sure the drill above works first:
   `kubectl -n hci delete cluster hci-db`
3. Sync. Then take a full backup at once, because the new folder has none until the nightly one:
   `kubectl -n hci create -f deploy/ops/backup-now.yaml`
4. Leave both values in place afterwards. The next restore uses `restoreFrom: hci-db-2` and `serverName: hci-db-3`.

This restores to the latest point. To go back to before a mistake, add `recoveryTarget.targetTime` under
`bootstrap.recovery` in `templates/postgres.yaml` first.
