import { test, expect, Page, Route } from '@playwright/test';
import crypto from 'node:crypto';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');
const PENDING_PREFIX = 'nekono-pending-annotation-ops-v1:';

test.use({ serviceWorkers: 'block' });

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadAndOpenBook(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await expect(page.locator('#up-open')).toBeVisible();
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return bookId;
}

async function drawStroke(page: Page) {
  const box = await page.locator('#annot-drawing').boundingBox();
  expect(box).toBeTruthy();
  const b = box!;
  await page.mouse.move(b.x + b.width * 0.35, b.y + b.height * 0.4);
  await page.mouse.down();
  await page.mouse.move(b.x + b.width * 0.55, b.y + b.height * 0.45, { steps: 4 });
  await page.mouse.up();
}

async function waitOpsCount(page: Page, bookId: string, expected: number) {
  await expect.poll(async () => {
    const res = await page.request.get(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}/changes?since=0`);
    if (!res.ok()) return -1;
    const body = await res.json();
    return Array.isArray(body.ops) ? body.ops.length : -1;
  }, { timeout: 20_000 }).toBe(expected);
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

test('offline annotation survives page navigation and replays after reconnect', async ({ page, context }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Nav ${Date.now()}`);
  try {
    // Let the adjacent page data/image prefetch complete so offline page navigation works.
    await page.waitForTimeout(1200);
    await page.click('[data-tool="pen"]');

    await context.setOffline(true);
    await drawStroke(page);
    await expect.poll(() => page.locator('#annot-status').getAttribute('data-pending')).toBe('1');

    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');

    await context.setOffline(false);
    await waitOpsCount(page, bookId, 1);

    const pageOne = await page.request.get(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}/pages/1`);
    expect(pageOne.ok()).toBe(true);
    const snapshot = await pageOne.json();
    expect(snapshot.elements.filter((el: any) => el.type === 'stroke')).toHaveLength(1);

    await page.click('#prev-btn');
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
  } finally {
    await context.setOffline(false);
    await deleteBook(page, bookId);
  }
});

test('pending offline annotation replays after reload', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Reload ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  let blockOps = true;
  const abortOps = (route: Route) => {
    if (blockOps) return route.abort();
    return route.continue();
  };
  await page.route(opsPattern, abortOps);
  try {
    await page.click('[data-tool="pen"]');
    await drawStroke(page);
    await expect.poll(() => page.locator('#annot-status').getAttribute('data-pending')).toBe('1');
    await expect.poll(() => page.evaluate((prefix) => (
      Object.keys(localStorage).some((key) => key.startsWith(prefix))
    ), PENDING_PREFIX), { timeout: 5_000 }).toBe(true);
    expect(await page.evaluate((prefix) => {
      const key = Object.keys(localStorage).find((k) => k.startsWith(prefix));
      return key ? JSON.parse(localStorage.getItem(key) || '{}') : null;
    }, PENDING_PREFIX)).toBeTruthy();

    await page.reload();
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
    await expect.poll(() => page.locator('#annot-status').getAttribute('data-pending')).toBe('1');
    await waitOpsCount(page, bookId, 0);

    blockOps = false;
    await page.unroute(opsPattern, abortOps);
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await waitOpsCount(page, bookId, 1);
    await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');

    const pageOne = await page.request.get(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}/pages/1`);
    expect(pageOne.ok()).toBe(true);
    const snapshot = await pageOne.json();
    expect(snapshot.elements.filter((el: any) => el.type === 'stroke')).toHaveLength(1);
  } finally {
    blockOps = false;
    await page.unroute(opsPattern, abortOps).catch(() => {});
    await deleteBook(page, bookId);
  }
});

async function openViewerAt(page: Page, bookId: string) {
  await page.goto(`${BASE_URL}/#/doc/${encodeURIComponent(bookId)}/1`);
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
}

async function pendingStorage(page: Page) {
  return page.evaluate((prefix) => {
    const key = Object.keys(localStorage).find((k) => k.startsWith(prefix));
    if (!key) return null;
    return { key, raw: localStorage.getItem(key) || '' };
  }, PENDING_PREFIX);
}

