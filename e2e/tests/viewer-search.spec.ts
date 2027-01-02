import { test, expect, Page } from '@playwright/test';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function waitViewerReady(page: Page) {
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
}

async function findBooksByTitle(page: Page, title: string) {
  const res = await page.request.get(`${BASE_URL}/api/v1/books?q=${encodeURIComponent(title)}&limit=50`);
  if (!res.ok()) return [];
  const data = await res.json();
  return (data.books || []).filter((b: { title?: string }) => b.title === title);
}

async function findFoldersByName(page: Page, name: string) {
  const res = await page.request.get(`${BASE_URL}/api/v1/folders`);
  if (!res.ok()) return [];
  const data = await res.json();
  const out: Array<{ id: string; name: string }> = [];
  const walk = (nodes: Array<{ id: string; name: string; children?: any[] }>) => {
    for (const n of nodes || []) {
      if (n.name === name) out.push({ id: n.id, name: n.name });
      walk(n.children || []);
    }
  };
  walk(data.folders || []);
  return out;
}

async function cleanupTestData(page: Page, title: string, folderName: string, bookId?: string) {
  if (bookId) {
    await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`).catch(() => {});
  }
  for (const book of await findBooksByTitle(page, title)) {
    await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(book.id)}`).catch(() => {});
  }
  for (const folder of await findFoldersByName(page, folderName)) {
    const res = await page.request.delete(`${BASE_URL}/api/v1/folders/${encodeURIComponent(folder.id)}`).catch(() => null);
    if (res && res.status() === 409) {
      await page.request.delete(`${BASE_URL}/api/v1/folders/${encodeURIComponent(folder.id)}?recursive=true`).catch(() => {});
    }
  }
}

async function uploadScanBook(page: Page, title: string, folderName: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'scan-book.zip'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', folderName);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await expect(page.locator('#up-open')).toBeVisible();
  const books = await findBooksByTitle(page, title);
  return books[0]?.id as string | undefined;
}

async function openUploadedBook(page: Page) {
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  await waitViewerReady(page);
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)\//)![1]);
}

async function openSearch(page: Page) {
  await page.click('#viewer-search-btn');
  await expect(page.locator('#viewer-search-bar')).toBeVisible();
  await expect(page.locator('#viewer-search-input')).toBeFocused();
}

async function closeSearchWithEscape(page: Page) {
  await page.locator('#viewer-search-input').focus();
  await page.keyboard.press('Escape');
  await expect(page.locator('#viewer-search-bar')).toBeHidden();
}

async function highlightRatios(page: Page) {
  return page.evaluate(() => {
    const hl = document.querySelector('.search-highlight.current') as HTMLElement | null;
    const pageEl = document.getElementById('page-canvas-wrap') as HTMLElement | null;
    if (!hl || !pageEl) return null;
    const h = hl.getBoundingClientRect();
    const p = pageEl.getBoundingClientRect();
    return {
      x: (h.left - p.left) / p.width,
      y: (h.top - p.top) / p.height,
      w: h.width / p.width,
      h: h.height / p.height,
      pxWidth: h.width,
      inside: h.left >= p.left - 1 && h.top >= p.top - 1 && h.right <= p.right + 1 && h.bottom <= p.bottom + 1,
    };
  });
}

