import { test, expect, Page } from '@playwright/test';
import http from 'node:http';
import path from 'node:path';

const BACKEND = new URL(process.env.E2E_BASE_URL || 'http://localhost:8080');
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

const LEGACY_SW = `const CACHE = 'nekono-shell-v8';
const SHELL = [
  '/', '/index.html', '/app.js', '/annotations.js', '/styles.css', '/manifest.webmanifest', '/icon.svg',
  '/icons/icon-192.png', '/icons/icon-512.png',
  '/icons/icon-maskable-192.png', '/icons/icon-maskable-512.png',
  '/icons/apple-touch-icon.png', '/icons/favicon-32.png', '/icons/favicon-16.png',
];
self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE).then((c) => c.addAll(SHELL)).then(() => self.skipWaiting()));
});
self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});
self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== location.origin) return;
  if (url.pathname === '/api/v1/version') return;
  if (url.pathname.startsWith('/api/')) return;
  if (url.pathname.startsWith('/assets/')) return;
  event.respondWith(
    caches.match(req).then((cached) => cached || fetch(req).then((res) => {
      if (res.ok && (url.pathname === '/' || url.pathname.endsWith('.js') || url.pathname.endsWith('.css') || url.pathname.endsWith('.svg') || url.pathname.endsWith('.png') || url.pathname.endsWith('.webmanifest') || url.pathname.endsWith('.woff2') || url.pathname.endsWith('.ttf'))) {
        const copy = res.clone();
        caches.open(CACHE).then((c) => c.put(req, copy));
      }
      return res;
    }).catch(() => caches.match('/index.html')))
  );
});
`;

type Phase = 'legacy' | 'v2' | 'v3';
const VERSIONS: Record<Phase, string> = { legacy: 'old-1', v2: 'new-2', v3: 'new-3' };

function makeLegacyApp(source: string) {
  return source
    .replace('await deleteShellCaches();', '/* legacy client does not clear shell caches */')
    .replace("register('/sw.js', { updateViaCache: 'none' })", "register('/sw.js')")
    .replace(
      /const nextUrl = new URL\(location\.href\);\s*nextUrl\.searchParams\.set\('_v', String\(Date\.now\(\)\)\);\s*location\.replace\(nextUrl\.toString\(\)\);/,
      'location.reload();',
    );
}

