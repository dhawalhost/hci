// A small client for a blog that runs on HCI. No dependencies. It works in
// browsers, Node 18 and later, Deno, Bun and Cloudflare Workers.
//
//   import { Blog } from "https://your-blog.example/api/client.js";
//   const { posts } = await new Blog("https://your-blog.example").posts({ topic: "go" });
//
// Reading published posts needs no key. Editor does, so keep it on a server:
// a key in a web page is a key anybody can take.

/** What went wrong, with the status and code the server gave. */
export class ApiError extends Error {
  constructor(status, code, message) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

async function call(base, method, path, { query, body, key, once } = {}) {
  const url = new URL(base.replace(/\/+$/, "") + "/api/v1" + path);
  for (const [name, value] of Object.entries(query ?? {})) {
    if (value !== undefined && value !== null && value !== "") url.searchParams.set(name, value);
  }
  const headers = { Accept: "application/json" };
  if (key) headers.Authorization = "Bearer " + key;
  if (once) headers["Idempotency-Key"] = once;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(url, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  if (res.status === 204) return null;
  const answer = await res.json().catch(() => ({}));
  if (!res.ok) {
    const e = answer.error;
    throw new ApiError(res.status, e?.code ?? "", (typeof e === "string" ? e : e?.message) ?? "The server answered " + res.status + ".");
  }
  return answer;
}

const at = (kind, id) => "/" + kind + "/" + encodeURIComponent(id);

/** Published posts and pages, for anybody. */
export class Blog {
  constructor(address) {
    this.address = address;
  }
  /** { limit, page, topic, author, q, include: "html" } → { posts, total, page, next_page } */
  posts(query) {
    return call(this.address, "GET", "/posts", { query });
  }
  /** Every post, page after page: for await (const post of blog.all()) … */
  async *all(query) {
    for (let page = 1; page; ) {
      const got = await this.posts({ limit: 100, ...query, page });
      yield* got.posts;
      page = got.next_page;
    }
  }
  async post(slug) {
    return (await call(this.address, "GET", at("posts", slug))).post;
  }
  async pages() {
    return (await call(this.address, "GET", "/pages")).pages;
  }
  async page(slug) {
    return (await call(this.address, "GET", at("pages", slug))).page;
  }
  async topics() {
    return (await call(this.address, "GET", "/topics")).topics;
  }
  async authors() {
    return (await call(this.address, "GET", "/authors")).authors;
  }
  async site() {
    return (await call(this.address, "GET", "/site")).site;
  }
}

/** The editor, with a key from its Developers page. For servers only. */
export class Editor {
  #key;
  constructor(address, key) {
    this.address = address;
    this.#key = key;
  }
  /** Any address of the API: request("GET", "/destinations") */
  request(method, path, options) {
    return call(this.address, method, path, { ...options, key: this.#key });
  }
  /** Whose key this is and what it may do. */
  me() {
    return this.request("GET", "/me");
  }
  async post(id) {
    return this.request("GET", at("posts", id));
  }
  /** { title, markdown, slug, description, tags, cover, access }. once: a key that makes a repeat harmless. */
  createPost(post, once) {
    return this.request("POST", "/posts", { body: post, once });
  }
  /** changes must have revision_id: the version you read. */
  changePost(id, changes, once) {
    return this.request("PATCH", at("posts", id), { body: changes, once });
  }
  /** { revision_id, destinations }. Left out: the latest version, to your own blog. */
  publish(id, options = {}, once) {
    return this.request("POST", at("posts", id) + "/publish", { body: options, once });
  }
  unpublish(id, options = {}, once) {
    return this.request("POST", at("posts", id) + "/unpublish", { body: options, once });
  }
  subscribers(query) {
    return this.request("GET", "/subscribers", { query });
  }
  /** { email, name, labels, consent }. consent says how the person agreed. */
  addSubscriber(person) {
    return this.request("POST", "/subscribers", { body: person });
  }
  comments(query) {
    return this.request("GET", "/comments", { query });
  }
  settings() {
    return this.request("GET", "/settings");
  }
  /** { name, url, events } → { webhook: { id, secret, … } } */
  addWebhook(hook) {
    return this.request("POST", "/webhooks", { body: hook });
  }
  removeWebhook(id) {
    return this.request("DELETE", at("webhooks", id));
  }
}

/**
 * Says whether a message really came from the blog. body is the text of the
 * request exactly as it arrived; headers is a Headers object or a plain object
 * with names in small letters. Messages older than maxAge seconds are refused,
 * so an old one cannot be sent again.
 */
export async function verifyWebhook(secret, headers, body, maxAge = 300) {
  const read = (name) => (typeof headers.get === "function" ? headers.get(name) : headers[name]) ?? "";
  const time = read("x-webhook-timestamp");
  const given = read("x-webhook-signature");
  if (!/^[0-9a-f]{64}$/.test(given) || !/^\d+$/.test(time) || Math.abs(Date.now() / 1000 - Number(time)) > maxAge) return false;
  const text = new TextEncoder();
  const key = await crypto.subtle.importKey("raw", text.encode(secret), { name: "HMAC", hash: "SHA-256" }, false, ["verify"]);
  const bytes = Uint8Array.from(given.match(/../g), (pair) => parseInt(pair, 16));
  return crypto.subtle.verify("HMAC", key, bytes, text.encode(time + "." + body));
}