test.describe('viewer search without service worker', () => {
  test.use({ serviceWorkers: 'block' });

  test('viewer search uses word_boxes, moves hits, ignores IME, clears state, and fits mobile', async ({ page, context }) => {
    test.setTimeout(180_000);
    await login(page);
    const title = `Viewer Search ${Date.now()}`;
    const folderName = `Viewer Search E2E ${Date.now()}`;
    let bookId = '';
    try {
      bookId = (await uploadScanBook(page, title, folderName)) || '';
      const openedId = await openUploadedBook(page);
      if (bookId) expect(bookId).toBe(openedId);
      else bookId = openedId;
      const originalViewport = page.viewportSize()!;

      const searchButton = page.locator('#viewer-search-btn');
      const searchBar = page.locator('#viewer-search-bar');
      const input = page.locator('#viewer-search-input');
      const count = page.locator('#viewer-search-count');
      await expect(searchBar).toBeHidden();

      // The fixture's word_boxes entry is [0,14,4,8,56,16] on a 64x96pt page.
      await openSearch(page);
      const searchResponse = page.waitForResponse(
        (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
      );
      await input.fill('e2e-searchterm');
      const response = await searchResponse;
      expect(response.status()).toBe(200);
      const requestUrl = new URL(response.url());
      expect(requestUrl.searchParams.get('q')).toBe('e2e-searchterm');
      expect(requestUrl.searchParams.get('doc_id')).toBe(bookId);
      expect(requestUrl.searchParams.get('limit')).toBe('100');
      expect(requestUrl.searchParams.get('offset')).toBe('0');
      await expect(count).toHaveText('1 件');
      await page.keyboard.press('Enter');
      await expect(count).toHaveText('1 / 1 件');
      await expect(page.locator('.search-highlight.current')).toBeVisible();
      const ratios = await highlightRatios(page);
      expect(ratios).not.toBeNull();
      expect(ratios!.inside).toBe(true);
      expect(ratios!.x).toBeCloseTo(4 / 64, 2);
      expect(ratios!.y).toBeCloseTo(8 / 96, 2);
      expect(ratios!.w).toBeCloseTo(56 / 64, 2);
      expect(ratios!.h).toBeCloseTo(16 / 96, 2);
      expect(ratios!.w).toBeLessThan(0.95);
      expect(ratios!.h).toBeLessThan(0.25);

      // Highlight stacking is isolated below the annotation canvases.
      const stacking = await page.evaluate(() => {
        const layer = document.getElementById('search-highlights')!;
        const canvas = document.getElementById('annot-committed')!;
        const style = getComputedStyle(layer);
        return {
          isolation: style.isolation,
          zIndex: style.zIndex,
          layerBeforeCanvas: !!(layer.compareDocumentPosition(canvas) & Node.DOCUMENT_POSITION_FOLLOWING),
        };
      });
      expect(stacking.isolation).toBe('isolate');
      expect(stacking.zIndex).toBe('0');
      expect(stacking.layerBeforeCanvas).toBe(true);

      // Zoom and viewport resize keep the same word-box proportions.
      const beforeZoom = await page.locator('.search-highlight.current').boundingBox();
      await page.click('#zoom-in-btn');
      await expect.poll(async () => (await page.locator('.search-highlight.current').boundingBox())?.width ?? 0)
        .toBeGreaterThan(beforeZoom!.width + 1);
      const zoomedRatios = await highlightRatios(page);
      expect(zoomedRatios!.w).toBeCloseTo(ratios!.w, 2);
      expect(zoomedRatios!.h).toBeCloseTo(ratios!.h, 2);
      await page.click('#zoom-fit-btn');
      await page.setViewportSize({ width: 900, height: 700 });
      await expect.poll(async () => (await highlightRatios(page))?.w ?? 0).toBeCloseTo(ratios!.w, 1);
      const resizedRatios = await highlightRatios(page);
      expect(resizedRatios!.inside).toBe(true);
      expect(resizedRatios!.w).toBeCloseTo(ratios!.w, 2);
      expect(resizedRatios!.h).toBeCloseTo(ratios!.h, 2);
      await page.setViewportSize(originalViewport);

      await closeSearchWithEscape(page);
      await expect(page.locator('.search-highlight')).toHaveCount(0);
      await expect(count).toHaveText('');

      // Page-level hits across two pages, IME composition handling, and keys/buttons.
      await openSearch(page);
      const pageHitsResponse = page.waitForResponse(
        (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
      );
      await input.fill('本文');
      expect((await pageHitsResponse).status()).toBe(200);
      await expect(count).toHaveText('2 件');
      await page.keyboard.press('Enter');
      await expect(count).toHaveText('1 / 2 件');
      await expect(page.locator('#page-input')).toHaveValue('1');

      await input.evaluate((el) => {
        el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true }));
        el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }));
      });
      await expect(count).toHaveText('1 / 2 件');
      await expect(page.locator('#page-input')).toHaveValue('1');
      await expect(searchBar).toBeVisible();

      await page.keyboard.press('Enter');
      await expect(page.locator('#page-input')).toHaveValue('2');
      await expect(count).toHaveText('2 / 2 件');
      await expect(page.locator('#search-highlights .search-highlight.current')).toBeVisible();
      await page.keyboard.press('Shift+Enter');
      await expect(page.locator('#page-input')).toHaveValue('1');
      await expect(count).toHaveText('1 / 2 件');
      await page.click('#viewer-search-next');
      await expect(page.locator('#page-input')).toHaveValue('2');
      await page.click('#viewer-search-prev');
      await expect(page.locator('#page-input')).toHaveValue('1');
      await expect(count).toHaveText('1 / 2 件');
      await expect(page.locator('#search-highlights .search-highlight.current')).toBeVisible();
      await closeSearchWithEscape(page);
      await expect(page.locator('.search-highlight')).toHaveCount(0);

      // Multiple occurrences on the same page are counted and visited in order.
      await openSearch(page);
      const multiResponse = page.waitForResponse(
        (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
      );
      await input.fill('の');
      expect((await multiResponse).status()).toBe(200);
      await expect(count).toHaveText('3 件');
      await page.keyboard.press('Enter');
      await expect(count).toHaveText('1 / 3 件');
      await expect(page.locator('#page-input')).toHaveValue('1');
      await page.keyboard.press('Enter');
      await expect(count).toHaveText('2 / 3 件');
      await expect(page.locator('#page-input')).toHaveValue('1');
      await page.keyboard.press('Enter');
      await expect(count).toHaveText('3 / 3 件');
      await expect(page.locator('#page-input')).toHaveValue('2');
      await page.click('#viewer-search-close');
      await expect(searchBar).toBeHidden();
      await expect(page.locator('.search-highlight')).toHaveCount(0);

      // Offline and unauthenticated failures are shown quietly in the count slot.
      await openSearch(page);
      await context.setOffline(true);
      try {
        await input.fill('本文');
        await expect(count).toContainText('オフラインのため検索できません');
        await expect(page.locator('.search-highlight')).toHaveCount(0);
        await page.keyboard.press('Escape');
      } finally {
        await context.setOffline(false);
      }
      const unauthorizedRoute = (route: import('@playwright/test').Route) => route.fulfill({
        status: 401,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'unauthenticated', message: 'login required' } }),
      });
      await page.route('**/api/v1/search**', unauthorizedRoute);
      try {
        await openSearch(page);
        await input.fill('本文');
        await expect(count).toContainText('ログインし直してください');
        await page.keyboard.press('Escape');
        await expect(searchBar).toBeHidden();
      } finally {
        await page.unroute('**/api/v1/search**', unauthorizedRoute);
      }

      // The search bar fits narrow mobile widths without horizontal overflow.
      for (const width of [320, 360, 390]) {
        await page.setViewportSize({ width, height: 640 });
        await openSearch(page);
        await input.fill('本文');
        await expect(count).toHaveText('2 件');
        const layout = await page.evaluate(() => {
          const bar = document.getElementById('viewer-search-bar')!.getBoundingClientRect();
          return {
            vw: window.innerWidth,
            docSW: document.documentElement.scrollWidth,
            bodySW: document.body.scrollWidth,
            left: bar.left,
            right: bar.right,
          };
        });
        expect(layout.docSW, `${width}px document overflow`).toBeLessThanOrEqual(layout.vw);
        expect(layout.bodySW, `${width}px body overflow`).toBeLessThanOrEqual(layout.vw);
        expect(layout.left, `${width}px bar left`).toBeGreaterThanOrEqual(-1);
        expect(layout.right, `${width}px bar right`).toBeLessThanOrEqual(layout.vw + 1);
        await page.keyboard.press('Escape');
        await expect(searchBar).toBeHidden();
      }

      // Truncated totals are rendered with a plus suffix even when the API returns fewer occurrences.
      const truncatedRoute = (route: import('@playwright/test').Route) => route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          query: '上限',
          hits: [{
            book_id: bookId,
            book_title: title,
            page: 1,
            text: '上限テスト',
            snippet: '上限テスト',
            match_offset: 0,
            match_len: 2,
            viewer_url: `#/doc/${bookId}/1`,
            occurrences: [
              { match_offset: 0, match_len: 2, snippet: '上限テスト' },
              { match_offset: 2, match_len: 2, snippet: '上限テスト' },
            ],
          }],
          total: 100,
          total_truncated: true,
          limit: 100,
          offset: 0,
          has_more: false,
        }),
      });
      await page.route('**/api/v1/search**', truncatedRoute);
      try {
        await openSearch(page);
        await input.fill('上限');
        await expect(count).toHaveText('100+ 件');
        await expect(count).toHaveAttribute('data-truncated', 'true');
        await page.keyboard.press('Enter');
        await expect(count).toHaveText('1 / 100+ 件');
        await page.keyboard.press('Escape');
        await expect(searchBar).toBeHidden();
      } finally {
        await page.unroute('**/api/v1/search**', truncatedRoute);
      }
    } finally {
      await page.unroute('**/api/v1/search**').catch(() => {});
      await cleanupTestData(page, title, folderName, bookId || undefined);
    }
  });

  test('rapidly selecting a mounted hit supersedes a pending page load', async ({ page }) => {
    test.setTimeout(180_000);
    await login(page);
    const title = `Viewer Search Pending ${Date.now()}`;
    const folderName = `Viewer Search Pending E2E ${Date.now()}`;
    let bookId = '';
    try {
      bookId = (await uploadScanBook(page, title, folderName)) || '';
      const openedId = await openUploadedBook(page);
      if (bookId) expect(bookId).toBe(openedId);
      else bookId = openedId;
      const input = page.locator('#viewer-search-input');
      const count = page.locator('#viewer-search-count');
      await openSearch(page);
      const response = page.waitForResponse(
        (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
      );
      await input.fill('本文');
      expect((await response).status()).toBe(200);
      await expect(count).toHaveText('2 件');
      await page.keyboard.press('Enter');
      await expect(count).toHaveText('1 / 2 件');
      await expect(page.locator('#page-input')).toHaveValue('1');
      await expect(page.locator('.search-highlight.current')).toBeVisible();

      // Hold page 2 image loading, start navigating to hit 2, then move back to hit 1 before it completes.
      let releaseGate!: () => void;
      const gate = new Promise<void>((resolve) => { releaseGate = resolve; });
      let page2Requests = 0;
      const page2Image = /\/api\/v1\/books\/[^/]+\/pages\/2\/image\?w=(450|1600)$/;
      const holdPage2 = async (route: import('@playwright/test').Route) => {
        page2Requests++;
        await gate;
        await route.continue().catch(() => {});
      };
      await page.route(page2Image, holdPage2);
      try {
        await page.keyboard.press('Enter');
        await expect.poll(() => page2Requests).toBeGreaterThan(0);
        await page.keyboard.press('Shift+Enter');
        await expect(count).toHaveText('1 / 2 件');
        await expect(page.locator('#page-input')).toHaveValue('1');
        releaseGate();
        await page.waitForTimeout(500);
        await expect(page.locator('#page-input')).toHaveValue('1');
        await expect(count).toHaveText('1 / 2 件');
        await expect(page.locator('.search-highlight.current')).toBeVisible();
        await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/1\/image\?w=1600$/);
      } finally {
        releaseGate();
        await page.unroute(page2Image, holdPage2).catch(() => {});
      }
    } finally {
      await cleanupTestData(page, title, folderName, bookId || undefined);
    }
  });
});

