// Reader accounts, a post for members and comments between readers, in a real
// browser. Accounts are off for the other screenshots, so these pages are drawn here.
const { test, expect } = require('@playwright/test');
const { editor, watch, settle, noSidewaysScroll, signIn } = require('./helpers');

const blog = 'http://127.0.0.1:8193';
const sizes = { desktop: { width: 1280, height: 800 }, mobile: { width: 390, height: 844 } };
async function draw(page, name) {
  for (const [size, viewport] of Object.entries(sizes)) {
    await page.setViewportSize(viewport);
    await settle(page);
    await noSidewaysScroll(page);
    await page.evaluate(() => {
      window.scrollTo(0, 0);
      const month = 'Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sep(?:tember)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?';
      const date = new RegExp(`\\d+ (?:${month})(?: \\d{4})?(?: \\d\\d:\\d\\d UTC)?`, 'g');
      const words = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      while (words.nextNode()) words.currentNode.data = words.currentNode.data.replace(date, '1 March');
      document.querySelectorAll('.secret').forEach((e) => { e.textContent = 'https://blog.example/gift/secret'; });
    });
    await expect(page).toHaveScreenshot(`members-${name}-${size}.png`, { fullPage: true });
  }
  await page.setViewportSize(sizes.desktop);
}
const email = async (request, to, words) => {
  let found;
  await expect.poll(async () => {
    const all = (await (await request.get('http://127.0.0.1:8191/')).json()) || [];
    found = all.filter((m) => m.To === to && words.test(m.Subject + m.Text)).pop();
    return !!found;
  }, { timeout: 20000 }).toBe(true);
  return found;
};

test('members read, comment and are looked after', async ({ page, browser, request }) => {
  test.setTimeout(120000);
  const problems = watch(page);
  await signIn(page);
  await page.goto(editor + '/accounts');
  await draw(page, 'accounts-off');
  await page.getByRole('button', { name: 'Turn accounts on' }).click();
  await page.getByPlaceholder('New field').fill('City');
  await page.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(page.getByLabel('Name of the field City')).toBeVisible();
  await draw(page, 'accounts-on');

  // Write a post for members with the "/" menu.
  await page.getByRole('link', { name: 'Write', exact: true }).click();
  await page.getByRole('textbox', { name: 'Title', exact: true }).fill('What the restore test found');
  await page.getByRole('textbox', { name: 'Text' }).click();
  await page.keyboard.type('Every backup worked. One restore did not, and it was the one we needed.');
  await page.keyboard.press('Enter');
  const add = async (word) => {
    await page.keyboard.type('/' + word);
    await expect(page.getByRole('option').first()).toBeVisible();
    await page.keyboard.press('Enter');
    await expect(page.getByRole('listbox')).toBeHidden();
    await page.keyboard.press('ControlOrMeta+End');
    await page.keyboard.press('Enter');
    await page.keyboard.press('Enter');
  };
  await add('end of');
  await page.keyboard.type('The dump was fine. The role that owned it was gone.');
  await page.keyboard.press('Enter');
  await add('only for members');
  await expect(page.locator('blockquote[data-block=members]')).toBeVisible();
  await expect(page.locator('blockquote[data-block=previewend]')).toBeVisible();
  await expect(page.locator('#body')).toHaveValue(/> \[!PREVIEWEND\]\n[\s\S]*> \[!MEMBERS\]\n>\n> What only members see\./);
  await page.getByText('Who can read it', { exact: true }).click();
  await page.getByRole('radio', { name: 'Members', exact: true }).check();
  await page.getByRole('button', { name: 'Preview' }).click();
  await page.getByLabel('See it as').selectOption({ label: 'Somebody not signed in' });
  await page.getByRole('button', { name: 'Show', exact: true }).click();
  await expect(page.locator('#preview')).toContainText('One restore did not');
  await expect(page.locator('#preview')).not.toContainText('The dump was fine');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await page.getByRole('button', { name: 'Publish', exact: true }).click();
  await expect(page.locator('.state').first()).toHaveText('published');
  await page.getByRole('button', { name: 'Make a link', exact: true }).last().click();
  await expect(page.locator('#gift code')).toContainText('/gift/');
  await draw(page, 'editor');
  await page.goto(editor + '/comments');
  await page.getByRole('button', { name: 'Open comments' }).click();
  await page.getByText('Who can comment').first().click();
  await page.getByLabel('Show what members write at once').check();
  await page.getByRole('button', { name: 'Save', exact: true }).click();

  // A reader who is not signed in meets the end of the public part.
  const reader = await browser.newPage({ reducedMotion: 'reduce' });
  const seen = watch(reader);
  await reader.goto(blog + '/posts/what-the-restore-test-found');
  await expect(reader.locator('body')).not.toContainText('The dump was fine');
  await draw(reader, 'gate');
  await reader.goto(blog + '/sign-in?back=/posts/what-the-restore-test-found');
  await draw(reader, 'signin');
  await reader.getByLabel('Your email').fill('first.reader@example.com');
  await reader.getByLabel('Your email').press('Enter');
  const message = await email(request, 'first.reader@example.com', /code/i);
  await draw(reader, 'code');
  await reader.getByLabel('The code from the email').fill(message.Text.match(/\b(\d{4}) ?(\d{4})\b/).slice(1).join(''));
  await reader.getByLabel('The code from the email').press('Enter');
  await reader.getByRole('link', { name: 'Go back to where you were' }).click(); // the first time, the account shows first
  await expect(reader.locator('body')).toContainText('The dump was fine');
  await expect(reader.locator('body')).toContainText('What only members see.');

  await reader.locator('#comment').fill('We had the same thing happen with a renamed role.');
  await reader.getByRole('button', { name: /^(Post|Send)/ }).first().click();
  await expect(reader.locator('#comments')).toContainText('renamed role');
  await reader.getByText('Reply', { exact: true }).first().click();
  await reader.locator('textarea[id^=reply-]').first().fill('And the restore said nothing about it.');
  await reader.locator('details[open] button').first().click();
  await expect(reader.locator('#comments')).toContainText('said nothing about it');
  await draw(reader, 'post');
  await reader.goto(blog + '/account');
  await reader.getByLabel('City').fill('Pune');
  await draw(reader, 'account');
  await reader.getByRole('button', { name: 'Save', exact: true }).click();

  await page.goto(editor + '/comments');
  await draw(page, 'comments');
  await page.goto(editor + '/subscribers?account=yes');
  await draw(page, 'people');
  await page.getByRole('link', { name: 'first.reader@example.com' }).click();
  await expect(page.getByLabel('City')).toHaveValue('Pune');
  await draw(page, 'person');
  // Leave things as the other tests expect them.
  await page.goto(editor + '/comments');
  await page.getByText('Who can comment').first().click();
  await page.getByLabel('Show what members write at once').uncheck();
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await page.getByRole('button', { name: 'Close comments' }).click();
  await page.goto(editor + '/accounts');
  await page.getByRole('button', { name: 'Turn accounts off' }).click();
  await expect(page.getByText('Nobody can sign in now.')).toBeVisible();
  expect(problems).toEqual([]);
  expect(seen).toEqual([]);
});