async function startVersionProxy() {
  let phase: Phase = 'legacy';
  let port = 0;
  const fetchBackend = (pathname: string, method = 'GET', reqHeaders: http.IncomingHttpHeaders = {}) => new Promise<{ status: number; headers: http.IncomingHttpHeaders; body: Buffer }>((resolve, reject) => {
    const headers = { ...reqHeaders, host: BACKEND.host };
    delete headers['accept-encoding'];
    const request = http.request({
      hostname: BACKEND.hostname,
      port: BACKEND.port || 80,
      path: pathname,
      method,
      headers,
    }, (res) => {
      const chunks: Buffer[] = [];
      res.on('data', (chunk) => chunks.push(chunk));
      res.on('end', () => resolve({ status: res.statusCode || 500, headers: res.headers, body: Buffer.concat(chunks) }));
    });
    request.on('error', reject);
    request.end();
  });

  const server = http.createServer(async (req, res) => {
    const method = req.method || 'GET';
    const reqUrl = new URL(req.url || '/', `http://localhost:${port}`);
    const version = VERSIONS[phase];
    const send = (status: number, headers: http.IncomingHttpHeaders, body: Buffer | string) => {
      const buf = Buffer.isBuffer(body) ? body : Buffer.from(body);
      const outHeaders: http.IncomingHttpHeaders = {
        ...headers,
        'content-length': String(buf.length),
        'x-app-version': version,
      };
      delete outHeaders['content-encoding'];
      delete outHeaders['transfer-encoding'];
      res.writeHead(status, outHeaders);
      res.end(buf);
    };
    try {
      if (reqUrl.pathname === '/api/v1/version') {
        send(200, {
          'content-type': 'application/json',
          'cache-control': 'no-store',
          'access-control-expose-headers': 'X-App-Version',
        }, JSON.stringify({ version }));
        return;
      }
      if (reqUrl.pathname === '/sw.js') {
        if (phase === 'legacy') {
          send(200, { 'content-type': 'text/javascript; charset=utf-8', 'cache-control': 'no-store' }, LEGACY_SW);
          return;
        }
        const result = await fetchBackend('/sw.js');
        send(result.status, { ...result.headers, 'content-type': 'text/javascript; charset=utf-8', 'cache-control': 'no-store' }, result.body);
        return;
      }
      if (reqUrl.pathname === '/' || reqUrl.pathname === '/index.html') {
        const result = await fetchBackend('/index.html');
        const body = result.body.toString('utf8').replace(
          /<meta name="app-version" content="[^"]*">/,
          `<meta name="app-version" content="${version}">`,
        );
        send(result.status, { ...result.headers, 'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-cache' }, body);
        return;
      }
      if (reqUrl.pathname === '/app.js') {
        const result = await fetchBackend('/app.js');
        let body = result.body.toString('utf8');
        if (phase === 'legacy') body = makeLegacyApp(body);
        send(result.status, { ...result.headers, 'content-type': 'text/javascript; charset=utf-8', 'cache-control': 'no-cache' }, body);
        return;
      }

      const headers: http.IncomingHttpHeaders = { ...req.headers, host: BACKEND.host };
      delete headers['accept-encoding'];
      if (headers.origin) headers.origin = BACKEND.origin;
      if (headers.referer) headers.referer = headers.referer.replace(`http://localhost:${port}`, BACKEND.origin);
      const proxyReq = http.request({
        hostname: BACKEND.hostname,
        port: BACKEND.port || 80,
        path: req.url,
        method,
        headers,
      }, (proxyRes) => {
        const chunks: Buffer[] = [];
        proxyRes.on('data', (chunk) => chunks.push(chunk));
        proxyRes.on('end', () => send(proxyRes.statusCode || 500, proxyRes.headers, Buffer.concat(chunks)));
      });
      proxyReq.on('error', (error) => {
        console.error('version proxy request failed', error);
        send(502, { 'content-type': 'text/plain' }, 'Bad Gateway');
      });
      req.pipe(proxyReq);
    } catch (error) {
      console.error('version proxy internal error', error);
      send(500, { 'content-type': 'text/plain' }, 'Internal Server Error');
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
  const address = server.address();
  if (!address || typeof address === 'string') throw new Error('proxy port unavailable');
  port = address.port;
  return {
    origin: `http://localhost:${port}`,
    setPhase(next: Phase) { phase = next; },
    close: () => new Promise<void>((resolve) => server.close(() => resolve())),
  };
}

async function waitForLegacyServiceWorker(page: Page) {
  await page.waitForFunction(async () => {
    if (!('serviceWorker' in navigator)) return false;
    const reg = await navigator.serviceWorker.ready;
    return !!reg.active && !!navigator.serviceWorker.controller;
  }, null, { timeout: 15_000 });
}

test('legacy SW update flow reloads to the new shell and keeps cached images from re-showing the banner', async ({ page }) => {
  test.setTimeout(120_000);
  const proxy = await startVersionProxy();
  await page.goto(`${proxy.origin}/`);
  await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'old-1');
  await page.fill('input[name="username"]', 'owner');
  await page.fill('input[name="password"]', 'e2e-password');
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();

  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', 'Legacy SW Update Flow');
  await page.fill('#up-folder', 'SW Flow');
  await page.fill('#up-tags', 'sw-flow');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/0$/);
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  const image = page.locator('#page-image');
  await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 20_000 });
  await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
  await waitForLegacyServiceWorker(page);
  const initial = await page.evaluate(async () => ({
    meta: document.querySelector('meta[name="app-version"]')?.getAttribute('content'),
    caches: await caches.keys(),
  }));
  expect(initial.meta).toBe('old-1');
  expect(initial.caches).toContain('nekono-shell-v8');

  try {
    proxy.setPhase('v2');
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('2');
    const banner = page.locator('[data-update-banner]');
    await expect(banner).toBeVisible({ timeout: 15_000 });
    await expect(banner).toContainText('old-1 → new-2');

    await Promise.all([
      page.waitForNavigation({ waitUntil: 'load' }),
      banner.locator('.update-banner-reload').click(),
    ]);
    await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'new-2');
    await expect(page.locator('#page-input')).toHaveValue('2');
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/1`);
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 20_000 });
    await page.waitForTimeout(300);
    await expect(page.locator('[data-update-banner]')).toHaveCount(0);

    const afterLegacyReload = await page.evaluate(async () => ({
      caches: await caches.keys(),
      sw: navigator.serviceWorker.controller?.scriptURL || '',
      lowres: await caches.has('nekono-lowres-pages-v1'),
    }));
    expect(afterLegacyReload.caches).not.toContain('nekono-shell-v8');
    expect(afterLegacyReload.caches).toContain('nekono-shell-v10');
    expect(afterLegacyReload.lowres).toBe(true);
    expect(afterLegacyReload.sw).toMatch(/\/sw\.js$/);

    await page.click('#prev-btn');
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 20_000 });
    await page.waitForTimeout(300);
    await expect(page.locator('[data-update-banner]')).toHaveCount(0);

    proxy.setPhase('v3');
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await expect(page.locator('[data-update-banner]')).toBeVisible({ timeout: 15_000 });
    await expect(page.locator('[data-update-banner]')).toContainText('new-2 → new-3');

    const navigationRequests: string[] = [];
    const onRequest = (req: import('@playwright/test').Request) => {
      if (req.isNavigationRequest()) navigationRequests.push(req.url());
    };
    page.on('request', onRequest);
    await Promise.all([
      page.waitForNavigation({ waitUntil: 'load' }),
      page.locator('[data-update-banner] .update-banner-reload').click(),
    ]);
    page.off('request', onRequest);
    await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'new-3');
    const navigatedUrl = navigationRequests.find((url) => new URL(url).searchParams.has('_v'));
    expect(navigatedUrl).toBeTruthy();
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/1`);
    await expect(page.locator('#page-input')).toHaveValue('2');
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 20_000 });
    await page.waitForTimeout(300);
    await expect(page.locator('[data-update-banner]')).toHaveCount(0);

    await page.click('#prev-btn');
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 20_000 });
    await page.waitForTimeout(300);
    await expect(page.locator('[data-update-banner]')).toHaveCount(0);
  } finally {
    await proxy.close();
    await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(bookId)}`).catch(() => {});
  }
});
