import { test, expect, Page, Route, BrowserContext } from '@playwright/test';
import path from 'node:path';

const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block' });

test.afterEach(async ({ page }) => {
  await deleteBookFromUrl(page);
});

async function login(page: Page, touch = false) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  const submit = page.locator('#login-form button[type="submit"]');
  if (touch) await submit.tap(); else await submit.click();
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadScan(page: Page, title: string, tag: string, touch = false) {
  const press = async (locator: ReturnType<Page['locator']>) => {
    if (touch) await locator.tap(); else await locator.click();
  };
  const chooserPromise = page.waitForEvent('filechooser');
  await press(page.locator('#upload-button'));
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Viewer E2E');
  await page.fill('#up-tags', tag);
  await press(page.locator('#up-start'));
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await expect(page.locator('#up-open')).toBeVisible();
}

async function openBookFromUpload(page: Page, touch = false) {
  if (touch) await page.locator('#up-open').tap(); else await page.locator('#up-open').click();
  await page.waitForURL(/#\/doc\/.+\/1$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
}

async function waitAnnotationSaved(page: Page) {
  await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');
  await expect(page.locator('#annot-status')).toContainText('保存済み');
}

function waitOpsResponse(page: Page) {
  return page.waitForResponse(
    (resp) => resp.url().includes('/api/v1/books/') && resp.url().endsWith('/ops') && resp.request().method() === 'POST',
  );
}

async function deleteBookFromUrl(page: Page) {
  const m = page.url().match(/#\/doc\/([^/]+)/);
  if (!m) return;
  const id = decodeURIComponent(m[1]);
  await page.request.delete(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${encodeURIComponent(id)}`);
}


async function waitSettingsTabSettled(page: Page, tabName: string) {
  await page.waitForFunction((name) => new Promise<boolean>((resolve) => {
    const sample = () => {
      const list = document.querySelector('.settings-tabs') as HTMLElement | null;
      const tab = document.getElementById(`settings-tab-${name}`);
      if (!list || !tab) return { ok: false, scrollLeft: -1 };
      const lr = list.getBoundingClientRect();
      const tr = tab.getBoundingClientRect();
      const margin = 4;
      const ok = tr.left >= lr.left + margin && tr.right <= lr.right - margin && tr.right <= window.innerWidth && tr.left >= 0;
      return { ok, scrollLeft: list.scrollLeft };
    };
    const first = sample();
    requestAnimationFrame(() => requestAnimationFrame(() => {
      const second = sample();
      resolve(first.ok && second.ok && first.scrollLeft === second.scrollLeft);
    }));
  }), tabName, { timeout: 5_000 });
}

async function buttonRects(page: Page) {
  return page.evaluate(() => Array.from(document.querySelectorAll('#annot-toolbar button, .viewer-pagebar button, #page-input'))
    .map((el) => {
      const r = el.getBoundingClientRect();
      const e = el as HTMLElement;
      return {
        key: e.id || e.dataset.tool || e.dataset.widthSlot || e.getAttribute('aria-label') || '',
        left: r.left, top: r.top, width: r.width, height: r.height,
      };
    }));
}

function expectRectsClose(a: Awaited<ReturnType<typeof buttonRects>>, b: Awaited<ReturnType<typeof buttonRects>>) {
  expect(a.length).toBe(b.length);
  for (let i = 0; i < a.length; i++) {
    expect(Math.abs(a[i].left - b[i].left)).toBeLessThanOrEqual(1);
    expect(Math.abs(a[i].top - b[i].top)).toBeLessThanOrEqual(1);
    expect(Math.abs(a[i].width - b[i].width)).toBeLessThanOrEqual(1);
    expect(Math.abs(a[i].height - b[i].height)).toBeLessThanOrEqual(1);
  }
}

async function pageRects(page: Page) {
  return page.evaluate(() => {
    const rect = (sel: string) => {
      const el = document.querySelector(sel)!;
      const r = el.getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    };
    return {
      toolbar: rect('#annot-toolbar'),
      pagebar: rect('.viewer-pagebar'),
      wrap: rect('#page-canvas-wrap'),
      canvas: rect('#annot-drawing'),
      stage: rect('#page-stage'),
    };
  });
}

function expectPageRectsClose(a: Awaited<ReturnType<typeof pageRects>>, b: Awaited<ReturnType<typeof pageRects>>) {
  for (const key of ['toolbar', 'pagebar', 'wrap', 'canvas', 'stage'] as const) {
    expect(Math.abs(a[key].left - b[key].left), `${key}.left`).toBeLessThanOrEqual(1);
    expect(Math.abs(a[key].top - b[key].top), `${key}.top`).toBeLessThanOrEqual(1);
    expect(Math.abs(a[key].width - b[key].width), `${key}.width`).toBeLessThanOrEqual(1);
    expect(Math.abs(a[key].height - b[key].height), `${key}.height`).toBeLessThanOrEqual(1);
  }
}

async function touchDrag(context: BrowserContext, page: Page, dx: number, dy: number, { steps = 6, points = 1 } = {}) {
  const box = (await page.locator('#annot-drawing').boundingBox())!;
  const cx = box.x + box.width / 2;
  const cy = box.y + box.height / 2;
  const cdp = await context.newCDPSession(page);
  if (points === 1) {
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: cx, y: cy, id: 1 }] });
    for (let i = 1; i <= steps; i++) {
      await cdp.send('Input.dispatchTouchEvent', {
        type: 'touchMove',
        touchPoints: [{ x: cx + (dx * i) / steps, y: cy + (dy * i) / steps, id: 1 }],
      });
      await page.waitForTimeout(16);
    }
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  }
  await page.waitForTimeout(400);
  await cdp.detach();
}

async function mobileLayoutMetrics(page: Page) {
  return page.evaluate(() => {
    const sel = ['.topbar', '#viewer-toolrow', '#annot-toolbar', '.viewer-pagebar', '#page-stage', '#page-canvas-wrap', '#page-image', '#annot-committed', '#annot-drawing'];
    const rects: Record<string, { left: number; right: number; top: number; bottom: number; width: number; height: number }> = {};
    for (const s of sel) {
      const el = document.querySelector(s);
      if (!el) continue;
      const r = el.getBoundingClientRect();
      rects[s] = { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
    }
    const stage = document.getElementById('page-stage')!;
    return {
      vw: window.innerWidth,
      vh: window.innerHeight,
      docSW: document.documentElement.scrollWidth,
      bodySW: document.body.scrollWidth,
      stageSW: stage.scrollWidth,
      stageCW: stage.clientWidth,
      stageSH: stage.scrollHeight,
      stageCH: stage.clientHeight,
      rects,
    };
  });
}

function expectMobileFits(m: Awaited<ReturnType<typeof mobileLayoutMetrics>>, portrait: boolean) {
  expect(m.docSW).toBeLessThanOrEqual(m.vw);
  expect(m.bodySW).toBeLessThanOrEqual(m.vw);
  for (const [name, r] of Object.entries(m.rects)) {
    expect(r.left, `${name} left`).toBeGreaterThanOrEqual(-1);
    expect(r.right, `${name} right`).toBeLessThanOrEqual(m.vw + 1);
  }
  const stage = m.rects['#page-stage'];
  const wrap = m.rects['#page-canvas-wrap'];
  const image = m.rects['#page-image'];
  const canvas = m.rects['#annot-drawing'];
  expect(wrap.left).toBeGreaterThanOrEqual(stage.left - 1);
  expect(wrap.right).toBeLessThanOrEqual(stage.right + 1);
  expect(wrap.top).toBeGreaterThanOrEqual(stage.top - 1);
  expect(wrap.bottom).toBeLessThanOrEqual(stage.bottom + 1);
  expect(Math.abs(image.left - wrap.left)).toBeLessThanOrEqual(1);
  expect(Math.abs(image.top - wrap.top)).toBeLessThanOrEqual(1);
  expect(Math.abs(image.width - wrap.width)).toBeLessThanOrEqual(1);
  expect(Math.abs(canvas.width - wrap.width)).toBeLessThanOrEqual(1);
  expect(Math.abs(canvas.height - wrap.height)).toBeLessThanOrEqual(1);
  expect(m.stageSW).toBeLessThanOrEqual(m.stageCW + 1);
  if (portrait) {
    expect(wrap.width).toBeGreaterThan(stage.width * 0.8);
  } else {
    expect(wrap.width).toBeGreaterThan(40);
  }
}

test.describe('viewer desktop regressions', () => {
  test('progressive high-res, loading overlay, tool palettes/widths, single-row toolbar', async ({ page }) => {
    await login(page);
    await uploadScan(page, 'Viewer Desktop E2E', 'viewer-desktop');

    let releaseLow!: () => void;
    let releaseHigh!: () => void;
    const lowGate = new Promise<void>((resolve) => { releaseLow = resolve; });
    const highGate = new Promise<void>((resolve) => { releaseHigh = resolve; });
    const counts = { low: 0, high: 0 };
    const imagePattern = /\/api\/v1\/books\/[^/]+\/pages\/1\/image\?w=(450|1600)$/;
    const holdImage = async (route: Route) => {
      const url = route.request().url();
      if (url.endsWith('w=450')) {
        counts.low++;
        await lowGate;
      } else {
        counts.high++;
        await highGate;
      }
      await route.continue();
    };
    await page.route(imagePattern, holdImage);
    await page.click('#up-open');
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await expect(page.locator('#annot-toolbar')).toBeVisible();

    // Loading is an absolute, non-interactive overlay and must not shift controls.
    const loading = page.locator('#page-loading');
    await expect(loading).toBeVisible({ timeout: 5_000 });
    const loadingStyle = await loading.evaluate((el) => {
      const s = getComputedStyle(el);
      const r = el.getBoundingClientRect();
      const st = document.getElementById('page-stage')!.getBoundingClientRect();
      return {
        position: s.position,
        pointerEvents: s.pointerEvents,
        width: r.width,
        height: r.height,
        backgroundColor: s.backgroundColor,
        borderTopColor: s.borderTopColor,
        dx: Math.abs(r.left + r.width / 2 - (st.left + st.width / 2)),
        dy: Math.abs(r.top + r.height / 2 - (st.top + st.height / 2)),
      };
    });
    expect(loadingStyle.position).toBe('absolute');
    expect(loadingStyle.pointerEvents).toBe('none');
    expect(loadingStyle.width).toBeGreaterThanOrEqual(32);
    expect(loadingStyle.height).toBeGreaterThanOrEqual(32);
    expect(loadingStyle.backgroundColor).not.toBe('rgba(0, 0, 0, 0)');
    expect(loadingStyle.borderTopColor).toBe('rgb(122, 92, 62)');
    expect(loadingStyle.dx).toBeLessThanOrEqual(2);
    expect(loadingStyle.dy).toBeLessThanOrEqual(2);
    const rectsDuringLoading = await buttonRects(page);
    const layoutDuringLoading = await pageRects(page);
    releaseLow();
    const image = page.locator('#page-image');
    await expect(image).toHaveAttribute('data-quality', 'low');
    await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBe(450);
    await expect(loading).toBeHidden();
    expectRectsClose(rectsDuringLoading, await buttonRects(page));
    expectPageRectsClose(layoutDuringLoading, await pageRects(page));
    await expect.poll(() => counts.high).toBe(1);
    const beforeHigh = await pageRects(page);

    releaseHigh();
    await expect(image).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(image).toHaveAttribute('data-high-src', /\/pages\/1\/image\?w=1600$/);
    await expect(image).toHaveAttribute('src', /^blob:/);
    await expect.poll(() => image.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
    const highNaturalWidth = await image.evaluate((el: HTMLImageElement) => el.naturalWidth);
    expect(highNaturalWidth).toBeLessThanOrEqual(1610);
    const afterHigh = await pageRects(page);
    expect(Math.abs(afterHigh.wrap.left - beforeHigh.wrap.left)).toBeLessThanOrEqual(1);
    expect(Math.abs(afterHigh.wrap.top - beforeHigh.wrap.top)).toBeLessThanOrEqual(1);
    expect(Math.abs(afterHigh.wrap.width - beforeHigh.wrap.width)).toBeLessThanOrEqual(1);
    expect(Math.abs(afterHigh.canvas.left - beforeHigh.canvas.left)).toBeLessThanOrEqual(1);
    expect(Math.abs(afterHigh.canvas.top - beforeHigh.canvas.top)).toBeLessThanOrEqual(1);
    expect(Math.abs(afterHigh.canvas.width - beforeHigh.canvas.width)).toBeLessThanOrEqual(1);
    expect(Math.abs(afterHigh.canvas.height - beforeHigh.canvas.height)).toBeLessThanOrEqual(1);
    // Give any delayed duplicate/prefetch request a chance to surface before
    // checking that each quality was fetched exactly once.
    await page.waitForTimeout(150);
    expect(counts.low).toBe(1);
    expect(counts.high).toBe(1);
    await page.unroute(imagePattern, holdImage);

    // Toolbar layout must also stay put when annotation status/dot visibility changes.
    const layoutBeforeStatus = await pageRects(page);
    const buttonsBeforeStatus = await buttonRects(page);
    await page.evaluate(() => {
      document.getElementById('annot-sync-dot')?.classList.remove('hidden');
      const status = document.getElementById('annot-status');
      if (status) {
        status.dataset.pending = '3';
        status.textContent = '保存中…（失敗 3 件）';
      }
    });
    expectPageRectsClose(layoutBeforeStatus, await pageRects(page));
    expectRectsClose(buttonsBeforeStatus, await buttonRects(page));
    await page.evaluate(() => {
      document.getElementById('annot-sync-dot')?.classList.add('hidden');
      const status = document.getElementById('annot-status');
      if (status) {
        status.dataset.pending = '0';
        status.textContent = '準備完了';
      }
    });
    expectPageRectsClose(layoutBeforeStatus, await pageRects(page));

    // Page navigation buttons expose disabled state visually as well as in DOM.
    const prevButton = page.locator('#prev-btn');
    const nextButton = page.locator('#next-btn');
    await expect(prevButton).toBeDisabled();
    await expect(nextButton).toBeEnabled();
    const disabledPrevStyle = await prevButton.evaluate((el) => ({
      disabled: (el as HTMLButtonElement).disabled,
      opacity: Number(getComputedStyle(el).opacity),
    }));
    const enabledNextStyle = await nextButton.evaluate((el) => ({
      disabled: (el as HTMLButtonElement).disabled,
      opacity: Number(getComputedStyle(el).opacity),
    }));
    expect(disabledPrevStyle.disabled).toBe(true);
    expect(disabledPrevStyle.opacity).toBeLessThanOrEqual(0.4);
    expect(enabledNextStyle.disabled).toBe(false);
    expect(enabledNextStyle.opacity).toBeGreaterThan(0.8);

    // Default tool is hand (pan), with no drawing palette shown.
    const toolbar = page.locator('#annot-toolbar');
    await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
    await expect(page.locator('button[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await expect(page.locator('#annot-width-presets')).toBeHidden();
    await expect(page.locator('#annot-text-size-control')).toBeHidden();

    // Tool palettes and per-tool color/width slots stay independent.
    await page.click('button[data-tool="pen"]');
    await expect(page.locator('#annot-palette-group')).toBeVisible();
    await expect(page.locator('#annot-width-presets')).toBeVisible();
    await expect(page.locator('#annot-text-size-control')).toBeHidden();
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(3);
    await page.click('#annot-palette [data-color-slot="2"]');
    await page.click('#annot-width-presets [data-width-slot="2"]');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '8');

    await page.click('button[data-tool="marker"]');
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(5);
    await page.click('#annot-palette [data-color-slot="1"]');
    await page.click('#annot-width-presets [data-width-slot="0"]');
    await expect(page.locator('#annot-width-presets [data-width-slot="0"]')).toHaveAttribute('data-width-value', '3.5');

    await page.click('button[data-tool="pen"]');
    await expect(page.locator('#annot-palette [data-color-slot="2"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '8');
    await page.click('button[data-tool="marker"]');
    await expect(page.locator('#annot-palette [data-color-slot="1"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="0"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="0"]')).toHaveAttribute('data-width-value', '3.5');

    // The selected pen width is used for actual drawing.
    await page.click('button[data-tool="pen"]');
    const canvasBox = (await page.locator('#annot-drawing').boundingBox())!;
    const opsPromise = waitOpsResponse(page);
    await page.mouse.move(canvasBox.x + canvasBox.width * 0.2, canvasBox.y + canvasBox.height * 0.2);
    await page.mouse.down();
    await page.mouse.move(canvasBox.x + canvasBox.width * 0.4, canvasBox.y + canvasBox.height * 0.24, { steps: 4 });
    await page.mouse.up();
    await opsPromise;
    await waitAnnotationSaved(page);
    const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
    const snapshotResp = await page.request.get(`${process.env.E2E_BASE_URL || 'http://localhost:8080'}/api/v1/books/${bookId}/pages/1`);
    const snapshot = await snapshotResp.json();
    const penStroke = snapshot.elements.find((el: any) => el.type === 'stroke' && el.tool === 'pen');
    expect(penStroke).toBeTruthy();
    expect(penStroke.width).toBe(8);

    await page.click('button[data-tool="text"]');
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await expect(page.locator('#annot-width-presets')).toBeHidden();
    await expect(page.locator('#annot-text-size-control')).toBeVisible();
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(0);
    await expect(page.locator('#annot-width-presets [data-width-slot]')).toHaveCount(0);
    await page.click('button[data-tool="eraser"]');
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await expect(page.locator('#annot-width-presets')).toBeHidden();
    await expect(page.locator('#annot-text-size-control')).toBeHidden();
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(0);
    await page.click('button[data-tool="hand"]');
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await expect(page.locator('#annot-width-presets')).toBeHidden();
    await expect(page.locator('#annot-text-size-control')).toBeHidden();
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(0);

    // Selected tool persists across page navigation within the same viewer.
    await page.click('button[data-tool="pen"]');
    await page.click('#next-btn');
    await expect(page.locator('#page-input')).toHaveValue('2');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect(toolbar).toHaveAttribute('data-active-tool', 'pen');
    await expect(page.locator('button[data-tool="pen"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette-group')).toBeVisible();
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(prevButton).toBeEnabled();
    await expect(nextButton).toBeDisabled();
    const disabledNextOpacity = await nextButton.evaluate((el) => Number(getComputedStyle(el).opacity));
    expect(disabledNextOpacity).toBeLessThanOrEqual(0.4);

    // Desktop: toolbar tools and page operations share one row.
    await page.click('button[data-tool="marker"]');
    const desktopRow = await page.evaluate(() => {
      const tb = document.getElementById('annot-toolbar')!.getBoundingClientRect();
      const pb = document.querySelector('.viewer-pagebar')!.getBoundingClientRect();
      const row = document.getElementById('viewer-toolrow')!.getBoundingClientRect();
      return {
        tbTop: tb.top, tbBottom: tb.bottom, pbTop: pb.top, pbBottom: pb.bottom,
        rowHeight: row.height,
        vw: window.innerWidth,
        buttons: Array.from(document.querySelectorAll('#annot-toolbar button, .viewer-pagebar button, #page-input')).map((el) => {
          const r = el.getBoundingClientRect();
          return { left: r.left, right: r.right, top: r.top, bottom: r.bottom };
        }),
      };
    });
    expect(Math.abs(desktopRow.tbTop - desktopRow.pbTop)).toBeLessThanOrEqual(1);
    expect(desktopRow.rowHeight).toBeLessThanOrEqual(50);
    for (const b of desktopRow.buttons) {
      expect(b.left).toBeGreaterThanOrEqual(-1);
      expect(b.right).toBeLessThanOrEqual(desktopRow.vw + 1);
    }

    // Wide viewport keeps the legacy 1500px centered max width.
    await page.setViewportSize({ width: 1800, height: 900 });
    await page.waitForTimeout(150);
    const wideViewer = await page.evaluate(() => {
      const r = document.querySelector('.viewer')!.getBoundingClientRect();
      return { left: r.left, right: r.right, width: r.width, vw: window.innerWidth };
    });
    expect(wideViewer.width).toBeLessThanOrEqual(1501);
    expect(wideViewer.width).toBeGreaterThan(1400);
    expect(Math.abs((wideViewer.left + wideViewer.right) / 2 - wideViewer.vw / 2)).toBeLessThanOrEqual(1);

    // Narrow width: the two groups wrap naturally to two rows.
    await page.setViewportSize({ width: 700, height: 720 });
    await expect.poll(async () => page.evaluate(() => {
      const tb = document.getElementById('annot-toolbar')!.getBoundingClientRect();
      const pb = document.querySelector('.viewer-pagebar')!.getBoundingClientRect();
      return pb.top - tb.top;
    })).toBeGreaterThan(20);
    const narrow = await page.evaluate(() => {
      const tb = document.getElementById('annot-toolbar')!.getBoundingClientRect();
      const pb = document.querySelector('.viewer-pagebar')!.getBoundingClientRect();
      return {
        tbHeight: tb.height, pbHeight: pb.height,
        docSW: document.documentElement.scrollWidth, vw: window.innerWidth,
        buttons: Array.from(document.querySelectorAll('#annot-toolbar button, .viewer-pagebar button, #page-input')).map((el) => {
          const r = el.getBoundingClientRect();
          return { left: r.left, right: r.right };
        }),
      };
    });
    expect(narrow.tbHeight).toBeLessThanOrEqual(50);
    expect(narrow.pbHeight).toBeLessThanOrEqual(50);
    expect(narrow.docSW).toBeLessThanOrEqual(narrow.vw);
    for (const b of narrow.buttons) {
      expect(b.left).toBeGreaterThanOrEqual(-1);
      expect(b.right).toBeLessThanOrEqual(narrow.vw + 1);
    }

    // Reopening (reload) resets the tool to hand.
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.reload();
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
    await expect(page.locator('button[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette-group')).toBeHidden();


    await deleteBookFromUrl(page);
  });

});

test.describe('viewer mobile layout and touch', () => {
  test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });

  test('mobile fit, no overflow, loading stability, hover reset, inline text, touch pan and swipe', async ({ page, context }) => {
    await login(page, true);
    await uploadScan(page, 'Viewer Mobile E2E', 'viewer-mobile', true);
    let releaseLow!: () => void;
    let releaseHigh!: () => void;
    const lowGate = new Promise<void>((resolve) => { releaseLow = resolve; });
    const highGate = new Promise<void>((resolve) => { releaseHigh = resolve; });
    const imagePattern = /\/api\/v1\/books\/[^/]+\/pages\/1\/image\?w=(450|1600)$/;
    const holdImages = async (route: Route) => {
      if (route.request().url().endsWith('w=450')) await lowGate;
      else await highGate;
      await route.continue();
    };
    await page.route(imagePattern, holdImages);
    await page.locator('#up-open').tap();
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await expect(page.locator('#annot-toolbar')).toBeVisible();
    await expect(page.locator('#page-loading')).toBeVisible({ timeout: 5_000 });
    const mobileButtonsDuringLoading = await buttonRects(page);
    const mobileLayoutDuringLoading = await pageRects(page);
    releaseLow();
    releaseHigh();
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(page.locator('#page-loading')).toBeHidden();
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    expectRectsClose(mobileButtonsDuringLoading, await buttonRects(page));
    expectPageRectsClose(mobileLayoutDuringLoading, await pageRects(page));
    await page.unroute(imagePattern, holdImages);
    const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);

    const toolbar = page.locator('#annot-toolbar');
    await expect(toolbar).toHaveAttribute('data-active-tool', 'hand');
    await expect(page.locator('button[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await expect(page.locator('#annot-drawing')).toHaveCSS('touch-action', 'none');

    // Portrait fit and viewport containment.
    expectMobileFits(await mobileLayoutMetrics(page), true);
    const portraitRow = await page.evaluate(() => {
      const tb = document.getElementById('annot-toolbar')!.getBoundingClientRect();
      const pb = document.querySelector('.viewer-pagebar')!.getBoundingClientRect();
      return { tbTop: tb.top, pbTop: pb.top, tbBottom: tb.bottom, pbBottom: pb.bottom };
    });
    expect(portraitRow.pbTop).toBeGreaterThanOrEqual(portraitRow.tbBottom - 1);

    // Landscape also has no horizontal overflow and keeps controls inside the viewport.
    await page.setViewportSize({ width: 844, height: 390 });
    await page.waitForTimeout(300);
    expectMobileFits(await mobileLayoutMetrics(page), false);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(300);
    expectMobileFits(await mobileLayoutMetrics(page), true);

    // Hand tap must not create annotation or open inline editor.
    const canvas = page.locator('#annot-drawing');
    let box = (await canvas.boundingBox())!;
    await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
    await page.waitForTimeout(150);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '0');
    await expect(page.locator('#text-inline-editor')).toBeHidden();
    await expect(page.locator('#text-selection-box')).toBeHidden();

    // Touch hover styles are not sticky after taps; selection uses aria-pressed/active.
    const zoomIn = page.locator('#zoom-in-btn');
    await zoomIn.tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('125%');
    await page.waitForTimeout(250);
    const zoomStyle = await zoomIn.evaluate((el) => ({
      bg: getComputedStyle(el).backgroundColor,
      active: el.matches(':active'),
    }));
    expect(zoomStyle.bg).not.toBe('rgb(239, 230, 218)');
    expect(zoomStyle.bg).not.toBe('rgba(239, 230, 218, 0.706)');
    expect(zoomStyle.active).toBe(false);
    await page.locator('#zoom-fit-btn').tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');

    const pen = page.locator('button[data-tool="pen"]');
    await pen.tap();
    await expect(pen).toHaveAttribute('aria-pressed', 'true');
    await page.waitForTimeout(250);
    expect(await pen.evaluate((el) => getComputedStyle(el).backgroundColor)).toBe('rgb(239, 230, 218)');
    await page.locator('button[data-tool="hand"]').tap();
    await page.waitForTimeout(250);
    const penAfterSwitch = await pen.evaluate((el) => ({
      bg: getComputedStyle(el).backgroundColor,
      pressed: el.getAttribute('aria-pressed'),
    }));
    expect(penAfterSwitch.pressed).toBe('false');
    expect(penAfterSwitch.bg).not.toBe('rgb(239, 230, 218)');
    expect(penAfterSwitch.bg).not.toBe('rgba(239, 230, 218, 0.706)');

    // Inline text editing works on mobile and stays inside the page canvas/viewport.
    await page.locator('button[data-tool="text"]').tap();
    await expect(page.locator('#annot-text-size-control')).toBeVisible();
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await expect(page.locator('#annot-width-presets')).toBeHidden();
    box = (await canvas.boundingBox())!;
    await page.touchscreen.tap(box.x + box.width * 0.25, box.y + box.height * 0.15);
    const inlineEditor = page.locator('#text-inline-editor');
    await expect(inlineEditor).toBeVisible();
    await expect(inlineEditor).toBeFocused();
    const editBox = (await inlineEditor.boundingBox())!;
    const wrapBox = (await page.locator('#page-canvas-wrap').boundingBox())!;
    const viewport = page.viewportSize()!;
    expect(editBox.x).toBeGreaterThanOrEqual(wrapBox.x - 1);
    expect(editBox.y).toBeGreaterThanOrEqual(wrapBox.y - 1);
    expect(editBox.x + editBox.width).toBeLessThanOrEqual(wrapBox.x + wrapBox.width + 1);
    expect(editBox.y + editBox.height).toBeLessThanOrEqual(wrapBox.y + wrapBox.height + 1);
    expect(editBox.x).toBeGreaterThanOrEqual(-1);
    expect(editBox.y).toBeGreaterThanOrEqual(-1);
    expect(editBox.x + editBox.width).toBeLessThanOrEqual(viewport.width + 1);
    expect(editBox.y + editBox.height).toBeLessThanOrEqual(viewport.height + 1);
    await page.fill('#text-inline-editor', 'モバイル注釈');
    const textOps = waitOpsResponse(page);
    await page.keyboard.press('Escape');
    await textOps;
    await waitAnnotationSaved(page);
    await expect(inlineEditor).toBeHidden();
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
    await expect(page.locator('#text-selection-box')).toBeVisible();

    // Hand mode swipes turn pages at fit; vertical swipes do not.
    await page.locator('button[data-tool="hand"]').tap();
    await expect(page.locator('#page-input')).toHaveValue('1');
    await touchDrag(context, page, -140, 0);
    await expect(page.locator('#page-input')).toHaveValue('2');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await touchDrag(context, page, 140, 0);
    await expect(page.locator('#page-input')).toHaveValue('1');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await touchDrag(context, page, 10, 150);
    await expect(page.locator('#page-input')).toHaveValue('1');

    // Zoomed hand drag pans the stage without turning the page or drawing.
    await page.locator('#zoom-in-btn').tap();
    await page.locator('#zoom-in-btn').tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('156%');
    await page.waitForTimeout(200);
    const scrollBefore = await page.locator('#page-stage').evaluate((el) => ({
      left: el.scrollLeft, top: el.scrollTop,
      sw: el.scrollWidth, cw: el.clientWidth,
      sh: el.scrollHeight, ch: el.clientHeight,
      scrollbarWidth: getComputedStyle(el).scrollbarWidth,
      scrollbarColor: getComputedStyle(el).scrollbarColor,
    }));
    expect(scrollBefore.sw).toBeGreaterThan(scrollBefore.cw);
    expect(scrollBefore.scrollbarWidth).toBe('thin');
    expect(scrollBefore.scrollbarColor).not.toBe('auto');
    expect(scrollBefore.sh).toBeGreaterThan(scrollBefore.ch);
    await touchDrag(context, page, -80, -70);
    const scrollAfter = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    expect(scrollAfter.left).toBeGreaterThan(scrollBefore.left);
    expect(scrollAfter.top).toBeGreaterThan(scrollBefore.top);
    await expect(page.locator('#page-input')).toHaveValue('1');
    await page.locator('#zoom-fit-btn').tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');

    // Two-finger pinch+pan works even with the pen tool selected and never draws.
    await page.locator('button[data-tool="pen"]').tap();
    await expect(page.locator('[data-tool="pen"]')).toHaveAttribute('aria-pressed', 'true');
    const pinchBox = (await canvas.boundingBox())!;
    const pxc = pinchBox.x + pinchBox.width / 2;
    const pyc = pinchBox.y + pinchBox.height / 2;
    const cdp = await context.newCDPSession(page);
    await cdp.send('Input.dispatchTouchEvent', {
      type: 'touchStart',
      touchPoints: [{ x: pxc - 30, y: pyc, id: 1 }, { x: pxc + 30, y: pyc, id: 2 }],
    });
    for (let i = 1; i <= 6; i++) {
      const offset = 30 + i * 9;
      const shiftX = -i * 8;
      const shiftY = -i * 7;
      await cdp.send('Input.dispatchTouchEvent', {
        type: 'touchMove',
        touchPoints: [
          { x: pxc - offset + shiftX, y: pyc + shiftY, id: 1 },
          { x: pxc + offset + shiftX, y: pyc + shiftY, id: 2 },
        ],
      });
      await page.waitForTimeout(16);
    }
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
    await page.waitForTimeout(80);
    await expect.poll(async () => Number((await page.locator('#zoom-indicator').textContent())?.replace('%', '') || 0)).toBeGreaterThan(100);
    const pinchPanScroll = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    expect(pinchPanScroll.left).toBeGreaterThan(0);
    expect(pinchPanScroll.top).toBeGreaterThan(0);
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');

    // Two fingers translating together pan while keeping the zoom level.
    await page.locator('#zoom-fit-btn').tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await page.locator('#zoom-in-btn').tap();
    await page.locator('#zoom-in-btn').tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('156%');
    await page.waitForTimeout(150);
    const panBefore = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    await cdp.send('Input.dispatchTouchEvent', {
      type: 'touchStart',
      touchPoints: [{ x: pxc - 40, y: pyc, id: 1 }, { x: pxc + 40, y: pyc, id: 2 }],
    });
    for (let i = 1; i <= 5; i++) {
      const shift = i * 6;
      await cdp.send('Input.dispatchTouchEvent', {
        type: 'touchMove',
        touchPoints: [
          { x: pxc - 40 - shift, y: pyc - shift, id: 1 },
          { x: pxc + 40 - shift, y: pyc - shift, id: 2 },
        ],
      });
      await page.waitForTimeout(16);
    }
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
    await cdp.detach();
    await page.waitForTimeout(80);
    await expect(page.locator('#zoom-indicator')).toHaveText('156%');
    const panAfter = await page.locator('#page-stage').evaluate((el) => ({ left: el.scrollLeft, top: el.scrollTop }));
    expect(panAfter.left).toBeGreaterThan(panBefore.left);
    expect(panAfter.top).toBeGreaterThan(panBefore.top);
    await expect(page.locator('#page-input')).toHaveValue('1');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
    await page.locator('#zoom-fit-btn').tap();
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');

    await deleteBookFromUrl(page);
  });

  test('settings tabs stay on one row and scroll the selected tab into view on narrow mobile', async ({ page }) => {
    await login(page, true);
    await page.locator('#settings-button').tap();
    await expect(page.locator('#settings-panel-general')).toBeVisible();
    for (const width of [390, 320]) {
      await page.setViewportSize({ width, height: 844 });
      await page.waitForTimeout(100);
      const layout = await page.evaluate(() => {
        const list = document.querySelector('.settings-tabs') as HTMLElement;
        const tabs = Array.from(list.querySelectorAll('[role="tab"]'));
        const tops = tabs.map((tab) => Math.round(tab.getBoundingClientRect().top));
        const style = getComputedStyle(list);
        return {
          uniqueTops: new Set(tops).size,
          flexWrap: style.flexWrap,
          overflowX: style.overflowX,
          docScrollWidth: document.documentElement.scrollWidth,
          viewportWidth: window.innerWidth,
        };
      });
      expect(layout.uniqueTops).toBe(1);
      expect(layout.flexWrap).toBe('nowrap');
      expect(layout.overflowX).toBe('auto');
      expect(layout.docScrollWidth).toBeLessThanOrEqual(layout.viewportWidth);
      await page.locator('#settings-tab-general').focus();
      await page.keyboard.press('End');
      await expect(page.locator('#settings-tab-license')).toHaveAttribute('aria-selected', 'true');
      await waitSettingsTabSettled(page, 'license');
      const visible = await page.evaluate(() => {
        const list = document.querySelector('.settings-tabs') as HTMLElement;
        const tab = document.getElementById('settings-tab-license')!;
        const lr = list.getBoundingClientRect();
        const tr = tab.getBoundingClientRect();
        return {
          tabLeft: tr.left,
          tabRight: tr.right,
          listLeft: lr.left,
          listRight: lr.right,
          listScrollLeft: list.scrollLeft,
        };
      });
      expect(visible.tabLeft).toBeGreaterThanOrEqual(visible.listLeft + 4);
      expect(visible.tabRight).toBeLessThanOrEqual(visible.listRight - 4);
      if (width === 320) expect(visible.listScrollLeft).toBeGreaterThan(0);
      await page.keyboard.press('Home');
      await expect(page.locator('#settings-tab-general')).toHaveAttribute('aria-selected', 'true');
      await waitSettingsTabSettled(page, 'general');
      const generalVisible = await page.evaluate(() => {
        const list = document.querySelector('.settings-tabs') as HTMLElement;
        const tab = document.getElementById('settings-tab-general')!;
        const lr = list.getBoundingClientRect();
        const tr = tab.getBoundingClientRect();
        return { tabLeft: tr.left, tabRight: tr.right, listLeft: lr.left, listRight: lr.right, listScrollLeft: list.scrollLeft };
      });
      expect(generalVisible.tabLeft).toBeGreaterThanOrEqual(generalVisible.listLeft + 4);
      expect(generalVisible.tabRight).toBeLessThanOrEqual(generalVisible.listRight - 4);
    }
  });

});
