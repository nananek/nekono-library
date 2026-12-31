import { test, expect, Page, BrowserContext } from '@playwright/test';
import path from 'node:path';
import { PIXEL_10A } from '../pixel10a.device';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ ...PIXEL_10A, serviceWorkers: 'block' });

async function loginTouch(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.locator('#login-form button[type="submit"]').tap();
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadAndOpen(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.locator('#upload-button').tap();
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Pixel 10a');
  await page.fill('#up-tags', 'pixel10a');
  await page.locator('#up-start').tap();
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.locator('#up-open').tap();
  await page.waitForURL(/#\/doc\/.+\/1$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

async function assertNoHorizontalOverflow(page: Page, label: string) {
  const r = await page.evaluate(() => ({
    vw: window.innerWidth,
    docSW: document.documentElement.scrollWidth,
    bodySW: document.body.scrollWidth,
    dpr: window.devicePixelRatio,
  }));
  expect(r.dpr, label).toBeCloseTo(2.625, 2);
  expect(r.docSW, `${label} document overflow`).toBeLessThanOrEqual(r.vw);
  expect(r.bodySW, `${label} body overflow`).toBeLessThanOrEqual(r.vw);
}

async function assertViewerFits(page: Page, label: string) {
  await assertNoHorizontalOverflow(page, label);
  const m = await page.evaluate(() => {
    const sels = ['.topbar', '#close-viewer', '#notification-button', '#viewer-toolrow', '#annot-toolbar', '.viewer-pagebar', '#page-stage', '#page-canvas-wrap', '#page-image', '#annot-drawing'];
    const rects: Record<string, { left: number; right: number; top: number; bottom: number; width: number; height: number }> = {};
    for (const s of sels) {
      const el = document.querySelector(s);
      if (!el) continue;
      const r = el.getBoundingClientRect();
      rects[s] = { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
    }
    return { vw: window.innerWidth, vh: window.innerHeight, rects };
  });
  for (const [name, r] of Object.entries(m.rects)) {
    expect(r.left, `${label} ${name}.left`).toBeGreaterThanOrEqual(-1);
    expect(r.right, `${label} ${name}.right`).toBeLessThanOrEqual(m.vw + 1);
    expect(r.top, `${label} ${name}.top`).toBeGreaterThanOrEqual(-1);
    expect(r.bottom, `${label} ${name}.bottom`).toBeLessThanOrEqual(m.vh + 1);
  }
  const stage = m.rects['#page-stage'];
  const wrap = m.rects['#page-canvas-wrap'];
  expect(wrap.left).toBeGreaterThanOrEqual(stage.left - 1);
  expect(wrap.right).toBeLessThanOrEqual(stage.right + 1);
  expect(wrap.top).toBeGreaterThanOrEqual(stage.top - 1);
  expect(wrap.bottom).toBeLessThanOrEqual(stage.bottom + 1);
}

async function waitSettingsTabSettled(page: Page, tabName: string) {
  await page.waitForFunction((name) => new Promise<boolean>((resolve) => {
    const sample = () => {
      const list = document.querySelector('.settings-tabs') as HTMLElement | null;
      const tab = document.getElementById(`settings-tab-${name}`);
      if (!list || !tab) return { ok: false, scrollLeft: -1 };
      const lr = list.getBoundingClientRect();
      const tr = tab.getBoundingClientRect();
      return { ok: tr.left >= lr.left + 4 && tr.right <= lr.right - 4 && tr.right <= window.innerWidth && tr.left >= 0, scrollLeft: list.scrollLeft };
    };
    const first = sample();
    requestAnimationFrame(() => requestAnimationFrame(() => {
      const second = sample();
      resolve(first.ok && second.ok && first.scrollLeft === second.scrollLeft);
    }));
  }), tabName, { timeout: 5_000 });
}

async function touchSwipe(context: BrowserContext, page: Page, dx: number) {
  const box = (await page.locator('#annot-drawing').boundingBox())!;
  const cx = box.x + box.width / 2;
  const cy = box.y + box.height / 2;
  const cdp = await context.newCDPSession(page);
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: cx, y: cy, id: 1 }] });
  for (let i = 1; i <= 6; i++) {
    await cdp.send('Input.dispatchTouchEvent', {
      type: 'touchMove',
      touchPoints: [{ x: cx + (dx * i) / 6, y: cy, id: 1 }],
    });
    await page.waitForTimeout(16);
  }
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  await cdp.detach();
  await page.waitForTimeout(300);
}

