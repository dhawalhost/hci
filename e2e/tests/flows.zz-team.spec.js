// The team: an invitation, a contributor who asks, an editor's yes, a byline, the log. It publishes, so it runs last.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

const aside = 'http://127.0.0.1:8191';
const phone = { width: 390, height: 844 };
const wide = { width: 1280, height: 800 };

test('invite somebody, let them write and ask, publish it under their name', async ({ page, browser, request }, info) => {
  test.setTimeout(90000);
  const problems = watch(page);
  // look keeps a picture of a page at both widths, for a person to judge, and checks what a machine can.
  const look = async (p, name) => {
    for (const [size, viewport] of Object.entries({ wide, phone })) {
      await p.setViewportSize(viewport);
      await settle(p);
      await noSidewaysScroll(p);
      await p.screenshot({ path: info.outputPath(`${name}-${size}.png`), fullPage: true });
    }
    await p.setViewportSize(wide);
  };

  await signIn(page);
  await page.getByText('More', { exact: false }).first().click();
  await page.getByRole('link', { name: 'Team', exact: true }).click();
  await page.getByLabel('Name', { exact: true }).fill('Ada Lovelace');
  await page.getByLabel('Email they sign in with').fill('ada@example.com');
  await page.getByRole('radio', { name: /^contributor/ }).check();
  await page.getByRole('button', { name: 'Add' }).click();
  await expect(page.getByRole('link', { name: 'Ada Lovelace' })).toBeVisible();
  await look(page, 'team');
  await expect.poll(async () => (await (await request.get(aside)).json() || []).some((m) => m.To === 'ada@example.com')).toBe(true);

  await request.post(`${aside}/as?email=ada@example.com`);
  const hers = await (await browser.newContext({ viewport: wide, reducedMotion: 'reduce' })).newPage();
  const herProblems = watch(hers);
  await signIn(hers);
  await request.post(`${aside}/as`);
  await expect(hers.getByRole('link', { name: 'Subscribers' })).toHaveCount(0);
  await look(hers, 'home');

  await hers.goto(editor + '/me');
  await hers.getByLabel('About you').fill('Writes about engines that do more than count.');
  await hers.getByLabel('Website').fill('https://ada.example.com');
  await hers.locator('input[name=picture]').setInputFiles({ name: 'me.png', mimeType: 'image/png',
    buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAAFElEQVR4nGP8z8Dwn4GBgYkBCgAAHhIDAZ9xvU4AAAAASUVORK5CYII=', 'base64') });
  await hers.getByRole('button', { name: 'Save' }).first().click();
  await expect(hers.getByText('Saved.')).toBeVisible();
  await look(hers, 'profile');

  await hers.goto(editor + '/new');
  await hers.getByRole('textbox', { name: 'Title', exact: true }).fill('Notes on the engine');
  await hers.getByRole('textbox', { name: 'Text' }).click();
  await hers.keyboard.type('It weaves algebraic patterns.');
  await hers.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(hers).toHaveURL(/\/posts\/[0-9A-Z]{26}/);
  const post = new URL(hers.url()).pathname;
  await hers.getByLabel('Note for the editor').fill('Please check the dates.');
  // The plugin flow may have connected another place before this.
  for (const place of await hers.locator('#ask input[name=destination]').all()) await place.uncheck();
  await hers.locator('#ask').getByLabel('Blog', { exact: true }).check();
  await look(hers, 'contributor');
  await hers.getByRole('button', { name: 'Ask to publish' }).click();
  await expect(hers.getByText('waiting for an editor')).toBeVisible();

  // Both have it open: each is told of the other.
  await page.goto(editor + post);
  await expect(page.locator('#others')).toHaveText('Ada Lovelace has this post open too.');
  await expect(page.getByRole('group').filter({ hasText: 'Written by' }).getByLabel('Ada Lovelace')).toBeChecked();
  await look(page, 'editor');

  await page.goto(editor + '/approvals');
  await page.getByRole('link', { name: 'Notes on the engine' }).click();
  await expect(page.getByText('Note from Ada Lovelace')).toBeVisible();
  await look(page, 'approval');
  await page.getByRole('button', { name: /Approve/ }).click();
  await expect.poll(async () => (await request.get('/posts/notes-on-the-engine')).status()).toBe(200);

  const reader = await (await browser.newContext({ viewport: wide, reducedMotion: 'reduce' })).newPage();
  const readerProblems = watch(reader);
  await reader.goto('/posts/notes-on-the-engine');
  await look(reader, 'post');
  await reader.locator('.byline').getByRole('link', { name: 'Ada Lovelace' }).click();
  await expect(reader.getByRole('heading', { level: 1, name: 'Ada Lovelace' })).toBeVisible();
  await expect(reader.getByRole('link', { name: 'Notes on the engine' })).toBeVisible();
  await look(reader, 'author');

  await page.goto(editor + '/log');
  await expect(page.getByRole('listitem').filter({ hasText: 'Ada Lovelace asked to publish Notes on the engine' })).toBeVisible();
  await look(page, 'log');

  await page.goto(editor + '/team');
  await page.getByRole('link', { name: 'Ada Lovelace' }).click();
  await look(page, 'member');
  await page.getByRole('button', { name: 'Remove from the team' }).click();
  await expect(page.getByText('No longer here')).toBeVisible();
  await hers.goto(editor + '/');
  await expect(hers.getByRole('link', { name: 'Write', exact: true })).toHaveCount(0);

  expect(problems).toEqual([]);
  expect(herProblems.filter((p) => !p.includes('401') && !p.includes('403'))).toEqual([]);
  expect(readerProblems).toEqual([]);
});
