import { test, expect, Page } from '@playwright/test';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block', viewport: { width: 390, height: 844 }, hasTouch: true, deviceScaleFactor: 2 });

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadBook(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Stylus E2E');
  await page.fill('#up-tags', 'stylus');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/1$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
}

async function dispatchPointerOn(page: Page, selector: string, type: string, opts: { pointerType: string; pointerId: number; x: number; y: number; pressure?: number }) {
  await page.locator(selector).evaluate((el, ev) => {
    el.dispatchEvent(new PointerEvent(ev.type, {
      bubbles: true,
      cancelable: true,
      composed: true,
      pointerId: ev.pointerId,
      pointerType: ev.pointerType,
      isPrimary: true,
      button: 0,
      buttons: ev.type === 'pointerup' ? 0 : 1,
      clientX: ev.x,
      clientY: ev.y,
      pressure: ev.pressure ?? 0.5,
      tiltX: 0,
      tiltY: 0,
    }));
  }, { type, ...opts });
}

async function dispatchPointer(page: Page, type: string, opts: { pointerType: string; pointerId: number; x: number; y: number; pressure?: number }) {
  await dispatchPointerOn(page, '#annot-drawing', type, opts);
}

async function dispatchWindowPointer(page: Page, type: string, opts: { pointerType: string; pointerId: number; x: number; y: number; pressure?: number }) {
  await page.evaluate((ev) => {
    window.dispatchEvent(new PointerEvent(ev.type, {
      bubbles: true,
      cancelable: true,
      composed: true,
      pointerId: ev.pointerId,
      pointerType: ev.pointerType,
      isPrimary: true,
      button: 0,
      buttons: ev.type === 'pointerup' ? 0 : 1,
      clientX: ev.x,
      clientY: ev.y,
      pressure: ev.pressure ?? 0.5,
      tiltX: 0,
      tiltY: 0,
    }));
  }, { type, ...opts });
}

async function drawGesture(page: Page, pointerType: 'pen' | 'touch', pointerId: number, from: { x: number; y: number }, to: { x: number; y: number }) {
  await dispatchPointer(page, 'pointerdown', { pointerType, pointerId, x: from.x, y: from.y });
  for (let i = 1; i <= 4; i++) {
    await dispatchPointer(page, 'pointermove', {
      pointerType,
      pointerId,
      x: from.x + ((to.x - from.x) * i) / 4,
      y: from.y + ((to.y - from.y) * i) / 4,
    });
  }
  await dispatchPointer(page, 'pointerup', { pointerType, pointerId, x: to.x, y: to.y });
  await page.waitForTimeout(80);
}

async function paletteMetrics(page: Page) {
  return page.evaluate(() => {
    const readGroup = (selector: string) => {
      const group = document.querySelector(selector) as HTMLElement;
      const buttons = Array.from(group.querySelectorAll('button'));
      const rects = buttons.map((b) => {
        const r = b.getBoundingClientRect();
        const cs = getComputedStyle(b);
        return {
          left: r.left, right: r.right, top: r.top, bottom: r.bottom,
          active: b.classList.contains('active'),
          outlineWidth: parseFloat(cs.outlineWidth) || 0,
          outlineOffset: parseFloat(cs.outlineOffset) || 0,
        };
      });
      const gaps = rects.slice(1).map((r, i) => r.left - rects[i].right);
      const active = rects.find((r) => r.active);
      const gr = group.getBoundingClientRect();
      return {
        minGap: Math.min(...gaps),
        group: { left: gr.left, right: gr.right, top: gr.top, bottom: gr.bottom },
        activeRing: active ? {
          left: active.left - active.outlineWidth - active.outlineOffset,
          right: active.right + active.outlineWidth + active.outlineOffset,
          top: active.top - active.outlineWidth - active.outlineOffset,
          bottom: active.bottom + active.outlineWidth + active.outlineOffset,
        } : null,
      };
    };
    const toolbar = document.getElementById('annot-toolbar')!.getBoundingClientRect();
    return {
      palette: readGroup('#annot-palette'),
      widths: readGroup('#annot-width-presets'),
      toolbar: { left: toolbar.left, right: toolbar.right, top: toolbar.top, bottom: toolbar.bottom },
    };
  });
}

