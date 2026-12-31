import { test, expect, Page, Route } from '@playwright/test';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');
const CACHE_NAME = 'nekono-lowres-pages-v1';
const META_KEY = 'nekono-lowres-cache-meta-v1';
const SETTINGS_KEY = 'nekono-lowres-cache-settings-v1';

test.use({ serviceWorkers: 'block' });

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadBook(page: Page, filePath: string, title: string, tag: string, open = true): Promise<string | null> {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(filePath);
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Cache E2E');
  await page.fill('#up-tags', tag);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await expect(page.locator('#up-open')).toBeVisible();
  if (!open) return null;
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return bookId;
}

async function closeViewer(page: Page) {
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function openCacheTab(page: Page) {
  await page.click('#settings-button');
  await expect(page.locator('#settings-panel-general')).toBeVisible();
  await page.click('#settings-tab-cache');
  await expect(page.locator('#settings-panel-cache')).toBeVisible();
}

async function deleteBookViaApi(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

async function metaCounts(page: Page, bookId: string, quality: 'low' | 'high') {
  return page.evaluate(({ key, id, q }) => {
    const meta = JSON.parse(localStorage.getItem(key) || '{"books":{}}');
    return Object.keys(meta.books?.[id]?.qualities?.[q]?.pages || {}).length;
  }, { key: META_KEY, id: bookId, q: quality });
}

async function waitCachedCount(page: Page, bookId: string, quality: 'low' | 'high', expected: number) {
  await expect.poll(() => metaCounts(page, bookId, quality), { timeout: 20_000 }).toBe(expected);
}

async function cacheConsistency(page: Page) {
  return page.evaluate(async ({ cacheName, metaKey }) => {
    const meta = JSON.parse(localStorage.getItem(metaKey) || '{"books":{}}');
    const expected = [];
    for (const [bookId, book] of Object.entries<any>(meta.books || {})) {
      for (const quality of ['low', 'high']) {
        for (const page of Object.keys(book?.qualities?.[quality]?.pages || {})) {
          const width = quality === 'high' ? 1600 : 450;
          expected.push(new URL(`/__page-cache/${encodeURIComponent(bookId)}/w=${width}/${page}`, location.origin).toString());
        }
      }
    }
    expected.sort();
    const cache = await caches.open(cacheName);
    const actual = (await cache.keys()).map((req) => req.url).sort();
    return {
      metaPages: expected.length,
      actualKeys: actual,
      expectedKeys: expected,
      match: expected.length === actual.length && expected.every((value, i) => value === actual[i]),
    };
  }, { cacheName: CACHE_NAME, metaKey: META_KEY });
}

test('context menu low cache shows progress for an already-running background job', async ({ page }) => {
  await login(page);
  const delayLow = async (route: Route) => {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    await route.continue();
  };
  const lowPattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=450$/;
  await page.route(lowPattern, delayLow);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'many-pages.pdf'), 'Background Progress Book', 'bg-progress'))!;
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await closeViewer(page);

  // The viewer started background low-res caching before closing; context menu must attach to it.
  const badge = page.locator('#notification-button [data-notification-badge]');
  await expect(badge).toBeVisible({ timeout: 2_000 });
  await expect(badge).toHaveText('1');
  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await card.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="cache-low"]').click();
  await expect(page.locator('#notification-button')).toHaveAttribute('aria-expanded', 'false');
  await page.click('#notification-button');
  const panel = page.locator('#notification-panel');
  await expect(panel).toBeVisible();
  const item = panel.locator('.notification-item[data-notification-type="cache-job"]').filter({ hasText: 'Background Progress Book' });
  await expect(item).toBeVisible({ timeout: 2_000 });
  await expect(item).toContainText('低画質');
  await expect(item.locator('[data-notification-pages]')).toContainText(/\d+\/8 ページ/);
  await expect(item).toHaveAttribute('data-status', 'done', { timeout: 20_000 });
  await expect(item.locator('[data-notification-pages]')).toHaveText('8/8 ページ');
  await expect(item.locator('[data-notification-percent]')).toHaveText('100%');
  await expect(item.locator('[data-notification-failed]')).toHaveText('失敗 0');
  await expect(item.locator('[data-notification-status]')).toHaveText('完了');
  await expect(page.locator('[data-cache-progress]')).toHaveCount(0);
  await waitCachedCount(page, bookId, 'low', 8);
  const consistency = await cacheConsistency(page);
  expect(consistency.match).toBe(true);
  expect(consistency.metaPages).toBe(8);
  await page.unroute(lowPattern, delayLow);
  await deleteBookViaApi(page, bookId);
});

