import { test, expect, Page, BrowserContext } from '@playwright/test';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block' });

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadAndOpen(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer Viewport');
  await page.fill('#up-tags', 'viewer-viewport');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/0$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

async function touchDragBackground(context: BrowserContext, page: Page, dx: number, dy: number) {
  const stage = (await page.locator('#page-stage').boundingBox())!;
  const x = Math.max(20, Math.min(60, stage.x + stage.width / 2));
  const y = Math.max(80, stage.y + stage.height - 20);
  const cdp = await context.newCDPSession(page);
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y, id: 1 }] });
  for (let i = 1; i <= 5; i++) {
    await cdp.send('Input.dispatchTouchEvent', {
      type: 'touchMove',
      touchPoints: [{ x: x + (dx * i) / 5, y: y + (dy * i) / 5, id: 1 }],
    });
    await page.waitForTimeout(16);
  }
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  await page.waitForTimeout(150);
  await cdp.detach();
}

async function viewerMetrics(page: Page) {
  return page.evaluate(() => ({
    innerHeight: window.innerHeight,
    docScrollHeight: document.documentElement.scrollHeight,
    bodyScrollHeight: document.body.scrollHeight,
    bodyOverflow: getComputedStyle(document.body).overflow,
    bodyHeight: document.body.getBoundingClientRect().height,
    viewerBottom: document.querySelector('.viewer')?.getBoundingClientRect().bottom ?? 0,
    viewerOpen: document.body.classList.contains('viewer-open'),
    scrollY: window.scrollY,
  }));
}

test('viewer is pinned to the visual viewport without outer scroll', async ({ page, context }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadAndOpen(page, 'Viewer Viewport Book');

  for (const viewport of [
    { width: 320, height: 640 },
    { width: 360, height: 640 },
    { width: 390, height: 844 },
    { width: 412, height: 915 },
  ]) {
    await page.setViewportSize(viewport);
    const tag = `${viewport.width}x${viewport.height}`;
    await page.evaluate(() => window.scrollTo(0, 0));

    const before = await viewerMetrics(page);
    expect(before.viewerOpen, tag).toBe(true);
    expect(before.docScrollHeight, tag).toBeLessThanOrEqual(before.innerHeight + 1);
    expect(before.bodyOverflow, tag).toBe('hidden');
    expect(before.viewerBottom, tag).toBeLessThanOrEqual(before.innerHeight + 1);

    await page.mouse.move(Math.min(20, viewport.width / 2), Math.max(120, viewport.height - 40));
    await page.mouse.wheel(0, 400);
    await page.waitForTimeout(100);
    const afterWheel = await viewerMetrics(page);
    expect(afterWheel.scrollY, tag).toBe(before.scrollY);
    expect(afterWheel.docScrollHeight, tag).toBeLessThanOrEqual(afterWheel.innerHeight + 1);

    await touchDragBackground(context, page, 0, 140);
    const afterTouch = await viewerMetrics(page);
    expect(afterTouch.scrollY, tag).toBe(before.scrollY);
    expect(afterTouch.docScrollHeight, tag).toBeLessThanOrEqual(afterTouch.innerHeight + 1);
  }

  // Returning to the library releases the body lock and restores normal scrolling.
  await page.setViewportSize({ width: 412, height: 915 });
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
  await page.goto('/');
  await expect(page.locator(`.book-card[data-book-id="${bookId}"]`)).toBeVisible();
  const library = await page.evaluate(() => ({
    viewerOpen: document.body.classList.contains('viewer-open'),
    overflow: getComputedStyle(document.body).overflow,
    minHeight: getComputedStyle(document.body).minHeight,
  }));
  expect(library.viewerOpen).toBe(false);
  expect(library.overflow).not.toBe('hidden');
  expect(library.minHeight).not.toBe('0px');

  await deleteBook(page, bookId);
});
