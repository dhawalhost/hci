// Blocks, the "/" menu, scheduling and site settings, in a real browser.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, noSidewaysScroll } = require('./helpers');

const start = async (page, title) => {
  await signIn(page);
  await page.getByRole('link', { name: 'Write', exact: true }).click();
  await page.getByRole('textbox', { name: 'Title', exact: true }).fill(title);
  const text = page.getByRole('textbox', { name: 'Text' });
  await text.click();
  return text;
};
const add = async (page, word) => {
  await page.keyboard.type('/' + word);
  await expect(page.getByRole('option').first()).toBeVisible();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('listbox')).toBeHidden();
};
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');

test('add blocks from the "/" menu and see them as readers do', async ({ page }, info) => {
  const problems = watch(page);
  await start(page, `Blocks ${info.project.name}`);
  await add(page, 'tip');
  await expect(page.locator('blockquote[data-block=tip]')).toBeVisible();
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.press('Enter');
  await page.keyboard.press('Enter');

  const answers = ['https://example.com/go', 'Go there'];
  const answer = (d) => d.accept(answers.shift());
  page.on('dialog', answer);
  await add(page, 'button');
  await expect(page.locator('p[data-card=Button]')).toHaveText('Go there');
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.press('Enter');
  answers.push('https://www.youtube.com/watch?v=dQw4w9WgXcQ');
  await add(page, 'player');
  await expect(page.locator('p[data-card=Player]')).toBeVisible();
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.press('Enter');

  const files = page.waitForEvent('filechooser');
  await add(page, 'gallery');
  await (await files).setFiles([{ name: 'a.png', mimeType: 'image/png', buffer: png }, { name: 'b.png', mimeType: 'image/png', buffer: png }]);
  await expect(page.locator('.ProseMirror img:not(.ProseMirror-separator)')).toHaveCount(2);
  page.off('dialog', answer);

  // The Markdown behind it is plain and survives a change of mode.
  await page.getByRole('button', { name: 'Markdown', exact: true }).click();
  const source = page.locator('#body');
  await expect(source).toHaveValue(/^> \[!TIP\] Title\n>\n> What helps\./);
  await expect(source).toHaveValue(/\[Go there\]\(https:\/\/example\.com\/go "button"\)/);
  await expect(source).toHaveValue(/"embed"\)/);
  const before = await source.inputValue();
  await page.getByRole('button', { name: 'Rich text', exact: true }).click();
  await page.getByRole('textbox', { name: 'Text' }).press('ControlOrMeta+End');
  await page.keyboard.type(' ');
  await page.keyboard.press('Backspace');
  expect((await source.inputValue()).trim()).toBe(before.trim());
  await page.screenshot({ path: info.outputPath('writing.png'), fullPage: true });

  // Players from other sites are not fetched in a test.
  await page.route(/youtube/, (r) => r.fulfill({ contentType: 'text/html', body: 'player' }));
  await page.keyboard.press('ControlOrMeta+p');
  const preview = page.getByRole('region', { name: 'Preview' });
  await expect(preview.locator('.callout-tip')).toBeVisible();
  await expect(preview.locator('a.button')).toHaveText('Go there');
  await expect(preview.locator('.gallery img')).toHaveCount(2);
  await expect(preview.locator('.embed iframe')).toHaveAttribute('src', /youtube-nocookie\.com\/embed\/dQw4w9WgXcQ/);
  await noSidewaysScroll(page);
  await page.screenshot({ path: info.outputPath('preview.png'), fullPage: true });
  expect(problems).toEqual([]);
});

