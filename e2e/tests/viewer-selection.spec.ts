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

async function uploadAndOpen(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'scan-book.zip'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Selection Guard');
  await page.fill('#up-tags', 'selection-guard');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/\d+$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
  return decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

async function dragBox(page: Page, selector: string, fromRatio = 0.1, toRatio = 0.9, dy = 0) {
  const box = await page.locator(selector).boundingBox();
  if (!box) throw new Error(`missing box for ${selector}`);
  const y = box.y + box.height / 2 + dy;
  await page.mouse.move(box.x + box.width * fromRatio, y);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width * toRatio, y, { steps: 6 });
  await page.mouse.up();
}

async function selectionState(page: Page) {
  return page.evaluate(() => {
    const sel = window.getSelection();
    const anchor = sel?.anchorNode;
    const anchorEl = anchor && (anchor.nodeType === 1 ? anchor : anchor.parentElement);
    return {
      text: sel?.toString() ?? '',
      inViewer: !!anchorEl?.closest('.viewer, .topbar-viewer'),
      inTitle: !!anchorEl?.closest('.topbar-viewer, .viewer-title-text, #topbar-title'),
    };
  });
}

async function clearSelection(page: Page) {
  await page.evaluate(() => window.getSelection()?.removeAllRanges());
}

test('viewer chrome and body reject selection except editable controls', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadAndOpen(page, 'Selection Guard Book');
  try {
    // The whole viewer chrome uses the single consolidated rule; editable controls win via the exception.
    for (const sel of ['.topbar-viewer', '.viewer', '.viewer-title-text', '#topbar-title', '.page-indicator', '.annot-toolbar', '.viewer-pagebar', '.viewer-side', '#annot-drawing']) {
      const userSelect = await page.locator(sel).first().evaluate((el) => getComputedStyle(el).userSelect);
      expect(userSelect, `${sel} user-select`).toBe('none');
    }
    for (const viewport of [{ width: 1280, height: 720 }, { width: 390, height: 844 }]) {
      await page.setViewportSize(viewport);
      await page.waitForTimeout(120);
      for (const [label, sel] of [
        ['title', '.topbar-viewer #topbar-title'],
        ['indicator', '.page-indicator'],
        ['outline', '.viewer-side-head h2'],
        ['toolbar', '#annot-toolbar'],
        ['page canvas', '#annot-drawing'],
      ] as const) {
        await clearSelection(page);
        await dragBox(page, sel);
        const state = await selectionState(page);
        expect(state.text, `${viewport.width} ${label} selection text`).toBe('');
        expect(state.inViewer, `${viewport.width} ${label} selection anchor`).toBe(false);
        expect(state.inTitle, `${viewport.width} ${label} title selection`).toBe(false);
      }
    }

    await page.setViewportSize({ width: 1280, height: 720 });
    await page.click('[data-tool="text"]');
    await expect(page.locator('#annot-text-size-control')).toBeVisible();
    for (const sel of ['#annot-font-size', '#annot-font-family', '#annot-font-align']) {
      const userSelect = await page.locator(sel).evaluate((el) => getComputedStyle(el).userSelect);
      expect(userSelect, `${sel} editable user-select`).toBe('text');
    }
    await page.locator('#annot-font-size').fill('18');
    await page.selectOption('#annot-font-family', 'serif');
    await page.selectOption('#annot-font-align', 'center');
    await expect(page.locator('#annot-font-size')).toHaveValue('18');
    await expect(page.locator('#annot-font-family')).toHaveValue('serif');

    const canvasBox = (await page.locator('#annot-drawing').boundingBox())!;
    await page.mouse.click(canvasBox.x + canvasBox.width * 0.35, canvasBox.y + canvasBox.height * 0.25);
    const inline = page.locator('#text-inline-editor');
    await expect(inline).toBeVisible();
    expect(await inline.evaluate((el) => getComputedStyle(el).userSelect)).toBe('text');
    await inline.fill('編集中のテキスト');
    await inline.selectText();
    const inlineSelection = await inline.evaluate((el: HTMLTextAreaElement) => ({
      start: el.selectionStart,
      end: el.selectionEnd,
      value: el.value,
    }));
    expect(inlineSelection.end).toBeGreaterThan(inlineSelection.start);
    await page.keyboard.type('更新');
    await expect(inline).toHaveValue('更新');
    await page.keyboard.press('Escape');
    await expect(inline).toBeHidden();

    const pageInput = page.locator('#page-input');
    expect(await pageInput.evaluate((el) => getComputedStyle(el).userSelect)).toBe('text');
    await pageInput.focus();
    await pageInput.press('Control+A');
    await pageInput.pressSequentially('2');
    await pageInput.press('Enter');
    await expect(pageInput).toHaveValue('2');

    await page.click('#close-viewer');
    await expect(page.locator('#upload-button')).toBeVisible();
    const librarySelection = await page.evaluate(() => {
      const title = document.querySelector('.book-card .title');
      if (!title) return '';
      const range = document.createRange();
      range.selectNodeContents(title);
      const sel = window.getSelection();
      sel?.removeAllRanges();
      sel?.addRange(range);
      return sel?.toString() ?? '';
    });
    expect(librarySelection.length).toBeGreaterThan(0);
    await clearSelection(page);
  } finally {
    await deleteBook(page, bookId);
  }
});

test('pen drag from page toward the title does not select viewer text', async ({ page, context }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadAndOpen(page, 'Pen Selection Guard Book');
  try {
    await page.click('[data-tool="pen"]');
    await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-active-tool', 'pen');
    const canvas = (await page.locator('#annot-drawing').boundingBox())!;
    const title = (await page.locator('.topbar-viewer #topbar-title').boundingBox())!;
    const start = { x: canvas.x + canvas.width * 0.5, y: canvas.y + Math.min(24, canvas.height * 0.1) };
    const end = { x: title.x + title.width * 0.5, y: title.y + title.height / 2 };
    const cdp = await context.newCDPSession(page);
    await clearSelection(page);
    await cdp.send('Input.dispatchMouseEvent', {
      type: 'mousePressed', x: start.x, y: start.y, button: 'left', buttons: 1, clickCount: 1, pointerType: 'pen',
    });
    for (let i = 1; i <= 8; i++) {
      await cdp.send('Input.dispatchMouseEvent', {
        type: 'mouseMoved',
        x: start.x + ((end.x - start.x) * i) / 8,
        y: start.y + ((end.y - start.y) * i) / 8,
        button: 'left',
        buttons: 1,
        pointerType: 'pen',
      });
      await page.waitForTimeout(16);
    }
    await cdp.send('Input.dispatchMouseEvent', {
      type: 'mouseReleased', x: end.x, y: end.y, button: 'left', buttons: 0, clickCount: 1, pointerType: 'pen',
    });
    await cdp.detach();
    await page.waitForTimeout(120);
    const state = await selectionState(page);
    expect(state.text).toBe('');
    expect(state.inTitle).toBe(false);
    expect(state.inViewer).toBe(false);
    const titleUserSelect = await page.locator('.topbar-viewer #topbar-title').evaluate((el) => getComputedStyle(el).userSelect);
    expect(titleUserSelect).toBe('none');
  } finally {
    await deleteBook(page, bookId);
  }
});
