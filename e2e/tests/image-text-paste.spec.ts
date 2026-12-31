import { test, expect, Page } from '@playwright/test';
import fs from 'node:fs/promises';
import crypto from 'node:crypto';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');
const PNG_PATH = path.join(FIXTURES, 'annot-image.png');
const JPG_PATH = path.join(FIXTURES, 'annot-image.jpg');
const WEBP_PATH = path.join(FIXTURES, 'annot-image.webp');

test.use({ serviceWorkers: 'block', viewport: { width: 1280, height: 800 } });

function sha256(data: Buffer): string {
  return crypto.createHash('sha256').update(data).digest('hex');
}

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function waitPendingZero(page: Page) {
  await expect.poll(async () => page.locator('#annot-status').getAttribute('data-pending')).toBe('0');
  await expect.poll(async () => page.locator('#annot-status').getAttribute('data-failed')).toBe('0');
}

async function pageSnapshot(page: Page, bookId: string): Promise<any> {
  const res = await page.request.get(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}/pages/1`);
  expect(res.status()).toBe(200);
  return res.json();
}

async function canvasPixelAt(page: Page, xPt: number, yPt: number, pageWidth: number, pageHeight: number) {
  return page.locator('#annot-committed').evaluate((canvas: HTMLCanvasElement, arg) => {
    const ctx = canvas.getContext('2d');
    if (!ctx) return { r: 0, g: 0, b: 0, a: 0 };
    const x = Math.max(0, Math.min(canvas.width - 1, Math.floor((arg.xPt / arg.pageWidth) * canvas.width)));
    const y = Math.max(0, Math.min(canvas.height - 1, Math.floor((arg.yPt / arg.pageHeight) * canvas.height)));
    const d = ctx.getImageData(x, y, 1, 1).data;
    return { r: d[0], g: d[1], b: d[2], a: d[3] };
  }, { xPt, yPt, pageWidth, pageHeight });
}

test('image file, paste button, paste events, persistence, export and 320px toolbar', async ({ page, context }) => {
  test.setTimeout(180_000);
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: new URL(BASE_URL).origin });
  await login(page);

  // Upload the 2-page scan fixture and open the viewer.
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'image-paste-book.zip'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', '画像貼り付け E2E');
  await page.fill('#up-folder', 'E2E/画像');
  await page.fill('#up-tags', 'image-paste');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/);
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);

  const assetResponses: { url: string; status: number; contentType: string }[] = [];
  page.on('response', (res) => {
    if (/\/api\/v1\/books\/[^/]+\/assets\/[0-9a-f]{64}$/.test(res.url())) {
      assetResponses.push({ url: res.url(), status: res.status(), contentType: res.headers()['content-type'] || '' });
    }
  });

  // Toolbar: hidden image file input and explicit paste button.
  const fileInput = page.locator('#annot-image-input');
  await expect(fileInput).toHaveAttribute('accept', 'image/png,image/jpeg,image/webp');
  await expect(fileInput).toHaveAttribute('hidden', '');
  await expect(fileInput).toHaveAttribute('multiple', '');
  await expect(page.locator('#annot-image-btn')).toHaveAttribute('data-tool', 'image');
  await expect(page.locator('#annot-image-btn')).toHaveAttribute('aria-label', '画像');
  await expect(page.locator('#annot-paste-btn')).toHaveAttribute('aria-label', '貼り付け');
  await expect(page.locator('#annot-paste-btn svg')).toHaveCount(1);
  const pageData = await pageSnapshot(page, bookId);
  const pageWidth = Number(pageData.width_pt);
  const pageHeight = Number(pageData.height_pt);

  const pngBytes = await fs.readFile(PNG_PATH);
  const jpgBytes = await fs.readFile(JPG_PATH);
  const webpBytes = await fs.readFile(WEBP_PATH);
  const pngSha = sha256(pngBytes);
  const jpgSha = sha256(jpgBytes);
  const webpSha = sha256(webpBytes);

  // 1) Image tool opens the file chooser and inserts a centered PNG annotation.
  const imageChooserPromise = page.waitForEvent('filechooser');
  await page.click('#annot-image-btn');
  const imageChooser = await imageChooserPromise;
  await imageChooser.setFiles(PNG_PATH);
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
  await waitPendingZero(page);
  let snap = await pageSnapshot(page, bookId);
  let pngEl = snap.elements.find((el: any) => el.type === 'image' && el.attachment === pngSha);
  expect(pngEl).toBeTruthy();
  expect(pngEl.frame[2]).toBeCloseTo(12, 1);
  expect(pngEl.frame[3]).toBeCloseTo(8, 1);
  expect(pngEl.frame[2]).toBeLessThanOrEqual(pageWidth * 0.8 + 0.5);
  expect(pngEl.frame[3]).toBeLessThanOrEqual(pageHeight * 0.8 + 0.5);
  expect(Math.abs(pngEl.frame[0] + pngEl.frame[2] / 2 - pageWidth / 2)).toBeLessThanOrEqual(1);
  expect(Math.abs(pngEl.frame[1] + pngEl.frame[3] / 2 - pageHeight / 2)).toBeLessThanOrEqual(1);
  await expect.poll(() => assetResponses.some((r) => r.url.endsWith(`/assets/${pngSha}`) && r.status === 200 && r.contentType === 'image/png')).toBe(true);
  await expect.poll(async () => {
    const px = await canvasPixelAt(page, pngEl.frame[0] + pngEl.frame[2] / 2, pngEl.frame[1] + pngEl.frame[3] / 2, pageWidth, pageHeight);
    return px.a > 200 && px.b > 150 && px.g > 100;
  }).toBe(true);

  // 2) Selecting multiple files inserts each one with a stagger offset; WebP keeps transparency.
  await fileInput.setInputFiles([JPG_PATH, WEBP_PATH]);
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
  await waitPendingZero(page);
  snap = await pageSnapshot(page, bookId);
  const jpgEl = snap.elements.find((el: any) => el.type === 'image' && el.attachment === jpgSha);
  const webpEl = snap.elements.find((el: any) => el.type === 'image' && el.attachment === webpSha);
  expect(jpgEl).toBeTruthy();
  expect(webpEl).toBeTruthy();
  expect(jpgEl.frame[2]).toBeCloseTo(16, 1);
  expect(jpgEl.frame[3]).toBeCloseTo(10, 1);
  expect(webpEl.frame[2]).toBeCloseTo(16, 1);
  expect(webpEl.frame[3]).toBeCloseTo(12, 1);
  expect(Math.abs(jpgEl.frame[0] - webpEl.frame[0])).toBeGreaterThanOrEqual(5);
  await expect.poll(() => assetResponses.some((r) => r.url.endsWith(`/assets/${jpgSha}`) && r.status === 200 && r.contentType === 'image/jpeg')).toBe(true);
  await expect.poll(() => assetResponses.some((r) => r.url.endsWith(`/assets/${webpSha}`) && r.status === 200 && r.contentType === 'image/webp')).toBe(true);
  await expect.poll(async () => {
    const left = await canvasPixelAt(page, webpEl.frame[0] + webpEl.frame[2] * 0.25, webpEl.frame[1] + webpEl.frame[3] / 2, pageWidth, pageHeight);
    const right = await canvasPixelAt(page, webpEl.frame[0] + webpEl.frame[2] * 0.75, webpEl.frame[1] + webpEl.frame[3] / 2, pageWidth, pageHeight);
    return left.a > 200 && left.r > 180 && left.b > 140 && right.a === 0;
  }).toBe(true);

  // Latest image is selected with the existing selection overlay; edit is hidden for images.
  await expect(page.locator('#text-selection-box')).toBeVisible();
  await expect(page.locator('#text-edit-btn')).toHaveClass(/hidden/);
  await expect(page.locator('#text-delete-btn')).toHaveAttribute('aria-label', '画像を削除');
  await page.click('#text-delete-btn');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '2');
  await waitPendingZero(page);
  snap = await pageSnapshot(page, bookId);
  expect(snap.elements.some((el: any) => el.id === webpEl.id)).toBe(false);

  // 3) Paste button reads an image from the clipboard.
  await page.evaluate(async () => {
    const canvas = document.createElement('canvas');
    canvas.width = 10;
    canvas.height = 10;
    const ctx = canvas.getContext('2d')!;
    ctx.fillStyle = '#22aa44';
    ctx.fillRect(0, 0, 10, 10);
    const blob = await new Promise<Blob>((resolve) => canvas.toBlob((b) => resolve(b!), 'image/png'));
    await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
  });
  await page.click('#annot-paste-btn');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
  await waitPendingZero(page);
  snap = await pageSnapshot(page, bookId);
  const pastedImage = snap.elements.find((el: any) => el.type === 'image' && el.attachment !== pngSha && el.attachment !== jpgSha);
  expect(pastedImage).toBeTruthy();
  expect(pastedImage.frame[2]).toBeCloseTo(10, 1);
  expect(pastedImage.frame[3]).toBeCloseTo(10, 1);
  await expect.poll(() => assetResponses.some((r) => r.url.endsWith(`/assets/${pastedImage.attachment}`) && r.status === 200)).toBe(true);
  await expect.poll(async () => {
    const px = await canvasPixelAt(page, pastedImage.frame[0] + 5, pastedImage.frame[1] + 5, pageWidth, pageHeight);
    return px.a > 200 && px.g > px.r + 40 && px.g > px.b + 30;
  }).toBe(true);

  // 4) Paste button reads text and applies the current text style with left alignment.
  await page.click('[data-tool="text"]');
  await page.selectOption('#annot-font-family', 'serif');
  await page.fill('#annot-font-size', '14');
  await page.locator('#annot-text-toolbar-color').evaluate((el: HTMLInputElement) => {
    el.value = '#a33a2c';
    el.dispatchEvent(new Event('input', { bubbles: true }));
  });
  await page.evaluate(() => navigator.clipboard.writeText('貼り付けテキスト\n2行目'));
  await page.click('#annot-paste-btn');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '4');
  await waitPendingZero(page);
  snap = await pageSnapshot(page, bookId);
  const pastedText = snap.elements.find((el: any) => el.type === 'text' && el.text === '貼り付けテキスト\n2行目');
  expect(pastedText).toBeTruthy();
  expect(pastedText.font).toBe('serif');
  expect(pastedText.font_size).toBe(14);
  expect(pastedText.align).toBe('left');
  expect(pastedText.color[0]).toBeCloseTo(0xa3 / 255, 2);
  expect(pastedText.frame[2]).toBeLessThanOrEqual(pageWidth * 0.8 + 0.5);
  expect(pastedText.frame[3]).toBeLessThanOrEqual(pageHeight * 0.8 + 0.5);
  expect(Math.abs(pastedText.frame[0] + pastedText.frame[2] / 2 - pageWidth / 2)).toBeLessThanOrEqual(1);
  expect(Math.abs(pastedText.frame[1] + pastedText.frame[3] / 2 - pageHeight / 2)).toBeLessThanOrEqual(1);

  // 5) Normal paste event: text on the viewer becomes a new text annotation.
  await page.evaluate(() => {
    const dt = new DataTransfer();
    dt.setData('text/plain', '通常ペースト\n改行2');
    document.getElementById('annot-drawing')!.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt }));
  });
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '5');
  await waitPendingZero(page);
  snap = await pageSnapshot(page, bookId);
  expect(snap.elements.some((el: any) => el.type === 'text' && el.text === '通常ペースト\n改行2')).toBe(true);

  // Inline editor keeps normal paste behavior: no new annotation is created.
  const canvasBox = (await page.locator('#annot-drawing').boundingBox())!;
  await page.mouse.click(canvasBox.x + canvasBox.width * 0.08, canvasBox.y + canvasBox.height * 0.92);
  await expect(page.locator('#text-inline-editor')).toBeVisible();
  await page.locator('#text-inline-editor').evaluate((el) => {
    const dt = new DataTransfer();
    dt.setData('text/plain', 'エディタ内');
    el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt }));
  });
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '5');
  await page.keyboard.press('Escape');
  await expect(page.locator('#text-inline-editor')).toBeHidden();

  // 6) Normal paste event: image file on the viewer is uploaded and inserted.
  const pngB64 = pngBytes.toString('base64');
  await page.evaluate((b64) => {
    const bin = atob(b64);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    const file = new File([bytes], 'pasted.png', { type: 'image/png' });
    const dt = new DataTransfer();
    dt.items.add(file);
    document.getElementById('annot-drawing')!.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt }));
  }, pngB64);
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '6');
  await waitPendingZero(page);
  snap = await pageSnapshot(page, bookId);
  const imageEls = snap.elements.filter((el: any) => el.type === 'image');
  expect(imageEls).toHaveLength(4);
  const pastedPngEl = imageEls.find((el: any) => el.attachment === pngSha && el.id !== pngEl.id);
  expect(pastedPngEl).toBeTruthy();

  // 7) Move a selected image using the image tool (existing move + ops path).
  await page.click('[data-tool="image"]');
  const moveBox = (await page.locator('#annot-drawing').boundingBox())!;
  const beforeMove = (await pageSnapshot(page, bookId)).elements.find((el: any) => el.id === pngEl.id);
  const centerClientX = moveBox.x + ((beforeMove.frame[0] + beforeMove.frame[2] / 2) / pageWidth) * moveBox.width;
  const centerClientY = moveBox.y + ((beforeMove.frame[1] + beforeMove.frame[3] / 2) / pageHeight) * moveBox.height;
  await page.mouse.move(centerClientX, centerClientY);
  await page.mouse.down();
  await page.mouse.move(centerClientX + 20, centerClientY + 12, { steps: 4 });
  await page.mouse.up();
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '6');
  await waitPendingZero(page);
  const afterMove = (await pageSnapshot(page, bookId)).elements.find((el: any) => el.id === pngEl.id);
  expect(afterMove.frame[0]).toBeGreaterThan(beforeMove.frame[0] + 1);
  expect(afterMove.frame[1]).toBeGreaterThan(beforeMove.frame[1] + 0.5);
  pngEl = afterMove;

  // 8) Persistence after reload.
  await page.reload();
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/);
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '6');
  await expect.poll(async () => {
    const px = await canvasPixelAt(page, pngEl.frame[0] + pngEl.frame[2] / 2, pngEl.frame[1] + pngEl.frame[3] / 2, pageWidth, pageHeight);
    return px.a > 200 && px.b > 150 && px.g > 100;
  }).toBe(true);

  // 9) Mobile 320px toolbar: no horizontal overflow, controls stay in viewport, at most two rows.
  for (const width of [320, 390]) {
    await page.setViewportSize({ width, height: 700 });
    await page.waitForTimeout(250);
    const metrics = await page.evaluate(() => {
      const buttons = Array.from(document.querySelectorAll('#annot-toolbar button, .viewer-pagebar button, #page-input'));
      const toolbar = document.getElementById('annot-toolbar')!;
      const rows = new Set(Array.from(toolbar.querySelectorAll('button:not(.hidden)')).map((el) => Math.round(el.getBoundingClientRect().top)));
      return {
        vw: window.innerWidth,
        docSW: document.documentElement.scrollWidth,
        rows: rows.size,
        outside: buttons.filter((el) => {
          const r = el.getBoundingClientRect();
          return r.left < -1 || r.right > window.innerWidth + 1;
        }).length,
      };
    });
    expect(metrics.docSW).toBeLessThanOrEqual(metrics.vw + 1);
    expect(metrics.outside).toBe(0);
    expect(metrics.rows).toBeLessThanOrEqual(2);
  }
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.waitForTimeout(200);

  // 10) Exported annotated PDF contains the annotation image XObjects.
  await page.click('#close-viewer');
  await page.waitForURL(/#\/$/);
  await page.click('#view-list');
  const row = page.locator('.book-row').filter({ hasText: '画像貼り付け E2E' });
  await expect(row).toBeVisible();
  await row.click({ button: 'right' });
  const downloadPromise = page.waitForEvent('download', { timeout: 60_000 });
  await page.locator('#book-context-menu [data-action="export"]').click();
  await expect(page.locator('#export-status')).toBeVisible();
  const download = await downloadPromise;
  const downloadPath = await download.path();
  expect(downloadPath).toBeTruthy();
  const pdfBytes = await fs.readFile(downloadPath as string);
  expect(pdfBytes.subarray(0, 5).toString()).toBe('%PDF-');
  expect(pdfBytes.includes(Buffer.from('/Subtype/Image'))).toBe(true);
  expect(pdfBytes.includes(Buffer.from('Width 12')) || pdfBytes.includes(Buffer.from('Width 16')) || pdfBytes.includes(Buffer.from('Width 10'))).toBe(true);
  await expect(page.locator('#export-status')).toContainText('完了');
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});