test('viewer releases Blob object URLs when closing', async ({ page }) => {
  await page.addInitScript(() => {
    const active = new Set();
    const originalCreate = URL.createObjectURL.bind(URL);
    const originalRevoke = URL.revokeObjectURL.bind(URL);
    URL.createObjectURL = (obj: Blob | MediaSource) => {
      const url = originalCreate(obj);
      active.add(url);
      return url;
    };
    URL.revokeObjectURL = (url: string) => {
      active.delete(url);
      return originalRevoke(url);
    };
    (window as any).__activeBlobUrls = active;
  });
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Blob Cleanup Book', 'blob-cleanup'))!;
  await waitCachedCount(page, bookId, 'low', 2);
  const highPattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=1600$/;
  const abortHigh = (route: Route) => route.abort();
  await page.route(highPattern, abortHigh);
  await closeViewer(page);
  await expect.poll(() => page.evaluate(() => (window as any).__activeBlobUrls.size)).toBe(0);

  await page.reload();
  await expect(page.locator('#upload-button')).toBeVisible();
  await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|low-fallback)$/);
  await expect.poll(() => page.locator('#page-image').evaluate((el: HTMLImageElement) => el.naturalWidth)).toBe(450);
  await expect.poll(() => page.evaluate(() => (window as any).__activeBlobUrls.size)).toBeGreaterThan(0);
  await closeViewer(page);
  await expect.poll(() => page.evaluate(() => (window as any).__activeBlobUrls.size)).toBe(0);
  await page.unroute(highPattern, abortHigh);
  await deleteBookViaApi(page, bookId);
});

test('startup reconcile removes orphan cache keys and repairs metadata', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Reconcile Book', 'reconcile'))!;
  await waitCachedCount(page, bookId, 'low', 2);
  await closeViewer(page);
  await page.evaluate(async ({ id }) => {
    const cache = await caches.open('nekono-lowres-pages-v1');
    const orphanUrl = new URL('/__page-cache/orphan-book/w=450/0', location.origin).toString();
    await cache.put(orphanUrl, new Response(new Blob(['orphan'], { type: 'image/jpeg' }), { headers: { 'Content-Type': 'image/jpeg' } }));
    const missingUrl = new URL(`/__page-cache/${encodeURIComponent(id)}/w=450/1`, location.origin).toString();
    await cache.delete(missingUrl);
  }, { id: bookId });
  await page.reload();
  await expect(page.locator('#upload-button')).toBeVisible();
  await expect.poll(async () => {
    const result = await cacheConsistency(page);
    return result.match && result.metaPages === 1 && !result.actualKeys.some((key) => key.includes('orphan-book'));
  }).toBe(true);
  const consistency = await cacheConsistency(page);
  expect(consistency.actualKeys.some((key) => key.includes('orphan-book'))).toBe(false);
  expect(consistency.metaPages).toBe(1);
  expect(consistency.actualKeys).toHaveLength(1);
  await deleteBookViaApi(page, bookId);
});