test.describe('viewer search with service worker', () => {
  test.use({ serviceWorkers: 'allow' });

  test('search responses stay out of Cache Storage and offline search is unavailable', async ({ page, context }) => {
    test.setTimeout(180_000);
    await login(page);
    const title = `Viewer Search SW ${Date.now()}`;
    const folderName = `Viewer Search SW E2E ${Date.now()}`;
    let bookId = '';
    try {
      bookId = (await uploadScanBook(page, title, folderName)) || '';
      const openedId = await openUploadedBook(page);
      if (bookId) expect(bookId).toBe(openedId);
      else bookId = openedId;
      await page.waitForFunction(async () => {
        if (!('serviceWorker' in navigator)) return false;
        const registration = await navigator.serviceWorker.ready;
        return !!registration.active && !!navigator.serviceWorker.controller;
      }, null, { timeout: 15_000 });

      const input = page.locator('#viewer-search-input');
      const count = page.locator('#viewer-search-count');
      await openSearch(page);
      const responsePromise = page.waitForResponse(
        (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
      );
      await input.fill('e2e-searchterm');
      expect((await responsePromise).status()).toBe(200);
      await expect(count).toHaveText('1 件');

      const leaked = await page.evaluate(async () => {
        const out: string[] = [];
        for (const key of await caches.keys()) {
          const cache = await caches.open(key);
          for (const req of await cache.keys()) {
            if (new URL(req.url).pathname.includes('/api/v1/search')) out.push(`${key}:${req.url}`);
          }
        }
        return out;
      });
      expect(leaked).toEqual([]);

      await context.setOffline(true);
      try {
        await input.fill('本文');
        await expect(count).toContainText('オフラインのため検索できません');
        await expect(page.locator('.search-highlight')).toHaveCount(0);
      } finally {
        await context.setOffline(false);
      }
      await page.locator('#viewer-search-input').focus();
      await page.keyboard.press('Escape');
      await expect(page.locator('#viewer-search-bar')).toBeHidden();
    } finally {
      await cleanupTestData(page, title, folderName, bookId || undefined);
    }
  });
});