async function pinchAndPan(context: BrowserContext, page: Page) {
  const box = (await page.locator('#annot-drawing').boundingBox())!;
  const cx = box.x + box.width / 2;
  const cy = box.y + box.height / 2;
  const cdp = await context.newCDPSession(page);
  await cdp.send('Input.dispatchTouchEvent', {
    type: 'touchStart',
    touchPoints: [{ x: cx - 30, y: cy, id: 1 }, { x: cx + 30, y: cy, id: 2 }],
  });
  for (let i = 1; i <= 6; i++) {
    const off = 30 + i * 9;
    const shift = -i * 7;
    await cdp.send('Input.dispatchTouchEvent', {
      type: 'touchMove',
      touchPoints: [{ x: cx - off + shift, y: cy + shift, id: 1 }, { x: cx + off + shift, y: cy + shift, id: 2 }],
    });
    await page.waitForTimeout(16);
  }
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  await cdp.detach();
  await expect.poll(async () => Number((await page.locator('#zoom-indicator').textContent())?.replace('%', '') || 0)).toBeGreaterThan(100);
}

test('Pixel 10a portrait: viewer, touch gestures, settings tabs, notifications, and long-press menu fit', async ({ page, context }) => {
  test.setTimeout(180_000);
  await loginTouch(page);
  await assertNoHorizontalOverflow(page, 'library');
  const bookId = await uploadAndOpen(page, 'Pixel 10a Portrait Book');
  await assertViewerFits(page, 'viewer portrait');

  // Notification panel fits the Pixel 10a viewport and closes with Escape/back.
  await page.locator('#notification-button').tap();
  const panel = page.locator('#notification-panel');
  await expect(panel).toBeVisible();
  const panelRect = await panel.evaluate((el) => {
    const r = el.getBoundingClientRect();
    return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: window.innerWidth, vh: window.innerHeight };
  });
  expect(panelRect.left).toBeGreaterThanOrEqual(0);
  expect(panelRect.right).toBeLessThanOrEqual(panelRect.vw + 1);
  expect(panelRect.top).toBeGreaterThanOrEqual(0);
  expect(panelRect.bottom).toBeLessThanOrEqual(panelRect.vh + 1);
  await page.keyboard.press('Escape');
  await expect(panel).toBeHidden();

  // Touch swipe moves to the next page.
  await page.locator('button[data-tool="hand"]').tap();
  await touchSwipe(context, page, -180);
  await expect(page.locator('#page-input')).toHaveValue('2');
  // Two-finger pinch+pan works and keeps the page.
  await pinchAndPan(context, page);
  const scroll = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
  expect(scroll.left).toBeGreaterThanOrEqual(0);
  expect(scroll.top).toBeGreaterThanOrEqual(0);
  await page.locator('#zoom-fit-btn').tap();
  await assertViewerFits(page, 'viewer after pinch');

  // Back to library, settings tabs work at 412px.
  await page.locator('#close-viewer').tap();
  await expect(page.locator('#upload-button')).toBeVisible();
  await page.locator('#settings-button').tap();
  await expect(page.locator('#settings-panel-general')).toBeVisible();
  for (const tab of ['general', 'passkeys', 'cache', 'license']) {
    await page.locator(`#settings-tab-${tab}`).tap();
    await expect(page.locator(`#settings-panel-${tab}`)).toBeVisible();
    if (tab === 'license') await expect(page.locator('#license-agpl')).toContainText('GNU AFFERO GENERAL PUBLIC LICENSE', { timeout: 15_000 });
    await waitSettingsTabSettled(page, tab);
    await assertNoHorizontalOverflow(page, `settings/${tab}`);
    const tabVisible = await page.evaluate((name) => {
      const list = document.querySelector('.settings-tabs') as HTMLElement;
      const tab = document.getElementById(`settings-tab-${name}`)!;
      const lr = list.getBoundingClientRect();
      const tr = tab.getBoundingClientRect();
      return tr.left >= lr.left + 4 && tr.right <= lr.right - 4;
    }, tab);
    expect(tabVisible, `selected settings tab ${tab}`).toBe(true);
  }
  await page.locator('#settings-tab-cache').tap();
  await expect(page.locator('#settings-panel-cache #benchmark-run')).toBeVisible();
  await page.locator('#settings-back').tap();
  await expect(page.locator('#upload-button')).toBeVisible();

  // Long-press context menu near bottom-right fits and all items are reachable.
  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await card.dispatchEvent('pointerdown', {
    bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 11, isPrimary: true,
    clientX: 410, clientY: 913,
  });
  await page.waitForTimeout(650);
  const menu = page.locator('#book-context-menu');
  await expect(menu).toBeVisible();
  const menuInfo = await menu.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const items = Array.from(el.querySelectorAll('[role="menuitem"]'));
    return {
      left: r.left, right: r.right, top: r.top, bottom: r.bottom,
      vw: window.innerWidth, vh: window.innerHeight, count: items.length,
      scrollHeight: el.scrollHeight, clientHeight: el.clientHeight,
    };
  });
  expect(menuInfo.left).toBeGreaterThanOrEqual(0);
  expect(menuInfo.right).toBeLessThanOrEqual(menuInfo.vw + 1);
  expect(menuInfo.top).toBeGreaterThanOrEqual(0);
  expect(menuInfo.bottom).toBeLessThanOrEqual(menuInfo.vh + 1);
  expect(menuInfo.count).toBe(6);
  const last = menu.locator('[role="menuitem"]').last();
  await last.scrollIntoViewIfNeeded();
  await last.tap();
  await expect(page.locator('.confirm-modal')).toBeVisible();
  await page.locator('#confirm-cancel').tap();

  await deleteBook(page, bookId);
});

