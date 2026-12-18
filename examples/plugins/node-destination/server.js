// A destination plugin in plain Node, with no packages: it keeps published
// posts in memory and lets HCI publish to it. Replace the `pages` map with
// calls to your own service and keep the rules in the comments.
//
//   HCI_PLUGIN_SECRET=<the secret HCI showed> PORT=8301 node server.js
//   HCI_PLUGIN_SECRET=<the secret> hci plugin test --local http://127.0.0.1:8301
'use strict';
const http = require('node:http');
const crypto = require('node:crypto');

const secret = process.env.HCI_PLUGIN_SECRET;
if (!secret) {
  console.error('set HCI_PLUGIN_SECRET to the signing secret HCI showed when you installed the plugin');
  process.exit(1);
}
const TOLERANCE_SECONDS = 300; // refuse older requests: a copied request cannot be played back

const manifest = {
  schema: 1,
  name: 'memory-pages',
  version: '1.0.0',
  description: 'Keeps published posts in memory. A starting point for a real destination.',
  provides: ['destination'],
  scopes: ['read'],
  destination: { kind: 'memory_pages', config_fields: [{ name: 'site', label: 'Site name' }] },
};

// pages: remote id -> page. byRef: HCI's operation_ref -> remote id.
// A real plugin stores the operation_ref next to each article (a tag, a custom
// field, a column) so `find` can answer after a lost reply.
const pages = new Map();
const byRef = new Map();
let counter = 0;

const token = (p) => `v${p.version}`;
const wire = (p) => ({ remote_id: p.id, url: p.url, version_token: token(p), content_hash: p.hash, slug: p.slug, draft: p.draft });

// HCI signs hex(HMAC-SHA256(secret, timestamp + "." + body)).
function verified(req, body) {
  const ts = req.headers['x-webhook-timestamp'];
  const got = req.headers['x-webhook-signature'];
  if (!/^\d+$/.test(ts || '') || !got) return false;
  if (Math.abs(Date.now() / 1000 - Number(ts)) > TOLERANCE_SECONDS) return false;
  const want = crypto.createHmac('sha256', secret).update(`${ts}.`).update(body).digest('hex');
  const a = Buffer.from(want), b = Buffer.from(got);
  return a.length === b.length && crypto.timingSafeEqual(a, b);
}

function send(res, status, value) {
  res.writeHead(status, { 'Content-Type': 'application/json' });
  res.end(value === undefined ? '' : JSON.stringify(value));
}

// The class tells HCI what to do next: retryable, ambiguous, terminal, auth,
// unsupported, not_found, remote_changed or rate_limited. Leave it out and the
// HTTP status decides (404 not_found, 409 remote_changed, 5xx ambiguous...).
const refuse = (res, status, code, message) => send(res, status, { error: { code, message } });

const handlers = {
  capabilities: () => [200, { update: true, delete: true, idempotency_reference: true, optimistic_concurrency: true,
    unsupported_blocks: 'omitted', draft: true, canonical_url: false }],

  // What `get` will report after this request is delivered. HCI compares it to
  // what it reads back to decide whether the post is the version it sent.
  fingerprint: (q) => [200, { content_hash: q.content_hash }],

  create(q) {
    // The same operation_ref must never make two posts: HCI may retry a create
    // whose reply was lost.
    const seen = q.operation_ref && byRef.get(q.operation_ref);
    if (seen && pages.has(seen)) return [200, wire(pages.get(seen))];
    const id = `page-${++counter}`;
    const p = { id, slug: q.slug, title: q.title, hash: q.content_hash, version: 1, draft: !!q.draft, ref: q.operation_ref,
      url: `https://pages.example/${q.slug}` };
    pages.set(id, p);
    if (q.operation_ref) byRef.set(q.operation_ref, id);
    return [201, wire(p)];
  },

  update(q) {
    const p = pages.get(q.remote_id);
    if (!p) return [404, { error: { code: 'not_found', message: 'no such page' } }];
    // Someone edited the page since HCI last saw it: refuse instead of overwriting.
    if (q.expected_version_token && q.expected_version_token !== token(p)) {
      return [409, { error: { code: 'changed', message: 'the page changed since the version you hold' } }];
    }
    Object.assign(p, { title: q.title, hash: q.content_hash, draft: !!q.draft, version: p.version + 1 });
    return [200, wire(p)];
  },

  delete(q) {
    if (!pages.delete(q.remote_id)) return [404, { error: { code: 'not_found', message: 'no such page' } }];
    return [204];
  },

  // A draft is not public, so `get` answers 404 for it and `get_draft` finds it.
  get(q) {
    const p = pages.get(q.remote_id);
    return p && !p.draft ? [200, wire(p)] : [404, { error: { code: 'not_found', message: 'no such page' } }];
  },
  get_draft(q) {
    const p = pages.get(q.remote_id);
    return p ? [200, wire(p)] : [404, { error: { code: 'not_found', message: 'no such page' } }];
  },

  // After a lost reply HCI asks what an earlier attempt wrote.
  find(q) {
    const p = pages.get(byRef.get(q.reference));
    return [200, p ? { found: true, remote: wire(p) } : { found: false }];
  },
};

const server = http.createServer((req, res) => {
  if (req.method === 'GET' && req.url === '/.well-known/hci-plugin.json') return send(res, 200, manifest);
  const chunks = [];
  let size = 0;
  req.on('data', (c) => { size += c.length; if (size <= 4 << 20) chunks.push(c); });
  req.on('end', () => {
    const body = Buffer.concat(chunks);
    if (req.method !== 'POST' || !verified(req, body)) return refuse(res, 401, 'bad_signature', 'the signature does not verify');
    const method = req.url.startsWith('/hci/destination/') ? req.url.slice('/hci/destination/'.length) : '';
    const handler = handlers[method];
    if (!handler) return refuse(res, 501, 'unsupported', 'no such method');
    let q;
    try { q = body.length ? JSON.parse(body) : {}; } catch { return refuse(res, 400, 'bad_request', 'the body is not JSON'); }
    const [status, value] = handler(q);
    send(res, status, value);
  });
});

server.listen(Number(process.env.PORT || 8301), '127.0.0.1');