test('concurrent cache writes in two tabs keep metadata and Cache Storage consistent', async ({ page, context }) => {
  await login(page);
  const bookA = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Concurrent Tab A', 'tab-a'))!;
  await closeViewer(page);
  const bookB = (await uploadBook(page, path.join(FIXTURES, 'evict-b.pdf'), 'Concurrent Tab B', 'tab-b'))!;
  await closeViewer(page);
  await page.evaluate(async () => {
    await caches.delete('nekono-lowres-pages-v1');
    localStorage.removeItem('nekono-lowres-cache-meta-v1');
    localStorage.removeItem('nekono-page-cache-generation-v1');
    localStorage.removeItem('nekono-page-cache-lock-v1');
  });
  await page.reload();
  await expect(page.locator('#upload-button')).toBeVisible();

  const page2 = await context.newPage();
  await page2.goto('/');
  await expect(page2.locator('#upload-button')).toBeVisible();
  const imagePattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=(450|1600)$/;
  const delayedImage = async (route: Route) => {
    await new Promise((resolve) => setTimeout(resolve, 80));
    await route.continue();
  };
  await context.route(imagePattern, delayedImage);

  const cardA = page.locator(`.book-card[data-book-id="${bookA}"]`);
  await cardA.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="cache-high"]').click();
  await page.click('#confirm-ok');

  const cardB = page2.locator(`.book-card[data-book-id="${bookB}"]`);
  await cardB.click({ button: 'right', position: { x: 40, y: 40 } });
  await page2.locator('#book-context-menu [data-action="cache-low"]').click();

  await expect.poll(() => metaCounts(page, bookA, 'high'), { timeout: 20_000 }).toBe(2);
  await expect.poll(() => metaCounts(page2, bookB, 'low'), { timeout: 20_000 }).toBe(2);
  await page2.reload();
  await expect(page2.locator('#upload-button')).toBeVisible();
  const consistency = await page2.evaluate(async ({ cacheName, metaKey }) => {
    const meta = JSON.parse(localStorage.getItem(metaKey) || '{"books":{}}');
    const expected = [];
    let metaTotalBytes = 0;
    for (const [bookId, book] of Object.entries<any>(meta.books || {})) {
      metaTotalBytes += Number(book.totalBytes || 0);
      for (const quality of ['low', 'high']) {
        for (const page of Object.keys(book?.qualities?.[quality]?.pages || {})) {
          const width = quality === 'high' ? 1600 : 450;
          expected.push(new URL(`/__page-cache/${encodeURIComponent(bookId)}/w=${width}/${page}`, location.origin).toString());
        }
      }
    }
    expected.sort();
    const cache = await caches.open(cacheName);
    const requests = await cache.keys();
    const actual = requests.map((req) => req.url).sort();
    let actualTotalBytes = 0;
    for (const req of requests) {
      const res = await cache.match(req);
      const blob = await res!.blob();
      actualTotalBytes += blob.size;
    }
    return {
      metaPages: expected.length,
      actualCount: actual.length,
      actual,
      expected,
      metaTotalBytes,
      actualTotalBytes,
      match: expected.length === actual.length && expected.every((value, i) => value === actual[i]),
    };
  }, { cacheName: CACHE_NAME, metaKey: META_KEY });
  expect(consistency.match).toBe(true);
  expect(consistency.metaPages).toBe(4);
  expect(consistency.actualCount).toBe(4);
  expect(consistency.metaTotalBytes).toBe(consistency.actualTotalBytes);
  expect(consistency.metaTotalBytes).toBeGreaterThan(0);
  expect(consistency.actual.some((key) => key.includes(encodeURIComponent(bookA)) && key.includes('/w=1600/'))).toBe(true);
  expect(consistency.actual.some((key) => key.includes(encodeURIComponent(bookB)) && key.includes('/w=450/'))).toBe(true);

  // The other tab's cache tab updates through the storage event without reload.
  await openCacheTab(page2);
  await expect(page2.locator('.cache-book-row')).toHaveCount(2);
  await openCacheTab(page);
  const rowB = page.locator(`.cache-book-row[data-book-id="${bookB}"]`);
  await rowB.locator('.cache-quality-row[data-cache-quality="low"] button[data-delete-book-cache]').click();
  await page.click('#confirm-ok');
  await expect(page.locator('.cache-book-row')).toHaveCount(1);
  await expect(page2.locator('.cache-book-row')).toHaveCount(1);
  await expect(page2.locator(`.cache-book-row[data-book-id="${bookA}"]`)).toBeVisible();

  await page2.close();
  await context.unroute(imagePattern, delayedImage);
  await deleteBookViaApi(page, bookA);
  await deleteBookViaApi(page, bookB);
});

test('settings benchmark measures API RTT, 1MiB payload range, and reference image speed', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Benchmark Book', 'benchmark-e2e'))!;
  await closeViewer(page);

  const versionRequests: string[] = [];
  const payloadRequests: string[] = [];
  const imageRequests: string[] = [];
  await page.route(/\/api\/v1\/version\?/, async (route) => {
    versionRequests.push(route.request().url());
    await new Promise((resolve) => setTimeout(resolve, 20));
    await route.continue();
  });
  await page.route(/\/api\/v1\/bench\/payload\?bytes=1048576&_=/, async (route) => {
    payloadRequests.push(route.request().url());
    await new Promise((resolve) => setTimeout(resolve, 25));
    await route.continue();
  });
  await page.route(/\/api\/v1\/books\/[^/]+\/pages\/1\/image\?w=400&_=/, async (route) => {
    imageRequests.push(route.request().url());
    await new Promise((resolve) => setTimeout(resolve, 60));
    await route.continue();
  });

  await page.click('#settings-button');
  await expect(page.locator('#settings-panel-general')).toBeVisible();
  await expect(page.locator('#settings-panel-general #benchmark-run')).toHaveCount(0);
  await page.click('#settings-tab-cache');
  await expect(page.locator('#settings-panel-cache')).toBeVisible();
  const benchmarkSections = page.locator('#settings-panel-cache > .settings-section');
  await expect(benchmarkSections.last()).toHaveAttribute('aria-labelledby', 'benchmark-heading');
  const runBtn = page.locator('#settings-panel-cache #benchmark-run');
  await runBtn.click();
  await expect(page.locator('#benchmark-results')).toBeVisible({ timeout: 20_000 });
  await expect(runBtn).toBeEnabled();
  await expect(page.locator('#benchmark-status')).toHaveText('計測完了');
  await expect(page.locator('#bench-api-min')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-median')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-avg')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-max')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-jitter')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-payload-status')).toContainText('3回中2回');
  for (const id of [
    'bench-payload-ttfb-median', 'bench-payload-ttfb-min', 'bench-payload-ttfb-max',
    'bench-payload-transfer-median', 'bench-payload-transfer-min', 'bench-payload-transfer-max',
    'bench-payload-total-median', 'bench-payload-total-min', 'bench-payload-total-max',
  ]) {
    await expect(page.locator(`#${id}`)).toHaveText(/\d+(\.\d+)? ms/);
  }
  await expect(page.locator('#bench-payload-speed')).toHaveText(/\d+(\.\d+)? KB\/s/);
  await expect(page.locator('#settings-panel-cache')).toContainText('参考: ページ画像（レンダー込み）');
  await expect(page.locator('#bench-image-status')).toHaveText('取得成功');
  await expect(page.locator('#bench-image-ttfb')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-image-transfer')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-image-time')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-image-size')).toHaveText(/\d+(\.\d+)? KB/);
  await expect(page.locator('#bench-image-speed')).toHaveText(/\d+(\.\d+)? KB\/s/);
  expect(versionRequests.length).toBe(10);
  for (const url of versionRequests) expect(url).toMatch(/_=\d+-/);
  expect(payloadRequests.length).toBe(3);
  for (const url of payloadRequests) expect(url).toMatch(/bytes=1048576&_=\d+-/);
  expect(imageRequests.length).toBe(1);
  expect(imageRequests[0]).toContain('/pages/1/image?w=400&_=');

  await deleteBookViaApi(page, bookId);
});

