// The social web: another blog follows, likes and answers; the owner answers back and follows it.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

const aside = 'http://127.0.0.1:8191';
const phone = { width: 390, height: 844 };
const wide = { width: 1280, height: 800 };

test('turn the account on, talk with a friend, recommend a site', async ({ page, request, baseURL }, info) => {
  test.setTimeout(90000);
  const problems = watch(page);
  // look keeps a picture of a page at both widths, for a person to judge, and checks what a machine can.
  const look = async (name) => {
    for (const [size, viewport] of Object.entries({ wide, phone })) {
      await page.setViewportSize(viewport);
      await settle(page);
      await noSidewaysScroll(page);
      await page.screenshot({ path: info.outputPath(`${name}-${size}.png`), fullPage: true });
    }
    await page.setViewportSize(wide);
  };
  // Messages travel in the background, so a page may need another look.
  const comes = async (path, text) => {
    await expect(async () => {
      await page.goto(editor + path);
      await expect(page.getByText(text).first()).toBeVisible({ timeout: 500 });
    }).toPass({ timeout: 20000 });
  };
  const friend = (what, params) => expect(async () => {
    expect((await request.post(`${aside}/friend/${what}?${new URLSearchParams(params)}`)).ok()).toBe(true);
  }).toPass({ timeout: 20000 });

  await signIn(page);
  await page.getByText('More', { exact: false }).first().click();
  await page.getByRole('link', { name: 'Social web' }).click();
  await look('setup-first');
  await page.getByLabel('Name of the account').fill('dhawal');
  await page.getByLabel('About your blog').fill('Notes on building and running software.');
  await page.getByRole('button', { name: 'Turn on' }).click();
  await expect(page.getByText('@dhawal@127.0.0.1:8193').first()).toBeVisible();
  await look('setup-on');

  await friend('follow', { who: '@dhawal@127.0.0.1:8193' });
  await comes('/social/people', 'Maria’s notes');
  await page.goto(editor + '/social/notes');
  await page.getByLabel('New note').fill('A new post is on its way. #go');
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.getByText('Sent to your followers.')).toBeVisible();
  await look('notes');
  await friend('answer', { text: 'Looking forward to it!' });
  await comes('/social/notices', 'Looking forward to it!');
  await expect(page.getByText('follows your blog')).toBeVisible();
  await look('notices');
  await page.getByText('Answer', { exact: true }).first().click();
  await page.getByLabel(/^Your answer to/).fill('Tomorrow, with luck.');
  await page.getByRole('button', { name: 'Send answer' }).click();
  await expect(page.getByText('Answer sent.')).toBeVisible();

  await page.goto(editor + '/social/people');
  await page.getByLabel('Find somebody').fill('@nobody@127.0.0.1:8189');
  await page.getByRole('button', { name: 'Find' }).click();
  await expect(page.getByText('No account was found there.')).toBeVisible();
  await page.getByLabel('Find somebody').fill('@maria@127.0.0.1:8189');
  await page.getByRole('button', { name: 'Find' }).click();
  await page.getByRole('button', { name: 'Follow back' }).first().click();
  await comes('/social/people', 'Stop following');
  await expect(async () => {
    await page.reload();
    await expect(page.getByText('Waiting for their yes')).toHaveCount(0, { timeout: 500 });
  }).toPass({ timeout: 20000 });
  await look('people');
  await friend('write', { text: 'Reading about leases today. https://example.com/leases' });
  await comes('/social', 'Reading about leases today.');
  await page.getByRole('button', { name: 'Like' }).click();
  await expect(page.getByRole('button', { name: 'Like' })).toHaveAttribute('aria-pressed', 'true');
  await look('reader');

  await page.goto(editor + '/sites');
  await page.getByLabel('Name').first().fill('Maria’s notes');
  await page.getByLabel('Address').first().fill('https://maria.example.com');
  await page.getByLabel('Why (optional)').first().fill('She answers every question.');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByText('Saved.')).toBeVisible();
  await look('sites');

  await expect(async () => {
    await page.goto(baseURL + '/recommendations');
    await expect(page.getByRole('link', { name: 'Maria’s notes' })).toBeVisible({ timeout: 500 });
  }).toPass({ timeout: 20000 });
  await expect(page.getByText('@dhawal@127.0.0.1:8193')).toBeVisible();
  await look('recommendations');
  const box = await (await request.get(baseURL + '/ap/outbox')).json();
  await page.goto(box.orderedItems.find((i) => i.object.type === 'Note').object.url);
  await look('note');
  expect(problems.filter((p) => !p.includes('422'))).toEqual([]); // the misspelt name
});
