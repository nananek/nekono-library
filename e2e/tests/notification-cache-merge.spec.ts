import { test, expect } from '@playwright/test';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

test('updateNotification preserves existing cache keys on partial cache patches', () => {
  const src = fs.readFileSync(
    path.resolve(__dirname, '..', '..', 'server', 'internal', 'web', 'static', 'app.js'),
    'utf8',
  );
  const start = src.indexOf('const NOTIFICATION_STATUS_LABEL =');
  const end = src.indexOf('function notificationItemHtml');
  expect(start).toBeGreaterThanOrEqual(0);
  expect(end).toBeGreaterThan(start);

  const sandbox: Record<string, unknown> = {};
  vm.createContext(sandbox);
  vm.runInContext(`
    let __renderCalls = 0;
    let __syncCalls = 0;
    const CACHE_QUALITY_LABEL = { low: '低画質', high: '高画質' };
    function renderNotificationPanel() { __renderCalls++; }
    function syncNotificationUi() { __syncCalls++; }
  ` + src.slice(start, end), sandbox);

  const result = vm.runInContext(`
    (() => {
      const n = createNotification({ id: 'partial-cache', type: 'cache-job' });
      updateNotification('partial-cache', { cache: { bookId: 'b1', quality: 'low', label: '低画質' } });
      updateNotification('partial-cache', { cache: { label: '高画質' } });
      return { cache: n.cache, renderCalls: __renderCalls, syncCalls: __syncCalls };
    })()
  `, sandbox) as { cache: Record<string, unknown>; renderCalls: number; syncCalls: number };

  expect(result.cache).toEqual({ bookId: 'b1', quality: 'low', label: '高画質' });
  expect(result.renderCalls).toBeGreaterThan(0);
  expect(result.syncCalls).toBeGreaterThan(0);
});
