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
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))); // the snow follows a new size in the next frame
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
    // How high the snow lies on something, in pixels, near its middle or at a share of its width.
    const crust = (selector, share = 0.5) => page.locator(selector).first().evaluate((e, part) => {
      const c = e.querySelector('.effect-pile');
      if (!c) return -1;
      const scale = c.width / c.offsetWidth, x = Math.round((e.getBoundingClientRect().left - c.getBoundingClientRect().left + e.offsetWidth * part) * scale);
      const column = c.getContext('2d').getImageData(x, 0, 1, c.height).data;
      return column.filter((_, i) => i % 4 === 3 && column[i] > 128).length / scale;
    }, share);
    // Time goes by faster for the snow than for the test.
    const later = (seconds) => page.evaluate((s) => {
      if (!window.later) {
        const next = window.requestAnimationFrame.bind(window);
        window.later = 0;
        window.requestAnimationFrame = (f) => next((t) => f(t + window.later));
      }
      window.later += s * 1000;
    }, seconds);
    const drawn = () => page.locator('.effect canvas').evaluate((c) => c.toDataURL().length + c.toDataURL().slice(-400));
    // It falls.
    await expect(page.locator('.effect canvas')).toBeAttached();
    const before = await drawn();
    await expect.poll(drawn).not.toBe(before);
    // It settles, higher as time goes by.
    const button = '.signup button, .field-row button';
    await page.locator(button).first().scrollIntoViewIfNeeded();
    await expect.poll(() => crust(button)).toBeGreaterThan(1);
    const early = await crust(button);
    await later(0);
    await page.waitForTimeout(100);
    await later(90);
    await expect.poll(() => crust(button)).toBeGreaterThan(early + 3);
    await look('blog-settled');
    // The pointer ploughs it off, and what was not touched stays.
    await page.locator(button).first().scrollIntoViewIfNeeded();
    const box = await page.locator(button).first().boundingBox();
    const high = await crust(button, 0.8);
    await page.mouse.move(box.x + 4, box.y - 40);
    await page.mouse.move(box.x + 4, box.y - 3);
    for (let x = 4; x < box.width * 0.45; x += 5) { await page.mouse.move(box.x + x, box.y - 3); await page.waitForTimeout(16); }
    await expect.poll(() => crust(button, 0.25)).toBeLessThan(4);
    expect(await crust(button, 0.8)).toBeGreaterThan(high - 1);
    await page.mouse.move(box.x + box.width * 0.45, box.y - 90);
    await page.screenshot({ path: info.outputPath('blog-ploughed.png'), animations: 'allow' });
    // It rolled a ball, which can be picked up and thrown. Clicks elsewhere are left alone.
    const cursor = () => page.evaluate(() => document.documentElement.style.cursor);
    const find = async () => {
      for (let y = box.y - 44; y < box.y; y += 4) for (let x = box.x + box.width * 0.4; x < box.x + box.width; x += 4) {
        await page.mouse.move(x, y);
        await page.waitForTimeout(20);
        if (await cursor() === 'grab') return true;
      }
      return false;
    };
    expect(await find()).toBe(true);
    await page.mouse.down();
    await expect.poll(cursor).toBe('grabbing');
    await expect(page.locator('.effect-bits')).toBeAttached();
    await page.mouse.move(box.x + 200, box.y - 200, { steps: 5 });
    await page.mouse.up();
    await expect.poll(cursor).toBe('');
    await expect(page.locator('.effect-bits')).toHaveCount(0); // it came down and is gone
    // The gap fills again.
    await later(90);
    await expect.poll(() => crust(button, 0.25)).toBeGreaterThan(6);
    // Links and buttons work under it.
    expect(await page.locator('.effect-pile').first().evaluate((e) => getComputedStyle(e).pointerEvents)).toBe('none');
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await expect(page.locator('.effect-pile')).toHaveCount(0);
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