test('viewer and settings remain usable when Cache Storage fails', async ({ page }) => {
  await page.addInitScript(() => {
    if (typeof caches !== 'undefined') {
      Object.defineProperty(caches, 'open', {
        configurable: true,
        value: () => Promise.reject(new DOMException('Quota exceeded', 'QuotaExceededError')),
      });
    }
  });
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Cache Failure Book', 'cache-failure'))!;
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await expect.poll(() => page.locator('#page-image').evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  await closeViewer(page);
  await openCacheTab(page);
  await expect(page.locator('#cache-book-list')).toContainText('キャッシュされた本はありません');
  const metaBooks = await page.evaluate((key) => {
    const meta = JSON.parse(localStorage.getItem(key) || '{"books":{}}');
    return Object.keys(meta.books || {}).length;
  }, META_KEY);
  expect(metaBooks).toBe(0);
  await deleteBookViaApi(page, bookId);
});

test('low/high local cache, offline reload, cache tab actions, and logout persistence', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Cache Lifecycle Book', 'cache-lifecycle'))!;
  await waitCachedCount(page, bookId, 'low', 2);
  expect(await metaCounts(page, bookId, 'high')).toBe(0);
  const lowConsistency = await cacheConsistency(page);
  expect(lowConsistency.match).toBe(true);
  expect(lowConsistency.metaPages).toBe(2);

  // Offline: after reload and with image APIs blocked, cached low-res pages still display.
  const blockImages = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=(450|1600)$/;
  const abortImages = (route: Route) => route.abort();
  await page.route(blockImages, abortImages);
  await page.reload();
  await expect(page.locator('#page-input')).toHaveValue('1');
  await page.waitForFunction(() => {
    const img = document.getElementById('page-image') as HTMLImageElement | null;
    return !!img && img.complete && img.naturalWidth === 450;
  });
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|low-fallback)$/);
  expect(await page.locator('#page-image').getAttribute('src')).toMatch(/^blob:/);
  await page.click('#next-btn');
  await expect(page.locator('#page-input')).toHaveValue('2');
  await page.waitForFunction(() => {
    const img = document.getElementById('page-image') as HTMLImageElement | null;
    return !!img && img.complete && img.naturalWidth === 450;
  });
  await page.unroute(blockImages, abortImages);

  await closeViewer(page);
  await openCacheTab(page);
  await expect(page.locator('.cache-book-row')).toHaveCount(1);
  const lowRow = page.locator('.cache-book-row .cache-quality-row[data-cache-quality="low"]');
  const highRow = page.locator('.cache-book-row .cache-quality-row[data-cache-quality="high"]');
  await expect(lowRow).toContainText('低画質: 2 / 2 ページ');
  await expect(lowRow).toContainText(/\d+(\.\d+)? KB/);
  await expect(highRow).toContainText('高画質: 0 / 2 ページ');
  await expect(page.locator('#cache-summary')).toContainText('上限 1024 MiB');
  await expect(page.locator('#cache-storage-estimate')).toContainText('使用量');
  await expect(page.locator('#cache-storage-estimate')).toContainText('割当');
  await page.click('#cache-persist-btn');
  await expect(page.locator('#cache-persist-status')).toContainText('永続化');
  await page.click('#settings-back');
  await expect(page.locator('#upload-button')).toBeVisible();

  // Cache all high-res pages from the library context menu.
  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  const highRequests: string[] = [];
  const trackHighRequests = (req: import('@playwright/test').Request) => {
    if (new RegExp(`/books/${bookId}/pages/\\d+/image\\?w=1600$`).test(req.url())) highRequests.push(req.url());
  };
  page.on('request', trackHighRequests);
  await card.click({ button: 'right', position: { x: 40, y: 40 } });
  await expect(page.locator('#book-context-menu')).toBeVisible();
  await expect(page.locator('#book-context-menu [data-action="cache-low"]')).toBeVisible();
  await page.locator('#book-context-menu [data-action="cache-high"]').click();
  const confirm = page.locator('.confirm-modal');
  await expect(confirm).toBeVisible();
  await expect(confirm).toContainText('高画質');
  await expect(confirm).toContainText('全 2 ページ');
  await page.click('#confirm-ok');
  const highBadge = page.locator('#notification-button [data-notification-badge]');
  await expect(highBadge).toBeVisible();
  await page.click('#notification-button');
  const highPanel = page.locator('#notification-panel');
  await expect(highPanel).toBeVisible();
  const highItem = highPanel.locator('.notification-item[data-notification-type="cache-job"]').filter({ hasText: 'Cache Lifecycle Book' }).filter({ hasText: '高画質' });
  await expect(highItem).toBeVisible();
  await waitCachedCount(page, bookId, 'high', 2);
  await expect(highItem).toHaveAttribute('data-status', 'done');
  await expect(highItem.locator('[data-notification-pages]')).toHaveText('2/2 ページ');
  await expect(highItem.locator('[data-notification-status]')).toHaveText('完了');
  await page.keyboard.press('Escape');
  await expect(highPanel).toBeHidden();
  expect(highRequests.some((url) => url.includes('/pages/1/image?w=1600'))).toBe(true);
  expect(highRequests.some((url) => url.includes('/pages/2/image?w=1600'))).toBe(true);
  page.off('request', trackHighRequests);
  const bothConsistency = await cacheConsistency(page);
  expect(bothConsistency.match).toBe(true);
  expect(bothConsistency.metaPages).toBe(4);

  // With high-res cached, blocked image APIs still show the high-res page from cache.
  await page.route(blockImages, abortImages);
  await card.locator('.book-card-link').click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await expect.poll(() => page.locator('#page-image').evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  await page.click('#next-btn');
  await expect(page.locator('#page-input')).toHaveValue('2');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await expect.poll(() => page.locator('#page-image').evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  await page.unroute(blockImages, abortImages);
  await closeViewer(page);

  // Cache tab displays both qualities and deletes a single quality without orphaning blobs.
  await openCacheTab(page);
  await expect(lowRow).toContainText('低画質: 2 / 2 ページ');
  await expect(highRow).toContainText('高画質: 2 / 2 ページ');
  await expect(highRow).toContainText(/\d+(\.\d+)? KB/);
  await highRow.locator('button[data-delete-book-cache]').click();
  await page.click('#confirm-ok');
  await expect(highRow).toContainText('高画質: 0 / 2 ページ');
  expect(await metaCounts(page, bookId, 'high')).toBe(0);
  const afterDeleteConsistency = await cacheConsistency(page);
  expect(afterDeleteConsistency.match).toBe(true);
  expect(afterDeleteConsistency.metaPages).toBe(2);

  // Manual clear all removes both metadata and Cache Storage entries.
  await page.click('#cache-clear-all');
  await page.click('#confirm-ok');
  await expect(page.locator('.cache-book-row')).toHaveCount(0);
  await expect(page.locator('#cache-book-list')).toContainText('キャッシュされた本はありません');
  const clearedConsistency = await cacheConsistency(page);
  expect(clearedConsistency.match).toBe(true);
  expect(clearedConsistency.metaPages).toBe(0);
  expect(clearedConsistency.actualKeys).toEqual([]);
  await page.click('#settings-back');

  // Re-cache low-res, then verify logout does not automatically delete local cache.
  await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await waitCachedCount(page, bookId, 'low', 2);
  await closeViewer(page);
  await page.click('#logout');
  await expect(page.locator('#login-form')).toBeVisible();
  const afterLogout = await page.evaluate((key) => {
    const meta = JSON.parse(localStorage.getItem(key) || '{"books":{}}');
    return Object.keys(meta.books || {}).length;
  }, META_KEY);
  expect(afterLogout).toBeGreaterThan(0);
  const persistedCache = await cacheConsistency(page);
  expect(persistedCache.metaPages).toBeGreaterThan(0);
  expect(persistedCache.match).toBe(true);
  await login(page);
  const cardAfterLogin = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await expect(cardAfterLogin).toBeVisible();
  await cardAfterLogin.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="delete"]').click();
  await page.click('#confirm-ok');
  await expect(page.locator(`.book-card[data-book-id="${bookId}"]`)).toHaveCount(0);
  const afterBookDelete = await cacheConsistency(page);
  expect(afterBookDelete.match).toBe(true);
  expect(afterBookDelete.metaPages).toBe(0);
  expect(afterBookDelete.actualKeys).toEqual([]);
});

