// AI apps: one signs in through the editor, saves a draft, and is stopped again.
const http = require('http');
const crypto = require('crypto');
const { test, expect } = require('@playwright/test');
const { editor, watch, settle, noSidewaysScroll } = require('./helpers');

test('let an AI app in, and stop it', async ({ page, request }, info) => {
  const problems = watch(page);
  const look = async (name) => {
    for (const [size, viewport] of Object.entries({ phone: { width: 390, height: 844 }, wide: { width: 1280, height: 800 } })) {
      await page.setViewportSize(viewport);
      await settle(page);
      await noSidewaysScroll(page);
      await page.screenshot({ path: info.outputPath(`${name}-${size}.png`), fullPage: true });
    }
  };

  // The app: a program on this computer that waits for its answer.
  let told;
  const app = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname === '/callback') told = url.searchParams;
    res.setHeader('Content-Type', 'text/html');
    res.end('<!doctype html><title>Back</title><h1>Back in the app</h1>');
  });
  await new Promise((done) => app.listen(0, '127.0.0.1', done));
  try {
    const back = `http://127.0.0.1:${app.address().port}/callback`;
    const { client_id } = await (await request.post(`${editor}/oauth/register`, { data: { client_name: 'Claude', redirect_uris: [back] } })).json();
    const verifier = crypto.randomBytes(32).toString('base64url');
    const door = `${editor}/oauth/authorize?` + new URLSearchParams({
      response_type: 'code', client_id, redirect_uri: back, state: 'abc', scope: 'read write', resource: `${editor}/mcp`,
      code_challenge: crypto.createHash('sha256').update(verifier).digest('base64url'), code_challenge_method: 'S256',
    });

    // Signed out, so signing in comes first and leads back to the question.
    await page.goto(door);
    await page.getByRole('link', { name: 'Sign in' }).click();
    await expect(page.getByRole('heading', { name: 'Let Claude in?' })).toBeVisible();
    await look('app-door');
    await page.getByRole('button', { name: 'Allow', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'Back in the app' })).toBeVisible();
    expect(told.get('state')).toBe('abc');
    expect(told.get('iss')).toBe(editor);

    const tokens = await (await request.post(`${editor}/oauth/token`, {
      form: { grant_type: 'authorization_code', client_id, code: told.get('code'), redirect_uri: back, code_verifier: verifier },
    })).json();
    const call = (name, args) => request.post(`${editor}/mcp`, {
      headers: { Authorization: `Bearer ${tokens.access_token}` },
      data: { jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } },
    });
    const { result } = await (await call('create_draft', { title: 'Written in a chat', markdown: 'By an *app*.' })).json();
    await page.goto(JSON.parse(result.content[0].text).open_in_editor);
    await expect(page.locator('.tiptap')).toContainText('By an app.');

    await page.goto(editor);
    await page.getByText('More').click();
    await page.getByRole('link', { name: 'AI apps' }).click();
    await expect(page.locator('[data-address]')).toHaveText(`${editor}/mcp`);
    await look('apps');
    await page.getByRole('button', { name: 'Stop this app' }).click();
    await expect(page.getByText('The app can no longer reach your blog.')).toBeVisible();
    expect((await call('list_posts', {})).status()).toBe(401);
  } finally {
    app.close();
  }
  expect(problems).toEqual([]);
});
