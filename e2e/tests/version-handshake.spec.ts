import { test, expect, Page, Route } from '@playwright/test';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';

test.use({ serviceWorkers: 'block' });

type VersionRouteOptions = {
  clientVersion?: string;
  serverVersion?: string | null | ((pathname: string) => string | null);
};

function versionRoute(options: VersionRouteOptions) {
  return async (route: Route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (req.resourceType() === 'document') {
      const res = await route.fetch();
      let body = await res.text();
      if (options.clientVersion) {
        body = body.replace(
          /<meta name="app-version" content="[^"]*">/,
          `<meta name="app-version" content="${options.clientVersion}">`,
        );
      }
      const headers = { ...res.headers() };
      delete headers['content-length'];
      delete headers['content-encoding'];
      await route.fulfill({ response: res, body, headers });
      return;
    }
    if (url.pathname.startsWith('/api/v1/')) {
      const res = await route.fetch();
      const headers = { ...res.headers() };
      const value = typeof options.serverVersion === 'function'
        ? options.serverVersion(url.pathname)
        : options.serverVersion;
      if (value === null) delete headers['x-app-version'];
      else if (value !== undefined) headers['x-app-version'] = value;
      if (url.pathname === '/api/v1/version' && value !== null && value !== undefined) {
        headers['content-type'] = 'application/json';
        delete headers['content-length'];
        await route.fulfill({ response: res, headers, body: JSON.stringify({ version: value }) });
        return;
      }
      await route.fulfill({ response: res, headers });
      return;
    }
    await route.continue();
  };
}

async function expectNoBanner(page: Page) {
  await expect(page.locator('[data-update-banner]')).toHaveCount(0);
}

test.describe('app version handshake', () => {
  test('dev default exposes header/version endpoint and shows no update banner', async ({ page }) => {
    const apiRes = await page.request.get(`${BASE_URL}/api/v1/version`);
    expect(apiRes.status()).toBe(200);
    expect(apiRes.headers()['x-app-version']).toBe('dev');
    expect(apiRes.headers()['access-control-expose-headers']).toContain('X-App-Version');
    expect(apiRes.headers()['cache-control']).toBe('no-store');
    expect(await apiRes.json()).toEqual({ version: 'dev' });

    const versionRequests: string[] = [];
    page.on('request', (req) => {
      if (new URL(req.url()).pathname === '/api/v1/version') versionRequests.push(req.url());
    });
    await page.goto('/');
    await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'dev');
    await expect(page.locator('#login-form')).toBeVisible();
    await expect.poll(() => versionRequests.length).toBeGreaterThanOrEqual(1);
    await expectNoBanner(page);
  });

  test('does not show a banner when X-App-Version header is absent', async ({ page }) => {
    await page.route('**/*', versionRoute({ serverVersion: null }));
    await page.goto('/');
    await expect(page.locator('#login-form')).toBeVisible();
    await page.waitForTimeout(300);
    await expect(page.locator('[data-update-banner]')).toHaveCount(0);
  });

  test('does not show a banner when non-dev client and server versions match', async ({ page }) => {
    await page.route('**/*', versionRoute({ clientVersion: 'rel-match', serverVersion: 'rel-match' }));
    await page.goto('/');
    await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'rel-match');
    await expect(page.locator('#login-form')).toBeVisible();
    await page.waitForTimeout(300);
    await expectNoBanner(page);
  });

  test('shows version banner on mismatch and reloads after clearing the shell', async ({ page }) => {
    const handler = versionRoute({ clientVersion: 'rel-old', serverVersion: 'rel-new' });
    await page.route('**/*', handler);
    await page.goto('/');
    await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'rel-old');
    const banner = page.locator('[data-update-banner]');
    await expect(banner).toBeVisible();
    await expect(banner).toHaveAttribute('role', 'status');
    await expect(banner).toContainText('新しいバージョンが利用可能です');
    await expect(banner).toContainText('rel-old → rel-new');
    await expect(banner.locator('button')).toHaveText('リロード');

    await page.unroute('**/*', handler);
    await banner.locator('button').click();
    await expect(page.locator('meta[name="app-version"]')).toHaveAttribute('content', 'dev');
    await expect(page.locator('#login-form')).toBeVisible();
    await expectNoBanner(page);
  });

  test('settings shows client and server versions', async ({ page }) => {
    const handler = versionRoute({ clientVersion: 'rel-client', serverVersion: 'rel-server' });
    await page.route('**/*', handler);
    await page.goto('/');
    await page.fill('input[name="username"]', USERNAME);
    await page.fill('input[name="password"]', PASSWORD);
    await page.click('#login-form button[type="submit"]');
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.click('#settings-button');
    await expect(page.locator('#settings-panel-general')).toBeVisible();
    await expect(page.locator('#settings-app-version')).toHaveText('rel-client');
    await expect(page.locator('#settings-server-version')).toHaveText('rel-server');
    await page.unroute('**/*', handler);
  });

  test('detects a version change while idle via the version endpoint on focus', async ({ page }) => {
    let changed = false;
    const handler = versionRoute({
      clientVersion: 'rel-1',
      serverVersion: (pathname) => (pathname === '/api/v1/version' && changed ? 'rel-2' : 'rel-1'),
    });
    await page.route('**/*', handler);
    await page.goto('/');
    await expect(page.locator('#login-form')).toBeVisible();
    await expectNoBanner(page);
    changed = true;
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    const banner = page.locator('[data-update-banner]');
    await expect(banner).toBeVisible();
    await expect(banner).toContainText('rel-1 → rel-2');
    await page.unroute('**/*', handler);
  });
});