test('stale cache deletion uses the configurable unused-days threshold', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Stale Cache Book', 'stale-cache'))!;
  await waitCachedCount(page, bookId, 'low', 2);
  await closeViewer(page);
  await openCacheTab(page);
  await page.fill('#cache-stale-days', '1');
  await page.click('#cache-settings-save');
  await expect(page.locator('#cache-settings-status')).toContainText('保存しました');
  expect(await page.evaluate((key) => JSON.parse(localStorage.getItem(key) || '{}').staleDays, SETTINGS_KEY)).toBe(1);
  await page.evaluate(({ metaKey, id }) => {
    const meta = JSON.parse(localStorage.getItem(metaKey) || '{"books":{}}');
    const old = Date.now() - 3 * 24 * 60 * 60 * 1000;
    if (meta.books?.[id]) {
      meta.books[id].lastUsedAt = old;
      for (const quality of ['low', 'high']) {
        if (meta.books[id].qualities?.[quality]) meta.books[id].qualities[quality].lastUsedAt = old;
      }
    }
    localStorage.setItem(metaKey, JSON.stringify(meta));
  }, { metaKey: META_KEY, id: bookId });
  await page.reload();
  await page.click('#settings-tab-cache');
  await expect(page.locator('#cache-delete-stale')).toContainText('1日以上');
  await page.click('#cache-delete-stale');
  await page.click('#confirm-ok');
  await expect(page.locator('.cache-book-row')).toHaveCount(0);
  await expect(page.locator('#cache-status')).toContainText('削除しました');
  const consistency = await cacheConsistency(page);
  expect(consistency.match).toBe(true);
  expect(consistency.metaPages).toBe(0);
  expect(consistency.actualKeys).toEqual([]);
  await deleteBookViaApi(page, bookId);
});

