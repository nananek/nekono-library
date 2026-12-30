import { test, expect } from '@playwright/test';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';

test.use({ serviceWorkers: 'block' });

function pngSize(body: Buffer) {
  expect(body.subarray(1, 4).toString('ascii')).toBe('PNG');
  return { width: body.readUInt32BE(16), height: body.readUInt32BE(20) };
}

test('PWA manifest, icons, and branding metadata load without errors', async ({ page }) => {
  const consoleErrors: string[] = [];
  const failedResponses: string[] = [];
  const isBuildFont = (url: string) => url.includes('/fonts/');
  page.on('console', (msg) => {
    if (msg.type() !== 'error') return;
    if (isBuildFont(msg.location().url)) return;
    consoleErrors.push(`${msg.text()} @ ${msg.location().url}`);
  });
  page.on('pageerror', (err) => consoleErrors.push(String(err)));
  page.on('response', (resp) => {
    if (resp.status() >= 400 && !isBuildFont(resp.url())) failedResponses.push(`${resp.status()} ${resp.url()}`);
  });

  await page.goto('/');
  await expect(page).toHaveTitle('nekono-library');
  await expect(page.locator('h1')).toHaveText('nekono-library');

  const head = await page.evaluate(() => {
    const content = (selector: string) => document.querySelector(selector)?.getAttribute('content');
    return {
      themeColor: content('meta[name="theme-color"]'),
      appleCapable: content('meta[name="apple-mobile-web-app-capable"]'),
      mobileCapable: content('meta[name="mobile-web-app-capable"]'),
      appleTitle: content('meta[name="apple-mobile-web-app-title"]'),
      manifest: document.querySelector('link[rel="manifest"]')?.getAttribute('href'),
      icons: Array.from(document.querySelectorAll('link[rel="icon"], link[rel="apple-touch-icon"]')).map((el) => ({
        rel: el.getAttribute('rel'),
        href: el.getAttribute('href'),
        sizes: el.getAttribute('sizes'),
        type: el.getAttribute('type'),
      })),
    };
  });
  expect(head).toEqual({
    themeColor: '#f7f4ee',
    appleCapable: 'yes',
    mobileCapable: 'yes',
    appleTitle: 'nekono-library',
    manifest: '/manifest.webmanifest',
    icons: [
      { rel: 'icon', href: '/icon.svg', sizes: null, type: 'image/svg+xml' },
      { rel: 'icon', href: '/icons/favicon-32.png', sizes: '32x32', type: 'image/png' },
      { rel: 'icon', href: '/icons/favicon-16.png', sizes: '16x16', type: 'image/png' },
      { rel: 'apple-touch-icon', href: '/icons/apple-touch-icon.png', sizes: '180x180', type: null },
    ],
  });

  const manifestResp = await page.request.get(`${BASE_URL}/manifest.webmanifest`);
  expect(manifestResp.status()).toBe(200);
  expect(manifestResp.headers()['content-type']).toContain('application/manifest+json');
  const manifest = await manifestResp.json();
  expect(manifest).toMatchObject({
    name: 'nekono-library',
    short_name: 'nekono-library',
    lang: 'ja',
    start_url: '/',
    scope: '/',
    display: 'standalone',
    background_color: '#f7f4ee',
    theme_color: '#f7f4ee',
  });
  expect(manifest.description).toContain('電子書籍ライブラリ');
  expect(manifest.categories.length).toBeGreaterThan(0);

  const expectedIcons: Record<string, { sizes: string; type: string; purpose: string }> = {
    '/icon.svg': { sizes: 'any', type: 'image/svg+xml', purpose: 'any' },
    '/icons/icon-192.png': { sizes: '192x192', type: 'image/png', purpose: 'any' },
    '/icons/icon-512.png': { sizes: '512x512', type: 'image/png', purpose: 'any' },
    '/icons/icon-maskable-192.png': { sizes: '192x192', type: 'image/png', purpose: 'maskable' },
    '/icons/icon-maskable-512.png': { sizes: '512x512', type: 'image/png', purpose: 'maskable' },
    '/icons/apple-touch-icon.png': { sizes: '180x180', type: 'image/png', purpose: 'any' },
    '/icons/favicon-32.png': { sizes: '32x32', type: 'image/png', purpose: 'any' },
    '/icons/favicon-16.png': { sizes: '16x16', type: 'image/png', purpose: 'any' },
  };
  expect(new Set(manifest.icons.map((icon: any) => icon.src))).toEqual(new Set(Object.keys(expectedIcons)));
  for (const icon of manifest.icons) {
    const expected = expectedIcons[icon.src];
    expect(icon).toMatchObject(expected);
    const resp = await page.request.get(`${BASE_URL}${icon.src}`);
    expect(resp.status(), icon.src).toBe(200);
    expect(resp.headers()['content-type']).toContain(icon.type);
    const body = await resp.body();
    if (icon.type === 'image/png') {
      const [w, h] = icon.sizes.split('x').map(Number);
      expect(pngSize(body), icon.src).toEqual({ width: w, height: h });
    } else {
      expect(body.subarray(0, 4).toString('utf8')).toBe('<svg');
    }
  }

  const browserResults = await page.evaluate(async (urls: string[]) => {
    const results = [];
    for (const url of urls) {
      const res = await fetch(url, { cache: 'no-store' });
      await res.arrayBuffer();
      results.push({ url, status: res.status });
    }
    return results;
  }, ['/manifest.webmanifest', '/icon.svg', ...manifest.icons.map((icon: any) => icon.src), ...head.icons.map((icon) => icon.href!)]);
  for (const result of browserResults) {
    expect(result.status, result.url).toBe(200);
  }

  await page.waitForTimeout(100);
  expect(failedResponses).toEqual([]);
  expect(consoleErrors).toEqual([]);
});
