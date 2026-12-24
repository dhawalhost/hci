# Docker, Portainer and CasaOS

One stack: PostgreSQL, a setup step, API, worker, blog and, when you turn it on, the [editor](#editor). No manual database work.

**No backups are set up.** The data is in the `hci-db` volume. Back it up, for example with
`docker compose exec db pg_dump -U postgres hci > hci.sql`, and try a restore before relying on it.

You need four secrets, each from `openssl rand -hex 24`: `POSTGRES_PASSWORD`, `HCI_APP_DB_PASSWORD`,
`HCI_BLOG_DB_PASSWORD`, `HCI_API_TOKEN`. Changing `POSTGRES_PASSWORD` after the first start does not change the
database's password.

## Plain Docker, from source
```bash
cp deploy/compose/.env.example deploy/compose/.env
```
Fill in `.env`, then:

```bash
docker compose -f deploy/compose/docker-compose.yml -f deploy/compose/docker-compose.build.yml up -d --build
```
The blog is on port 8080.

## Portainer
- **From the Git repository:** Stacks, Add stack, Repository. Compose path `deploy/compose/docker-compose.yml`; add
  `deploy/compose/docker-compose.build.yml` as an additional path to build on the host. Enter the secrets as
  environment variables.
- **Pasted into the web editor:** paste `docker-compose.yml`, add the variables, and set `HCI_IMAGE`. Pasting cannot
  build, so the image must already be in a registry or on the host.

## CasaOS
Build or pull the image first; CasaOS does not build. To build on the CasaOS machine:

```bash
docker build -t hci:local .
```
Then App Store, Custom Install, Import, and paste `docker-compose.yml`. Replace each `${...}` value with your own in
the form if CasaOS does not ask for variables.

## Your own PostgreSQL
Use `docker-compose.external-db.yml` in place of `docker-compose.yml` (PostgreSQL 16 or newer). Create the database
and its owner once, as a database administrator:

```sql
CREATE ROLE hci_owner LOGIN CREATEROLE PASSWORD 'choose-one';
CREATE DATABASE hci OWNER hci_owner;
```

Set `HCI_DB_ADMIN_URL`, `HCI_DB_HOST` and the other `HCI_DB_*` values (see `.env.example`), plus the app, blog and
API secrets. From source:

```bash
docker compose -f deploy/compose/docker-compose.external-db.yml -f deploy/compose/docker-compose.build.yml up -d --build
```

- A database on the Docker host: use `host.docker.internal`, and let PostgreSQL accept that connection.
- The setup step creates roles `hci_runtime`, `hci_blog`, `hci_app` and `hci_blog_app`. Roles are shared by the whole
  server, so run **one HCI installation per database server**. If any of these roles already exist, `hci_owner` needs
  `ADMIN` option on them.
- Back up the database with whatever backs up that server.

## Editor
Write, preview and publish in the browser. It can be on the internet, behind HTTPS, and only the accounts you list
can sign in. HCI stores no passwords: sign-in is done by an OpenID Connect provider.

1. Choose the address, for example `https://write.dhawalhost.com`.
2. At your provider, create a "web application" client with redirect URI `<address>/auth/callback`. With Google:
   Google Cloud console, APIs and Services, Credentials, Create OAuth client ID. Auth0, Okta and others work too;
   set `HCI_ADMIN_OIDC_ISSUER` to theirs. (GitHub alone is not an OpenID Connect provider.)
3. Set the `HCI_ADMIN_*` values from `.env.example`, plus `COMPOSE_PROFILES=admin`, and start the stack.
4. Point your HTTPS proxy or Cloudflare Tunnel for that address at port `8082`. If the proxy is on another machine,
   set `HCI_ADMIN_BIND=0.0.0.0` and firewall the port.

Turn on two-step verification for the account you allow: whoever controls it can publish. Signing out clears the
browser; a session otherwise lasts 12 hours. To cut someone off at once, remove the address and restart. To end all
sessions, change `HCI_ADMIN_SESSION_KEY`.

## Public access
The blog speaks plain HTTP. Put HTTPS in front of it: your reverse proxy, or a Cloudflare Tunnel pointing
`blog.dhawalhost.com` at `http://<host>:8080` (no ports opened on your router).

## Email
Set `HCI_SMTP_HOST`, `HCI_SMTP_PORT`, `HCI_SMTP_USERNAME`, `HCI_SMTP_PASSWORD` and `HCI_MAIL_FROM` in `.env` and restart.
Sign-up and [newsletters](../../docs/GUIDE.md#newsletters) then appear on the blog and in the editor.

## Files
Sound, video and downloads are kept in the database, up to 25 MB each. For larger ones, set `HCI_FILES_ENDPOINT`,
`HCI_FILES_BUCKET`, `HCI_FILES_KEY_ID`, `HCI_FILES_SECRET_KEY` and, unless you use Cloudflare R2, `HCI_FILES_REGION` in
`.env` and restart. See [Files](../README.md#files).

## Publishing
The editor is the easy way. The API listens on `127.0.0.1:8081` of the host. From another computer:

```bash
ssh -L 8081:127.0.0.1:8081 user@host
```
Use `Authorization: Bearer <HCI_API_TOKEN>`; see `api/openapi.yaml`. `GET /v1/destinations` gives the blog
destination id.

## Publishing to DEV.to, WordPress, Ghost and Hashnode

Set `HCI_SECRETS_KEY` in `.env` (`openssl rand -hex 32`) and restart. Then open
the editor, go to Connections and paste the key of the place, such as your DEV API key. It is checked with that place,
stored encrypted and never shown again. If you change or lose `HCI_SECRETS_KEY`,
paste the key again. DEV can only load your pictures if the blog is on a public
https address.

## Backup and restore
Everything, images included, is in the database. From the repository root, with the stack running:

```bash
docker compose -f deploy/compose/docker-compose.yml exec -T db pg_dump -U postgres -Fc hci > hci-$(date +%F).dump
```

The file holds subscriber addresses: keep it private and out of Git, and copy it off this machine. Keep your
`.env` too, separately: without `HCI_SECRETS_KEY` the stored provider keys cannot be read.

To restore onto a **new, empty** database (a new machine, or after removing the `hci-db` volume), in this order:

```bash
docker compose -f deploy/compose/docker-compose.yml up -d db
```
```bash
docker compose -f deploy/compose/docker-compose.yml exec -T db psql -U postgres -d hci -c 'create role hci_runtime nologin' -c 'create role hci_blog nologin'
```
```bash
docker compose -f deploy/compose/docker-compose.yml exec -T db pg_restore -U postgres -d hci --exit-on-error < YOUR.dump
```
```bash
docker compose -f deploy/compose/docker-compose.yml up -d
```

For the editor, add `--profile admin` to the last command. These steps do not cover an external database.