test('queued annotation survives logout and replays after same-user login', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Logout ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const abortOps = (route: Route) => route.abort();
  let loggedBackIn = false;
  try {
    await page.route(opsPattern, abortOps);
    await page.click('[data-tool="pen"]');
    await drawStroke(page);
    await expect.poll(() => page.locator('#annot-status').getAttribute('data-pending')).toBe('1');
    await expect.poll(async () => (await pendingStorage(page)) !== null).toBe(true);

    await page.evaluate(() => { location.hash = '#/'; });
    await expect(page.locator('#logout')).toBeVisible();
    await page.click('#logout');
    await expect(page.locator('#login-form')).toBeVisible();
    expect(await pendingStorage(page)).not.toBeNull();

    await page.unroute(opsPattern, abortOps);
    await page.fill('input[name="username"]', USERNAME);
    await page.fill('input[name="password"]', PASSWORD);
    await page.click('#login-form button[type="submit"]');
    await expect(page.locator('#upload-button')).toBeVisible();
    loggedBackIn = true;
    await openViewerAt(page, bookId);
    await waitOpsCount(page, bookId, 1);
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
  } finally {
    await page.unroute(opsPattern, abortOps).catch(() => {});
    if (loggedBackIn) await deleteBook(page, bookId);
  }
});