test('stylus priority blocks touch drawing after pen input while keeping hand gestures and mouse drawing', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadBook(page, 'Stylus Priority Book');
  const count = page.locator('#annot-count');
  const canvas = page.locator('#annot-drawing');
  const box = (await canvas.boundingBox())!;
  const p = (fx: number, fy: number) => ({ x: box.x + box.width * fx, y: box.y + box.height * fy });

  // Palette spacing: selected color ring and width buttons must not touch neighbors or clip outside the toolbar.
  await page.click('button[data-tool="pen"]');
  await page.click('#annot-palette [data-color-slot="2"]');
  let metrics = await paletteMetrics(page);
  expect(metrics.palette.minGap).toBeGreaterThanOrEqual(5.5);
  expect(metrics.palette.activeRing).toBeTruthy();
  expect(metrics.palette.activeRing!.left).toBeGreaterThanOrEqual(metrics.toolbar.left - 1);
  expect(metrics.palette.activeRing!.right).toBeLessThanOrEqual(metrics.toolbar.right + 1);
  expect(metrics.palette.activeRing!.top).toBeGreaterThanOrEqual(metrics.toolbar.top - 1);
  expect(metrics.palette.activeRing!.bottom).toBeLessThanOrEqual(metrics.toolbar.bottom + 1);
  if (metrics.palette.group.left >= 0) {
    expect(metrics.palette.activeRing!.left).toBeGreaterThanOrEqual(metrics.palette.group.left - 1);
    expect(metrics.palette.activeRing!.right).toBeLessThanOrEqual(metrics.palette.group.right + 1);
  }
  await page.click('#annot-width-presets [data-width-slot="2"]');
  metrics = await paletteMetrics(page);
  expect(metrics.widths.minGap).toBeGreaterThanOrEqual(5.5);
  expect(metrics.widths.group.right).toBeLessThanOrEqual(390);

  // Before the first pen input, touch drawing still works.
  await page.click('button[data-tool="marker"]');
  await drawGesture(page, 'touch', 101, p(0.2, 0.25), p(0.4, 0.25));
  await expect(count).toHaveAttribute('data-count', '1');

  // First pen input switches the device session to stylus-detected.
  await page.click('button[data-tool="pen"]');
  await drawGesture(page, 'pen', 201, p(0.25, 0.4), p(0.5, 0.42));
  await expect(count).toHaveAttribute('data-count', '2');
  expect(await page.evaluate(() => sessionStorage.getItem('nekono-stylus-detected'))).toBe('1');
  expect(await page.evaluate(() => document.documentElement.dataset.stylusDetected)).toBe('true');

  // Touch is silently ignored for pen, marker, and eraser after pen detection.
  await page.click('button[data-tool="marker"]');
  await drawGesture(page, 'touch', 202, p(0.2, 0.55), p(0.4, 0.55));
  await expect(count).toHaveAttribute('data-count', '2');
  await page.click('button[data-tool="pen"]');
  await drawGesture(page, 'touch', 203, p(0.2, 0.65), p(0.4, 0.65));
  await expect(count).toHaveAttribute('data-count', '2');
  await page.click('button[data-tool="eraser"]');
  await drawGesture(page, 'touch', 204, p(0.3, 0.29), p(0.4, 0.29));
  await expect(count).toHaveAttribute('data-count', '2');
  await page.click('button[data-tool="text"]');
  await drawGesture(page, 'touch', 205, p(0.2, 0.72), p(0.2, 0.72));
  await expect(page.locator('#text-inline-editor')).toBeHidden();
  await expect(count).toHaveAttribute('data-count', '2');

  // Hand mode still pans and swipes with touch.
  await page.click('button[data-tool="hand"]');
  await page.click('#zoom-in-btn');
  await page.click('#zoom-in-btn');
  await page.waitForTimeout(150);
  const scrollBefore = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
  await dispatchPointer(page, 'pointerdown', { pointerType: 'touch', pointerId: 301, ...p(0.6, 0.7) });
  for (let i = 1; i <= 5; i++) {
    await dispatchPointer(page, 'pointermove', { pointerType: 'touch', pointerId: 301, x: p(0.6, 0.7).x - i * 16, y: p(0.6, 0.7).y - i * 12 });
    await page.waitForTimeout(16);
  }
  await dispatchPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 301, x: p(0.6, 0.7).x - 80, y: p(0.6, 0.7).y - 60 });
  const scrollAfter = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
  expect(scrollAfter.left).toBeGreaterThan(scrollBefore.left);
  expect(scrollAfter.top).toBeGreaterThan(scrollBefore.top);
  await page.click('#zoom-fit-btn');
  await expect(page.locator('#zoom-indicator')).toHaveText('100%');
  await dispatchPointer(page, 'pointerdown', { pointerType: 'touch', pointerId: 302, ...p(0.7, 0.5) });
  for (let i = 1; i <= 6; i++) {
    await dispatchPointer(page, 'pointermove', { pointerType: 'touch', pointerId: 302, x: p(0.7, 0.5).x - i * 28, y: p(0.7, 0.5).y });
    await page.waitForTimeout(10);
  }
  await dispatchPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 302, x: p(0.7, 0.5).x - 168, y: p(0.7, 0.5).y });
  await expect(page.locator('#page-input')).toHaveValue('2');
  await page.click('#prev-btn');
  await expect(page.locator('#page-input')).toHaveValue('1');
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  await expect(count).toHaveAttribute('data-count', '2');

  // Mouse drawing remains available while the stylus priority is ON.
  await page.click('button[data-tool="pen"]');
  const mouseBox = (await canvas.boundingBox())!;
  await page.mouse.move(mouseBox.x + mouseBox.width * 0.2, mouseBox.y + mouseBox.height * 0.75);
  await page.mouse.down();
  await page.mouse.move(mouseBox.x + mouseBox.width * 0.45, mouseBox.y + mouseBox.height * 0.78, { steps: 4 });
  await page.mouse.up();
  await expect(count).toHaveAttribute('data-count', '3');
  await expect(page.locator('#annot-status')).toContainText('保存済み');
  await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');

  // Turning the setting OFF allows touch drawing again.
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
  await page.click('#settings-button');
  await expect(page.locator('#settings-panel-general')).toBeVisible();
  await expect(page.locator('#settings-stylus-priority')).toBeChecked();
  await expect(page.locator('.settings-hint')).toContainText('pointerType=pen');
  await expect(page.locator('.settings-hint')).toContainText('汎用静電容量式');
  await page.uncheck('#settings-stylus-priority');
  expect(await page.evaluate(() => localStorage.getItem('nekono-stylus-priority'))).toBe('0');
  await page.click('#settings-back');
  await expect(page.locator('#upload-button')).toBeVisible();
  await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
  await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  await expect(count).toHaveAttribute('data-count', '3');
  await page.click('button[data-tool="pen"]');
  const box2 = (await canvas.boundingBox())!;
  await drawGesture(page, 'touch', 401, { x: box2.x + box2.width * 0.2, y: box2.y + box2.height * 0.88 }, { x: box2.x + box2.width * 0.4, y: box2.y + box2.height * 0.9 });
  await expect(count).toHaveAttribute('data-count', '4');

  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});

