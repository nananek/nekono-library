import { test, expect, Page } from '@playwright/test';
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

async function waitViewerReady(page: Page) {
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
}

async function uploadAndOpenScan(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'scan-book.zip'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer Search E2E');
  await page.fill('#up-tags', 'viewer-search');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await expect(page.locator('#up-open')).toBeVisible();
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  await waitViewerReady(page);
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)\//)![1]);
}

test('viewer search shows counts, moves between hit pages, highlights, and clears on Escape', async ({ page, context }) => {
  test.setTimeout(180_000);
  await login(page);
  let bookId = '';
  try {
    bookId = await uploadAndOpenScan(page, `Viewer Search ${Date.now()}`);

    const searchButton = page.locator('#viewer-search-btn');
    const searchBar = page.locator('#viewer-search-bar');
    const input = page.locator('#viewer-search-input');
    const count = page.locator('#viewer-search-count');
    await expect(searchButton).toBeVisible();
    await expect(searchBar).toBeHidden();

    await searchButton.click();
    await expect(searchBar).toBeVisible();
    await expect(input).toBeFocused();

    const searchResponse = page.waitForResponse(
      (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
    );
    await input.fill('本文');
    const response = await searchResponse;
    expect(response.status()).toBe(200);
    const requestUrl = new URL(response.url());
    expect(requestUrl.searchParams.get('q')).toBe('本文');
    expect(requestUrl.searchParams.get('doc_id')).toBe(bookId);
    expect(requestUrl.searchParams.get('limit')).toBe('100');
    expect(requestUrl.searchParams.get('offset')).toBe('0');

    await expect(count).toHaveText('2 件');
    await expect(page.locator('.search-highlight')).toHaveCount(1);
    await expect(page.locator('.search-highlight.current')).toHaveCount(0);

    // Enter selects the first hit on page 1.
    await page.keyboard.press('Enter');
    await expect(count).toHaveText('1 / 2 件');
    await expect(page.locator('#page-input')).toHaveValue('1');
    const firstHighlight = page.locator('.search-highlight.current').first();
    await expect(firstHighlight).toBeVisible();
    const box = await firstHighlight.boundingBox();
    const pageBox = await page.locator('#page-canvas-wrap').boundingBox();
    expect(box!.width).toBeGreaterThan(0);
    expect(box!.height).toBeGreaterThan(0);
    expect(box!.x).toBeGreaterThanOrEqual(pageBox!.x - 1);
    expect(box!.x + box!.width).toBeLessThanOrEqual(pageBox!.x + pageBox!.width + 1);

    // The highlight overlay follows zoom changes.
    await page.click('#zoom-in-btn');
    await expect.poll(async () => (await firstHighlight.boundingBox())?.width ?? 0).toBeGreaterThan(box!.width + 1);
    await page.click('#zoom-fit-btn');
    await input.focus();

    // Enter moves to the second hit on page 2.
    await page.keyboard.press('Enter');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await expect(count).toHaveText('2 / 2 件');
    await expect(page.locator('#search-highlights .search-highlight.current')).toBeVisible();

    // Shift+Enter and the buttons move back and forth.
    await page.keyboard.press('Shift+Enter');
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(count).toHaveText('1 / 2 件');
    await page.click('#viewer-search-next');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await page.click('#viewer-search-prev');
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(count).toHaveText('1 / 2 件');
    await expect(page.locator('#search-highlights .search-highlight.current')).toBeVisible();

    // Escape clears highlights and all search state, so reopening starts empty.
    await input.focus();
    await page.keyboard.press('Escape');
    await expect(searchBar).toBeHidden();
    await expect(page.locator('.search-highlight')).toHaveCount(0);
    await expect(count).toHaveText('');

    await searchButton.click();
    await expect(searchBar).toBeVisible();
    await expect(input).toHaveValue('');
    await expect(count).toHaveText('');
    await expect(page.locator('.search-highlight')).toHaveCount(0);

    // Multiple occurrences on the same page are counted and visited in source order.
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
    await searchButton.click();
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
      await searchButton.click();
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
      await searchButton.click();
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
  } finally {
    if (bookId) {
      await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
    }
  }
});
