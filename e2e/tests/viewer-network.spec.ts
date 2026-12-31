import { test, expect, Page, Route } from '@playwright/test';
import fs from 'node:fs';
import os from 'node:os';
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

async function uploadPagesBook(page: Page, title: string, tag: string, fixture = 'many-pages.pdf') {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.isAbsolute(fixture) ? fixture : path.join(FIXTURES, fixture));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer Network E2E');
  await page.fill('#up-tags', tag);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
}

async function openUploadedBook(page: Page) {
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return bookId;
}

async function openManyPagesBook(page: Page, title: string, tag: string, fixture = 'many-pages.pdf') {
  await uploadPagesBook(page, title, tag, fixture);
  return openUploadedBook(page);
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
  await expect(image).toHaveAttribute('data-high-src', /\/pages\/1\/image\?w=1600$/);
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

  const decodedFinals = new Set<number>();
  for (const clicks of [5, 10, 20]) {
    await jumpToFirstPage(page);
    await page.waitForTimeout(250);
    highRequests.length = 0;
    lowRequests.length = 0;
    const finalPage = Math.min(clicks, 7);
    const alreadyDecoded = decodedFinals.has(finalPage);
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
      await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/${finalPage + 1}`);
      if (alreadyDecoded) {
        await expect(image).toHaveAttribute('data-quality', 'high');
        await expect.poll(() => highRequests.length).toBe(0);
        expect(lowRequests).toEqual([]);
      } else {
        await expect(image).toHaveAttribute('data-quality', 'low');
        await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBe(450);
        await expect.poll(() => highRequests.length).toBe(1);
        await page.waitForTimeout(120);
        expect(highRequests).toHaveLength(1);
        expect(highRequests[0]).toContain(`/pages/${finalPage + 1}/image?w=1600`);
        expect(lowRequests).toEqual([]);
        decodedFinals.add(finalPage);
        releaseHigh();
      }
    } finally {
      releaseHigh();
      await page.unroute(highPattern, holdHigh);
    }
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(image).toHaveAttribute('data-high-src', new RegExp(`/pages/${finalPage + 1}/image\\?w=1600$`));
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
  const failedOne = page.waitForEvent('requestfailed', (req) => req.url().includes('/pages/2/image?w=1600'), { timeout: 10_000 });
  const holdPageOne = async (route: Route) => {
    pageOneRequested = true;
    await heldGate;
    await route.continue().catch(() => {});
  };
  const pageOnePattern = new RegExp(`/books/${encodeURIComponent(bookId)}/pages/2/image\\?w=1600$`);
  await page.route(pageOnePattern, holdPageOne);
  try {
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'low');
    await expect.poll(() => pageOneRequested, { timeout: 5_000 }).toBe(true);
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('3');
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/3\/image\?w=1600$/);
    const failed = await failedOne;
    expect(failed.url()).toContain('/pages/2/image?w=1600');
  } finally {
    releaseHeld();
    await page.unroute(pageOnePattern, holdPageOne);
  }
  await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`);
});

