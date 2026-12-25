// Blocks, the "/" menu, scheduling and site settings, in a real browser.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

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

// through puts Markdown into the rich editor, touches the text and returns what came out.
async function through(page, markdown) {
  const source = page.locator('#body');
  await page.getByRole('button', { name: 'Markdown', exact: true }).click();
  await source.fill(markdown);
  await page.getByRole('button', { name: 'Rich text', exact: true }).click();
  await page.getByRole('textbox', { name: 'Text' }).press('ControlOrMeta+End');
  await page.keyboard.type(' ');
  await page.keyboard.press('Backspace');
  return (await source.inputValue()).trim();
}

test('write a table and footnotes, and publish them', async ({ page }, info) => {
  const problems = watch(page);
  const text = await start(page, `Table and notes ${info.project.name}`);
  const source = page.locator('#body');
  const type = (words) => page.keyboard.type(words);
  const press = (key) => page.keyboard.press(key);
  const tool = (name) => page.getByRole('button', { name, exact: true });

  await expect(tool('Row below')).toBeHidden();
  await type('Go is fast');
  await tool('Footnote').click();
  await type('Mostly.');
  await expect(page.locator('[data-footnote]')).toHaveAttribute('data-number', '1');
  await press('Enter'); // back to the text
  await type(', and small.');
  await expect(source).toHaveValue(/^Go is fast\[\^1\], and small\.\n\n\[\^1\]: Mostly\./);
  await press('Enter');
  await add(page, 'table');
  await expect(tool('Row below')).toBeVisible();
  await expect(tool('Quote')).toBeDisabled();
  for (const word of ['Name', 'Size', 'Note', 'a|b', '12', 'x']) { await type(word); await press('Tab'); }
  await type('c');
  await press('Shift+Tab');
  await press('Shift+Tab');
  await tool('Align the column').click();
  await tool('Align the column').click();
  await tool('Column after').click();
  await tool('Delete the column').click();
  await expect(source).toHaveValue(/\| Name \| {2}\| Note \|\n\| --- \| --- \| --- \|\n\| a\\\|b \| {2}\| x \|\n\| c \| {2}\| {2}\|/);
  await press('ControlOrMeta+z');
  await expect(source).toHaveValue(/\| Name \| Size \| {2}\| Note \|\n\| --- \| --: \| --- \| --- \|/);
  await press('ControlOrMeta+z');
  await expect(source).toHaveValue(/\| Name \| Size \| Note \|\n\| --- \| --: \| --- \|/);

  await page.screenshot({ path: info.outputPath('table-tools.png') });

  // Tab in the last cell makes a row, Enter goes down and out.
  await page.locator('.ProseMirror td').last().click();
  await press('Tab');
  await type('d');
  await expect(page.locator('.ProseMirror tr')).toHaveCount(4);
  await press('Enter');
  await type('After the table.');
  await expect(page.locator('.ProseMirror > table + p')).toHaveText('After the table.');
  await tool('Footnote').click();
  await type('Second, with a [bracket].');
  await expect(source).toHaveValue(/After the table\.\[\^2\]\n\n\[\^1\]: Mostly\.\n\n\[\^2\]: Second/);

  // The header stays one, whatever is deleted.
  await page.locator('.ProseMirror th').first().click();
  await tool('Row above').click();
  await expect(page.locator('.ProseMirror tr')).toHaveCount(5);
  await expect(page.locator('.ProseMirror th')).toHaveCount(3);
  await page.locator('.ProseMirror th').first().click();
  await tool('Delete the row').click();
  await expect(page.locator('.ProseMirror th').first()).toHaveText('Name');

  // A footnote nobody mentions says so. An empty one goes with its number.
  await page.locator('.ProseMirror > p').first().click({ position: { x: 1, y: 8 } });
  await tool('Footnote').click();
  await expect(page.locator('sup[data-note="3"]')).toHaveAttribute('data-number', '1');
  await expect(page.locator('sup[data-note="1"]')).toHaveAttribute('data-number', '2');
  await press('Backspace');
  await expect(page.locator('sup[data-note="3"]')).toHaveCount(0);
  await expect(page.locator('[data-footnote="3"]')).toHaveCount(0);
  await type('So ');
  await expect(source).toHaveValue(/^So Go is fast/);
  await page.screenshot({ path: info.outputPath('table.png'), fullPage: true });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.locator('.ProseMirror td').first().click();
  await noSidewaysScroll(page);
  await expect(tool('Row above')).toBeInViewport(); // without searching for it
  await page.screenshot({ path: info.outputPath('table-phone.png') });
  await page.setViewportSize({ width: 1280, height: 800 });

  // Saved and opened again it is still the rich editor, and readers see it.
  await page.getByRole('button', { name: 'Save', exact: false }).first().click();
  await expect(text).toBeVisible();
  await expect(page.locator('.ProseMirror table')).toBeVisible();
  await expect(page.locator('[data-footnote]')).toHaveCount(2);
  await press('ControlOrMeta+p');
  const preview = page.getByRole('region', { name: 'Preview' });
  await expect(preview.locator('table td').first()).toHaveText('a|b');
  await expect(preview.locator('td[align=right]').first()).toHaveText('12');
  await expect(preview.locator('.footnotes li')).toHaveCount(2);
  await expect(preview.locator('.notice')).toHaveCount(0);
  await page.screenshot({ path: info.outputPath('table-preview.png'), fullPage: true });
  expect(problems).toEqual([]);
});

