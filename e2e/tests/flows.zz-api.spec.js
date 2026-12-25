// Developers: a key, the API with the client the blog serves, and a webhook.
const http = require('http');
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

test('let a program in, and tell one what happened', async ({ page, baseURL }, info) => {
  test.setTimeout(90000);
  const problems = watch(page);
  const look = async (name) => {
    for (const [size, viewport] of Object.entries({ phone: { width: 390, height: 844 }, wide: { width: 1280, height: 800 } })) {
      await page.setViewportSize(viewport);
      await settle(page);
      await noSidewaysScroll(page);
      await page.screenshot({ path: info.outputPath(`${name}-${size}.png`), fullPage: true });
    }
  };
  // The client as anybody would get it, loaded the way Node loads any module.
  const source = await (await page.request.get(`${baseURL}/api/client.js`)).text();
  const { Blog, Editor, ApiError, verifyWebhook } = await import('data:text/javascript,' + encodeURIComponent(source));

  await signIn(page);
  await page.getByText('More').click();
  await page.getByRole('link', { name: 'Developers', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Developers', level: 1 })).toBeVisible();
  await look('developers-empty');

  const keys = page.locator('form[action="/developers/keys"]');
  await keys.getByLabel('Name').fill('Release script');
  await keys.getByLabel('Save drafts and ask to publish them').check();
  await keys.getByLabel('Publish posts and take them down').check();
  await keys.getByRole('button', { name: 'Make the key' }).click();
  const key = (await page.locator('[data-secret]').innerText()).trim();
  expect(key).toMatch(/^hci_/);
  await look('developers-key');

  // A webhook to a program of ours, tested as it is added.
  const heard = [];
  const receiver = http.createServer((req, res) => {
    let body = '';
    req.on('data', (d) => (body += d));
    req.on('end', () => { heard.push({ headers: req.headers, body }); res.end('ok'); });
  });
  await new Promise((done) => receiver.listen(0, '127.0.0.1', done));
  try {
    const hooks = page.locator('form[action="/developers/webhooks"]');
    await hooks.getByLabel('Name').fill('Our program');
    await hooks.getByLabel('Address to send to').fill(`http://127.0.0.1:${receiver.address().port}/hook`);
    await hooks.getByRole('button', { name: 'Test it and add it' }).click();
    await expect(page.getByRole('heading', { name: "The webhook's signing secret" })).toBeVisible();
    const secret = (await page.locator('[data-secret]').innerText()).trim();
    expect(heard).toHaveLength(1);
    await look('developers-webhook');

    const desk = new Editor(editor, key);
    expect((await desk.me()).permissions).toEqual(['read', 'write', 'publish']);
    const { post } = await desk.createPost({ title: 'Sent by a script', markdown: 'Written *by a program*.', tags: ['scripts'] });
    const refused = await desk.subscribers().catch((e) => e);
    expect(refused).toBeInstanceOf(ApiError);
    expect(refused.status).toBe(403);
    await desk.publish(post.id);

    const blog = new Blog(baseURL);
    await expect(async () => expect((await blog.post('sent-by-a-script')).html).toContain('<em>by a program</em>')).toPass({ timeout: 20000 });
    const found = [];
    for await (const p of blog.all({ topic: 'scripts' })) found.push(p.title);
    expect(found).toEqual(['Sent by a script']);

    // The message is signed, and a changed one is not believed.
    await expect.poll(() => heard.length, { timeout: 20000 }).toBe(2);
    const { headers, body } = heard[1];
    expect(JSON.parse(body).type).toBe('publication.published');
    expect(await verifyWebhook(secret, headers, body)).toBe(true);
    expect(await verifyWebhook(secret, headers, body + ' ')).toBe(false);
    expect(await verifyWebhook('other', headers, body)).toBe(false);

    await page.goto(editor + '/developers');
    await page.getByRole('link', { name: 'Our program' }).click();
    await expect(page.getByText('1 delivered')).toBeVisible();
    await look('webhook');
    await page.getByLabel(/Remove this webhook/).check();
    await page.getByRole('button', { name: 'Remove' }).click();
    await page.goto(editor + '/developers');
    await page.getByRole('button', { name: 'Stop this key' }).click();
    await expect(page.getByText('The key no longer works.')).toBeVisible();
    expect((await desk.me().catch((e) => e)).status).toBe(401);
  } finally {
    receiver.close();
  }
  expect(problems).toEqual([]);
});
