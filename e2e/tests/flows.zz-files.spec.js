// Sound, downloads, picture sizes and cropping. It publishes posts, so it runs after the flows that take screenshots.
const { test, expect } = require('@playwright/test');
const { editor, watch, signIn, settle, noSidewaysScroll } = require('./helpers');

// wav is a second of silence that a browser can really play.
const wav = () => {
  const data = Buffer.alloc(44 + 8000, 128);
  data.write('RIFF', 0); data.writeUInt32LE(36 + 8000, 4); data.write('WAVEfmt ', 8);
  data.writeUInt32LE(16, 16); data.writeUInt16LE(1, 20); data.writeUInt16LE(1, 22);
  data.writeUInt32LE(8000, 24); data.writeUInt32LE(8000, 28); data.writeUInt16LE(1, 32); data.writeUInt16LE(8, 34);
  data.write('data', 36); data.writeUInt32LE(8000, 40);
  return data;
};
// drawn makes a photo-like JPEG in the browser.
const drawn = async (page, width, height) => Buffer.from(await page.evaluate(([w, h]) => {
  const c = document.createElement('canvas');
  c.width = w; c.height = h;
  const p = c.getContext('2d'), g = p.createLinearGradient(0, 0, w, h);
  g.addColorStop(0, '#ff5925'); g.addColorStop(1, '#1b3a6b');
  p.fillStyle = g; p.fillRect(0, 0, w, h);
  p.fillStyle = '#f3e9e1'; p.beginPath(); p.arc(w * 0.7, h * 0.4, h / 5, 0, 7); p.fill();
  return c.toDataURL('image/jpeg', 0.9).split(',')[1];
}, [width, height]), 'base64');

