import { test, expect, Page } from '@playwright/test';

async function waitForServiceWorkerControl(page: Page) {
  await page.waitForFunction(async () => {
    if (!('serviceWorker' in navigator)) return false;
    const registration = await navigator.serviceWorker.ready;
    return !!registration.active && !!navigator.serviceWorker.controller;
  }, null, { timeout: 15_000 });
}

test('reload button clears shell caches, unregisters service worker, and keeps page cache', async ({ page }) => {
  await page.addInitScript(() => {
    const originalFetch = window.fetch.bind(window);
    window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input);
      if (url.endsWith('/api/v1/version') && sessionStorage.getItem('e2e-sw-banner-done') !== '1') {
        return Promise.resolve(new Response(JSON.stringify({ version: 'rel-new' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', 'X-App-Version': 'rel-new', 'Cache-Control': 'no-store' },
        }));
      }
      return originalFetch(input, init);
    };
  });
  let firstDocument = true;
  const handler = async (route: import('@playwright/test').Route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (req.resourceType() === 'document' && url.pathname === '/' && firstDocument) {
      firstDocument = false;
      const res = await route.fetch();
      let body = await res.text();
      body = body.replace(
        /<meta name="app-version" content="[^"]*">/,
        '<meta name="app-version" content="rel-old">',
      );
      const headers = { ...res.headers() };
      delete headers['content-length'];
      delete headers['content-encoding'];
      await route.fulfill({ response: res, body, headers });
      return;
    }
    await route.continue();
  };
  await page.route('**/*', handler);
  await page.goto('/');
  await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'rel-old');
  await waitForServiceWorkerControl(page);
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  const banner = page.locator('[data-update-banner]');
  await expect(banner).toBeVisible();
  await expect(banner).toContainText('rel-old → rel-new');

  await page.evaluate(async () => {
    const oldShell = await caches.open('nekono-shell-v8');
    await oldShell.put('/', new Response('<!doctype html><title>old-shell</title><div id="old-shell">old</div>', {
      headers: { 'Content-Type': 'text/html' },
    }));
    await oldShell.put('/app.js', new Response('window.__OLD_SHELL__ = true;', {
      headers: { 'Content-Type': 'text/javascript' },
    }));
    const bookId = 'keep-book';
    const now = Date.now();
    localStorage.setItem('nekono-lowres-cache-meta-v1', JSON.stringify({
      version: 1,
      books: {
        [bookId]: {
          bookId,
          title: 'Keep',
          totalPages: 2,
          lastUsedAt: now,
          qualities: {
            low: { pages: { 0: 4 }, totalBytes: 4, lastUsedAt: now },
            high: { pages: {}, totalBytes: 0, lastUsedAt: 0 },
          },
        },
      },
    }));
    const pageCache = await caches.open('nekono-lowres-pages-v1');
    await pageCache.put(
      new URL(`/__page-cache/${bookId}/w=450/0`, location.origin).toString(),
      new Response('keep', { headers: { 'Content-Type': 'image/jpeg' } }),
    );
  });
  const before = await page.evaluate(async () => {
    const keys = await caches.keys();
    const oldShell = await caches.open('nekono-shell-v8');
    const oldApp = await oldShell.match('/app.js');
    return { keys, oldApp: oldApp ? await oldApp.text() : '' };
  });
  expect(before.keys).toContain('nekono-shell-v8');
  expect(before.oldApp).toContain('__OLD_SHELL__');

  await page.evaluate(() => sessionStorage.setItem('e2e-sw-banner-done', '1'));
  await page.unroute('**/*', handler);
  const reloadRequests: string[] = [];
  const onReloadRequest = (req: import('@playwright/test').Request) => {
    if (req.isNavigationRequest()) reloadRequests.push(req.url());
  };
  page.on('request', onReloadRequest);
  const reloadButton = page.locator('[data-update-banner] .update-banner-reload');
  await Promise.all([
    page.waitForNavigation({ waitUntil: 'load' }),
    reloadButton.click(),
  ]);
  page.off('request', onReloadRequest);
  expect(reloadRequests.some((url) => new URL(url).searchParams.has('_v'))).toBe(true);

  await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'dev');
  await expect(page.locator('#login-form')).toBeVisible();
  await expect(page.locator('#old-shell')).toHaveCount(0);
  expect(await page.evaluate(() => (window as any).__OLD_SHELL__)).toBeUndefined();
  await waitForServiceWorkerControl(page);

  const after = await page.evaluate(async () => {
    const keys = (await caches.keys()).sort();
    const pageCache = await caches.open('nekono-lowres-pages-v1');
    const kept = await pageCache.match(new URL('/__page-cache/keep-book/w=450/0', location.origin).toString());
    let oldShellStillCached = false;
    for (const key of keys.filter((name) => name.startsWith('nekono-shell-'))) {
      const cache = await caches.open(key);
      const root = await cache.match('/');
      if (root && (await root.text()).includes('old-shell')) oldShellStillCached = true;
    }
    const registration = await navigator.serviceWorker.ready;
    return {
      keys,
      kept: kept ? await kept.text() : null,
      oldShellStillCached,
      active: registration.active?.scriptURL || '',
    };
  });
  expect(after.keys).not.toContain('nekono-shell-v8');
  expect(after.keys).toContain('nekono-shell-v10');
  expect(after.keys).toContain('nekono-lowres-pages-v1');
  expect(after.kept).toBe('keep');
  expect(after.oldShellStillCached).toBe(false);
  expect(after.active).toMatch(/\/sw\.js$/);
});

