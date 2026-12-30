// These change the data, so they run after every screenshot has been taken.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, noSidewaysScroll } = require('./helpers');

test('write, format, publish and read a post', async ({ page }) => {
  const problems = watch(page);
  await signIn(page);
  await page.getByRole('link', { name: 'Write', exact: true }).click();
  await page.getByRole('textbox', { name: 'Title', exact: true }).fill('Written in the browser');
  await page.getByRole('textbox', { name: 'Title', exact: true }).press('Enter'); // one line only
  await expect(page.getByRole('textbox', { name: 'Title', exact: true })).toHaveValue('Written in the browser');
  await page.getByPlaceholder('One line that makes people').fill('From the first key to the public page.');

  const text = page.getByRole('textbox', { name: 'Text' });
  await text.click();
  await page.getByRole('button', { name: 'Heading', exact: true }).click();
  await page.keyboard.type('A heading');
  await page.keyboard.press('Enter');
  await page.keyboard.type('Plain words, then ');
  await page.getByRole('button', { name: 'Bold' }).click();
  await page.keyboard.type('bold ones');
  await page.getByRole('button', { name: 'Save', exact: true }).click();

  await expect(page.getByRole('heading', { name: 'Publishing' })).toBeVisible();
  await page.getByRole('button', { name: 'Preview', exact: true }).click();
  await expect(page.getByRole('region', { name: 'Preview' }).locator('.prose strong')).toHaveText('bold ones');
  await page.getByRole('button', { name: 'Publish', exact: true }).click();
  await expect(async () => {
    await page.reload();
    await expect(page.locator('.target .state')).toHaveText('published', { timeout: 500 });
  }).toPass({ timeout: 20000 });

  await page.goto('/posts/written-in-the-browser');
  await expect(page.getByRole('heading', { level: 1, name: 'Written in the browser' })).toBeVisible();
  await expect(page.getByRole('heading', { level: 2, name: 'A heading' })).toBeVisible();
  await expect(page.locator('.prose strong')).toHaveText('bold ones');
  expect(problems).toEqual([]);
});

test("approve an assistant's draft and read it", async ({ page }) => {
  await signIn(page);
  await page.goto(editor + '/approvals');
  await page.getByRole('link', { name: 'Drafted by an assistant' }).click();
  await page.getByRole('button', { name: 'Approve and publish' }).click();
  await expect(async () => {
    const res = await page.request.get('/posts/assistant-draft');
    expect(res.status()).toBe(200);
  }).toPass({ timeout: 20000 });
});

const inbox = async (request, to) => {
  const all = (await (await request.get('http://127.0.0.1:8191/')).json()) || [];
  return all.filter((m) => m.To === to);
};

