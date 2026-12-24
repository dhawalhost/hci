const { expect } = require('@playwright/test');

const editor = 'http://127.0.0.1:8192';

// watch collects what a reader never sees but should never happen: script errors,
// blocked content (the pages have a strict security policy) and failed requests.
function watch(page) {
  const problems = [];
  page.on('console', (m) => m.type() === 'error' && problems.push(m.text()));
  page.on('pageerror', (e) => problems.push(e.message));
  page.on('response', (r) => r.status() >= 500 && problems.push(`${r.status()} ${r.url()}`));
  return problems;
}

// settle waits for fonts and pictures, so a screenshot is not of a half-drawn page.
async function settle(page) {
  await page.evaluate(async () => {
    for (const img of document.images) img.loading = 'eager';
    await Promise.all([...document.images].map((i) => i.decode().catch(() => {})));
    await document.fonts.ready;
  });
  // Browsers do not draw a frame that is off the screen, so make the screen as tall as the page.
  if (await page.locator('iframe:visible').count()) {
    const height = await page.evaluate(() => document.documentElement.scrollHeight);
    await page.setViewportSize({ width: page.viewportSize().width, height });
    for (const frame of await page.locator('iframe:visible').all()) await frame.contentFrame().getByText('unsubscribe').waitFor();
  }
}

async function noSidewaysScroll(page) {
  const [scroll, width] = await page.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.clientWidth]);
  expect(scroll, `${page.url()} scrolls sideways`).toBeLessThanOrEqual(width);
}

async function signIn(page) {
  await page.goto(editor + '/login'); // the stand-in provider signs the owner straight in
  await expect(page.getByRole('link', { name: 'Write', exact: true })).toBeVisible();
}

module.exports = { editor, watch, settle, noSidewaysScroll, signIn };
