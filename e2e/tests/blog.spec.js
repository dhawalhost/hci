const { test, expect } = require('@playwright/test');
const { watch, settle, noSidewaysScroll } = require('./helpers');

const pages = {
  home: '/',
  post: '/posts/small-services',
  'post-table': '/posts/publishing-twice',
  topic: '/topics/go',
  about: '/about',
  missing: '/no-such-page',
  search: '/search?q=worker',
  subscribe: '/subscribe',
};

for (const [name, path] of Object.entries(pages)) {
  for (const colorScheme of ['light', 'dark']) {
    test(`${name} looks right in ${colorScheme}`, async ({ page }) => {
      const problems = watch(page);
      await page.emulateMedia({ colorScheme });
      await page.goto(path);
      await settle(page);
      await noSidewaysScroll(page);
      await expect(page).toHaveScreenshot(`blog-${name}-${colorScheme}.png`, { fullPage: true });
      // The missing page answers 404, which the browser logs.
      expect(problems.filter((p) => name !== 'missing' || !p.includes('404'))).toEqual([]);
    });
  }
}

test('nothing scrolls sideways on the narrowest phones', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  for (const path of Object.values(pages)) {
    await page.goto(path);
    await noSidewaysScroll(page);
  }
});

test('a post is comfortable to read', async ({ page }) => {
  await page.goto('/posts/small-services');
  const { size, leading, chars } = await page.locator('.prose p').first().evaluate((p) => {
    const s = getComputedStyle(p);
    const size = parseFloat(s.fontSize);
    const canvas = document.createElement('canvas').getContext('2d');
    canvas.font = `${s.fontSize} ${s.fontFamily}`;
    const average = canvas.measureText(p.textContent).width / p.textContent.length;
    return { size, leading: parseFloat(s.lineHeight) / size, chars: p.clientWidth / average };
  });
  expect(size).toBeGreaterThanOrEqual(18);
  expect(leading).toBeGreaterThanOrEqual(1.5);
  expect(chars).toBeLessThanOrEqual(85);
});

test('the title and the text share a left edge', async ({ page }) => {
  await page.goto('/posts/small-services');
  const left = (s) => page.locator(s).first().evaluate((e) => Math.round(e.getBoundingClientRect().left));
  expect(await left('header.post h1')).toBe(await left('.prose p'));
});

test('a reader can move around', async ({ page }, info) => {
  await page.goto('/');
  await page.keyboard.press('Tab');
  await expect(page.getByRole('link', { name: 'Skip to content' })).toBeFocused();

  // The whole row opens the post, not only its title: this clicks away from it.
  await page.locator('.feed li', { hasText: 'Splitting early costs more' }).click({ position: { x: 20, y: 20 } });
  await expect(page).toHaveURL(/\/posts\/small-services$/);

  if (info.project.name === 'desktop') {
    await page.getByRole('navigation', { name: 'In this post' }).getByRole('link', { name: 'When it is worth it' }).click();
    await expect(page.getByRole('heading', { name: 'When it is worth it' })).toBeInViewport();
  }

  await page.locator('.tags').getByRole('link', { name: 'architecture' }).click();
  await expect(page.getByRole('heading', { name: 'Posts about architecture' })).toBeVisible();
  await expect(page.locator('.feed li')).toHaveCount(1);
});

// Each theme is previewed by address, so the owner's choice is left alone.
for (const theme of ['line', 'studio', 'journal', 'notebook', 'dispatch']) {
  test(`the ${theme} theme looks right`, async ({ page }) => {
    const problems = watch(page);
    await page.goto(`/?theme=${theme}`);
    await settle(page);
    await noSidewaysScroll(page);
    await expect(page).toHaveScreenshot(`blog-theme-${theme}.png`, { fullPage: true });
    expect(problems).toEqual([]);
  });
}

test('the archive lists every post', async ({ page }) => {
  await page.goto('/archive');
  await expect(page.locator('ul.plain li')).toHaveCount(6);
  await noSidewaysScroll(page);
});

test('the reading panel looks right and closes by itself', async ({ page }) => {
  await page.goto('/about');
  const panel = page.locator('#look');
  await expect(panel).toBeHidden();
  await page.getByRole('button', { name: 'Colours and text size' }).click();
  await expect(panel).toBeVisible();
  await noSidewaysScroll(page);
  await expect(page).toHaveScreenshot('blog-reading-panel.png');
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
});

test('a reader can choose dark and large', async ({ page }) => {
  await page.goto('/about');
  await page.getByRole('button', { name: 'Colours and text size' }).click();
  await page.getByRole('button', { name: 'Dark', exact: true }).click();
  await page.getByRole('button', { name: 'Colours and text size' }).click();
  await page.getByRole('button', { name: 'Large', exact: true }).click();
  await expect(page).toHaveURL(/\/about$/);
  await expect(page.locator('html')).toHaveAttribute('data-mode', 'dark');
  await expect(page.locator('html')).toHaveAttribute('data-size', 'large');
  await noSidewaysScroll(page);
});