test('LRU eviction removes old qualities/books and keeps metadata and Cache Storage in sync', async ({ page }) => {
  await login(page);
  await page.click('#settings-button');
  await page.click('#settings-tab-cache');
  await page.fill('#cache-max-mib', '2');
  await page.click('#cache-settings-save');
  await expect(page.locator('#cache-settings-status')).toContainText('保存しました');
  await page.click('#settings-back');
  await expect(page.locator('#upload-button')).toBeVisible();

  const padSize = 600 * 1024;
  const padPageImage = async (route: Route) => {
    try {
      const res = await route.fetch();
      const body = await res.body();
      const padded = body.length >= padSize ? body : Buffer.concat([body, Buffer.alloc(padSize - body.length)]);
      const headers = { ...res.headers() };
      delete headers['content-length'];
      delete headers['content-encoding'];
      await route.fulfill({ response: res, body: padded, headers });
    } catch {
      // The viewer may abort a prefetch while the test closes; ignore that route.
      await route.continue().catch(() => {});
    }
  };
  const imagePattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=(450|1600)$/;
  await page.route(imagePattern, padPageImage);

  const bookA = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'LRU Book A', 'lru-a'))!;
  await waitCachedCount(page, bookA, 'low', 2);
  await closeViewer(page);
  // Cache high for book A: combined low+high exceeds 2 MiB, so old low quality is evicted.
  const cardA = page.locator(`.book-card[data-book-id="${bookA}"]`);
  await cardA.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="cache-high"]').click();
  await page.click('#confirm-ok');
  await waitCachedCount(page, bookA, 'high', 2);
  expect(await metaCounts(page, bookA, 'low')).toBe(0);
  const afterQualityEvict = await cacheConsistency(page);
  expect(afterQualityEvict.match).toBe(true);
  expect(afterQualityEvict.metaPages).toBe(2);
  expect(afterQualityEvict.actualKeys.every((key) => key.includes('/w=1600/'))).toBe(true);

  await page.waitForTimeout(20);
  // Opening book B caches its low-res pages; the older book A high-res cache is evicted.
  const bookB = (await uploadBook(page, path.join(FIXTURES, 'evict-b.pdf'), 'LRU Book B', 'lru-b'))!;
  await waitCachedCount(page, bookB, 'low', 2);
  await expect.poll(() => metaCounts(page, bookA, 'high'), { timeout: 20_000 }).toBe(0);
  const afterBookEvict = await cacheConsistency(page);
  expect(afterBookEvict.match).toBe(true);
  expect(afterBookEvict.metaPages).toBe(2);
  expect(afterBookEvict.actualKeys.some((key) => key.includes(encodeURIComponent(bookA)))).toBe(false);
  expect(afterBookEvict.actualKeys.every((key) => key.includes(encodeURIComponent(bookB)) && key.includes('/w=450/'))).toBe(true);
  const maxBytes = await page.evaluate((settingsKey) => {
    const settings = JSON.parse(localStorage.getItem(settingsKey) || '{}');
    return Number(settings.maxMiB) * 1024 * 1024;
  }, SETTINGS_KEY);
  const totalBytes = await page.evaluate((metaKey) => {
    const meta = JSON.parse(localStorage.getItem(metaKey) || '{"books":{}}');
    return Object.values<any>(meta.books || {}).reduce((sum, book) => sum + Number(book.totalBytes || 0), 0);
  }, META_KEY);
  expect(totalBytes).toBeLessThanOrEqual(maxBytes);

  // Lowering the configured limit and saving evicts over-limit entries immediately.
  await closeViewer(page);
  await openCacheTab(page);
  await page.fill('#cache-max-mib', '1');
  await page.click('#cache-settings-save');
  await expect(page.locator('#cache-settings-status')).toContainText('保存しました');
  await expect(page.locator('.cache-book-row')).toHaveCount(0);
  const afterLimitChange = await cacheConsistency(page);
  expect(afterLimitChange.match).toBe(true);
  expect(afterLimitChange.metaPages).toBe(0);
  expect(afterLimitChange.actualKeys).toEqual([]);

  await page.unroute(imagePattern, padPageImage);
  await deleteBookViaApi(page, bookB);
});