test('cross-tab pending op flushes while another tab keeps the same book open', async ({ page, context }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline CrossTab ${Date.now()}`);
  const pageB = await context.newPage();
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const abortOps = (route: Route) => route.abort();
  try {
    await openViewerAt(pageB, bookId);
    await page.route(opsPattern, abortOps);
    await page.click('[data-tool="pen"]');
    await drawStroke(page);
    await page.close();

    await pageB.evaluate(() => {
      window.dispatchEvent(new Event('online'));
      window.dispatchEvent(new Event('focus'));
    });
    await waitOpsCount(pageB, bookId, 1);
    await expect.poll(async () => (await pendingStorage(pageB)) === null, { timeout: 15_000 }).toBe(true);
    await expect(pageB.locator('#annot-count')).toHaveAttribute('data-count', '1');
  } finally {
    await pageB.unroute(opsPattern, abortOps).catch(() => {});
    await deleteBook(pageB, bookId);
  }
});

test('capacity overflow is surfaced without dropping the oldest pending op', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Capacity ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const abortOps = (route: Route) => route.abort();
  try {
    await page.route(opsPattern, abortOps);
    await page.click('[data-tool="pen"]');
    await drawStroke(page);
    await expect.poll(async () => (await pendingStorage(page)) !== null).toBe(true);
    const stored = await pendingStorage(page);
    const queue = JSON.parse(stored!.raw);
    const template = queue.books[bookId][0];
    const seeded = [];
    for (let i = 0; i < 500; i++) {
      const elemId = crypto.randomUUID();
      const rec = JSON.parse(JSON.stringify(template));
      rec.op.op_id = crypto.randomUUID();
      rec.op.elem_id = elemId;
      rec.op.lww.counter = Number(template.op.lww.counter) + i;
      rec.op.element.id = elemId;
      seeded.push(rec);
    }
    await page.evaluate(({ key, bookId: id, records }) => {
      localStorage.setItem(key, JSON.stringify({ v: 1, books: { [id]: records } }));
    }, { key: stored!.key, bookId, records: seeded });

    await drawStroke(page);
    await expect(page.locator('body')).toContainText(/上限|容量/);
    const retainedOldest = await page.evaluate(({ key, opId }) => (localStorage.getItem(key) || '').includes(opId), {
      key: stored!.key, opId: seeded[0].op.op_id,
    });
    expect(retainedOldest).toBe(true);
  } finally {
    await page.unroute(opsPattern, abortOps).catch(() => {});
    await deleteBook(page, bookId);
  }
});

test('localStorage quota failure is surfaced and retains the annotation', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Quota ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const abortOps = (route: Route) => route.abort();
  try {
    await page.route(opsPattern, abortOps);
    await page.evaluate((prefix) => {
      const orig = Storage.prototype.setItem;
      Storage.prototype.setItem = function (key, value) {
        if (String(key).startsWith(prefix)) {
          throw new DOMException('quota exceeded', 'QuotaExceededError');
        }
        return orig.call(this, key, value);
      };
    }, PENDING_PREFIX);
    await page.click('[data-tool="pen"]');
    await drawStroke(page);
    await expect(page.locator('body')).toContainText(/ストレージ|容量|保存でき/);
    expect(await pendingStorage(page)).toBeNull();

    await page.reload();
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
  } finally {
    await page.unroute(opsPattern, abortOps).catch(() => {});
    await deleteBook(page, bookId);
  }
});

test('global 409 conflict is quarantined and surfaced outside the viewer', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Conflict ${Date.now()}`);
  try {
    const deviceId = `e2e-conflict-${Date.now()}`;
    let res = await page.request.post(`${BASE_URL}/api/v1/devices`, { data: { id: deviceId, name: 'e2e' } });
    expect(res.ok()).toBe(true);
    const elemId = crypto.randomUUID();
    const element = {
      id: elemId, type: 'stroke', tool: 'pen', color: [0.1, 0.1, 0.1, 1],
      width: 2, points: [[10, 10], [20, 20]],
    };
    const opId = crypto.randomUUID();
    res = await page.request.post(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}/ops`, {
      data: {
        op_id: opId, page_idx: 1, elem_id: elemId, kind: 'upsert',
        lww: { counter: 1000, hash: 'hash-a' }, device_id: deviceId, element,
      },
    });
    expect(res.ok()).toBe(true);
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const key = PENDING_PREFIX + encodeURIComponent(String(me.user_id || me.username || ''));
    const conflicting = {
      op: {
        op_id: opId, page_idx: 1, elem_id: elemId, kind: 'upsert',
        lww: { counter: 2000, hash: 'hash-b' }, device_id: deviceId, element,
      },
      element,
    };
    await page.evaluate(({ key, id, record }) => {
      localStorage.setItem(key, JSON.stringify({ v: 1, books: { [id]: [record] } }));
    }, { key, id: bookId, record: conflicting });
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
    const retained = await page.evaluate((id) => Object.keys(localStorage).some((k) => (localStorage.getItem(k) || '').includes(id)), opId);
    expect(retained).toBe(true);
    await expect(page.locator('body')).toContainText(/失敗|競合|conflict/);
    await waitOpsCount(page, bookId, 1);
  } finally {
    await deleteBook(page, bookId);
  }
});

async function countFailedRecords(page: Page) {
  return page.evaluate(() => {
    const count = (store: Storage, prefixes: string[]) => {
      let total = 0;
      for (let i = 0; i < store.length; i++) {
        const key = store.key(i);
        if (!key || !prefixes.some((prefix) => key.startsWith(prefix))) continue;
        try {
          const data = JSON.parse(store.getItem(key) || '{}');
          for (const list of Object.values<any>(data.books || {})) {
            if (Array.isArray(list)) total += list.length;
          }
        } catch { /* ignore corrupt entries */ }
      }
      return total;
    };
    return count(localStorage, ['nekono-failed-annotation-ops-v1:']) +
      count(sessionStorage, ['nekono-failed-annotation-ops-fallback-v1:']);
  });
}

test('failed-op quarantine is capped and can be cleared from the UI', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Quarantine Cap ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const conflict = (route: Route) => route.fulfill({
    status: 409,
    contentType: 'application/json',
    body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }),
  });
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.route(opsPattern, conflict);
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const key = PENDING_PREFIX + encodeURIComponent(String(me.user_id || me.username || ''));
    const records = [];
    for (let i = 0; i < 505; i++) {
      const elemId = crypto.randomUUID();
      const element = { id: elemId, type: 'stroke', tool: 'pen', color: [0, 0, 0, 1], width: 2, points: [[1, 1], [2, 2]] };
      records.push({
        op: { op_id: crypto.randomUUID(), page_idx: 1, elem_id: elemId, kind: 'upsert', lww: { counter: 100 + i, hash: `h${i}` }, device_id: 'e2e-dev', element },
        element,
      });
    }
    await page.evaluate(({ key, id, records }) => {
      localStorage.setItem(key, JSON.stringify({ v: 1, books: { [id]: records } }));
    }, { key, id: bookId, records });
    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 30_000 }).toBe(true);
    expect(await countFailedRecords(page)).toBe(500);
    await expect(page.locator('body')).toContainText(/上限|破棄/);
    await expect(page.locator('#annot-global-clear')).toBeVisible();
    await page.click('#annot-global-clear');
    expect(await countFailedRecords(page)).toBe(0);
  } finally {
    await page.unroute(opsPattern, conflict).catch(() => {});
    await deleteBook(page, bookId);
  }
});

test('failed quarantine write keeps pending op and warning across reload until retry succeeds', async ({ page }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    const orig = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      const s = String(key);
      if ((s.startsWith('nekono-failed-annotation-ops-v1:') || s.startsWith('nekono-failed-annotation-ops-fallback-v1:')) &&
          sessionStorage.getItem('e2e-block-failed-writes') === '1') {
        throw new DOMException('quota exceeded', 'QuotaExceededError');
      }
      return orig.call(this, key, value);
    };
  });
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Quarantine Retry ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const conflict = (route: Route) => route.fulfill({
    status: 409,
    contentType: 'application/json',
    body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }),
  });
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.route(opsPattern, conflict);
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const key = PENDING_PREFIX + encodeURIComponent(String(me.user_id || me.username || ''));
    const elemId = crypto.randomUUID();
    const element = { id: elemId, type: 'stroke', tool: 'pen', color: [0, 0, 0, 1], width: 2, points: [[1, 1], [2, 2]] };
    const opId = crypto.randomUUID();
    const rec = {
      op: { op_id: opId, page_idx: 1, elem_id: elemId, kind: 'upsert', lww: { counter: 5, hash: 'h5' }, device_id: 'e2e-dev', element },
      element,
    };
    await page.evaluate(({ key, id, rec }) => {
      sessionStorage.setItem('e2e-block-failed-writes', '1');
      localStorage.setItem(key, JSON.stringify({ v: 1, books: { [id]: [rec] } }));
    }, { key, id: bookId, rec });
    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await expect.poll(async () => {
      const stored = await pendingStorage(page);
      return !!stored && stored.raw.includes('"failure"');
    }, { timeout: 15_000 }).toBe(true);
    await expect(page.locator('body')).toContainText(/失敗|再試行|保存でき/);

    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await expect.poll(async () => (await pendingStorage(page)) !== null).toBe(true);
    await expect(page.locator('body')).toContainText(/失敗|再試行/);

    await page.evaluate(() => {
      sessionStorage.setItem('e2e-block-failed-writes', '0');
      window.dispatchEvent(new Event('online'));
    });
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
    await expect.poll(() => page.evaluate((id) => Object.keys(localStorage).some((k) =>
      k.startsWith('nekono-failed-annotation-ops-v1:') && (localStorage.getItem(k) || '').includes(id)), opId), { timeout: 10_000 }).toBe(true);
    await expect(page.locator('body')).toContainText(/失敗|競合/);
  } finally {
    await page.unroute(opsPattern, conflict).catch(() => {});
    await deleteBook(page, bookId);
  }
});

function makeStrokeRecord(counter: number) {
  const elemId = crypto.randomUUID();
  const element = { id: elemId, type: 'stroke', tool: 'pen', color: [0, 0, 0, 1], width: 2, points: [[1, 1], [2, 2]] };
  return {
    record: {
      op: { op_id: crypto.randomUUID(), page_idx: 1, elem_id: elemId, kind: 'upsert', lww: { counter, hash: `h${counter}` }, device_id: 'e2e-dev', element },
      element,
    },
    element,
  };
}

test('quarantine fallback consolidates stores within the cap and drops stale local entries', async ({ page }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    const orig = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      if (String(key).startsWith('nekono-failed-annotation-ops-v1:') &&
          sessionStorage.getItem('e2e-block-local-failed') === '1') {
        throw new DOMException('quota exceeded', 'QuotaExceededError');
      }
      return orig.call(this, key, value);
    };
  });
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Quarantine Consolidate ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const conflict = (route: Route) => route.fulfill({
    status: 409,
    contentType: 'application/json',
    body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }),
  });
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.route(opsPattern, conflict);
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const uid = String(me.user_id || me.username || '');
    const pendingKey = PENDING_PREFIX + encodeURIComponent(uid);
    const failedKey = 'nekono-failed-annotation-ops-v1:' + encodeURIComponent(uid);
    const oldFailed = [];
    for (let i = 0; i < 500; i++) {
      oldFailed.push({ ...makeStrokeRecord(100 + i).record, status: 409, code: 'op_conflict', message: 'old', failed_at: new Date().toISOString() });
    }
    const newest = makeStrokeRecord(999).record;
    await page.evaluate(({ pendingKey, failedKey, id, oldFailed, newest }) => {
      localStorage.setItem(failedKey, JSON.stringify({ v: 1, books: { [id]: oldFailed } }));
      localStorage.setItem(pendingKey, JSON.stringify({ v: 1, books: { [id]: [newest] } }));
      sessionStorage.setItem('e2e-block-local-failed', '1');
    }, { pendingKey, failedKey, id: bookId, oldFailed, newest });
    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
    const result = await page.evaluate(({ failedKey, bookId: id, evictedId, newId }) => {
      const read = (store: Storage, key: string) => { try { return JSON.parse(store.getItem(key) || 'null'); } catch { return null; } };
      const suffix = failedKey.slice(failedKey.indexOf(':'));
      const local = read(localStorage, failedKey);
      const session = read(sessionStorage, 'nekono-failed-annotation-ops-fallback-v1' + suffix);
      const ids = (data: any) => Object.values<any>(data?.books || {}).flat().map((r: any) => r.op.op_id);
      const localIds = ids(local);
      const sessionIds = ids(session);
      const union = [...new Set([...localIds, ...sessionIds])];
      return { localIds, sessionIds, union, evictedPresent: union.includes(evictedId), newestPresent: union.includes(newId) };
    }, { failedKey, bookId, evictedId: oldFailed[0].op.op_id, newId: newest.op.op_id });
    expect(result.localIds).toHaveLength(0);
    expect(result.union).toHaveLength(500);
    expect(result.evictedPresent).toBe(false);
    expect(result.newestPresent).toBe(true);
    await expect(page.locator('body')).toContainText(/1 件破棄/);
  } finally {
    await page.unroute(opsPattern, conflict).catch(() => {});
    await deleteBook(page, bookId);
  }
});

test('oversized permanent failure does not block later pending ops and remains clearable', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Oversize ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const counts = { oversized: 0, normal: 0 };
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const key = PENDING_PREFIX + encodeURIComponent(String(me.user_id || me.username || ''));
    let pad = 510000;
    const buildBig = (n: number) => {
      const elemId = crypto.randomUUID();
      const element = { id: elemId, type: 'text', frame: [1, 1, 10, 10], text: 'x'.repeat(n), font: 'sans', font_size: 12, color: [0, 0, 0, 1], align: 'left' };
      const op = { op_id: crypto.randomUUID(), page_idx: 1, elem_id: elemId, kind: 'upsert', lww: { counter: 10, hash: 'h10' }, device_id: 'e2e-dev', element };
      return { op, element };
    };
    let big = buildBig(pad);
    while (JSON.stringify(big).length > 1048550) { pad -= 10; big = buildBig(pad); }
    while (JSON.stringify(big).length < 1048500) { pad += 10; big = buildBig(pad); }
    const bigOpId = big.op.op_id;
    const normal = makeStrokeRecord(20).record;
    await page.route(opsPattern, (route) => {
      let post: any = {};
      try { post = JSON.parse(route.request().postData() || '{}'); } catch { /* ignore */ }
      if (post.op_id === bigOpId) {
        counts.oversized += 1;
        return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }) });
      }
      counts.normal += 1;
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ results: [{ op_id: post.op_id, status: 'applied', cursor: 1 }] }) });
    });
    await page.evaluate(({ key, id, big, normal }) => {
      localStorage.setItem(key, JSON.stringify({ v: 1, books: { [id]: [big, normal] } }));
    }, { key, id: bookId, big, normal });
    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
    expect(counts.oversized).toBe(1);
    expect(counts.normal).toBe(1);
    expect(await countFailedRecords(page)).toBe(1);
    await expect(page.locator('body')).toContainText(/失敗/);
    await expect(page.locator('#annot-global-clear')).toBeVisible();
    await page.click('#annot-global-clear');
    expect(await countFailedRecords(page)).toBe(0);
  } finally {
    await page.unroute(opsPattern).catch(() => {});
    await deleteBook(page, bookId);
  }
});

test('quarantine overflow eviction count accumulates and clears across tabs', async ({ page, context }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Overflow Tabs ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const conflict = (route: Route) => route.fulfill({
    status: 409,
    contentType: 'application/json',
    body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }),
  });
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.route(opsPattern, conflict);
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const uid = String(me.user_id || me.username || '');
    const pendingKey = PENDING_PREFIX + encodeURIComponent(uid);
    const failedKey = 'nekono-failed-annotation-ops-v1:' + encodeURIComponent(uid);
    const oldFailed = [];
    for (let i = 0; i < 500; i++) {
      oldFailed.push({ ...makeStrokeRecord(100 + i).record, status: 409, code: 'op_conflict', message: 'old', failed_at: new Date().toISOString() });
    }
    const pend = [makeStrokeRecord(1001).record, makeStrokeRecord(1002).record];
    await page.evaluate(({ pendingKey, failedKey, id, oldFailed, pend }) => {
      localStorage.setItem(failedKey, JSON.stringify({ v: 1, books: { [id]: oldFailed } }));
      localStorage.setItem(pendingKey, JSON.stringify({ v: 1, books: { [id]: pend } }));
    }, { pendingKey, failedKey, id: bookId, oldFailed, pend });
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
    await expect(page.locator('body')).toContainText(/2 件破棄/);

    const pageB = await context.newPage();
    await pageB.goto(`${BASE_URL}/`);
    await expect(pageB.locator('#upload-button')).toBeVisible();
    await expect(pageB.locator('body')).toContainText(/2 件破棄/);
    await expect(pageB.locator('#annot-global-clear')).toBeVisible();

    await page.click('#annot-global-clear');
    await expect.poll(async () => (await countFailedRecords(pageB))).toBe(0);
    await expect.poll(async () => pageB.evaluate(() => {
      const el = document.getElementById('annot-global-status');
      return !el || el.style.display === 'none' || el.textContent === '';
    })).toBe(true);
    await pageB.close();
  } finally {
    await page.unroute(opsPattern, conflict).catch(() => {});
    await deleteBook(page, bookId);
  }
});

test('overflow count accumulates and clears across tabs when overflow storage write fails', async ({ page, context }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Overflow Quota ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const conflict = (route: Route) => route.fulfill({
    status: 409,
    contentType: 'application/json',
    body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }),
  });
  let pageB: Page | null = null;
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    pageB = await context.newPage();
    await pageB.addInitScript(() => {
      const orig = Storage.prototype.setItem;
      Storage.prototype.setItem = function (key, value) {
        const s = String(key);
        if (s.startsWith('nekono-quarantine-overflow-v1:') || s.startsWith('nekono-quarantine-overflow-fallback-v1:')) {
          throw new DOMException('quota exceeded', 'QuotaExceededError');
        }
        return orig.call(this, key, value);
      };
    });
    await pageB.route(opsPattern, conflict);
    await pageB.goto(`${BASE_URL}/`);
    await expect(pageB.locator('#upload-button')).toBeVisible();

    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const uid = String(me.user_id || me.username || '');
    const pendingKey = PENDING_PREFIX + encodeURIComponent(uid);
    const failedKey = 'nekono-failed-annotation-ops-v1:' + encodeURIComponent(uid);
    const oldFailed = [];
    for (let i = 0; i < 500; i++) {
      oldFailed.push({ ...makeStrokeRecord(100 + i).record, status: 409, code: 'op_conflict', message: 'old', failed_at: new Date().toISOString() });
    }
    const pend = [makeStrokeRecord(1001).record, makeStrokeRecord(1002).record];
    await page.evaluate(({ pendingKey, failedKey, id, oldFailed, pend }) => {
      localStorage.setItem(failedKey, JSON.stringify({ v: 1, books: { [id]: oldFailed } }));
      localStorage.setItem(pendingKey, JSON.stringify({ v: 1, books: { [id]: pend } }));
    }, { pendingKey, failedKey, id: bookId, oldFailed, pend });
    await pageB.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect.poll(async () => pageB!.evaluate((key) => localStorage.getItem(key) === null, pendingKey), { timeout: 15_000 }).toBe(true);
    await expect(pageB.locator('body')).toContainText(/2 件破棄/);
    await expect(pageB.locator('#annot-global-clear')).toBeVisible();
    expect(await pageB.evaluate(() => [...Object.keys(localStorage), ...Object.keys(sessionStorage)]
      .filter((k) => k.startsWith('nekono-quarantine-overflow')).length)).toBe(0);

    await expect(page.locator('#annot-global-clear')).toBeVisible();
    await page.click('#annot-global-clear');
    await expect.poll(async () => pageB!.evaluate(() => {
      const el = document.getElementById('annot-global-status');
      return !el || el.style.display === 'none' || el.textContent === '';
    }), { timeout: 15_000 }).toBe(true);
    expect(await page.evaluate(() => Object.keys(localStorage)
      .filter((k) => k.startsWith('nekono-failed-annotation-ops-v1:')).length)).toBe(0);
  } finally {
    await page.unroute(opsPattern, conflict).catch(() => {});
    if (pageB) {
      await pageB.unroute(opsPattern, conflict).catch(() => {});
      await pageB.close().catch(() => {});
    }
    await deleteBook(page, bookId);
  }
});

test('failed overflow-state update preserves the previously persisted warning across reload', async ({ page }) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    const orig = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      const s = String(key);
      if (sessionStorage.getItem('e2e-block-overflow') === '1' &&
          (s.startsWith('nekono-quarantine-overflow-v1:') || s.startsWith('nekono-quarantine-overflow-fallback-v1:'))) {
        throw new DOMException('quota exceeded', 'QuotaExceededError');
      }
      return orig.call(this, key, value);
    };
  });
  await login(page);
  const bookId = await uploadAndOpenBook(page, `Offline Stored Overflow ${Date.now()}`);
  const opsPattern = /\/api\/v1\/books\/[^/]+\/ops$/;
  const conflict = (route: Route) => route.fulfill({
    status: 409,
    contentType: 'application/json',
    body: JSON.stringify({ error: { code: 'op_conflict', message: 'op_id conflict' } }),
  });
  try {
    await page.goto(`${BASE_URL}/`);
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.route(opsPattern, conflict);
    const me = await (await page.request.get(`${BASE_URL}/api/v1/auth/me`)).json();
    const uid = String(me.user_id || me.username || '');
    const pendingKey = PENDING_PREFIX + encodeURIComponent(uid);
    const failedKey = 'nekono-failed-annotation-ops-v1:' + encodeURIComponent(uid);
    const overflowKey = 'nekono-quarantine-overflow-v1:' + encodeURIComponent(uid);
    const oldFailed = [];
    for (let i = 0; i < 500; i++) {
      oldFailed.push({ ...makeStrokeRecord(100 + i).record, status: 409, code: 'op_conflict', message: 'old', failed_at: new Date().toISOString() });
    }
    const pend = makeStrokeRecord(1001).record;
    await page.evaluate(({ pendingKey, failedKey, overflowKey, id, oldFailed, pend }) => {
      localStorage.setItem(failedKey, JSON.stringify({ v: 1, books: { [id]: oldFailed } }));
      localStorage.setItem(pendingKey, JSON.stringify({ v: 1, books: { [id]: [pend] } }));
      localStorage.setItem(overflowKey, JSON.stringify({ v: 1, count: 5 }));
      sessionStorage.setItem('e2e-block-overflow', '1');
    }, { pendingKey, failedKey, overflowKey, id: bookId, oldFailed, pend });
    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.evaluate(() => window.dispatchEvent(new Event('online')));
    await expect.poll(async () => (await pendingStorage(page)) === null, { timeout: 15_000 }).toBe(true);
    await expect(page.locator('body')).toContainText(/6 件破棄/);
    expect(await page.evaluate((key) => JSON.parse(localStorage.getItem(key) || 'null')?.count, overflowKey)).toBe(5);

    await page.evaluate(() => sessionStorage.removeItem('e2e-block-overflow'));
    await page.reload();
    await expect(page.locator('#upload-button')).toBeVisible();
    await expect.poll(() => page.locator('body').innerText()).toMatch(/破棄/);
    expect(await page.evaluate((key) => JSON.parse(localStorage.getItem(key) || 'null')?.count, overflowKey)).toBe(5);
  } finally {
    await page.unroute(opsPattern, conflict).catch(() => {});
    await deleteBook(page, bookId);
  }
});