test('tables and footnotes keep their Markdown', async ({ page }) => {
  const problems = watch(page);
  await start(page, 'Round trip');
  for (const markdown of [
    '| a | b |\n| --- | :-: |\n| 1 | **two** |\n| `x\\|y` | [link](https://example.com) |',
    '| a |\n| --- |\n| 1 |',
    '|  |  |\n| --- | --- |\n|  |  |',
    '> [!NOTE]\n>\n> | a | b |\n> | --- | --- |\n> | C:\\\\ | \\*no\\* |',
    '# Head[^h]\n\n- item[^1]\n- **bold**[^1]\n\n[^h]: Over\ntwo lines.\n\n[^1]: With *style*, `code` and [a link](https://example.com).',
    'Text.[^long name]\n\n[^long name]: Named.',
    'A class `[^a-z]` and [^a-z] with no note.',
  ]) expect(await through(page, markdown)).toBe(markdown);
  for (const markdown of [
    '- [ ] to do\n- [ ]\n- [x] **done**\n\nend',
    '> [!TIP]\n>\n> - [ ] in a block\n> - [x] too',
    '- [ ] first\n- [x] second\n\n- plain, [x](https://example.com)',
    '- [ ] over\n  two lines\n- [x] end',
  ]) expect((await through(page, markdown)).replace(/ +$/gm, '')).toBe(markdown);
  // Written another way, it comes out the usual way and says the same.
  expect(await through(page, 'Intro.\n[^1]: One.\n[^2]: Two.\n\na | b\n:-- | --:\n1 | 2 | 3\n4')).toBe('Intro.\n\n[^1]: One.\n\n[^2]: Two.\n\n| a | b |\n| :-- | --: |\n| 1 | 2 |\n| 4 |  |');
  expect(problems).toEqual([]);
});

test('paste into tables, and type a footnote', async ({ page }) => {
  const problems = watch(page);
  const text = await start(page, 'Pasting');
  const source = page.locator('#body');
  const paste = (type, data) => text.evaluate((node, [type, data]) => {
    const clipboardData = new DataTransfer();
    clipboardData.setData(type, data);
    node.dispatchEvent(new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true }));
  }, [type, data]);
  await paste('text/html', '<table><caption>No</caption><tr><td><p>One</p><p>more</p></td><td style="text-align:right">Two</td></tr><tr><td colspan="2"><b>Wide</b><br>cell</td></tr></table>');
  await expect(source).toHaveValue(/\| One more \| Two \|\n\| --- \| --: \|\n\| \*\*Wide\*\* cell \|  \|/);
  await page.locator('.ProseMirror td').last().click();
  await paste('text/plain', 'first\nsecond\n\nthird');
  await expect(source).toHaveValue(/cell \| first second third \|/);
  await page.keyboard.press('Shift+Enter');
  await page.keyboard.type('Below[^7]');
  await expect(page.locator('sup[data-note="7"]')).toHaveAttribute('data-number', '1');
  await page.keyboard.type(' goes on.');
  await expect(source).toHaveValue(/\n\nBelow\[\^7\] goes on\.\n\n\[\^7\]: /);
  // Making a heading or picture-like block of a cell must not break the table.
  await page.locator('.ProseMirror td').first().click();
  await page.keyboard.press('ControlOrMeta+Alt+2');
  await page.keyboard.press('ControlOrMeta+Shift+8');
  await page.keyboard.press('ControlOrMeta+Shift+b');
  await expect(page.locator('.ProseMirror table')).toHaveCount(1);
  await expect(page.locator('.ProseMirror table :is(h2, ul, blockquote)')).toHaveCount(0);
  await page.getByRole('button', { name: 'Delete the table', exact: true }).click();
  await expect(page.locator('.ProseMirror table')).toHaveCount(0);
  // The browser reports the style that came with the pasted text, and leaves it out.
  expect(problems.filter((p) => !p.includes('inline style'))).toEqual([]);
});

