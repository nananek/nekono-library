import { test, expect, Page } from '@playwright/test';
import path from 'node:path';
import { versionRoute } from './version-route';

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

    // All valid contenteditable values (empty attribute and plaintext-only) share the editable exception.
    await page.evaluate(() => {
      const viewer = document.querySelector('.viewer')!;
      for (const [id, value, text] of [
        ['pen-test-ce-empty', '', '空属性編集'],
        ['pen-test-ce-plain', 'plaintext-only', 'プレーンテキスト編集'],
      ]) {
        const el = document.createElement('div');
        el.id = id;
        el.setAttribute('contenteditable', value);
        el.textContent = text;
        el.style.cssText = 'position:fixed;left:24px;top:180px;z-index:1001;background:#fff;padding:4px;';
        viewer.append(el);
      }
    });
    for (const [id, text] of [['pen-test-ce-empty', '空属性編集'], ['pen-test-ce-plain', 'プレーンテキスト編集']] as const) {
      const el = page.locator(`#${id}`);
      expect(await el.evaluate((node) => getComputedStyle(node).userSelect), `${id} user-select`).toBe('text');
      const selectAllowed = await el.evaluate((node) => {
        const ev = new Event('selectstart', { bubbles: true, cancelable: true });
        return node.dispatchEvent(ev);
      });
      expect(selectAllowed, `${id} selectstart allowed`).toBe(true);
      const dragAllowed = await el.evaluate((node) => {
        const ev = new Event('dragstart', { bubbles: true, cancelable: true });
        return node.dispatchEvent(ev);
      });
      expect(dragAllowed, `${id} dragstart allowed`).toBe(true);
      await clearSelection(page);
      await dragBox(page, `#${id}`);
      const selected = await page.evaluate(() => window.getSelection()?.toString() ?? '');
      expect(selected, `${id} drag selection`).not.toBe('');
      await el.evaluate((node: HTMLElement) => node.focus());
      await page.keyboard.press('End');
      await page.keyboard.type('!');
      await expect(el).toContainText(`${text.slice(-1)}!`);
      await page.evaluate((targetId) => document.getElementById(targetId)?.remove(), id);
    }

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


test('overlays and legacy error remain selectable while viewer is open', async ({ page }) => {
  test.setTimeout(180_000);
  const handler = versionRoute({ clientVersion: 'rel-old', serverVersion: 'rel-new' });
  await page.route('**/*', handler);
  await login(page);
  let bookId = '';
  const legacyRoute = async (route: import('@playwright/test').Route) => {
    if (route.request().method() === 'GET') {
      await route.fulfill({
        status: 409,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'legacy_pdf_background', message: '旧形式の本です。削除して取り込み直してください' } }),
      });
      return;
    }
    await route.continue();
  };
  try {
    bookId = await uploadAndOpen(page, 'Overlay Selection Guard Book');
    const banner = page.locator('[data-update-banner]');
    await expect(banner).toBeVisible();
    const bannerMessage = page.locator('[data-update-banner] .update-banner-message');
    expect(await bannerMessage.evaluate((el) => getComputedStyle(el).userSelect)).not.toBe('none');
    await clearSelection(page);
    await dragBox(page, '[data-update-banner] .update-banner-message');
    let state = await selectionState(page);
    expect(state.text).toContain('バージョン');
    expect(state.inViewer).toBe(false);

    await clearSelection(page);
    await page.click('#notification-button');
    await expect(page.locator('#notification-panel')).toBeVisible();
    const notificationTitle = page.locator('#notification-panel-title');
    expect(await notificationTitle.evaluate((el) => getComputedStyle(el).userSelect)).not.toBe('none');
    await dragBox(page, '#notification-panel-title');
    state = await selectionState(page);
    expect(state.text).toContain('通知');
    expect(state.inViewer).toBe(false);
    await page.keyboard.press('Escape');
    await expect(page.locator('#notification-panel')).toBeHidden();

    await page.unroute('**/*', handler);
    await page.click('#close-viewer');
    await expect(page.locator('#upload-button')).toBeVisible();
    const pagePattern = new RegExp(`/api/v1/books/${bookId}/pages/\\d+$`);
    await page.route(pagePattern, legacyRoute);
    await page.locator(`.book-card[data-book-id="${bookId}"] .book-card-link`).click();
    const legacyMessage = page.locator('.legacy-viewer-message');
    await expect(legacyMessage).toBeVisible();
    expect(await legacyMessage.evaluate((el) => getComputedStyle(el).userSelect)).not.toBe('none');
    await clearSelection(page);
    await dragBox(page, '.legacy-viewer-message');
    state = await selectionState(page);
    expect(state.text).toContain('本です');
    expect(state.inViewer).toBe(false);
    await page.unroute(pagePattern, legacyRoute);
  } finally {
    await page.unroute('**/*', handler);
    if (bookId) await deleteBook(page, bookId);
  }
});

test('annotation text selection clears when switching tools and deleting', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadAndOpen(page, 'Annotation Selection Cleanup Book');
  const waitOps = () => page.waitForResponse(
    (resp) => resp.url().includes('/api/v1/books/') && resp.url().endsWith('/ops') && resp.request().method() === 'POST',
  );
  try {
    await page.click('[data-tool="text"]');
    await expect(page.locator('#annot-text-size-control')).toBeVisible();
    const canvasBox = (await page.locator('#annot-drawing').boundingBox())!;
    const textPoint = { x: canvasBox.x + canvasBox.width * 0.3, y: canvasBox.y + canvasBox.height * 0.25 };
    await page.mouse.click(textPoint.x, textPoint.y);
    const inline = page.locator('#text-inline-editor');
    await expect(inline).toBeVisible();
    await inline.fill('選択解除の確認');
    const createOps = waitOps();
    await page.keyboard.press('Escape');
    await createOps;
    await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');
    const selectionBox = page.locator('#text-selection-box');
    await expect(selectionBox).toBeVisible();

    // Switching to another tool clears the annotation text selection overlay.
    await page.click('[data-tool="pen"]');
    await expect(page.locator('[data-tool="pen"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(selectionBox).toBeHidden();
    await expect(page.locator('#annot-text-size-control')).toBeHidden();

    await page.click('[data-tool="hand"]');
    await expect(page.locator('[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(selectionBox).toBeHidden();

    // Re-select the text, then delete it with the selection toolbar button.
    await page.click('[data-tool="text"]');
    await page.mouse.click(textPoint.x + 24, textPoint.y + 24);
    await expect(selectionBox).toBeVisible();
    const deleteOps = waitOps();
    await page.click('#text-delete-btn');
    await deleteOps;
    await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');
    await expect(selectionBox).toBeHidden();
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '0');
  } finally {
    await deleteBook(page, bookId);
  }
});
