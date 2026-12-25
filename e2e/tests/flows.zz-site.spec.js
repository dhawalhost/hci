// The site made one's own: theme, collections, language, podcast, the team's bar, and changes to several posts.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

const phone = { width: 390, height: 844 };
const wide = { width: 1280, height: 800 };

test('make the site your own', async ({ page, browser, baseURL }, info) => {
  test.setTimeout(120000);
  const problems = watch(page);
  const look = async (name, on = page) => {
    for (const [size, viewport] of Object.entries({ wide, phone })) {
      await on.setViewportSize(viewport);
      await settle(on);
      await noSidewaysScroll(on);
      await on.screenshot({ path: info.outputPath(`${name}-${size}.png`), fullPage: true });
    }
    await on.setViewportSize(wide);
  };
  // The browser may keep a page of the blog for a minute, so each visit asks for a new one.
  let visits = 0;
  const visit = (path) => page.goto(`${baseURL}${path}?visit=${++visits}`);
  const save = async () => {
    await page.getByRole('button', { name: /^Save/ }).first().click();
    await expect(page.getByRole('status')).toContainText('Saved');
  };

  await signIn(page);
  await page.goto(editor + '/appearance');
  await look('appearance');
  await page.getByLabel('Pictures').selectOption({ index: 1 });
  await page.getByRole('button', { name: 'Save settings' }).click();
  await visit('/');
  await look('blog-without-pictures');

  // A theme: broken first, then live.
  await page.goto(editor + '/appearance');
  await page.getByText('Add your own theme').click();
  await page.locator('form[action="/themes"]').getByLabel('Name').fill('Ink');
  await page.getByLabel('Layout to start from').selectOption('journal');
  await page.getByRole('button', { name: 'Add it' }).click();
  await expect(page.getByRole('heading', { name: 'Ink', level: 1 })).toBeVisible();
  await look('theme');
  const sheet = page.getByLabel('Stylesheet');
  const good = await sheet.inputValue();
  await sheet.fill(good + '\na { background: url(https://example.com/x.png) }');
  await page.getByRole('button', { name: 'Put live' }).click();
  await expect(page.getByText('Saved as a draft, but not live')).toBeVisible();
  await look('theme-broken');
  await sheet.fill(good);
  await page.getByRole('button', { name: 'Save draft' }).click();
  await page.goto(await page.getByRole('link', { name: 'Preview the saved draft' }).getAttribute('href'));
  await expect(page.locator('body')).toHaveClass(/own-ink/);
  await look('blog-own-theme');
  await page.goto(editor + '/themes/ink');
  await page.getByLabel('Use this theme when I put it live').check();
  await page.getByRole('button', { name: 'Put live' }).click();
  await expect(page.getByText('Your blog uses this theme.')).toBeVisible();
  await page.goto(editor + '/appearance');
  await look('appearance-own');
  await page.getByRole('button', { name: 'Use Line' }).click();

  // Several posts at once.
  await page.goto(editor + '/');
  await page.getByText('Filter and sort').click();
  await page.getByText('Change several posts').click();
  await page.locator('.choosebox').first().check();
  await page.locator('#bulk').getByLabel('Topic').fill('picked');
  await look('bulk');
  await page.getByRole('button', { name: 'Add topic' }).click();
  await expect(page.getByRole('status')).toContainText('1 post changed.');
  await page.getByText('Filter and sort').click();
  await page.locator('.narrowing').getByLabel('Topic').selectOption('picked');
  await page.locator('.narrowing').getByRole('button', { name: 'Show' }).click();
  await expect(page.locator('.board tbody tr')).toHaveCount(1);
  await look('filtered');

  await page.goto(editor + '/collections');
  await page.getByLabel('Title').first().fill('Everything');
  await page.getByLabel('Address').first().fill('/everything');
  await page.getByLabel('About it (optional)').first().fill('All of it, from the first post on.');
  await page.getByLabel('Oldest first').first().check();
  await save();
  await look('collections');
  await visit('/everything');
  await expect(page.getByRole('heading', { name: 'Everything', level: 1 })).toBeVisible();
  await look('blog-collection');

  await page.goto(editor + '/podcast');
  await look('podcast');

  await page.goto(editor + '/language');
  await page.getByLabel('Deutsch').check();
  await save();
  await look('language');
  await visit('/');
  await expect(page.locator('html')).toHaveAttribute('lang', 'de');
  await look('blog-german');
  await page.goto(editor + '/language');
  await page.getByLabel('Another language, with the code').first().check();
  await page.getByLabel('Code of the language').fill('ar');
  await save();
  await look('language-other');
  await visit('/');
  await expect(page.locator('html')).toHaveAttribute('dir', 'rtl');
  await look('blog-rtl');
  const post = '/posts/small-services'; // it has a list of contents, so also the turning line
  await visit(post);
  await look('blog-rtl-post');
  await page.goto(editor + '/language');
  await page.getByLabel('English').first().check();
  await save();

  // The bar is for one browser only.
  await page.goto(editor + '/me');
  await page.getByRole('button', { name: 'Show it in this browser' }).click();
  await look('me');
  await page.goto(await page.getByRole('link', { name: 'Open the blog with the bar' }).getAttribute('href'));
  await visit(post);
  await expect(page.getByRole('link', { name: 'Edit this' })).toBeVisible();
  await look('blog-bar');
  const other = await browser.newPage();
  await other.goto(baseURL + post);
  await expect(other.getByRole('link', { name: 'Edit this' })).toHaveCount(0);
  await other.close();
  await page.getByRole('link', { name: 'Edit this' }).click();
  await expect(page).toHaveURL(new RegExp('^' + editor + '/posts/'));
  await visit('/');
  await page.getByRole('button', { name: 'Hide this bar' }).click();
  await expect(page.getByRole('link', { name: 'All posts' })).toHaveCount(0);

  await page.goto(editor + '/newsletters');
  await expect(page.getByLabel('After this many friends')).toBeVisible();
  await look('invites');

  // As it was, for whoever comes next.
  await page.goto(editor + '/collections');
  await page.getByLabel('Title').first().fill('');
  await page.getByLabel('Address').first().fill('');
  await save();
  await page.goto(editor + '/appearance');
  await page.getByLabel('Pictures').selectOption({ index: 0 });
  await page.getByRole('button', { name: 'Save settings' }).click();
  expect(problems.filter((p) => !p.includes('422'))).toEqual([]); // the broken theme
});
