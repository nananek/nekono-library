const CACHE = 'nekono-shell-v10';
const SHELL_CACHE_PREFIX = 'nekono-shell-';
const SHELL = [
  '/', '/index.html', '/app.js', '/annotations.js', '/styles.css', '/manifest.webmanifest', '/icon.svg',
  '/icons/icon-192.png', '/icons/icon-512.png',
  '/icons/icon-maskable-192.png', '/icons/icon-maskable-512.png',
  '/icons/apple-touch-icon.png', '/icons/favicon-32.png', '/icons/favicon-16.png',
];

function isShellRequest(request, url) {
  if (request.mode === 'navigate') return true;
  if (url.pathname === '/' || url.pathname === '/index.html') return true;
  return url.pathname.endsWith('.js') || url.pathname.endsWith('.css') || url.pathname.endsWith('.webmanifest');
}

async function cachePut(request, response) {
  try {
    const cache = await caches.open(CACHE);
    const url = new URL(request.url);
    const hasVersion = url.searchParams.has('_v');
    const unversionedResponse = hasVersion ? response.clone() : null;
    await cache.put(request, response);
    if (hasVersion) {
      url.searchParams.delete('_v');
      await cache.put(new Request(url.toString()), unversionedResponse);
    }
  } catch { /* ignore cache write errors */ }
}

async function networkFirst(request) {
  try {
    const response = await fetch(request);
    if (response && response.ok) await cachePut(request, response.clone());
    return response;
  } catch (error) {
    const cached = await caches.match(request);
    if (cached) return cached;
    if (request.mode === 'navigate') {
      const fallback = await caches.match('/index.html') || await caches.match('/');
      if (fallback) return fallback;
    }
    throw error;
  }
}

async function cacheFirst(request) {
  const cached = await caches.match(request);
  if (cached) return cached;
  const response = await fetch(request);
  if (response && response.ok) await cachePut(request, response.clone());
  return response;
}

self.addEventListener('install', (event) => {
  event.waitUntil((async () => {
    const keys = await caches.keys();
    const oldShells = keys.filter((key) => key.startsWith(SHELL_CACHE_PREFIX) && key !== CACHE);
    await Promise.all(oldShells.map((key) => caches.delete(key)));
    const cache = await caches.open(CACHE);
    await cache.addAll(SHELL);
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    const keys = await caches.keys();
    const oldShells = keys.filter((key) => key.startsWith(SHELL_CACHE_PREFIX) && key !== CACHE);
    await Promise.all(oldShells.map((key) => caches.delete(key)));
    await self.clients.claim();
  })());
});

self.addEventListener('message', (event) => {
  if (event.data === 'SKIP_WAITING') self.skipWaiting();
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  if (url.pathname === '/api/v1/version') return;
  if (url.pathname.startsWith('/api/')) return;
  if (url.pathname.startsWith('/assets/')) return;
  if (url.pathname.startsWith('/__page-cache/')) return;
  if (isShellRequest(req, url)) {
    event.respondWith(networkFirst(req));
    return;
  }
  event.respondWith(cacheFirst(req));
});
