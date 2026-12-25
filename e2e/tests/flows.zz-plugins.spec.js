// Installs a plugin the way the owner does, then publishes a post through it.
// Runs last: it adds a destination that the other flows should not see.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn } = require('./helpers');

const plugin = 'http://127.0.0.1:8190';

test('install a plugin, approve it, add its destination and publish through it', async ({ page, request }) => {
  const problems = watch(page);
  await signIn(page);
  await page.getByText('More').click();
  await page.getByRole('link', { name: 'Plugins', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Plugins', exact: true })).toBeVisible();

  // The page says how plugins work and offers the ones that ship with HCI.
  await expect(page.getByRole('heading', { name: 'How it works' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Chat notice' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'add a webhook' })).toBeVisible();

  // A bundled plugin tests its address first and adds nothing when it is refused.
  await page.getByText('Add Chat notice').click();
  await page.locator('form[action="/plugins-bundled/chat-notice"] input[name="url"]').fill(plugin + '/nowhere');
  await page.locator('form[action="/plugins-bundled/chat-notice"] button').click();
  await expect(page.getByText('test did not go through')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Chat notice' })).toBeVisible();

  // An address that is not a plugin explains itself.
  await page.getByLabel('Address', { exact: true }).fill('https://127.0.0.1:1/');
  await page.getByRole('button', { name: /Read it and add it/ }).click();
  await expect(page.getByText('could not be read from that address')).toBeVisible();

  await page.getByLabel('Address', { exact: true }).fill(plugin);
  await page.getByRole('button', { name: /Read it and add it/ }).click();
  await expect(page.getByText('Waiting for your approval')).toBeVisible();
  const secret = (await page.locator('[data-secret]').innerText()).trim();
  expect(secret).toMatch(/^[0-9a-f]{64}$/);
  await request.post(plugin + '/_secret', { data: secret }); // the plugin learns the secret, as its author would configure it

  // Nothing is on until the owner approves, and the secret is never shown again.
  await page.getByRole('link', { name: 'All plugins' }).click();
  await page.getByRole('link', { name: 'stubpages' }).click();
  await expect(page.locator('[data-secret]')).toHaveCount(0);
  await page.getByRole('button', { name: 'Approve and turn on' }).click();
  await expect(page.getByText('Approved')).toBeVisible();
  await page.getByLabel('Account or site').fill('docs-site');
  await page.getByRole('button', { name: 'Add destination' }).click();
  await expect(page.getByText('Added.')).toBeVisible();

  // Write a post and publish it through the plugin only.
  await page.getByRole('link', { name: 'Write', exact: true }).click();
  await page.getByRole('textbox', { name: 'Title', exact: true }).fill('Published through a plugin');
  await page.getByRole('textbox', { name: 'Text' }).click();
  await page.keyboard.type('Sent to a destination that HCI does not ship with.');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Publishing' })).toBeVisible();
  const pluginBox = page.locator('.target input[name="destination"]').last();
  for (const box of await page.locator('.target input[name="destination"]').all()) await box.uncheck();
  await pluginBox.check();
  await page.getByRole('button', { name: 'Publish', exact: true }).click();
  await expect(async () => {
    await page.reload();
    await expect(page.locator('.target .state').last()).toHaveText('published', { timeout: 500 });
  }).toPass({ timeout: 20000 });
  // The refused address above is answered with a 422 on purpose.
  expect(problems.filter((p) => !p.includes('422'))).toEqual([]);
});