test('rapid next clicks under 500KB/s cancel skipped low-res fetches while background caching runs', async ({ page, context }) => {
  test.setTimeout(180_000);
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'connection', {
      configurable: true,
      value: { saveData: false, effectiveType: '4g', downlink: 10 },
    });
  });
  await login(page);
  await uploadPagesBook(page, 'Rapid Stall E2E', 'rapid-stall', 'twenty-pages.pdf');

  const cdp = await context.newCDPSession(page);
  await cdp.send('Network.enable');
  await cdp.send('Network.emulateNetworkConditions', {
    offline: false,
    latency: 30,
    downloadThroughput: 500 * 1024,
    uploadThroughput: 500 * 1024,
    connectionType: 'cellular4g',
  });

  let bookId = '';
  let imageLowPattern: RegExp | null = null;
  const isLowImage = (req: import('@playwright/test').Request) => imageLowPattern?.test(req.url()) || false;
  const highSuffix = () => `/books/${encodeURIComponent(bookId)}/pages/20/image?w=1600`;
  const lowSuffix = () => `/books/${encodeURIComponent(bookId)}/pages/20/image?w=450`;
  const activeLow = new Set<import('@playwright/test').Request>();
  let peakLow = 0;
  const finishedLow = new Set<string>();
  const failedLow = new Map<string, string>();
  const finishedHigh = new Set<string>();
  const onRequest = (req: import('@playwright/test').Request) => {
    if (isLowImage(req)) {
      activeLow.add(req);
      peakLow = Math.max(peakLow, activeLow.size);
    }
  };
  const onFinished = (req: import('@playwright/test').Request) => {
    if (isLowImage(req)) {
      activeLow.delete(req);
      finishedLow.add(req.url());
    }
    if (req.url().endsWith(highSuffix())) finishedHigh.add(req.url());
  };
  const onFailed = (req: import('@playwright/test').Request) => {
    if (!isLowImage(req)) return;
    activeLow.delete(req);
    failedLow.set(req.url(), req.failure()?.errorText || '');
  };
  page.on('request', onRequest);
  page.on('requestfinished', onFinished);
  page.on('requestfailed', onFailed);

  try {
    bookId = await openUploadedBook(page);
    imageLowPattern = new RegExp(`/books/${encodeURIComponent(bookId)}/pages/(\\d+)/image\\?w=450$`);
    const backgroundStarted = page.waitForRequest((req) => {
      if (!isLowImage(req)) return false;
      const match = req.url().match(/\/pages\/(\d+)\/image\?w=450$/);
      return !!match && Number(match[1]) >= 4;
    }, { timeout: 15_000 });
    await backgroundStarted;

    const startedAt = Date.now();
    await page.evaluate(async () => {
      const btn = document.getElementById('next-btn') as HTMLButtonElement;
      for (let i = 0; i < 20; i++) {
        btn.click();
        await new Promise((resolve) => setTimeout(resolve, 60));
      }
    });
    const clicksDoneAt = Date.now();
    expect(clicksDoneAt - startedAt).toBeGreaterThanOrEqual(1000);

    await expect(page.locator('#page-input')).toHaveValue('20', { timeout: 30_000 });
    await expect(page.locator('#page-indicator')).toHaveText('20 / 20');
    await expect(page.locator('#page-loading')).toBeHidden({ timeout: 30_000 });
    const image = page.locator('#page-image');
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 40_000 });
    await expect(image).toHaveAttribute('data-high-src', /\/pages\/20\/image\?w=1600$/);
    await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth), { timeout: 15_000 }).toBeGreaterThanOrEqual(1590);
    await expect.poll(() => [...finishedLow].some((url) => url.endsWith(lowSuffix())), { timeout: 15_000 }).toBe(true);
    await expect.poll(() => [...finishedHigh].some((url) => url.endsWith(highSuffix())), { timeout: 15_000 }).toBe(true);
    const canceledSkipped = [...failedLow.keys()].filter((url) => !url.endsWith(lowSuffix()));
    expect(canceledSkipped.length > 0 || peakLow <= 4).toBe(true);
    expect(peakLow).toBeLessThanOrEqual(4);
  } finally {
    await cdp.send('Network.emulateNetworkConditions', {
      offline: false,
      latency: 0,
      downloadThroughput: -1,
      uploadThroughput: -1,
    });
    await cdp.detach();
    page.off('request', onRequest);
    page.off('requestfinished', onFinished);
    page.off('requestfailed', onFailed);
    if (bookId) {
      await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`);
    }
  }
});

test('rapid next clicks at full speed with background caching bound render queue and finish final page', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const uniqueTag = `R${Date.now().toString(36)}${Math.random().toString(36).slice(2)}`.slice(0, 10).padEnd(10, 'x');
  const source = fs.readFileSync(path.join(FIXTURES, 'twenty-pages.pdf')).toString('latin1').replaceAll('Rapid page', uniqueTag);
  const tempFixture = path.join(os.tmpdir(), `nekono-twenty-${uniqueTag}.pdf`);
  fs.writeFileSync(tempFixture, Buffer.from(source, 'latin1'));
  try {
    await uploadPagesBook(page, 'Rapid Full-Speed E2E', 'rapid-full-speed', tempFixture);
  } finally {
    fs.unlinkSync(tempFixture);
  }
  const bookId = await openUploadedBook(page);
  const imagePath = new RegExp(`/books/${encodeURIComponent(bookId)}/pages/(\\d+)/image\\?w=(450|1600)$`);
  const lowSuffix = `/books/${encodeURIComponent(bookId)}/pages/20/image?w=450`;
  const highSuffix = `/books/${encodeURIComponent(bookId)}/pages/20/image?w=1600`;
  const active = new Set<import('@playwright/test').Request>();
  const activeHigh = new Set<import('@playwright/test').Request>();
  let peakLow = 0;
  let peakHigh = 0;
  const finishedLow = new Set<string>();
  const finishedHigh = new Set<string>();
  const failedLow = new Set<string>();
  const failedHigh = new Set<string>();
  const timings: Array<{ page: number; width: number; total: number; queue: number; render: number; db: number; cache: number; read: number }> = [];
  const parseTiming = (header: string | undefined) => {
    const out: Record<string, number> = {};
    for (const part of (header || '').split(',')) {
      const match = part.trim().match(/^([^;]+);dur=([\d.]+)$/);
      if (match) out[match[1]] = Number(match[2]);
    }
    return out;
  };
  const isLow = (req: import('@playwright/test').Request) => /\/image\?w=450$/.test(req.url()) && imagePath.test(req.url());
  const isHigh = (req: import('@playwright/test').Request) => /\/image\?w=1600$/.test(req.url()) && imagePath.test(req.url());
  const isBookImage = (url: string) => imagePath.test(url);
  const onRequest = (req: import('@playwright/test').Request) => {
    if (isLow(req)) {
      active.add(req);
      peakLow = Math.max(peakLow, active.size);
    } else if (isHigh(req)) {
      activeHigh.add(req);
      peakHigh = Math.max(peakHigh, activeHigh.size);
    }
  };
  const onFinished = (req: import('@playwright/test').Request) => {
    if (isLow(req)) {
      active.delete(req);
      finishedLow.add(req.url());
    } else if (isHigh(req)) {
      activeHigh.delete(req);
      finishedHigh.add(req.url());
    }
  };
  const onFailed = (req: import('@playwright/test').Request) => {
    if (isLow(req)) {
      active.delete(req);
      failedLow.add(req.url());
    } else if (isHigh(req)) {
      activeHigh.delete(req);
      failedHigh.add(req.url());
    }
  };
  const onResponse = (resp: import('@playwright/test').Response) => {
    const url = resp.url();
    if (!isBookImage(url)) return;
    const match = url.match(/\/pages\/(\d+)\/image\?w=(450|1600)$/);
    if (!match) return;
    const t = parseTiming(resp.headers()['server-timing']);
    timings.push({
      page: Number(match[1]),
      width: Number(match[2]),
      total: Number(t.total || 0),
      queue: Number(t.queue || 0),
      render: Number(t.render || 0),
      db: Number(t.db || 0),
      cache: Number(t.cache || 0),
      read: Number(t.read || 0),
    });
  };
  page.on('request', onRequest);
  page.on('requestfinished', onFinished);
  page.on('requestfailed', onFailed);
  page.on('response', onResponse);
  try {
    const backgroundStarted = page.waitForRequest((req) => {
      if (!isLow(req)) return false;
      const match = req.url().match(/\/pages\/(\d+)\/image\?w=450$/);
      return !!match && Number(match[1]) >= 4;
    }, { timeout: 10_000 });
    await backgroundStarted;
    const clickStart = Date.now();
    await page.evaluate(async () => {
      const btn = document.getElementById('next-btn') as HTMLButtonElement;
      for (let i = 0; i < 20; i++) {
        btn.click();
        await new Promise((resolve) => setTimeout(resolve, 60));
      }
    });
    await expect(page.locator('#page-input')).toHaveValue('20', { timeout: 20_000 });
    await expect(page.locator('#page-indicator')).toHaveText('20 / 20');
    await expect(page.locator('#page-loading')).toBeHidden({ timeout: 20_000 });
    const image = page.locator('#page-image');
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 20_000 });
    await expect(image).toHaveAttribute('data-high-src', /\/pages\/20\/image\?w=1600$/);
    const finalShownMs = Date.now() - clickStart;
    await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth), { timeout: 10_000 }).toBeGreaterThanOrEqual(1590);
    await expect.poll(() => [...finishedLow].some((url) => url.endsWith(lowSuffix)), { timeout: 10_000 }).toBe(true);
    await expect.poll(() => [...finishedHigh].some((url) => url.endsWith(highSuffix)), { timeout: 10_000 }).toBe(true);

    const skippedAborted = [...failedLow].filter((url) => !url.endsWith(lowSuffix)).length +
      [...failedHigh].filter((url) => !url.endsWith(highSuffix)).length;
    expect(skippedAborted > 0 || peakLow <= 4).toBe(true);
    expect(peakLow).toBeLessThanOrEqual(4);
    expect(peakHigh).toBeLessThanOrEqual(2);
    expect(finalShownMs).toBeLessThan(15_000);

    const finalLow = [...timings].reverse().find((t) => t.page === 20 && t.width === 450);
    const finalHigh = [...timings].reverse().find((t) => t.page === 20 && t.width === 1600);
    expect(finalLow).toBeTruthy();
    expect(finalHigh).toBeTruthy();
    expect(finalLow!.render).toBeGreaterThan(0);
    expect(finalHigh!.render).toBeGreaterThan(0);
    expect(finalLow!.queue).toBeLessThan(5_000);
    expect(finalHigh!.queue).toBeLessThan(5_000);
    const maxQueue = Math.max(...timings.map((t) => t.queue));
    const maxRender = Math.max(...timings.map((t) => t.render));
    expect(maxQueue).toBeLessThan(5_000);
    expect(maxRender).toBeGreaterThan(0);
    expect(maxRender).toBeLessThan(5_000);
  } finally {
    page.off('request', onRequest);
    page.off('requestfinished', onFinished);
    page.off('requestfailed', onFailed);
    page.off('response', onResponse);
    await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`);
  }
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
    await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/8\/image\?w=1600$/);
    await page.waitForTimeout(250);
    expect(highRequests).toHaveLength(1);
    expect(highRequests[0]).toContain('/pages/8/image?w=1600');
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