test.describe('Pixel 10a landscape', () => {
  test.use({ viewport: { width: 915, height: 412 }, screen: { width: 915, height: 412 } });

  test('Pixel 10a landscape: viewer, notification panel, settings tabs, and context menu fit', async ({ page, context }) => {
    test.setTimeout(150_000);
    await loginTouch(page);
    await assertNoHorizontalOverflow(page, 'library landscape');
    const bookId = await uploadAndOpen(page, 'Pixel 10a Landscape Book');
    await assertViewerFits(page, 'viewer landscape');

    await page.locator('#notification-button').tap();
    const panel = page.locator('#notification-panel');
    await expect(panel).toBeVisible();
    const panelRect = await panel.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: window.innerWidth, vh: window.innerHeight };
    });
    expect(panelRect.left).toBeGreaterThanOrEqual(0);
    expect(panelRect.right).toBeLessThanOrEqual(panelRect.vw + 1);
    expect(panelRect.top).toBeGreaterThanOrEqual(0);
    expect(panelRect.bottom).toBeLessThanOrEqual(panelRect.vh + 1);
    await page.keyboard.press('Escape');

    await page.locator('#close-viewer').tap();
    await expect(page.locator('#upload-button')).toBeVisible();
    await page.locator('#settings-button').tap();
    await expect(page.locator('#settings-panel-general')).toBeVisible();
    await page.locator('#settings-tab-cache').tap();
    await expect(page.locator('#settings-panel-cache')).toBeVisible();
    await assertNoHorizontalOverflow(page, 'settings/cache landscape');
    await page.locator('#settings-back').tap();

    const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
    await card.dispatchEvent('contextmenu', {
      bubbles: true, cancelable: true, button: 2, clientX: 913, clientY: 410,
    });
    const menu = page.locator('#book-context-menu');
    await expect(menu).toBeVisible();
    const info = await menu.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const items = Array.from(el.querySelectorAll('[role="menuitem"]'));
      let allReachable = true;
      for (const item of items) {
        item.scrollIntoView({ block: 'nearest' });
        const ir = item.getBoundingClientRect();
        if (ir.top < r.top - 1 || ir.bottom > r.bottom + 1) allReachable = false;
      }
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: window.innerWidth, vh: window.innerHeight, allReachable };
    });
    expect(info.left).toBeGreaterThanOrEqual(0);
    expect(info.right).toBeLessThanOrEqual(info.vw + 1);
    expect(info.top).toBeGreaterThanOrEqual(0);
    expect(info.bottom).toBeLessThanOrEqual(info.vh + 1);
    expect(info.allReachable).toBe(true);
    await page.locator('#book-context-menu [data-action="open"]').tap();
    await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
    await page.locator('#close-viewer').tap();
    await deleteBook(page, bookId);
  });
});