for (const [size, viewport] of Object.entries({ wide: { width: 1280, height: 800 }, phone: { width: 390, height: 844 } })) {
  test(`put sound, a file and a cropped picture in a post, ${size}`, async ({ page }, info) => {
    await page.setViewportSize(viewport);
    const problems = watch(page);
    await signIn(page);
    await page.goto(editor + '/new');
    await page.getByRole('textbox', { name: 'Title', exact: true }).fill(`With files ${size}`);
    await page.getByRole('textbox', { name: 'Text' }).click();
    const insert = async (word, file) => {
      const chooser = page.waitForEvent('filechooser');
      await page.keyboard.type('/' + word);
      await expect(page.getByRole('option').first()).toBeVisible();
      await page.keyboard.press('Enter');
      await (await chooser).setFiles(file);
    };
    await insert('sound', { name: 'Hello there.wav', mimeType: 'audio/wav', buffer: wav() });
    await expect(page.locator('p[data-card=Sound]')).toHaveText('Hello there');
    await page.keyboard.press('ControlOrMeta+End');
    await page.keyboard.press('Enter');
    await insert('file', { name: 'Checklist.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-1.4 test') });
    await expect(page.locator('p[data-card=File]')).toHaveText('Checklist');
    await page.keyboard.press('ControlOrMeta+End');
    await page.keyboard.press('Enter');
    await insert('picture', { name: 'photo.jpg', mimeType: 'image/jpeg', buffer: await drawn(page, 1800, 1200) });
    const picture = page.locator('.ProseMirror img:not(.ProseMirror-separator)');
    await expect(picture).toHaveCount(1);
    const first = await picture.getAttribute('src');

    await picture.click();
    await page.getByRole('button', { name: 'Crop or turn the picture' }).click();
    const box = page.getByRole('dialog');
    await expect(box).toBeVisible();
    await box.getByLabel('Shape').selectOption({ label: 'Square' });
    await box.getByLabel('Black and white').check();
    const view = box.locator('canvas');
    await expect.poll(() => view.evaluate((c) => c.width)).toBeGreaterThan(200);
    const at = await view.boundingBox();
    await page.mouse.move(at.x + at.width / 2, at.y + at.height / 2);
    await page.mouse.down();
    await page.mouse.move(at.x + at.width / 2 + 60, at.y + at.height / 2, { steps: 4 });
    await page.mouse.up();
    await view.press('ArrowLeft');
    await noSidewaysScroll(page);
    await page.screenshot({ path: info.outputPath('crop.png') });
    await box.getByRole('button', { name: 'Use this' }).click();
    await expect(box).toBeHidden();
    await expect(picture).not.toHaveAttribute('src', first);

    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await page.getByRole('button', { name: 'Publish', exact: true }).click();
    await expect(async () => {
      await page.reload();
      await expect(page.locator('.target .state')).toHaveText('published', { timeout: 500 });
    }).toPass({ timeout: 20000 });

    await page.goto(`/posts/with-files-${size}`);
    const shown = page.locator('.prose img');
    await expect(shown).toHaveAttribute('width', '1200');
    await expect(shown).toHaveAttribute('height', '1200');
    await expect(shown).toHaveAttribute('srcset', /\?w=640 640w/);
    await settle(page);
    // The page's own rules let the sound load and play.
    const length = await page.locator('audio').evaluate((a) => new Promise((done, failed) => {
      a.addEventListener('loadedmetadata', () => done(a.duration));
      a.addEventListener('error', () => failed(new Error(a.error?.message)));
      a.load(); a.preload = 'auto';
    }));
    expect(length).toBeCloseTo(1, 1);
    const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('link', { name: /Checklist/ }).click()]);
    expect(download.suggestedFilename()).toBe('Checklist.pdf');
    await noSidewaysScroll(page);
    await page.screenshot({ path: info.outputPath('post.png'), fullPage: true });

    await page.goto(editor + '/files');
    await expect(page.getByRole('link', { name: `With files ${size}` }).first()).toBeVisible();
    const chooser = page.waitForEvent('filechooser');
    await page.getByRole('button', { name: 'Add files' }).click();
    await (await chooser).setFiles({ name: `Slides for ${size}.zip`, mimeType: 'application/zip', buffer: Buffer.from('zip') });
    const row = page.locator('.cards li', { hasText: `Slides-for-${size}.zip` });
    await expect(row).toContainText('Not used');
    await noSidewaysScroll(page);
    await row.getByText('Address and delete').click();
    await page.screenshot({ path: info.outputPath('files.png'), fullPage: true });
    await row.getByRole('checkbox').check();
    await row.getByRole('button', { name: 'Delete it' }).click();
    await expect(page.getByText('Deleted.')).toBeVisible();
    await expect(row).toHaveCount(0);

    // Pictures: the one in the post says so, one that nothing uses can go.
    await page.getByRole('navigation', { name: 'Files and pictures' }).getByRole('link', { name: 'Pictures' }).click();
    await expect(page.locator('.shots li', { hasText: `With files ${size}` }).first()).toBeVisible();
    const spare = await drawn(page, 300 + viewport.width, 200);
    const token = await page.locator('input[name=csrf]').first().inputValue();
    const added = await page.request.post(editor + '/media', { headers: { 'X-CSRF-Token': token, Origin: editor }, multipart: { file: { name: 'spare.jpg', mimeType: 'image/jpeg', buffer: spare } } });
    const { url } = await added.json();
    await page.getByRole('link', { name: /^Not used/ }).click();
    const shot = page.locator('.shots li', { has: page.locator(`a[href="${url}"]`) });
    await expect(shot).toContainText('Not used in anything saved');
    await noSidewaysScroll(page);
    await shot.getByText('Delete', { exact: true }).click();
    await page.screenshot({ path: info.outputPath('pictures.png'), fullPage: true });
    await shot.getByRole('checkbox').check();
    await shot.getByRole('button', { name: 'Delete it' }).click();
    await expect(page.getByText('Deleted.')).toBeVisible();
    await expect(shot).toHaveCount(0);
    await page.goto(editor + '/pictures');
    await page.screenshot({ path: info.outputPath('pictures-all.png'), fullPage: true });
    expect(problems).toEqual([]);
  });
}
