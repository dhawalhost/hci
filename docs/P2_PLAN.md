# P2 (M7) plan: public owned blog

Date: 2026-12-16. Status: steps 1 to 5 written; see deploy/README.md for the owner's steps. Image build and cluster sync not yet run.

## Decided by the owner
- Domain: `blog.dhawalhost.com` (no DNS record yet; the zone is on Cloudflare).
- Hosting: Kubernetes, packaged with Helm, deployed by Argo CD. This replaces the "no Kubernetes" note in PLAN.md.

## Design
- **Only the blog is public.** A new `cmd/blog` binary serves read-only pages. The API keeps its development-only
  static tokens (ADR 0003), so it gets a ClusterIP service and no Ingress. Publish through `kubectl port-forward`.
- **Least privilege.** The blog logs in with a new database role that can only read `owned_blog_posts`.
- **One blog per deployment.** Workspace and destination ids come from configuration.
- **Routes:** `/`, `/posts/{slug}`, `/topics/{tag}`, `/covers/{slug}.svg`, `/about`, `/feed.xml`, `/sitemap.xml`, `/robots.txt`, `/healthz`. Removed posts answer 410.
- **Rendering:** Markdown inline syntax and tables, using goldmark with raw HTML off and only `http`, `https`,
  `mailto` and relative URLs allowed. This adds one dependency.
- **Drift check.** The owned blog stores a hash of the HTML when it writes a post and compares with that, so a
  renderer upgrade is not mistaken for a remote edit.
- **Images:** external `https` URLs only. Image upload and hosting are not in P2.

## Steps
1. Renderer and drift check, with XSS tests.
2. `cmd/blog` with pages, feed and sitemap; migration for the read-only role.
3. Own design for the site, reviewed by the owner as a local preview before packaging:
   - Home, post, about, 404 and 410 pages with a shared header and footer.
   - Own typography, colours and code highlighting; light and dark themes; readable on phones.
   - Server-rendered HTML with one stylesheet embedded in the binary. No JavaScript framework or third-party fonts
     or trackers.
   - Page metadata for search and link previews (title, description, canonical, Open Graph).
   - Needs from the owner: site title, short about text, and any look to aim for or avoid.
4. Dockerfile (non-root, distroless) for api, worker, blog and migrate.
5. Helm chart in `deploy/helm/hci`: three Deployments, migration Job as an Argo CD Sync hook ordered after the database (a PreSync hook would run before the database exists), Services, Ingress
   for the blog only, NetworkPolicy, secrets referenced by name and never stored in Git. Argo CD Application manifest.
6. Owner: push the repository, build and push the image, create secrets and the DNS record, sync in Argo CD.
7. Monitoring and recovery: alerts when the site is down or publication operations fail, and one tested database
   restore from backup.
8. Publish one article to the blog, then to DEV.to with the blog URL as `canonical_url`.

**Done:** the article is readable at its public URL and appears in the feed.

## Assumed defaults (change any before the chart is written)
| Item | Default |
|---|---|
| Database | PostgreSQL run by CloudNativePG in the cluster, with scheduled backups to object storage |
| Ingress and TLS | ingress-nginx and cert-manager (Let's Encrypt) |
| Git and images | GitHub repository, GitHub Actions building to GHCR |
| Secrets | Kubernetes Secrets created by hand; External Secrets or Sealed Secrets if the cluster has one |

The repository has no remote yet, and Argo CD needs one.
