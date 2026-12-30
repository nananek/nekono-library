import { test, expect, Page, Route } from '@playwright/test';
import path from 'node:path';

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

async function openManyPagesBook(page: Page, title: string, tag: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'many-pages.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer Network E2E');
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

async function waitLowCacheComplete(page: Page, bookId: string, expected: number) {
  await expect.poll(async () => page.evaluate(({ key, id }) => {
    const meta = JSON.parse(localStorage.getItem(key) || '{"books":{}}');
    return Object.keys(meta.books?.[id]?.qualities?.low?.pages || {}).length;
  }, { key: META_KEY, id: bookId }), { timeout: 30_000 }).toBe(expected);
}

async function jumpToFirstPage(page: Page) {
  await page.evaluate(() => {
    const input = document.getElementById('page-input') as HTMLInputElement;
    input.value = '1';
    input.dispatchEvent(new Event('change', { bubbles: true }));
  });
  await expect(page.locator('#page-input')).toHaveValue('1');
  const image = page.locator('#page-image');
  await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await expect(image).toHaveAttribute('data-high-src', /\/pages\/0\/image\?w=1600$/);
}

test('rapid page clicks only request the final high-res image and show cached low-res immediately', async ({ page }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'connection', {
      configurable: true,
      value: { saveData: true, effectiveType: '2g', downlink: 0.2 },
    });
  });
  await login(page);
  const bookId = await openManyPagesBook(page, 'Rapid High-Res E2E', 'rapid-high');
  await waitLowCacheComplete(page, bookId, 8);

  const highRequests: string[] = [];
  const lowRequests: string[] = [];
  page.on('request', (req) => {
    const url = req.url();
    if (url.includes(`/books/${bookId}/pages/`) && url.includes('/image?w=1600')) highRequests.push(url);
    if (url.includes(`/books/${bookId}/pages/`) && url.includes('/image?w=450')) lowRequests.push(url);
  });
  const highPattern = new RegExp(`/books/${encodeURIComponent(bookId)}/pages/\\d+/image\\?w=1600$`);
  const image = page.locator('#page-image');

  for (const clicks of [5, 10, 20]) {
    await jumpToFirstPage(page);
    await page.waitForTimeout(250);
    highRequests.length = 0;
    lowRequests.length = 0;
    const finalPage = Math.min(clicks, 7);
    let releaseHigh!: () => void;
    const highGate = new Promise<void>((resolve) => { releaseHigh = resolve; });
    const holdHigh = async (route: Route) => {
      await highGate;
      await route.continue().catch(() => {});
    };
    await page.route(highPattern, holdHigh);
    try {
      await page.evaluate((n) => {
        const btn = document.getElementById('next-btn') as HTMLButtonElement;
        for (let i = 0; i < n; i++) btn.click();
      }, clicks);
      await expect(page.locator('#page-indicator')).toHaveText(`${finalPage + 1} / 8`);
      await expect(page.locator('#page-input')).toHaveValue(String(finalPage + 1));
      await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/${finalPage}`);
      await expect(image).toHaveAttribute('data-quality', 'low');
      await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBe(450);
      await expect.poll(() => highRequests.length).toBe(1);
      await page.waitForTimeout(120);
      expect(highRequests).toHaveLength(1);
      expect(highRequests[0]).toContain(`/pages/${finalPage}/image?w=1600`);
      expect(lowRequests).toEqual([]);
      releaseHigh();
    } finally {
      releaseHigh();
      await page.unroute(highPattern, holdHigh);
    }
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(image).toHaveAttribute('data-high-src', new RegExp(`/pages/${finalPage}/image\\?w=1600$`));
  }
  await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`);
});

test('navigating away cancels an in-flight high-res fetch', async ({ page }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'connection', {
      configurable: true,
      value: { saveData: true, effectiveType: '2g', downlink: 0.2 },
    });
  });
  await login(page);
  const bookId = await openManyPagesBook(page, 'Cancel High-Res E2E', 'cancel-high');
  await waitLowCacheComplete(page, bookId, 8);

  let releaseHeld!: () => void;
  const heldGate = new Promise<void>((resolve) => { releaseHeld = resolve; });
  let pageOneRequested = false;
  const failedOne = page.waitForEvent('requestfailed', (req) => req.url().includes('/pages/1/image?w=1600'), { timeout: 10_000 });
  const holdPageOne = async (route: Route) => {
    pageOneRequested = true;
    await heldGate;
    await route.continue().catch(() => {});
  };
  const pageOnePattern = new RegExp(`/books/${encodeURIComponent(bookId)}/pages/1/image\\?w=1600$`);
  await page.route(pageOnePattern, holdPageOne);
  try {
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'low');
    await expect.poll(() => pageOneRequested, { timeout: 5_000 }).toBe(true);
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('3');
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/2\/image\?w=1600$/);
    const failed = await failedOne;
    expect(failed.url()).toContain('/pages/1/image?w=1600');
  } finally {
    releaseHeld();
    await page.unroute(pageOnePattern, holdPageOne);
  }
  await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`);
});

test('slow 500KB/s network still reaches the final page and only requests its high-res image', async ({ page, context }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'connection', {
      configurable: true,
      value: { saveData: true, effectiveType: '2g', downlink: 0.2 },
    });
  });
  await login(page);
  const bookId = await openManyPagesBook(page, 'Slow Network E2E', 'slow-network');
  await waitLowCacheComplete(page, bookId, 8);

  const cdp = await context.newCDPSession(page);
  await cdp.send('Network.enable');
  await cdp.send('Network.emulateNetworkConditions', {
    offline: false,
    latency: 30,
    downloadThroughput: 500 * 1024,
    uploadThroughput: 500 * 1024,
    connectionType: 'cellular4g',
  });
  const highRequests: string[] = [];
  page.on('request', (req) => {
    const url = req.url();
    if (url.includes(`/books/${bookId}/pages/`) && url.includes('/image?w=1600')) highRequests.push(url);
  });
  try {
    await page.evaluate(() => {
      const btn = document.getElementById('next-btn') as HTMLButtonElement;
      for (let i = 0; i < 20; i++) btn.click();
    });
    await expect(page.locator('#page-indicator')).toHaveText('8 / 8');
    await expect(page.locator('#page-input')).toHaveValue('8');
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 30_000 });
    await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/7\/image\?w=1600$/);
    await page.waitForTimeout(250);
    expect(highRequests).toHaveLength(1);
    expect(highRequests[0]).toContain('/pages/7/image?w=1600');
  } finally {
    await cdp.send('Network.emulateNetworkConditions', {
      offline: false,
      latency: 0,
      downloadThroughput: -1,
      uploadThroughput: -1,
    });
    await cdp.detach();
  }
  await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`);
});
