import type { Route } from '@playwright/test';

export type VersionRouteOptions = {
  clientVersion?: string;
  serverVersion?: string | null | ((pathname: string) => string | null);
};

export function versionRoute(options: VersionRouteOptions) {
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