test('sign up, confirm, get a post by email, unsubscribe', async ({ page, request }) => {
  const reader = 'new.reader@example.com';
  await page.goto('/search');
  await page.getByRole('searchbox').fill('lease worker');
  await page.getByRole('button', { name: 'Search' }).click();
  await expect(page.getByRole('link', { name: 'Leases, not locks' })).toBeVisible();

  await page.goto('/');
  await page.getByPlaceholder('Your email').fill(reader);
  await page.getByRole('button', { name: 'Subscribe' }).click();
  await expect(page.getByRole('heading', { name: 'Check your inbox' })).toBeVisible();

  await expect.poll(async () => (await inbox(request, reader)).length, { timeout: 10000 }).toBe(1);
  const [confirm] = await inbox(request, reader);
  await page.goto(confirm.Text.match(/http\S+/)[0]);
  await page.getByRole('button', { name: 'Confirm' }).click();
  await expect(page.getByRole('heading', { name: 'You are subscribed' })).toBeVisible();

  await signIn(page);
  await page.getByRole('link', { name: 'Leases, not locks' }).click();
  await page.getByRole('link', { name: 'Prepare the email' }).click();
  await expect(page.frameLocator('iframe[title="The email on a computer"]').getByRole('heading', { name: 'Leases, not locks' })).toBeVisible();
  await page.getByLabel('I checked the preview').check();
  await page.getByRole('button', { name: /^Send to \d+ now/ }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Queued for 2' })).toBeVisible();

  await expect.poll(async () => (await inbox(request, reader)).length, { timeout: 10000 }).toBe(2);
  const [, post] = await inbox(request, reader);
  expect(post.Subject).toBe('Leases, not locks');
  // The email has the start of the post, and its button leads to the rest on the blog.
  await page.goto(post.HTML.match(/<a [^>]*href="([^"]+)"[^>]*>Continue reading</)[1].replaceAll('&amp;', '&'));
  await expect(page).toHaveURL(/\/posts\/[^/]+\?ref=newsletter$/);
  await expect(page.getByRole('heading', { name: 'Leases, not locks', level: 1 })).toBeVisible();
  await page.goto(post.Unsubscribe);
  await page.getByRole('button', { name: 'Unsubscribe' }).click();
  await expect(page.getByRole('heading', { name: 'You are unsubscribed' })).toBeVisible();
});

test('a welcome email goes to who subscribes next, and they choose what they get', async ({ page, request }) => {
  const reader = 'welcomed@example.com';
  await signIn(page);
  await page.goto(editor + '/automations');
  await page.getByRole('button', { name: 'Add a welcome email' }).click();
  await page.getByRole('button', { name: 'Turn it on' }).click();
  await expect(page.getByRole('status')).toContainText('On.');

  await page.goto('/subscribe');
  await page.getByLabel('Your email').fill(reader);
  await page.getByLabel('Short links').check();
  await page.getByRole('button', { name: 'Subscribe' }).click();
  await expect.poll(async () => (await inbox(request, reader)).length, { timeout: 10000 }).toBe(1);
  const [confirm] = await inbox(request, reader);
  await page.goto(confirm.Text.match(/http\S+/)[0]);
  await page.getByRole('button', { name: 'Confirm' }).click();

  await expect.poll(async () => (await inbox(request, reader)).length, { timeout: 10000 }).toBe(2);
  const [, welcome] = await inbox(request, reader);
  expect(welcome.Subject).toBe('Welcome to Dhawal Host');
  await page.goto(welcome.Text.match(/http\S+\/email\?\S+/)[0]);
  await expect(page.getByLabel('Short links')).toBeChecked();
  await page.getByLabel('Short links').uncheck();
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByRole('heading', { name: 'Saved' })).toBeVisible();
  await page.goto(editor + '/automations');
  await page.getByRole('link', { name: 'Welcome email' }).click();
  await page.getByRole('button', { name: 'Turn it off' }).click();
});

test('the owner changes how the blog looks', async ({ page }) => {
  await signIn(page);
  await page.goto(editor + '/appearance');
  await page.getByRole('button', { name: 'Use Journal' }).click();
  await expect(page.getByText('Saved. The blog changes within a minute.')).toBeVisible();
  await page.goto('/');
  await expect(page.locator('body')).toHaveClass('theme-journal');
  await page.goto(editor + '/appearance');
  await page.getByRole('button', { name: 'Use Studio' }).click();
});

test('a comment shows only after the owner approves it', async ({ page }) => {
  const problems = watch(page);
  await signIn(page);
  await page.goto(editor + '/comments');
  await page.getByRole('button', { name: 'Open comments' }).click();
  await expect(page.getByRole('button', { name: 'Close comments' })).toBeVisible();

  await page.goto('/posts/small-services');
  await page.getByLabel('Add a comment').fill('We split too early and paid for it.');
  await page.getByLabel('Your name').fill('Ada');
  await page.getByRole('button', { name: 'Send comment' }).click();
  await expect(page.getByText('Your comment appears once the author has read it.')).toBeVisible();
  await expect(page.locator('.talk li')).toHaveCount(0);

  await page.goto(editor + '/comments');
  await page.getByLabel('Your reply to Ada').fill('What did you merge back first?');
  await page.getByRole('button', { name: 'Approve' }).click();
  await page.goto('/posts/small-services');
  await page.reload(); // the page may be kept for a minute
  await expect(page.getByText('We split too early and paid for it.')).toBeVisible();
  await expect(page.getByText('What did you merge back first?')).toBeVisible();
  await noSidewaysScroll(page);
  await page.locator('#comments').screenshot({ path: 'test-results/comments.png' });
  await page.setViewportSize({ width: 320, height: 700 });
  await noSidewaysScroll(page);
  await page.goto(editor + '/comments');
  await noSidewaysScroll(page);
  await page.screenshot({ path: 'test-results/comments-editor.png' });
  expect(problems).toEqual([]);
});
