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
  await page.waitForURL(/#\/doc\/.+\/0$/);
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

test('settings benchmark measures API RTT and page image speed', async ({ page }) => {
  await login(page);
  const bookId = (await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), 'Benchmark Book', 'benchmark-e2e'))!;
  await closeViewer(page);

  const versionRequests: string[] = [];
  const imageRequests: string[] = [];
  await page.route(/\/api\/v1\/version\?/, async (route) => {
    versionRequests.push(route.request().url());
    await new Promise((resolve) => setTimeout(resolve, 20));
    await route.continue();
  });
  await page.route(/\/api\/v1\/books\/[^/]+\/pages\/0\/image\?w=400&_=/, async (route) => {
    imageRequests.push(route.request().url());
    await new Promise((resolve) => setTimeout(resolve, 60));
    await route.continue();
  });

  await page.click('#settings-button');
  await expect(page.locator('#settings-panel-general')).toBeVisible();
  const runBtn = page.locator('#benchmark-run');
  await runBtn.click();
  await expect(page.locator('#benchmark-results')).toBeVisible({ timeout: 20_000 });
  await expect(runBtn).toBeEnabled();
  await expect(page.locator('#benchmark-status')).toHaveText('計測完了');
  await expect(page.locator('#bench-api-min')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-median')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-avg')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-max')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-api-jitter')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-image-status')).toHaveText('取得成功');
  await expect(page.locator('#bench-image-time')).toHaveText(/\d+(\.\d+)? ms/);
  await expect(page.locator('#bench-image-size')).toHaveText(/\d+(\.\d+)? KB/);
  await expect(page.locator('#bench-image-speed')).toHaveText(/\d+(\.\d+)? KB\/s/);
  expect(versionRequests.length).toBe(10);
  for (const url of versionRequests) expect(url).toMatch(/_=\d+-/);
  expect(imageRequests.length).toBe(1);
  expect(imageRequests[0]).toContain('w=400&_=');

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
  await expect(page.locator('[data-cache-progress]')).toBeVisible();
  await waitCachedCount(page, bookId, 'high', 2);
  await expect(page.locator('[data-cache-progress]')).toContainText('高画質キャッシュ完了: 2/2 ページ');
  expect(highRequests.some((url) => url.includes('/pages/0/image?w=1600'))).toBe(true);
  expect(highRequests.some((url) => url.includes('/pages/1/image?w=1600'))).toBe(true);
  page.off('request', trackHighRequests);
  const bothConsistency = await cacheConsistency(page);
  expect(bothConsistency.match).toBe(true);
  expect(bothConsistency.metaPages).toBe(4);

  // With high-res cached, blocked image APIs still show the high-res page from cache.
  await page.route(blockImages, abortImages);
  await card.locator('.book-card-link').click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/0$`));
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
  await page.waitForURL(new RegExp(`#/doc/${bookId}/0$`));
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
    const res = await route.fetch();
    const body = await res.body();
    const padded = body.length >= padSize ? body : Buffer.concat([body, Buffer.alloc(padSize - body.length)]);
    const headers = { ...res.headers() };
    delete headers['content-length'];
    delete headers['content-encoding'];
    await route.fulfill({ response: res, body: padded, headers });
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
