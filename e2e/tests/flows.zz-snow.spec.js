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
    // The pointer sweeps it away where it passes, and nowhere else.
    await page.evaluate(() => document.getAnimations().filter((a) => a.animationName === 'effect-settle').forEach((a) => a.finish()));
    const gap = (selector) => page.locator(selector).first().evaluate((e) => (e.style.getPropertyValue('--swept').match(/[\d.]+px [\d.]+%/g) || []).map((p) => p.split(' ').map(parseFloat)).slice(0, -1)); // the last is the corner below
    const { width, height } = page.viewportSize();
    expect(await gap('body')).toEqual([]);
    await page.mouse.move(width * 0.3, 100);
    await page.mouse.move(width * 0.3, height - 15);
    await page.mouse.move(width * 0.5, height - 15, { steps: 4 });
    await expect.poll(async () => (await gap('body')).find(([x]) => x >= width * 0.4)?.[1]).toBe(100);
    expect((await gap('body')).filter(([x, depth]) => (x < width * 0.3 - 61 || x > width * 0.5 + 61) && depth > 0)).toEqual([]);
    const button = page.locator('.signup button, .field-row button').first();
    await button.scrollIntoViewIfNeeded();
    const box = await button.boundingBox();
    await page.mouse.move(box.x + 10, box.y - 30);
    await page.mouse.move(box.x + 14, box.y - 3, { steps: 5 });
    await expect.poll(async () => (await gap('.signup button, .field-row button')).some(([, depth]) => depth === 100)).toBe(true);
    await page.screenshot({ path: info.outputPath('blog-swept.png'), animations: 'allow' });
    // It comes back.
    await page.evaluate(() => { const now = performance.now.bind(performance); performance.now = () => now() + 60000; });
    await expect.poll(() => gap('body')).toEqual([]);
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