test('open with a header and show a product', async ({ page, browser, baseURL }, info) => {
  const problems = watch(page);
  await start(page, 'Cards');
  const below = async () => {
    await page.keyboard.press('ControlOrMeta+End');
    await page.keyboard.press('Enter');
    await page.keyboard.press('Enter');
  };
  // A picture with some size, drawn by the page itself.
  const shot = Buffer.from(await page.evaluate(() => {
    const c = Object.assign(document.createElement('canvas'), { width: 1200, height: 800 }), p = c.getContext('2d');
    p.fillStyle = '#f2e6b8'; p.fillRect(0, 0, 1200, 800); p.fillStyle = '#3d7a68'; p.fillRect(300, 200, 600, 400);
    return c.toDataURL('image/png').split(',')[1];
  }), 'base64');
  const picture = async () => {
    const files = page.waitForEvent('filechooser');
    await add(page, 'picture');
    await (await files).setFiles({ name: 'shot.png', mimeType: 'image/png', buffer: shot });
  };

  await add(page, 'header');
  await expect(page.locator('blockquote[data-block=header]')).toBeVisible();
  await page.keyboard.press('ControlOrMeta+End');
  await page.keyboard.press('Enter');
  await picture();
  await expect(page.locator('blockquote[data-block=header] img:not(.ProseMirror-separator)')).toHaveCount(1);
  await page.keyboard.press('ControlOrMeta+End');
  await below();
  await page.keyboard.press('Enter');
  page.once('dialog', (d) => d.accept('https://example.com/lamp'));
  await add(page, 'product');
  await expect(page.locator('blockquote[data-block=product]')).toBeVisible();
  await page.screenshot({ path: info.outputPath('writing.png'), fullPage: true });

  const source = page.locator('#body');
  await page.getByRole('button', { name: 'Markdown', exact: true }).click();
  const typed = await source.inputValue();
  expect(typed).toMatch(/^> \[!HEADER\] Title\n>\n> One line about it\.\n>\n> !\[shot\]\(\/media\/[^)]+\)/);
  expect(typed).toMatch(/> \[!PRODUCT\] Name ★★★★☆\n>\n> What it is like\.\n>\n> \[Get it\]\(https:\/\/example\.com\/lamp "button"\)/);
  const at = typed.match(/\/media\/[^)]+/)[0];
  await source.fill(typed.replace('> What it is like.', `> ![Lamp](${at})\n>\n> What it is like. It stands on a desk and lights a page without lighting the room.`)
    .replace('One line about it.', 'One line about it.\n>\n> [Read on](https://example.com "button")') + '\n\n> [!HEADER] Without a picture\n>\n> Only words.\n\nThe rest.');

  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Publishing' })).toBeVisible();
  await page.getByRole('button', { name: 'Publish', exact: true }).click();
  const blog = await (await browser.newContext({ reducedMotion: 'reduce' })).newPage();
  let n = 0;
  await expect(async () => {
    await blog.goto(`${baseURL}/posts/cards?visit=${++n}`);
    await expect(blog.locator('.prose .opener.pictured h2')).toHaveText('Title', { timeout: 500 });
  }).toPass({ timeout: 20000 });
  await expect(blog.getByRole('img', { name: '4/5' })).toBeVisible();
  for (const [size, width] of [['wide', 1280], ['phone', 390]]) {
    for (const colorScheme of ['light', 'dark']) {
      await blog.setViewportSize({ width, height: 900 });
      await blog.emulateMedia({ colorScheme });
      await noSidewaysScroll(blog);
      await blog.screenshot({ path: info.outputPath(`blog-${size}-${colorScheme}.png`), fullPage: true });
    }
  }
  await blog.context().close();
  expect(problems).toEqual([]);
});

test('escape closes the "/" menu and leaves the text', async ({ page }) => {
  await start(page, 'x');
  await page.keyboard.type('/zzz');
  await expect(page.getByText('Nothing by that name')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('listbox')).toBeHidden();
  await expect(page.getByRole('textbox', { name: 'Text' })).toHaveText('/zzz');
});

test('set a time in the writer\'s own zone, then cancel', async ({ page }, info) => {
  const problems = watch(page);
  await start(page, `Later ${info.project.name}`);
  await page.keyboard.type('Words for another day.');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await page.getByText('Choose a time').click();
  const next = new Date(Date.now() + 3 * 864e5).toISOString().slice(0, 10);
  await page.getByLabel('Day and time').fill(`${next}T09:30`);
  await page.screenshot({ path: info.outputPath('later.png'), fullPage: true });
  await page.getByRole('button', { name: 'Set the time' }).click();
  await expect(page.locator('#later time')).toContainText('9:30');
  await noSidewaysScroll(page);
  await page.goto(editor + '/?show=scheduled');
  await expect(page.getByRole('link', { name: `Later ${info.project.name}` }).first()).toBeVisible();
  await page.getByRole('row').filter({ hasText: `Later ${info.project.name}` }).getByRole('link', { name: 'Blog: Scheduled' }).click();
  await page.screenshot({ path: info.outputPath('board.png'), fullPage: true });
  await page.getByRole('link', { name: 'Change or cancel' }).click();
  await page.getByRole('button', { name: 'Do not send it' }).click();
  await expect(page.getByText('The post will not go out by itself.')).toBeVisible();
  expect(problems).toEqual([]);
});