test('service worker serves shell network-first online and falls back to shell cache offline', async ({ page, context }) => {
  await page.addInitScript(() => {
    const originalFetch = window.fetch.bind(window);
    window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input);
      if (url.endsWith('/api/v1/auth/me') && !navigator.onLine) {
        return Promise.resolve(new Response(JSON.stringify({ authenticated: false, has_passkeys: false }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }));
      }
      return originalFetch(input, init);
    };
  });
  await page.goto('/');
  await waitForServiceWorkerControl(page);

  await page.evaluate(async () => {
    const shell = await caches.open('nekono-shell-v10');
    await shell.put('/', new Response('<!doctype html><title>stale-shell</title><div id="stale-shell">stale</div>', {
      headers: { 'Content-Type': 'text/html' },
    }));
    await shell.put('/app.js', new Response('window.__STALE_SHELL__ = true;', {
      headers: { 'Content-Type': 'text/javascript' },
    }));
  });
  const versionedNavigation = await page.evaluate(async () => {
    const versionedUrl = new URL('/?_v=e2e-shell', location.origin).toString();
    const res = await fetch(versionedUrl);
    const text = await res.text();
    const shell = await caches.open('nekono-shell-v10');
    const versioned = await shell.match(versionedUrl);
    const unversioned = await shell.match('/');
    return {
      ok: res.ok,
      current: text.includes('<title>nekono-library</title>'),
      versionedCached: !!versioned,
      unversionedText: unversioned ? await unversioned.text() : '',
    };
  });
  expect(versionedNavigation.ok).toBe(true);
  expect(versionedNavigation.current).toBe(true);
  expect(versionedNavigation.versionedCached).toBe(true);
  expect(versionedNavigation.unversionedText).not.toContain('stale-shell');
  expect(versionedNavigation.unversionedText).toContain('<title>nekono-library</title>');
  const onlineApp = await page.evaluate(async () => {
    const res = await fetch('/app.js');
    const text = await res.text();
    const shell = await caches.open('nekono-shell-v10');
    const cached = await shell.match('/app.js');
    return {
      stale: text.includes('__STALE_SHELL__'),
      current: text.includes('reloadWithUpdatedShell'),
      cachedStale: cached ? (await cached.text()).includes('__STALE_SHELL__') : null,
    };
  });
  expect(onlineApp.stale).toBe(false);
  expect(onlineApp.current).toBe(true);
  expect(onlineApp.cachedStale).toBe(false);

  await context.setOffline(true);
  try {
    await page.reload({ waitUntil: 'domcontentloaded' });
    await expect(page.locator('#login-form')).toBeVisible({ timeout: 10_000 });
    await expect(page).toHaveTitle('nekono-library');
    await page.goto('/?_v=offline-stamp', { waitUntil: 'domcontentloaded' });
    await expect(page.locator('#login-form')).toBeVisible({ timeout: 10_000 });
    await expect(page).toHaveTitle('nekono-library');
    const offlineApp = await page.evaluate(async () => {
      const res = await fetch('/app.js');
      const text = await res.text();
      return { ok: res.ok, current: text.includes('reloadWithUpdatedShell') };
    });
    expect(offlineApp.ok).toBe(true);
    expect(offlineApp.current).toBe(true);
  } finally {
    await context.setOffline(false);
  }
});
