const { test, expect } = require('@playwright/test');
const { editor, watch, settle, noSidewaysScroll, signIn } = require('./helpers');

test('the sign-in page looks right', async ({ page }) => {
  await page.goto(editor);
  await settle(page);
  await expect(page).toHaveScreenshot('editor-signin.png', { fullPage: true });
});

// The posts are written when the server starts, so their dates are today's.
// Fixed text keeps the screenshots the same from one run to the next.
async function freezeClock(page) {
  await page.evaluate(() => {
    const fixed = { '.when:not(.step *, .actions *, .inline *), .history span': '1 Mar 2026 09:00 UTC', '.board .when': '1 March' };
    for (const [selector, text] of Object.entries(fixed)) document.querySelectorAll(selector).forEach((e) => { e.textContent = text; });
    document.querySelectorAll('dd').forEach((e) => { e.textContent = e.textContent.replace(/\d+ \w+ \d{4} \d\d:\d\d UTC/, '1 Mar 2026 09:00 UTC'); });
    document.querySelectorAll('input[type=datetime-local]').forEach((e) => { e.value = '2026-03-01T09:00'; });
  });
}

const screens = {
  posts: async () => {},
  writing: (page) => page.getByRole('link', { name: 'Keep it one service until it hurts' }).click(),
  activity: (page) => page.goto(editor + '/activity'),
  approvals: (page) => page.goto(editor + '/approvals'),
  approval: async (page) => {
    await page.goto(editor + '/approvals');
    await page.getByRole('link', { name: 'Drafted by an assistant' }).click();
  },
  readers: (page) => page.goto(editor + '/readers?from=2026-02-01&to=2026-03-02'),
  subscribers: (page) => page.goto(editor + '/subscribers'),
  subscriber: async (page) => {
    await page.goto(editor + '/subscribers');
    await page.getByRole('link', { name: 'first.reader@example.com' }).click();
  },
  newsletters: (page) => page.goto(editor + '/newsletters'),
  newsletter: async (page) => {
    await page.goto(editor + '/newsletters');
    await page.getByRole('link', { name: 'Short links' }).click();
  },
  automations: (page) => page.goto(editor + '/automations'),
  automation: async (page) => {
    await page.goto(editor + '/automations');
    await page.getByRole('link', { name: 'After the talk' }).click();
  },
  email: async (page) => {
    await page.getByRole('link', { name: 'Leases, not locks' }).click();
    await page.getByRole('link', { name: 'Prepare the email' }).click();
  },
  connections: (page) => page.goto(editor + '/connections'),
};

for (const [name, open] of Object.entries(screens)) {
  test(`the ${name} screen looks right`, async ({ page }) => {
    const problems = watch(page);
    await signIn(page);
    await open(page);
    await settle(page);
    await noSidewaysScroll(page);
    await freezeClock(page);
    await expect(page).toHaveScreenshot(`editor-${name}.png`, { fullPage: true });
    expect(problems).toEqual([]);
  });
}

test('a long summary stays readable while writing', async ({ page }) => {
  await signIn(page);
  await page.getByRole('link', { name: 'Keep it one service until it hurts' }).click();
  const hidden = await page.locator('textarea.standfirst').evaluate((t) => t.scrollWidth > t.clientWidth || t.scrollHeight > t.clientHeight + 1);
  expect(hidden).toBe(false);
});

test('the More menu opens', async ({ page }) => {
  await signIn(page);
  const link = page.getByRole('link', { name: 'Connections' });
  await expect(link).toBeHidden();
  await page.getByText('More').click();
  await expect(link).toBeVisible();
  await noSidewaysScroll(page);
});

test('picking a square on the board says how that copy stands', async ({ page }) => {
  const problems = watch(page);
  await signIn(page);
  const row = page.getByRole('row').filter({ hasText: 'Keep it one service until it hurts' });
  await row.getByRole('link', { name: 'Blog: Live' }).click();
  const panel = page.locator('#panel');
  await expect(panel.getByText('This copy matches your latest saved version.')).toBeVisible();
  await row.getByRole('link', { name: 'Email: Not sent' }).click();
  await expect(panel.getByRole('link', { name: 'Prepare the email' })).toBeVisible();
  await noSidewaysScroll(page);
  expect(problems).toEqual([]);
});

test('pointing at a day on the chart shows its figure', async ({ page }) => {
  await signIn(page);
  await page.getByRole('link', { name: 'Readers', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Readers', exact: true })).toBeVisible();
  await page.goto(editor + '/readers?from=2026-02-01&to=2026-03-02');
  const day = page.locator('.plot:visible').first().locator('.day').nth(18);
  await expect(day.locator('text')).toBeHidden();
  await day.locator('rect').hover();
  await expect(day.locator('text')).toBeVisible();
  await expect(day.locator('text')).toContainText('19 Feb');
  await page.getByRole('link', { name: 'Hacker News' }).click();
  await expect(page.getByText('Only: Hacker News')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Where they came from' })).toHaveCount(0);
});