test('stale palm touches do not block single-finger hand gestures and two-finger pinch still works', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadBook(page, 'Palm Touch Recovery Book');
  const canvas = page.locator('#annot-drawing');
  const stage = page.locator('#page-stage');
  const zoom = page.locator('#zoom-indicator');
  const toolbar = page.locator('#annot-toolbar');
  const box = (await canvas.boundingBox())!;
  const p = (fx: number, fy: number) => ({ x: box.x + box.width * fx, y: box.y + box.height * fy });

  const panWithSingleTouch = async (pointerId: number) => {
    await page.click('#zoom-fit-btn');
    await page.click('#zoom-in-btn');
    await page.click('#zoom-in-btn');
    await page.waitForTimeout(150);
    const before = await stage.evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    const zoomBefore = await zoom.textContent();
    const start = p(0.6, 0.7);
    await dispatchPointerOn(page, '#annot-drawing', 'pointerdown', { pointerType: 'touch', pointerId, ...start });
    for (let i = 1; i <= 5; i++) {
      await dispatchPointerOn(page, '#annot-drawing', 'pointermove', {
        pointerType: 'touch',
        pointerId,
        x: start.x - i * 18,
        y: start.y - i * 12,
      });
      await page.waitForTimeout(12);
    }
    await dispatchPointerOn(page, '#annot-drawing', 'pointerup', { pointerType: 'touch', pointerId, x: start.x - 90, y: start.y - 60 });
    const after = await stage.evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    expect(after.left).toBeGreaterThan(before.left);
    expect(after.top).toBeGreaterThan(before.top);
    expect(await zoom.textContent()).toBe(zoomBefore);
  };

  // Pen down without pointerup, palm touches on the stage (including one with
  // omitted pointerup), then tool switch to hand: one-finger pan must work.
  await page.click('button[data-tool="pen"]');
  await dispatchPointer(page, 'pointerdown', { pointerType: 'pen', pointerId: 901, ...p(0.3, 0.4) });
  await dispatchPointer(page, 'pointermove', { pointerType: 'pen', pointerId: 901, ...p(0.4, 0.42) });
  const stageBox = (await stage.boundingBox())!;
  const palm = { x: stageBox.x + stageBox.width * 0.5, y: stageBox.y + stageBox.height * 0.5 };
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 902, ...palm });
  await dispatchWindowPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 902, ...palm });
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 903, ...palm });
  await page.click('button[data-tool="hand"]');
  await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
  await panWithSingleTouch(601);

  // A palm touch added to stage tracking is removed when pointerup is received
  // on window instead of the stage; the next single touch must pan, not pinch.
  await page.waitForTimeout(350);
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 904, ...palm });
  await dispatchWindowPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 904, ...palm });
  await panWithSingleTouch(905);

  // Losing pointerup is recovered by blur and by tool switches.
  await page.waitForTimeout(350);
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 906, ...palm });
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await panWithSingleTouch(907);

  await page.waitForTimeout(350);
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 908, ...palm });
  await page.click('button[data-tool="pen"]');
  await page.click('button[data-tool="hand"]');
  await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
  await panWithSingleTouch(909);

  // Single-finger touch in hand mode does not enter pinch state and can swipe pages.
  await page.click('#zoom-fit-btn');
  const swipeY = p(0.5, 0.5).y;
  await dispatchPointer(page, 'pointerdown', { pointerType: 'touch', pointerId: 910, ...p(0.75, 0.5) });
  for (let i = 1; i <= 6; i++) {
    await dispatchPointer(page, 'pointermove', {
      pointerType: 'touch',
      pointerId: 910,
      x: p(0.75 - i * 0.08, 0.5).x,
      y: swipeY,
    });
    await page.waitForTimeout(12);
  }
  await dispatchPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 910, ...p(0.25, 0.5) });
  await expect(page.locator('#page-input')).toHaveValue('2', { timeout: 10_000 });
  await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/2\/image\?w=1600$/, { timeout: 15_000 });

  // Two-finger pinch still zooms.
  await page.click('#zoom-fit-btn');
  const zoomBefore = Number((await zoom.textContent())?.replace('%', '') || 0);
  const canvasBox = (await page.locator('#annot-drawing').boundingBox())!;
  const center = { x: canvasBox.x + canvasBox.width / 2, y: canvasBox.y + canvasBox.height / 2 };
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 1001, x: center.x - 35, y: center.y });
  await dispatchPointerOn(page, '#page-stage', 'pointerdown', { pointerType: 'touch', pointerId: 1002, x: center.x + 35, y: center.y });
  for (let i = 1; i <= 5; i++) {
    await dispatchPointerOn(page, '#page-stage', 'pointermove', { pointerType: 'touch', pointerId: 1001, x: center.x - 35 - i * 12, y: center.y });
    await dispatchPointerOn(page, '#page-stage', 'pointermove', { pointerType: 'touch', pointerId: 1002, x: center.x + 35 + i * 12, y: center.y });
    await page.waitForTimeout(16);
  }
  await dispatchWindowPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 1001, x: center.x - 95, y: center.y });
  await dispatchWindowPointer(page, 'pointerup', { pointerType: 'touch', pointerId: 1002, x: center.x + 95, y: center.y });
  await expect.poll(async () => Number((await zoom.textContent())?.replace('%', '') || 0)).toBeGreaterThan(zoomBefore);
  await page.click('#zoom-fit-btn');

  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});

