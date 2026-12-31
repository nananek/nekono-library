import { test, expect, Page, Route } from '@playwright/test';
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

async function uploadOnly(page: Page, filePath: string, title: string, tag: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(filePath);
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer E2E');
  await page.fill('#up-tags', tag);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await expect(page.locator('#up-open')).toBeVisible();
}

async function waitViewerReady(page: Page) {
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
}

async function waitPageHigh(page: Page, zeroBasedPage: number) {
  await expect(page.locator('#page-input')).toHaveValue(String(zeroBasedPage + 1));
  const image = page.locator('#page-image');
  await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await expect(image).toHaveAttribute('data-high-src', new RegExp(`/pages/${zeroBasedPage + 1}/image\\?w=1600$`));
  await expect(image).toHaveAttribute('src', /^blob:/);
  await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  await waitViewerReady(page);
}

async function waitAnnotationSaved(page: Page) {
  await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');
  await expect(page.locator('#annot-status')).toContainText('保存済み');
}

function waitOpsResponse(page: Page) {
  return page.waitForResponse(
    (resp) => resp.url().includes('/api/v1/books/') && resp.url().endsWith('/ops') && resp.request().method() === 'POST',
  );
}

test('parallel prefetch, hand tool lifecycle, rapid next/prev navigation with annotation', async ({ page }) => {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'connection', {
      configurable: true,
      value: { saveData: false, effectiveType: '4g', downlink: 10 },
    });
  });
  await login(page);
  await uploadOnly(page, path.join(FIXTURES, 'many-pages.pdf'), 'Rapid Navigation E2E', 'rapid-nav');
  await page.evaluate(() => {
    localStorage.setItem('nekono-annotation-settings', JSON.stringify({
      colors: {
        pen: ['#111111', '#222222', '#333333'],
        marker: ['#ffe45c', '#8ddb8d', '#79d7e3', '#ffb05c', '#e78bc4'],
      },
      widths: { pen: [1, 2, 3], marker: [2, 4, 6] },
      colorSlots: { pen: 2, marker: 1 },
      widthSlots: { pen: 2, marker: 0 },
    }));
  });

  // Hold adjacent page images and verify low-res (±1/±2) prefetches start
  // concurrently, while adjacent high-res prefetching stays disabled even on a fast connection.
  let releasePrefetch!: () => void;
  const prefetchGate = new Promise<void>((resolve) => { releasePrefetch = resolve; });
  const seenPrefetchImages = new Set<string>();
  const pendingRoutes = new Set<Promise<void>>();
  const heldPrefetchPattern = /\/api\/v1\/books\/[^/]+\/pages\/([2-5])\/image\?w=(450|1600)$/;
  const holdPrefetch = (route: Route) => {
    seenPrefetchImages.add(route.request().url());
    const pending = (async () => {
      await prefetchGate;
      await route.continue();
    })();
    pendingRoutes.add(pending);
    void pending.finally(() => pendingRoutes.delete(pending));
  };
  const seenPageData = new Set<string>();
  const onRequest = (req: import('@playwright/test').Request) => {
    const match = req.url().match(/\/pages\/(\d+)$/);
    if (match) seenPageData.add(match[1]);
  };
  page.on('request', onRequest);
  await page.route(heldPrefetchPattern, holdPrefetch);
  try {
    await page.click('#up-open');
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await waitPageHigh(page, 0);
    await expect.poll(() => [...seenPrefetchImages].filter((url) => url.endsWith('w=450')).length).toBeGreaterThanOrEqual(2);
    const lowUrls = [...seenPrefetchImages].filter((url) => url.endsWith('w=450'));
    expect(lowUrls.some((url) => url.includes('/pages/2/image'))).toBe(true);
    expect(lowUrls.some((url) => url.includes('/pages/3/image'))).toBe(true);
    await page.waitForTimeout(300);
    expect([...seenPrefetchImages].filter((url) => url.endsWith('w=1600'))).toEqual([]);
    await expect.poll(() => ['2', '3'].every((n) => seenPageData.has(n))).toBe(true);
  } finally {
    releasePrefetch();
    await Promise.allSettled([...pendingRoutes]);
    await page.unroute(heldPrefetchPattern, holdPrefetch);
    page.off('request', onRequest);
  }

  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  const toolbar = page.locator('#annot-toolbar');

  // Initial tool is hand even when annotation settings already exist in localStorage.
  await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
  await expect(page.locator('button[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('#annot-palette-group')).toBeHidden();

  // Selected tool persists across page navigation.
  await page.click('button[data-tool="pen"]');
  await expect(toolbar).toHaveAttribute('data-active-tool', 'pen');
  await page.click('#next-btn');
  await waitPageHigh(page, 1);
  await expect(toolbar).toHaveAttribute('data-active-tool', 'pen');
  await expect(page.locator('button[data-tool="pen"]')).toHaveAttribute('aria-pressed', 'true');

  // Reload resets the tool to hand.
  await page.reload();
  await waitPageHigh(page, 1);
  await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
  await expect(page.locator('button[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');

  // Closing the viewer and reopening the same book resets the tool to hand.
  await page.click('button[data-tool="pen"]');
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
  await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await waitPageHigh(page, 0);
  await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
  await expect(page.locator('button[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');

  // While the next page image is still loading, keep the old page counter/input/URL.
  await page.evaluate(async (id) => {
    const cache = await caches.open('nekono-lowres-pages-v1');
    for (const width of [450, 1600]) {
      const key = new URL(`/__page-cache/${encodeURIComponent(id)}/w=${width}/1`, location.origin).toString();
      await cache.delete(key);
    }
  }, bookId);
  let releaseNavLow!: () => void;
  let releaseNavHigh!: () => void;
  const navLowGate = new Promise<void>((resolve) => { releaseNavLow = resolve; });
  const navHighGate = new Promise<void>((resolve) => { releaseNavHigh = resolve; });
  const navImagePattern = /\/api\/v1\/books\/[^/]+\/pages\/2\/image\?w=(450|1600)$/;
  const holdNavImages = async (route: Route) => {
    if (route.request().url().endsWith('w=450')) await navLowGate;
    else await navHighGate;
    await route.continue();
  };
  await page.route(navImagePattern, holdNavImages);
  await page.click('#next-btn');
  await expect(page.locator('#page-loading')).toBeVisible({ timeout: 5_000 });
  await expect(page.locator('#page-input')).toHaveValue('1');
  await expect(page.locator('#page-indicator')).toHaveText('1 / 8');
  await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/1`);
  releaseNavLow();
  releaseNavHigh();
  await expect(page.locator('#page-input')).toHaveValue('2');
  await expect(page.locator('#page-indicator')).toHaveText('2 / 8');
  await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/2`);
  await waitPageHigh(page, 1);
  await page.unroute(navImagePattern, holdNavImages);
  await page.click('#prev-btn');
  await expect(page.locator('#page-input')).toHaveValue('1');
  await expect(page.locator('#page-indicator')).toHaveText('1 / 8');
  await waitPageHigh(page, 0);

  // Rapid next clicks must not drop any click: page 1 -> page 8 with 7 clicks.
  await page.evaluate(() => {
    const btn = document.getElementById('next-btn') as HTMLButtonElement;
    for (let i = 0; i < 7; i++) btn.click();
  });
  await expect(page.locator('#page-indicator')).toHaveText('8 / 8');
  await page.waitForURL(new RegExp(`#/doc/${bookId}/8$`));
  await waitPageHigh(page, 7);
  await expect(page.locator('#page-input')).toHaveValue('8');

  // Add an annotation on the final page so we can verify page/image/annotation agreement.
  await page.click('button[data-tool="text"]');
  const canvasBox = (await page.locator('#annot-drawing').boundingBox())!;
  await page.mouse.click(canvasBox.x + canvasBox.width * 0.3, canvasBox.y + canvasBox.height * 0.25);
  const inlineEditor = page.locator('#text-inline-editor');
  await expect(inlineEditor).toBeVisible();
  await page.fill('#text-inline-editor', '最終ページ注釈');
  const opsPromise = waitOpsResponse(page);
  await page.keyboard.press('Escape');
  await opsPromise;
  await waitAnnotationSaved(page);
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');

  // Rapid prev clicks: page 8 -> page 1 with 7 clicks.
  await page.evaluate(() => {
    const btn = document.getElementById('prev-btn') as HTMLButtonElement;
    for (let i = 0; i < 7; i++) btn.click();
  });
  await expect(page.locator('#page-indicator')).toHaveText('1 / 8');
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await waitPageHigh(page, 0);
  await expect(page.locator('#page-input')).toHaveValue('1');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '0');

  // Rapid next again: page 1 -> page 8, restoring the final page and its annotation.
  await page.evaluate(() => {
    const btn = document.getElementById('next-btn') as HTMLButtonElement;
    for (let i = 0; i < 7; i++) btn.click();
  });
  await expect(page.locator('#page-indicator')).toHaveText('8 / 8');
  await page.waitForURL(new RegExp(`#/doc/${bookId}/8$`));
  await waitPageHigh(page, 7);
  await expect(page.locator('#page-input')).toHaveValue('8');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');

  const snapshotResp = await page.request.get(`${BASE_URL}/api/v1/books/${bookId}/pages/8`);
  expect(snapshotResp.status()).toBe(200);
  const snapshot = await snapshotResp.json();
  const textElements = snapshot.elements.filter((el: any) => el.type === 'text');
  expect(textElements.some((el: any) => el.text === '最終ページ注釈')).toBe(true);

  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});
