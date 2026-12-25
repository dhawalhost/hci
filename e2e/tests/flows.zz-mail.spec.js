const { test, expect } = require('@playwright/test');
const { editor, watch, noSidewaysScroll, signIn } = require('./helpers');

const aside = 'http://127.0.0.1:8191';

test('see that emails fail and why, then send them again', async ({ page, request }) => {
  const problems = watch(page);
  const letters = async () => ((await (await request.get(aside + '/')).json()) || []).filter((m) => m.To === 'late@example.com');
  await signIn(page);
  try {
    await request.post(aside + '/mail/refuse');
    await page.goto('/subscribe');
    await page.getByLabel(/email/i).first().fill('late@example.com');
    await page.getByRole('button', { name: /subscribe/i }).first().click();

    const trouble = page.getByRole('region', { name: 'Emails are not going out' });
    await expect(async () => {
      await page.goto(editor + '/subscribers');
      await expect(trouble).toContainText('1 person signed up', { timeout: 500 });
    }).toPass();
    await expect(trouble).toContainText('refused the key or password');
    await expect(trouble).toContainText('535 Authentication credentials invalid');
    for (const [name, width] of [['wide', 1280], ['phone', 390]]) {
      await page.setViewportSize({ width, height: 844 });
      await noSidewaysScroll(page);
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/mail-${name}.png` });
    }
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto(editor + '/');
    if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/mail-home.png` });
    await page.getByRole('list', { name: 'Waiting on you' }).getByRole('link', { name: 'Emails' }).click();
  } finally {
    await request.post(aside + '/mail/work');
  }
  await page.getByRole('button', { name: 'Send it again' }).click();
  await expect(page.getByRole('status')).toContainText('Sending 1 again');
  await expect.poll(async () => (await letters()).length).toBe(1);
  await page.goto(editor + '/subscribers');
  await expect(page.getByRole('region', { name: /emails/i })).toHaveCount(0);
  expect(problems).toEqual([]);
});
