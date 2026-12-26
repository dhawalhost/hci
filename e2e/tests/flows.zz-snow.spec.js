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
    // It settles: on a button, and along the bottom of the window, higher as time goes by. Neither catches a click.
    const pile = (selector, pseudo) => page.locator(selector).first().evaluate((e, p) => {
      const lies = e.getAnimations({ subtree: true }).find((a) => a.animationName === 'effect-settle' && a.effect.target === e && a.effect.pseudoElement === p);
      const high = (s) => { lies.currentTime = s * 1000; return new DOMMatrix(getComputedStyle(e, p).transform).d; };
      return [high(0), high(10), high(1000), getComputedStyle(e, p).pointerEvents];
    }, pseudo);
    await page.evaluate(() => document.getAnimations().filter((a) => a.animationName === 'effect-settle').forEach((a) => { a.currentTime = 9000; }));
    await page.locator('.signup button, .field-row button').first().scrollIntoViewIfNeeded();
    await look('blog-settling');
    for (const [selector, pseudo] of [['.signup button, .field-row button', '::before'], ['body', '::after']]) {
      const [start, soon, later, clicks] = await pile(selector, pseudo);
      expect([start, later, clicks]).toEqual([0, 1, 'none']);
      expect(soon).toBeGreaterThan(0.2);
      expect(soon).toBeLessThan(0.7);
    }
    await look('blog-settled');
    await page.emulateMedia({ reducedMotion: 'reduce' });
    expect(await page.evaluate(() => getComputedStyle(document.body, '::after').content)).toBe('none');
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