test('notification center tracks cache progress across navigation and dismisses with Escape, outside click, and button', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'many-pages.pdf'), 'Notification Progress Book', 'notif-progress'))!;
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await closeViewer(page);

  const highPattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=1600$/;
  const delayHigh = async (route: Route) => {
    await new Promise((resolve) => setTimeout(resolve, 600));
    await route.continue();
  };
  await page.route(highPattern, delayHigh);

  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await card.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="cache-high"]').click();
  await page.click('#confirm-ok');

  const notifBtn = page.locator('#notification-button');
  const badge = page.locator('#notification-button [data-notification-badge]');
  await expect(notifBtn).toBeVisible();
  await expect(badge).toBeVisible({ timeout: 2_000 });
  await expect(badge).toHaveText('1');

  await notifBtn.click();
  const panel = page.locator('#notification-panel');
  await expect(panel).toBeVisible();
  await expect(notifBtn).toHaveAttribute('aria-expanded', 'true');
  await expect(page.locator('#notification-panel-title')).toBeFocused();
  const item = panel.locator('.notification-item[data-notification-type="cache-job"]').filter({ hasText: 'Notification Progress Book' }).filter({ hasText: '高画質' });
  await expect(item).toBeVisible();
  await expect(item).toContainText('高画質');
  await expect(item.locator('[data-notification-pages]')).toContainText(/[0-7]\/8 ページ/);
  await expect(item.locator('[data-notification-percent]')).toContainText('%');
  await expect(item.locator('.notification-progress-bar')).toBeVisible();
  await expect(item.locator('[data-notification-failed]')).toContainText('失敗 0');
  await expect(item.locator('[data-notification-status]')).toHaveText('実行中');

  // Navigate from library to viewer while the job is running; the viewer header keeps the notification entry.
  await card.locator('.book-card-link').click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await expect(page.locator('#notification-button')).toBeVisible();
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await expect(page.locator('#notification-button [data-notification-badge]')).toBeVisible({ timeout: 2_000 });
  await page.click('#notification-button');
  await expect(panel).toBeVisible();
  await expect(item).toBeVisible();
  await expect(item).toHaveAttribute('data-status', 'done', { timeout: 20_000 });
  await expect(item.locator('[data-notification-pages]')).toHaveText('8/8 ページ');
  await expect(item.locator('[data-notification-percent]')).toHaveText('100%');
  await expect(item.locator('[data-notification-status]')).toHaveText('完了');

  // Escape closes and returns focus to the notification button.
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();
  await expect(page.locator('#notification-button')).toBeFocused();
  await page.click('#notification-button');
  await expect(panel).toBeVisible();
  await page.mouse.click(8, 220);
  await expect(panel).toBeHidden();
  await page.click('#notification-button');
  await expect(panel).toBeVisible();
  await page.click('#notification-button');
  await expect(panel).toBeHidden();

  // Back to library: completed notification is still available and can be dismissed individually.
  await closeViewer(page);
  await page.click('#notification-button');
  await expect(panel).toBeVisible();
  await expect(item).toBeVisible();
  await expect(item.locator('[data-notification-status]')).toHaveText('完了');
  await item.locator('[data-notification-dismiss]').click();
  await expect(item).toHaveCount(0);
  await panel.locator('[data-clear-finished-notifications]').click();
  await expect(panel).toContainText('通知はありません');

  await page.unroute(highPattern, delayHigh);
  await deleteBookViaApi(page, bookId);
});

