import { test, expect, Page } from '@playwright/test';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block' });

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadAndOpen(page: Page, title: string, fixture = 'sample.pdf') {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, fixture));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Toolbar Layout');
  await page.fill('#up-tags', 'toolbar-layout');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/0$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

async function waitViewerReady(page: Page) {
  await expect(page.locator('#annot-toolbar')).toBeVisible();
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
}

const CONTROL_SELECTORS = [
  'button[data-tool="pen"]',
  'button[data-tool="marker"]',
  'button[data-tool="text"]',
  'button[data-tool="eraser"]',
  'button[data-tool="hand"]',
  '#annot-image-btn',
  '#annot-paste-btn',
  '#annot-undo',
  '#annot-redo',
  '#outline-toggle',
  '#prev-btn',
  '#next-btn',
  '#zoom-out-btn',
  '#zoom-in-btn',
  '#zoom-fit-btn',
  '#page-input',
];

async function controlBoxes(page: Page) {
  return page.evaluate((selectors) => {
    const out: Record<string, { x: number; y: number }> = {};
    for (const sel of selectors) {
      const el = document.querySelector(sel);
      if (!el) continue;
      const r = el.getBoundingClientRect();
      out[sel] = { x: r.x, y: r.y };
    }
    return out;
  }, CONTROL_SELECTORS);
}

test('tool switching keeps toolbar and pagebar controls fixed', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadAndOpen(page, 'Toolbar Layout Book');
  try {
    for (const viewport of [
      { width: 1280, height: 720, name: 'desktop' },
      { width: 390, height: 844, name: '390' },
      { width: 320, height: 640, name: '320' },
    ]) {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
      await page.waitForTimeout(120);
      await page.click('button[data-tool="hand"]');
      await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-active-tool', 'hand');
      const baseline = await controlBoxes(page);

      for (const tool of ['pen', 'marker', 'text', 'eraser', 'hand']) {
        await page.click(`button[data-tool="${tool}"]`);
        await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-active-tool', tool);
        await page.waitForTimeout(60);
        const current = await controlBoxes(page);
        expect(Object.keys(current).sort(), `${viewport.name} controls`).toEqual(Object.keys(baseline).sort());
        for (const sel of CONTROL_SELECTORS) {
          expect(Math.abs(current[sel].x - baseline[sel].x), `${viewport.name} ${sel} x after ${tool}`).toBeLessThan(1);
          expect(Math.abs(current[sel].y - baseline[sel].y), `${viewport.name} ${sel} y after ${tool}`).toBeLessThan(1);
        }
        const overflow = await page.evaluate(() => ({
          docSW: document.documentElement.scrollWidth,
          bodySW: document.body.scrollWidth,
          vw: window.innerWidth,
        }));
        expect(overflow.docSW, `${viewport.name} document overflow after ${tool}`).toBeLessThanOrEqual(overflow.vw);
        expect(overflow.bodySW, `${viewport.name} body overflow after ${tool}`).toBeLessThanOrEqual(overflow.vw);
      }

      const layout = await page.evaluate(() => {
        const row = document.getElementById('viewer-toolrow')!.getBoundingClientRect();
        const tb = document.getElementById('annot-toolbar')!.getBoundingClientRect();
        const pb = document.querySelector('.viewer-pagebar')!.getBoundingClientRect();
        return { rowLeft: row.left, rowRight: row.right, tbLeft: tb.left, tbTop: tb.top, pbRight: pb.right, pbTop: pb.top };
      });
      expect(layout.tbLeft - layout.rowLeft, `${viewport.name} toolbar left aligned`).toBeLessThan(2);
      expect(layout.rowRight - layout.pbRight, `${viewport.name} pagebar right aligned`).toBeLessThan(2);
      if (viewport.width >= 900) {
        expect(Math.abs(layout.tbTop - layout.pbTop), `${viewport.name} single row`).toBeLessThanOrEqual(1);
      }
    }
  } finally {
    await deleteBook(page, bookId);
  }
});

test('rapid page navigation does not select pagebar or indicator text', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadAndOpen(page, 'Pagebar Selection Book', 'many-pages.pdf');
  try {
    for (const viewport of [
      { width: 1280, height: 720, name: 'desktop' },
      { width: 390, height: 844, name: '390' },
      { width: 320, height: 640, name: '320' },
    ]) {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
      await page.goto(`${BASE_URL}/#/doc/${encodeURIComponent(bookId)}/0`);
      await waitViewerReady(page);
      await page.waitForTimeout(100);

      const indicator = page.locator('.page-indicator');
      const indicatorBox = (await indicator.boundingBox())!;
      const nextBox = (await page.locator('#next-btn').boundingBox())!;
      const prevBox = (await page.locator('#prev-btn').boundingBox())!;

      // Select text in the indicator region as a user gesture would, then click rapidly.
      await page.mouse.move(indicatorBox.x + 2, indicatorBox.y + indicatorBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(indicatorBox.x + indicatorBox.width - 2, indicatorBox.y + indicatorBox.height / 2, { steps: 4 });
      await page.mouse.up();

      const nextCenter = { x: nextBox.x + nextBox.width / 2, y: nextBox.y + nextBox.height / 2 };
      const prevCenter = { x: prevBox.x + prevBox.width / 2, y: prevBox.y + prevBox.height / 2 };
      for (let i = 0; i < 24; i++) {
        const target = i % 2 === 0 ? nextCenter : prevCenter;
        await page.mouse.click(target.x, target.y);
        await page.waitForTimeout(10);
      }
      await page.waitForTimeout(250);

      const selection = await page.evaluate(() => {
        const sel = window.getSelection();
        const anchor = sel?.anchorNode;
        const anchorEl = anchor && (anchor.nodeType === 1 ? anchor : anchor.parentElement);
        return {
          text: sel?.toString() ?? '',
          ranges: sel?.rangeCount ?? 0,
          inIndicator: !!anchorEl?.closest('.page-indicator'),
          inPagebar: !!anchorEl?.closest('.viewer-pagebar'),
        };
      });
      expect(selection.text, `${viewport.name} pagebar selection text`).toBe('');
      expect(selection.inIndicator, `${viewport.name} indicator selected`).toBe(false);
      expect(selection.inPagebar, `${viewport.name} pagebar selected`).toBe(false);

      for (const sel of ['.viewer-pagebar', '.viewer-pagebar button', '.page-indicator', '.zoom-indicator', '.pagebar-sep']) {
        const userSelect = await page.locator(sel).first().evaluate((el) => getComputedStyle(el).userSelect);
        expect(userSelect, `${viewport.name} ${sel} user-select`).toBe('none');
      }

      // The page input remains selectable and editable.
      const input = page.locator('#page-input');
      await input.focus();
      const inputUserSelect = await input.evaluate((el) => getComputedStyle(el).userSelect);
      expect(inputUserSelect, `${viewport.name} page input user-select`).toBe('text');
      await input.press(process.platform === 'darwin' ? 'Meta+A' : 'Control+A');
      await input.pressSequentially('2');
      await input.press('Enter');
      await expect(input, `${viewport.name} page input value`).toHaveValue('2');
      await page.waitForTimeout(100);
    }
  } finally {
    await deleteBook(page, bookId);
  }
});
