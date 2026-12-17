// These change the data, so they run after every screenshot has been taken.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn } = require('./helpers');

test('write, format, publish and read a post', async ({ page }) => {
  const problems = watch(page);
  await signIn(page);
  await page.getByRole('link', { name: 'Write', exact: true }).click();
  await page.getByRole('textbox', { name: 'Title', exact: true }).fill('Written in the browser');
  await page.getByRole('textbox', { name: 'Title', exact: true }).press('Enter'); // one line only
  await expect(page.getByRole('textbox', { name: 'Title', exact: true })).toHaveValue('Written in the browser');
  await page.getByPlaceholder('One line that makes people').fill('From the first key to the public page.');

  const text = page.getByRole('textbox', { name: 'Text' });
  await text.click();
  await page.getByRole('button', { name: 'Heading', exact: true }).click();
  await page.keyboard.type('A heading');
  await page.keyboard.press('Enter');
  await page.keyboard.type('Plain words, then ');
  await page.getByRole('button', { name: 'Bold' }).click();
  await page.keyboard.type('bold ones');
  await page.getByRole('button', { name: 'Save', exact: true }).click();

  await expect(page.getByRole('heading', { name: 'Publishing' })).toBeVisible();
  await page.getByRole('button', { name: 'Preview', exact: true }).click();
  await expect(page.getByRole('region', { name: 'Preview' }).locator('.prose strong')).toHaveText('bold ones');
  await page.getByRole('button', { name: 'Publish', exact: true }).click();
  await expect(async () => {
    await page.reload();
    await expect(page.locator('.target .state')).toHaveText('published', { timeout: 500 });
  }).toPass({ timeout: 20000 });

  await page.goto('/posts/written-in-the-browser');
  await expect(page.getByRole('heading', { level: 1, name: 'Written in the browser' })).toBeVisible();
  await expect(page.getByRole('heading', { level: 2, name: 'A heading' })).toBeVisible();
  await expect(page.locator('.prose strong')).toHaveText('bold ones');
  expect(problems).toEqual([]);
});

test("approve an assistant's draft and read it", async ({ page }) => {
  await signIn(page);
  await page.goto(editor + '/approvals');
  await page.getByRole('link', { name: 'Drafted by an assistant' }).click();
  await page.getByRole('button', { name: 'Approve and publish' }).click();
  await expect(async () => {
    const res = await page.request.get('/posts/assistant-draft');
    expect(res.status()).toBe(200);
  }).toPass({ timeout: 20000 });
});

const inbox = async (request, to) => {
  const all = (await (await request.get('http://127.0.0.1:8191/')).json()) || [];
  return all.filter((m) => m.To === to);
};

test('sign up, confirm, get a post by email, unsubscribe', async ({ page, request }) => {
  const reader = 'new.reader@example.com';
  await page.goto('/search');
  await page.getByRole('searchbox').fill('lease worker');
  await page.getByRole('button', { name: 'Search' }).click();
  await expect(page.getByRole('link', { name: 'Leases, not locks' })).toBeVisible();

  await page.goto('/');
  await page.getByPlaceholder('Your email').fill(reader);
  await page.getByRole('button', { name: 'Subscribe' }).click();
  await expect(page.getByRole('heading', { name: 'Check your inbox' })).toBeVisible();

  await expect.poll(async () => (await inbox(request, reader)).length, { timeout: 10000 }).toBe(1);
  const [confirm] = await inbox(request, reader);
  await page.goto(confirm.Text.match(/http\S+/)[0]);
  await page.getByRole('button', { name: 'Confirm' }).click();
  await expect(page.getByRole('heading', { name: 'You are subscribed' })).toBeVisible();

  await signIn(page);
  await page.getByRole('link', { name: 'Leases, not locks' }).click();
  await page.getByLabel('Email cannot be taken back').check();
  await page.getByRole('button', { name: /^Email \d+ subscriber/ }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Email queued' })).toBeVisible();

  await expect.poll(async () => (await inbox(request, reader)).length, { timeout: 10000 }).toBe(2);
  const [, post] = await inbox(request, reader);
  expect(post.Subject).toBe('Leases, not locks');
  await page.goto(post.Unsubscribe);
  await page.getByRole('button', { name: 'Unsubscribe' }).click();
  await expect(page.getByRole('heading', { name: 'You are unsubscribed' })).toBeVisible();
});
