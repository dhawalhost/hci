// Snow: chosen by the owner, turned off by a reader, never in the way.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

test('let it snow', async ({ page, baseURL }, info) => {
  const problems = watch(page);
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  const look = async (name) => {
    for (const [size, viewport] of Object.entries({ phone: { width: 390, height: 844 }, wide: { width: 1280, height: 800 } })) {
      await page.setViewportSize(viewport);
      await settle(page);
      await noSidewaysScroll(page);
      await page.screenshot({ path: info.outputPath(`${name}-${size}.png`), animations: 'allow' });
    }
  };
  await signIn(page);
  await page.goto(editor + '/appearance');
  await page.locator('select[name=effect]').selectOption('snow');
  await page.locator('select[name=when]').selectOption('always');
  await page.getByRole('button', { name: 'Save effect' }).click();
  await expect(page.getByRole('status')).toContainText('Saved');
  try {
    await expect(page.locator('.effect')).toBeAttached();
    await look('editor-snow');
    await page.locator('#effects').scrollIntoViewIfNeeded();
    await look('editor-switch');
    await page.goto(baseURL + '/?snow=1');
    await look('blog-snow');
    // It falls, and links stay clickable through it.
    const at = () => page.locator('.effect i').first().evaluate((e) => getComputedStyle(e).translate);
    const before = await at();
    await expect.poll(at).not.toBe(before);
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await expect(page.locator('.effect')).toBeHidden();
    await page.emulateMedia({ reducedMotion: 'no-preference', colorScheme: 'dark' });
    await look('blog-snow-dark');
    await page.getByRole('button', { name: 'Colours and text size' }).click();
    await look('blog-switch');
    await page.getByRole('button', { name: 'Off' }).click();
    await expect(page.locator('.effect')).toHaveCount(0);
  } finally {
    await page.goto(editor + '/appearance');
    await page.locator('select[name=effect]').selectOption('');
    await page.getByRole('button', { name: 'Save effect' }).click();
    await expect(page.getByRole('status')).toContainText('Saved');
  }
  expect(problems).toEqual([]);
});
