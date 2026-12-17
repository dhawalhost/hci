# Deploying the blog

Needs in the cluster: Argo CD, CloudNativePG operator, ingress-nginx, and cert-manager with a ClusterIssuer named
`letsencrypt-prod`. Change names in `helm/hci/values.yaml` if yours differ.

**Not set up yet: database backups and monitoring.** Do not keep the only copy of your writing here until a backup
has been restored once.

## 1. Repository and image
Push this repository to GitHub. The `ci` workflow tests and, on `main`, pushes `ghcr.io/dhawalhost/hci:<commit sha>`.
The chart, `argocd/application.yaml` and `ops/create-workspace-job.yaml` point at `dhawalhost/hci`; change them
if you fork. Set `image.tag` (and `TAG` in the job) to the pushed SHA. Commit and push. If the package is private, create a pull secret and set
`image.pullSecret`. If the repository is private, give Argo CD access to it.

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

## Publishing
With the port-forward running, use the API (`api/openapi.yaml`): create an asset, create a publication for the blog
destination, then create a `create` operation.

## External database
Set `postgres.enabled: false`. Create the database, then as its administrator:

```sql
CREATE ROLE hci_runtime NOLOGIN;
CREATE ROLE hci_blog NOLOGIN;
CREATE ROLE hci_app LOGIN PASSWORD '...' IN ROLE hci_runtime;
CREATE ROLE hci_blog_app LOGIN PASSWORD '...' IN ROLE hci_blog;
```

Create `hci-migrate`, `hci-app` and `hci-blog` as in step 2, with your server's host in place of `hci-db-rw`. The
`hci-db-*` secrets are not needed.

## Editor
Create a web client at your sign-in provider with redirect URI `https://write.dhawalhost.com/auth/callback`, then
create the secret yourself:

```bash
read -rp "Client ID: " ID; read -rsp "Client secret: " SECRET; echo
kubectl -n hci create secret generic hci-admin --from-literal=HCI_ADMIN_OIDC_CLIENT_ID="$ID" \
  --from-literal=HCI_ADMIN_OIDC_CLIENT_SECRET="$SECRET" --from-literal=HCI_ADMIN_SESSION_KEY="$(openssl rand -hex 32)"
```
Set `admin.enabled: true` and `admin.allowedEmails` in `values.yaml`, add the `write` DNS record, and sync.

To connect DEV.to from the editor, create the key that encrypts stored provider keys:

```bash
kubectl -n hci create secret generic hci-keys --from-literal=HCI_SECRETS_KEY="$(openssl rand -hex 32)"
```