test('write a task list, tick it and see it as readers do', async ({ page }, info) => {
  const problems = watch(page);
  const text = await start(page, `Tasks ${info.project.name}`);
  const source = page.locator('#body');
  await page.keyboard.type('- [ ] Buy milk');
  await page.keyboard.press('Enter');
  await page.keyboard.type('Write tests');
  await page.keyboard.press('Tab'); // the blog has no lists inside lists
  await expect(source).toHaveValue(/^- \[ \] Buy milk\n- \[ \] Write tests\s*$/);
  await page.getByRole('checkbox', { name: 'Done: Write tests' }).click();
  await expect(source).toHaveValue(/^- \[ \] Buy milk\n- \[x\] Write tests\s*$/);
  await page.keyboard.press('Enter');
  await page.keyboard.press('Enter');
  await page.keyboard.type('Then:');
  await page.keyboard.press('Enter');
  await add(page, 'task');
  await page.keyboard.type('Rest');
  await page.keyboard.press('Enter');
  await page.keyboard.press('Enter');
  await page.keyboard.type('[x] Typed');
  await expect(source).toHaveValue(/^- \[ \] Buy milk\n- \[x\] Write tests\n\nThen:\n\n- \[ \] Rest\n\n?- \[x\] Typed/);
  await page.keyboard.press('Enter');
  await page.keyboard.press('Enter');
  await text.evaluate((node) => {
    const clipboardData = new DataTransfer();
    clipboardData.setData('text/html', '<p>Pasted</p><ul><li><input type="checkbox" checked disabled> One</li><li><p><input type="checkbox"> Two</p></li></ul>');
    node.dispatchEvent(new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true }));
  });
  await expect(source).toHaveValue(/- \[x\] One\n- \[ \] Two/);
  await page.screenshot({ path: info.outputPath('tasks.png'), fullPage: true });
  await page.getByRole('button', { name: 'Save', exact: false }).first().click();
  await expect(page.locator('.ProseMirror li[data-checked]').first()).toBeVisible(); // still the rich editor
  await page.keyboard.press('ControlOrMeta+p');
  const preview = page.getByRole('region', { name: 'Preview' });
  await expect(preview.getByRole('checkbox', { checked: true })).toHaveCount(3);
  await expect(preview.getByRole('checkbox', { checked: false })).toHaveCount(3);
  await noSidewaysScroll(page);
  await page.screenshot({ path: info.outputPath('tasks-preview.png'), fullPage: true });
  expect(problems).toEqual([]);
});

test('jump to a post, a page and an action from the keyboard', async ({ page }, info) => {
  const problems = watch(page);
  const title = `Café notes ${info.project.name}`;
  await start(page, title);
  await page.keyboard.type('Words.');
  const palette = page.getByRole('dialog', { name: 'Jump to' });
  const field = palette.getByRole('combobox');
  const chosen = palette.getByRole('option', { selected: true });
  await page.keyboard.press('ControlOrMeta+k');
  await expect(field).toBeFocused();
  await page.keyboard.type('sav');
  await expect(chosen).toHaveText(/^Save/);
  await page.keyboard.press('Enter');
  await expect(page.locator('#status')).toHaveText('Version 1');
  await page.waitForLoadState();
  const post = page.url();

  await page.keyboard.press('ControlOrMeta+k');
  await field.fill('publish');
  await expect(chosen).toHaveText(/^Publish…/);
  await page.keyboard.press('Enter');
  await expect(palette).toBeHidden();
  await expect(page.locator('.actionbar .hot')).toBeFocused(); // and nothing is published yet
  await expect(page).toHaveURL(post);

  await page.goto(editor + '/');
  await page.locator('.more summary').click();
  await page.getByRole('button', { name: 'Jump to…' }).click();
  await expect(field).toBeFocused();
  await expect(palette.getByRole('option').first()).toContainText(title); // touched last
  await settle(page);
  await page.screenshot({ path: info.outputPath('palette.png') });
  await field.fill('mastodon'); // another word for it
  await expect(chosen).toHaveText('Social web');
  await field.fill('nothing like this');
  await expect(palette.getByRole('status')).toHaveText('Nothing matches.');
  await page.keyboard.press('Enter');
  await field.fill('cafe notes'); // without the accent
  await expect(chosen).toContainText(title);
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowUp');
  await page.setViewportSize({ width: 375, height: 700 });
  await noSidewaysScroll(page);
  await page.screenshot({ path: info.outputPath('palette-phone.png') });
  await page.keyboard.press('Enter');
  await expect(page.locator('#title')).toHaveValue(title);
  await page.waitForLoadState();
  await page.keyboard.press('ControlOrMeta+k');
  await page.keyboard.press('Escape');
  await expect(palette).toBeHidden();
  expect(problems).toEqual([]);
});