test('notification panel fits within narrow mobile viewport', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Mobile Notif Book', 'mobile-notif'))!;
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await closeViewer(page);
  await page.click('#notification-button');
  const panel = page.locator('#notification-panel');
  await expect(panel).toBeVisible();
  const rect = await panel.evaluate((el) => {
    const r = el.getBoundingClientRect();
    return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, viewportW: window.innerWidth, viewportH: window.innerHeight, scrollWidth: document.documentElement.scrollWidth };
  });
  expect(rect.left).toBeGreaterThanOrEqual(0);
  expect(rect.right).toBeLessThanOrEqual(rect.viewportW + 1);
  expect(rect.top).toBeGreaterThanOrEqual(0);
  expect(rect.bottom).toBeLessThanOrEqual(rect.viewportH + 1);
  expect(rect.scrollWidth).toBeLessThanOrEqual(rect.viewportW);
  await page.keyboard.press('Escape');
  await deleteBookViaApi(page, bookId);
});


test('already cached books do not accumulate duplicate cache notifications on reopen, page turn, or manual cache', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'No Duplicate Notification Book', 'no-dup-notif'))!;
  await waitCachedCount(page, bookId, 'low', 2);
  await expect(page.locator('#notification-button [data-notification-badge]')).toBeHidden({ timeout: 5_000 });
  await closeViewer(page);

  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await card.locator('.book-card-link').click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/);
  await page.click('#next-btn');
  await expect(page.locator('#page-input')).toHaveValue('2');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/);
  await page.waitForTimeout(300);
  await closeViewer(page);

  // Manual cache action for an already fully cached book reuses the existing notification.
  await card.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="cache-low"]').click();
  await page.waitForTimeout(200);

  await page.click('#notification-button');
  const panel = page.locator('#notification-panel');
  await expect(panel).toBeVisible();
  const items = panel.locator('.notification-item[data-notification-type="cache-job"]')
    .filter({ hasText: 'No Duplicate Notification Book' })
    .filter({ hasText: '低画質' });
  await expect(items).toHaveCount(1);
  await expect(items.first().locator('[data-notification-status]')).toHaveText('キャッシュ済み');
  await expect(items.first().locator('[data-notification-pages]')).toHaveText('2/2 ページ');
  await page.keyboard.press('Escape');
  await deleteBookViaApi(page, bookId);
});

test('legacy PDF error screen delete also clears local page cache', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Legacy Delete Cleanup Book', 'legacy-delete-cleanup'))!;
  await waitCachedCount(page, bookId, 'low', 2);
  await closeViewer(page);

  const pagePattern = new RegExp(`/api/v1/books/${bookId}/pages/1$`);
  const fulfillLegacy = async (route: Route) => {
    if (route.request().method() === 'GET') {
      await route.fulfill({
        status: 409,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'legacy_pdf_background', message: '旧形式の本です。削除して取り込み直してください' } }),
      });
      return;
    }
    await route.continue();
  };
  await page.route(pagePattern, fulfillLegacy);
  await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await expect(page.locator('#legacy-delete-book')).toBeVisible();
  await expect(page.locator('.legacy-viewer-message')).toContainText('旧形式の本です。削除して取り込み直してください');
  await page.click('#legacy-delete-book');
  await expect(page.locator('#upload-button')).toBeVisible();
  await expect(page.locator(`.book-card[data-book-id="${bookId}"]`)).toHaveCount(0);
  const consistency = await cacheConsistency(page);
  expect(consistency.match).toBe(true);
  expect(consistency.metaPages).toBe(0);
  expect(consistency.actualKeys).toEqual([]);
  await page.unroute(pagePattern, fulfillLegacy);
});

test('cache job notification clears the cancel action when a running job is cancelled', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'many-pages.pdf'), 'Notification Cancel Book', 'notif-cancel'))!;
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await closeViewer(page);

  const highPattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=1600$/;
  const delayHigh = async (route: Route) => {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    await route.continue();
  };
  await page.route(highPattern, delayHigh);

  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await card.click({ button: 'right', position: { x: 40, y: 40 } });
  await page.locator('#book-context-menu [data-action="cache-high"]').click();
  await page.click('#confirm-ok');

  await page.click('#notification-button');
  const panel = page.locator('#notification-panel');
  await expect(panel).toBeVisible();
  const item = panel.locator('.notification-item[data-notification-type="cache-job"]')
    .filter({ hasText: 'Notification Cancel Book' })
    .filter({ hasText: '高画質' });
  await expect(item).toBeVisible();
  await expect(item.locator('[data-notification-status]')).toHaveText('実行中');
  await expect(item.locator('[data-notification-action="cancel"]')).toBeVisible();
  await item.locator('[data-notification-action="cancel"]').click();
  await expect(item.locator('[data-notification-status]')).toHaveText('キャンセル', { timeout: 20_000 });
  await expect(item).toHaveAttribute('data-status', 'cancelled');
  await expect(item.locator('[data-notification-action="cancel"]')).toHaveCount(0);

  await page.unroute(highPattern, delayHigh);
  await deleteBookViaApi(page, bookId);
});
