import { test, expect, Page } from '@playwright/test';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');
const META_KEY = 'nekono-lowres-cache-meta-v1';

test.use({ serviceWorkers: 'block' });

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadBook(page: Page, title: string, tag: string, fixture = 'many-pages.pdf') {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, fixture));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer Stall UX E2E');
  await page.fill('#up-tags', tag);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/0$/);
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return bookId;
}

async function closeViewer(page: Page) {
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function cachedCount(page: Page, bookId: string, quality: 'low' | 'high') {
  return page.evaluate(({ key, id, q }) => {
    const meta = JSON.parse(localStorage.getItem(key) || '{"books":{}}');
    return Object.keys(meta.books?.[id]?.qualities?.[q]?.pages || {}).length;
  }, { key: META_KEY, id: bookId, q: quality });
}

async function waitCachedCount(page: Page, bookId: string, quality: 'low' | 'high', expected: number) {
  await expect.poll(() => cachedCount(page, bookId, quality), { timeout: 60_000 }).toBe(expected);
}

async function cacheHighFromContextMenu(page: Page, bookId: string) {
  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await card.click({ button: 'right', position: { x: 40, y: 40 } });
  await expect(page.locator('#book-context-menu')).toBeVisible();
  await page.locator('#book-context-menu [data-action="cache-high"]').click();
  await expect(page.locator('.confirm-modal')).toBeVisible();
  await page.click('#confirm-ok');
  await waitCachedCount(page, bookId, 'high', 8);
}

async function openBookFromLibrary(page: Page, bookId: string) {
  await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/0$`));
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
}

async function cacheStats(page: Page) {
  return page.evaluate(() => (window as any).__nekonoHighResCache.stats());
}

async function clickNextAndWaitHigh(page: Page, expectedPageInput: number): Promise<number> {
  return page.evaluate((expected) => new Promise<number>((resolve, reject) => {
    const started = performance.now();
    const btn = document.getElementById('next-btn') as HTMLButtonElement | null;
    if (!btn) {
      reject(new Error('next button missing'));
      return;
    }
    btn.click();
    const deadline = started + 10_000;
    const tick = () => {
      const input = document.getElementById('page-input') as HTMLInputElement | null;
      const img = document.getElementById('page-image') as HTMLImageElement | null;
      if (input?.value === String(expected) && img?.dataset.quality === 'high' && img.naturalWidth >= 1590) {
        resolve(performance.now() - started);
        return;
      }
      if (performance.now() > deadline) {
        reject(new Error(`timed out waiting for page ${expected}; input=${input?.value} quality=${img?.dataset.quality} width=${img?.naturalWidth}`));
        return;
      }
      requestAnimationFrame(tick);
    };
    tick();
  }), expectedPageInput);
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

test('high-res cached pages skip low-res work and reuse decoded images without re-fetching', async ({ page }) => {
  test.setTimeout(180_000);
  await page.addInitScript(() => {
    try { Object.defineProperty(navigator, 'deviceMemory', { configurable: true, value: undefined }); } catch { /* ignore */ }
    (window as any).__cacheReads = [];
    (window as any).__objectUrlsCreated = 0;
    const originalMatch = Cache.prototype.match;
    Cache.prototype.match = function patchedMatch(request: RequestInfo | URL, options?: CacheQueryOptions) {
      const url = typeof request === 'string' ? request : (request as Request)?.url || String(request);
      (window as any).__cacheReads.push(url);
      return originalMatch.call(this, request, options);
    };
    const originalCreate = URL.createObjectURL.bind(URL);
    URL.createObjectURL = (obj: Blob | MediaSource) => {
      (window as any).__objectUrlsCreated++;
      return originalCreate(obj);
    };
  });
  await login(page);
  const bookId = await uploadBook(page, 'Stall UX Cached High', 'stall-ux-high');
  await waitCachedCount(page, bookId, 'low', 8);
  await closeViewer(page);
  await cacheHighFromContextMenu(page, bookId);

  const lowRequests: string[] = [];
  const highRequests: string[] = [];
  page.on('request', (req) => {
    const url = req.url();
    if (url.includes(`/books/${bookId}/pages/`) && url.includes('/image?w=450')) lowRequests.push(url);
    if (url.includes(`/books/${bookId}/pages/`) && url.includes('/image?w=1600')) highRequests.push(url);
  });
  await page.evaluate(() => {
    (window as any).__cacheReads = [];
    (window as any).__objectUrlsCreated = 0;
  });
  await openBookFromLibrary(page, bookId);
  await expect.poll(() => page.locator('#page-image').evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  expect(lowRequests).toEqual([]);
  expect(highRequests).toEqual([]);
  const firstReads: string[] = await page.evaluate(() => (window as any).__cacheReads.slice());
  expect(firstReads.some((url) => url.includes('/w=1600/0'))).toBe(true);
  expect(firstReads.some((url) => url.includes('/w=450/'))).toBe(false);
  const statsFirst = await cacheStats(page);
  expect(statsFirst.entries).toBeGreaterThanOrEqual(1);
  expect(statsFirst.decodes).toBeGreaterThanOrEqual(1);
  expect(statsFirst.lowSkips).toBeGreaterThanOrEqual(1);
  expect(statsFirst.maxPages).toBeGreaterThanOrEqual(20);
  expect(statsFirst.maxPages).toBeLessThanOrEqual(30);
  expect(statsFirst.deviceMemory).toBeNull();
  expect(statsFirst.bytes).toBeGreaterThan(0);
  expect(statsFirst.bytes).toBeLessThanOrEqual(statsFirst.maxBytes);

  await page.evaluate(() => {
    (window as any).__cacheReads = [];
    (window as any).__objectUrlsCreated = 0;
  });
  const firstHighMs = await clickNextAndWaitHigh(page, 2);
  expect(lowRequests).toEqual([]);
  expect(highRequests).toEqual([]);
  const secondReads: string[] = await page.evaluate(() => (window as any).__cacheReads.slice());
  expect(secondReads.some((url) => url.includes('/w=1600/1'))).toBe(true);
  expect(secondReads.some((url) => url.includes('/w=450/'))).toBe(false);
  const statsSecond = await cacheStats(page);
  expect(statsSecond.entries).toBe(2);
  expect(statsSecond.decodes).toBe(2);
  expect(statsSecond.lowSkips).toBeGreaterThanOrEqual(2);

  await page.evaluate(() => {
    (window as any).__cacheReads = [];
    (window as any).__objectUrlsCreated = 0;
  });
  const prevStarted = Date.now();
  await page.click('#prev-btn');
  await expect(page.locator('#page-input')).toHaveValue('1');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high');
  await expect.poll(() => page.locator('#page-image').evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  const cachedReturnMs = Date.now() - prevStarted;
  const thirdReads: string[] = await page.evaluate(() => (window as any).__cacheReads.slice());
  const thirdObjectUrls = await page.evaluate(() => (window as any).__objectUrlsCreated as number);
  expect(thirdReads).toEqual([]);
  expect(thirdObjectUrls).toBe(0);
  expect(lowRequests).toEqual([]);
  expect(highRequests).toEqual([]);
  const statsThird = await cacheStats(page);
  expect(statsThird.hits).toBeGreaterThanOrEqual(1);
  expect(statsThird.decodes).toBe(statsSecond.decodes);
  expect(statsThird.bytes).toBeLessThanOrEqual(statsThird.maxBytes);
  test.info().annotations.push({ type: 'timing', description: `firstHighMs=${firstHighMs.toFixed(1)} cachedReturnMs=${cachedReturnMs}` });
  expect(cachedReturnMs).toBeLessThan(180);
  expect(firstHighMs).toBeLessThan(500);
  await deleteBook(page, bookId);
});

test('decoded high-res LRU respects explicit small deviceMemory and evicts old pages', async ({ page }) => {
  test.setTimeout(180_000);
  await page.addInitScript(() => {
    try { Object.defineProperty(navigator, 'deviceMemory', { configurable: true, value: 1 }); } catch { /* ignore */ }
  });
  await login(page);
  const bookId = await uploadBook(page, 'Stall UX Small Memory', 'stall-ux-lru');
  await waitCachedCount(page, bookId, 'low', 8);
  await closeViewer(page);
  await cacheHighFromContextMenu(page, bookId);
  await openBookFromLibrary(page, bookId);
  const initial = await cacheStats(page);
  expect(initial.maxPages).toBeGreaterThanOrEqual(6);
  expect(initial.maxPages).toBeLessThanOrEqual(12);
  expect(initial.deviceMemory).toBe(1);

  for (let pageNumber = 2; pageNumber <= 8; pageNumber++) {
    await clickNextAndWaitHigh(page, pageNumber);
  }
  const afterForward = await cacheStats(page);
  expect(afterForward.entries).toBeLessThanOrEqual(afterForward.maxPages);
  expect(afterForward.evictions).toBeGreaterThanOrEqual(2);
  expect(afterForward.decodes).toBeGreaterThanOrEqual(8);
  expect(afterForward.bytes).toBeLessThanOrEqual(afterForward.maxBytes);

  const hitsBefore = afterForward.hits;
  await page.click('#prev-btn');
  await expect(page.locator('#page-input')).toHaveValue('7');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high');
  await expect.poll(async () => (await cacheStats(page)).hits).toBeGreaterThan(hitsBefore);
  const afterBack = await cacheStats(page);
  expect(afterBack.decodes).toBe(afterForward.decodes);

  const evictionsBeforeReturn = afterBack.evictions;
  const decodesBeforeReturn = afterBack.decodes;
  await page.evaluate(() => {
    const input = document.getElementById('page-input') as HTMLInputElement;
    input.value = '1';
    input.dispatchEvent(new Event('change', { bubbles: true }));
  });
  await expect(page.locator('#page-input')).toHaveValue('1');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high');
  await expect.poll(async () => (await cacheStats(page)).decodes).toBeGreaterThan(decodesBeforeReturn);
  const afterReturn = await cacheStats(page);
  expect(afterReturn.evictions).toBeGreaterThan(evictionsBeforeReturn);
  expect(afterReturn.entries).toBeLessThanOrEqual(afterReturn.maxPages);
  expect(afterReturn.bytes).toBeLessThanOrEqual(afterReturn.maxBytes);
  test.info().annotations.push({ type: 'cache', description: JSON.stringify(afterReturn) });
  await deleteBook(page, bookId);
});

test('same-size page changes do not reassign annotation canvas buffers', async ({ page }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    (window as any).__canvasDimensionWrites = { width: 0, height: 0 };
    for (const prop of ['width', 'height'] as const) {
      const desc = Object.getOwnPropertyDescriptor(HTMLCanvasElement.prototype, prop)!;
      Object.defineProperty(HTMLCanvasElement.prototype, prop, {
        configurable: true,
        get() { return desc.get!.call(this); },
        set(value: number) {
          (window as any).__canvasDimensionWrites[prop]++;
          desc.set!.call(this, value);
        },
      });
    }
  });
  await login(page);
  const bookId = await uploadBook(page, 'Stall UX Canvas Resize', 'stall-ux-canvas');
  await waitCachedCount(page, bookId, 'low', 8);
  await page.waitForTimeout(200);
  const writesBefore = await page.evaluate(() => ({ ...(window as any).__canvasDimensionWrites }));
  await clickNextAndWaitHigh(page, 2);
  await page.waitForTimeout(250);
  const writesAfter = await page.evaluate(() => ({ ...(window as any).__canvasDimensionWrites }));
  expect(writesAfter).toEqual(writesBefore);
  const canvasSize = await page.locator('#annot-drawing').evaluate((el: HTMLCanvasElement) => ({ width: el.width, height: el.height }));
  expect(canvasSize.width).toBeGreaterThan(0);
  expect(canvasSize.height).toBeGreaterThan(0);
  await deleteBook(page, bookId);
});

test('stale clicks and keys during a main-thread stall are dropped while normal rapid clicks still advance', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadBook(page, 'Stall UX Input Guard', 'stall-ux-input');
  await waitCachedCount(page, bookId, 'low', 8);
  await page.waitForTimeout(150);

  await page.evaluate(() => new Promise<void>((resolve) => {
    const started = performance.now();
    window.setTimeout(() => {
      const next = document.getElementById('next-btn') as HTMLButtonElement | null;
      next?.click();
      next?.click();
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
      resolve();
    }, 40);
    while (performance.now() - started < 450) { /* intentionally block the main thread */ }
  }));
  await page.waitForTimeout(220);
  await expect(page.locator('#page-input')).toHaveValue('1');
  await expect(page.locator('#page-indicator')).toHaveText('1 / 8');
  await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/0`);

  await page.evaluate(() => {
    const btn = document.getElementById('next-btn') as HTMLButtonElement;
    for (let i = 0; i < 5; i++) btn.click();
  });
  await expect(page.locator('#page-indicator')).toHaveText('6 / 8', { timeout: 15_000 });
  await expect(page.locator('#page-input')).toHaveValue('6');
  await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/5`);

  await page.evaluate(() => new Promise<void>((resolve) => {
    const started = performance.now();
    window.setTimeout(() => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true }));
      resolve();
    }, 40);
    while (performance.now() - started < 400) { /* intentionally block the main thread */ }
  }));
  await page.waitForTimeout(220);
  await expect(page.locator('#page-input')).toHaveValue('6');
  await expect(page.locator('#page-indicator')).toHaveText('6 / 8');
  await deleteBook(page, bookId);
});