test('hand tool pans with touch immediately after pencil input and after stale pen state', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadBook(page, 'Pencil Hand Reset Book');
  const canvas = page.locator('#annot-drawing');
  const box = (await canvas.boundingBox())!;
  const p = (fx: number, fy: number) => ({ x: box.x + box.width * fx, y: box.y + box.height * fy });
  const stage = page.locator('#page-stage');
  const touchPan = async (pointerId: number) => {
    await page.click('#zoom-in-btn');
    await page.click('#zoom-in-btn');
    await page.waitForTimeout(150);
    const before = await stage.evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    await dispatchPointer(page, 'pointerdown', { pointerType: 'touch', pointerId, ...p(0.6, 0.7) });
    for (let i = 1; i <= 5; i++) {
      await dispatchPointer(page, 'pointermove', {
        pointerType: 'touch',
        pointerId,
        x: p(0.6, 0.7).x - i * 16,
        y: p(0.6, 0.7).y - i * 12,
      });
      await page.waitForTimeout(16);
    }
    await dispatchPointer(page, 'pointerup', { pointerType: 'touch', pointerId, x: p(0.6, 0.7).x - 80, y: p(0.6, 0.7).y - 60 });
    const after = await stage.evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    await page.click('#zoom-fit-btn');
    expect(after.left).toBeGreaterThan(before.left);
    expect(after.top).toBeGreaterThan(before.top);
  };

  // Finish a pencil stroke and switch to hand immediately (within the old 300ms guard).
  await page.click('button[data-tool="pen"]');
  await dispatchPointer(page, 'pointerdown', { pointerType: 'pen', pointerId: 501, ...p(0.25, 0.35) });
  await dispatchPointer(page, 'pointermove', { pointerType: 'pen', pointerId: 501, ...p(0.35, 0.37) });
  await dispatchPointer(page, 'pointerup', { pointerType: 'pen', pointerId: 501, ...p(0.45, 0.38) });
  await page.evaluate(() => (document.querySelector('button[data-tool="hand"]') as HTMLElement).click());
  await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-active-tool', 'hand');
  await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
  await touchPan(601);

  // A pen pointerdown without pointerup is cleared by switching tools.
  await page.click('button[data-tool="pen"]');
  await dispatchPointer(page, 'pointerdown', { pointerType: 'pen', pointerId: 701, ...p(0.3, 0.45) });
  await page.click('button[data-tool="hand"]');
  await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-active-tool', 'hand');
  await touchPan(602);

  // A window pointerup also clears an active pen stroke.
  await page.click('button[data-tool="pen"]');
  await dispatchPointer(page, 'pointerdown', { pointerType: 'pen', pointerId: 801, ...p(0.3, 0.5) });
  await page.evaluate(() => {
    window.dispatchEvent(new PointerEvent('pointerup', {
      bubbles: true,
      pointerId: 801,
      pointerType: 'pen',
      isPrimary: true,
      button: 0,
      buttons: 0,
    }));
  });
  await page.click('button[data-tool="hand"]');
  await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-active-tool', 'hand');
  await touchPan(603);

  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});