test('site settings, snippets and transfer pages work on every width', async ({ page }, info) => {
  const problems = watch(page);
  await signIn(page);
  await page.goto(editor + '/snippets');
  await page.getByLabel('Name').fill(`Bye ${info.project.name}`);
  await page.locator('.panel textarea').fill('Thanks for **reading**.');
  await page.locator('.panel').getByRole('button', { name: 'Save' }).click();
  await expect(page.getByRole('heading', { name: `Bye ${info.project.name}` })).toBeVisible();
  await noSidewaysScroll(page);
  await page.goto(editor + '/transfer');
  await noSidewaysScroll(page);
  await page.screenshot({ path: info.outputPath('transfer.png'), fullPage: true });
  await page.goto(editor + '/appearance');
  await noSidewaysScroll(page);
  await page.getByLabel('Text', { exact: true }).fill('A new season of posts');
  await page.getByLabel('Show share links under each post').check();
  await page.screenshot({ path: info.outputPath('settings.png'), fullPage: true });
  await page.locator('form.site').getByRole('button', { name: 'Save' }).click();
  await expect(page.getByText('Saved. The blog changes')).toBeVisible();

  await page.goto('/posts/leases-not-locks');
  await expect(page.getByText('A new season of posts')).toBeVisible();
  await expect(page.getByRole('link', { name: 'LinkedIn' })).toBeVisible();
  await noSidewaysScroll(page);
  await page.screenshot({ path: info.outputPath('blog.png'), fullPage: true });
  await page.goto(editor + '/appearance');
  await page.getByLabel('Text', { exact: true }).fill('');
  await page.getByLabel('Show share links under each post').uncheck();
  await page.locator('form.site').getByRole('button', { name: 'Save' }).click();

  await start(page, 'With a snippet');
  await page.keyboard.type('/bye');
  await expect(page.getByRole('option', { name: `Bye ${info.project.name}` })).toBeVisible();
  await page.getByRole('option', { name: `Bye ${info.project.name}` }).click();
  await expect(page.locator('.ProseMirror strong')).toHaveText('reading');
  expect(problems).toEqual([]);
});

test('delete a post for good, after taking it down', async ({ page }, info) => {
  const problems = watch(page);
  await start(page, `Mistake ${info.project.name}`);
  await page.keyboard.type('Something that should not be here.');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await page.getByRole('button', { name: 'Publish', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Take down' }).first()).toBeVisible();
  const address = new URL(page.url()).pathname;

  await page.getByRole('link', { name: 'Delete this post' }).click();
  await expect(page.getByText('It is still in')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Delete for good' })).toHaveCount(0);
  await page.getByRole('link', { name: 'Go to Publishing' }).click();
  while (await page.getByRole('button', { name: 'Take down' }).count()) {
    await page.getByRole('button', { name: 'Take down' }).first().click();
    await page.waitForLoadState();
  }
  await page.getByRole('link', { name: 'Delete this post' }).click();
  await expect(page.getByText('This cannot be undone.')).toBeVisible();
  await noSidewaysScroll(page);
  await page.screenshot({ path: info.outputPath('delete.png'), fullPage: true });

  await page.getByLabel('I am sure').check();
  // Followers on the social web are told first, which takes the worker a moment.
  await expect(async () => {
    await page.getByLabel('I am sure').check();
    await page.getByRole('button', { name: 'Delete for good' }).click();
    await expect(page.getByText('Deleted for good.')).toBeVisible({ timeout: 1000 });
  }).toPass({ timeout: 20000 });
  problems.length = 0; // a refusal while they are told is an error to the console
  expect((await page.goto(editor + address)).status()).toBe(404);
});
