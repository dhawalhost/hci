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
