import { test, expect, Page } from '@playwright/test';
import fs from 'node:fs/promises';
import path from 'node:path';
import { randomUUID } from 'node:crypto';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

async function uploadBook(
  page: Page,
  filePath: string,
  meta: { title: string; author?: string; folder: string; tags: string },
) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(filePath);
  await expect(page.locator('.modal')).toBeVisible();
  await expect(page.locator('#up-cancel')).toBeVisible();
  await expect(page.locator('#up-open')).toBeHidden();
  await expect(page.locator('#up-complete')).toBeHidden();
  await page.fill('#up-title', meta.title);
  if (meta.author) await page.fill('#up-author', meta.author);
  await page.fill('#up-folder', meta.folder);
  await page.fill('#up-tags', meta.tags);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  const complete = page.locator('#up-complete');
  await expect(complete).toBeVisible();
  await expect(complete).toHaveText('✅ アップロード完了！');
  await expect(complete).toHaveAttribute('role', 'status');
  await expect(page.locator('#up-cancel')).toBeHidden();
  const openBtn = page.locator('#up-open');
  await expect(openBtn).toBeVisible();
  await expect(openBtn).toHaveText('開く');
  await expect(openBtn).toHaveClass(/primary/);
  await openBtn.click();
  await expect(page.locator('.modal-backdrop')).toHaveCount(0);
  await page.waitForURL(/#\/doc\/.+\/0$/);
  await page.locator('.topbar .brand').click();
  await expect(page.locator('#upload-button')).toBeVisible();
  await expect(page.locator('.book-card .title').filter({ hasText: meta.title })).toBeVisible();
}

async function waitForPageImage(page: Page, expectedPage: number) {
  await expect(page.locator('#page-input')).toHaveValue(String(expectedPage));
  await page.waitForFunction(() => {
    const img = document.getElementById('page-image') as HTMLImageElement | null;
    return !!img && img.complete && img.naturalWidth > 0;
  });
}

async function waitAnnotationSaved(page: Page) {
  await expect(page.locator('#annot-status')).toHaveAttribute('data-pending', '0');
  await expect(page.locator('#annot-status')).toContainText('保存済み');
}

async function waitOpsResponse(page: Page) {
  return page.waitForResponse(
    (resp) => resp.url().includes('/api/v1/books/') && resp.url().endsWith('/ops') && resp.request().method() === 'POST',
  );
}

async function paintedPixels(page: Page): Promise<number> {
  return page.locator('#annot-committed').evaluate((canvas: HTMLCanvasElement) => {
    const ctx = canvas.getContext('2d');
    if (!ctx) return 0;
    const data = ctx.getImageData(0, 0, canvas.width, canvas.height).data;
    let count = 0;
    for (let i = 3; i < data.length; i += 4) {
      if (data[i] > 0) count++;
    }
    return count;
  });
}

test.describe('M1 browser E2E', () => {
  test('login, settings, passkey, upload, filters, view toggle, context menu, search, viewer, annotation, export, delete', async ({ page, context }) => {
    const cdp = await context.newCDPSession(page);
    await cdp.send('WebAuthn.enable');
    const { authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', {
      options: {
        protocol: 'ctap2',
        transport: 'internal',
        hasResidentKey: true,
        hasUserVerification: true,
        isUserVerified: true,
        automaticPresenceSimulation: true,
      },
    });
    expect(authenticatorId).toBeTruthy();

    // 1) Password login form with password-manager friendly attributes.
    await page.goto('/');
    const usernameInput = page.locator('input[name="username"]');
    const passwordInput = page.locator('input[name="password"]');
    await expect(usernameInput).toBeVisible();
    await expect(usernameInput).toHaveAttribute('autocomplete', 'username');
    await expect(passwordInput).toHaveAttribute('autocomplete', 'current-password');
    await expect(passwordInput).toHaveAttribute('type', 'password');
    await usernameInput.fill(USERNAME);
    await passwordInput.fill(PASSWORD);
    await page.click('#login-form button[type="submit"]');

    // Top bar is cleaned up: brand + icon-only settings/logout, floating + upload in library.
    await expect(page.locator('#upload-button')).toBeVisible();
    const brand = page.locator('.topbar .brand');
    await expect(brand).toHaveAttribute('href', '#/');
    await expect(brand).toHaveAttribute('aria-label', 'nekono-library');
    await expect(brand).toHaveAttribute('title', 'nekono-library');
    await expect(brand.locator('img')).toHaveAttribute('src', '/icon.svg');
    await expect(page.locator('.topbar')).not.toContainText('nekono-library');
    await expect(page.locator('.topbar #register-passkey')).toHaveCount(0);
    await expect(page.locator('.topbar #upload-button')).toHaveCount(0);
    await expect(page.locator('#settings-button')).toHaveAttribute('aria-label', '設定');
    await expect(page.locator('#settings-button')).toHaveAttribute('title', '設定');
    await expect(page.locator('#logout')).toHaveAttribute('aria-label', 'ログアウト');
    await expect(page.locator('#logout')).toHaveAttribute('title', 'ログアウト');
    await expect(page.locator('.topbar button:not([aria-label])')).toHaveCount(0);
    await expect(page.locator('#upload-button')).toHaveAttribute('aria-label', 'アップロード');
    await expect(page.locator('#upload-button')).toHaveText('+');

    // 2) Settings screen: username, passkey list, add with label, and delete.
    await page.click('#settings-button');
    await expect(page).toHaveURL(/#\/settings$/);
    await expect(page.locator('#settings-username')).toHaveText(USERNAME);
    await expect(page.locator('#settings-back')).toBeVisible();
    await page.fill('#passkey-label', 'E2E Key');
    await page.click('#register-passkey');
    await expect(page.locator('#passkey-status')).toContainText('追加しました');
    await expect(page.locator('#passkey-list')).toContainText('E2E Key');
    await expect(page.locator('.passkey-item')).toHaveCount(1);

    await page.click('#settings-back');
    await expect(page.locator('#upload-button')).toBeVisible();

    // Logout via icon, then log in with the registered passkey.
    await page.click('#logout');
    await expect(page.locator('#passkey-login')).toBeVisible();
    await expect(page.locator('input[name="password"]')).toHaveCount(0);

    // Password login must now be rejected by the server.
    const rejected = await page.request.post(`${BASE_URL}/api/v1/auth/password/login`, {
      data: { username: USERNAME, password: PASSWORD },
    });
    expect(rejected.status()).toBe(403);
    const rejectedBody = await rejected.json();
    expect(rejectedBody.error.code).toBe('passkey_required');

    await page.click('#passkey-login');
    await expect(page.locator('#upload-button')).toBeVisible();
    const cookies = await context.cookies();
    const session = cookies.find((c) => c.name === 'library_session');
    expect(session).toBeTruthy();
    expect(session?.httpOnly).toBe(true);
    expect(session?.secure).toBe(true);
    expect(session?.sameSite).toBe('Lax');

    // 3) Upload a scan ZIP and a PDF through the upload form.
    await uploadBook(page, path.join(FIXTURES, 'scan-book.zip'), {
      title: 'E2E スキャン本',
      author: 'E2E 著者',
      folder: 'E2E/スキャン',
      tags: 'e2e-scan, スキャン',
    });
    await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), {
      title: 'E2E PDF 本',
      author: 'E2E 著者',
      folder: 'E2E/PDF',
      tags: 'e2e-pdf',
    });

    // 4) Library folder/tag display and filtering.
    await expect(page.locator('button[data-folder]').filter({ hasText: 'E2E' })).toBeVisible();
    await expect(page.locator('button[data-folder]').filter({ hasText: 'スキャン' })).toBeVisible();
    await expect(page.locator('button[data-tag]').filter({ hasText: 'e2e-scan' })).toBeVisible();
    await page.locator('button[data-tag]').filter({ hasText: 'e2e-scan' }).click();
    await expect(page.locator('.book-card')).toHaveCount(1);
    await expect(page.locator('.book-card .title')).toHaveText('E2E スキャン本');
    await page.locator('button[data-tag]').filter({ hasText: 'e2e-scan' }).click();
    await expect(page.locator('.book-card')).toHaveCount(2);

    await page.locator('button[data-folder]').filter({ hasText: 'スキャン' }).click();
    await expect(page.locator('.book-card')).toHaveCount(1);
    await expect(page.locator('.book-card .title')).toHaveText('E2E スキャン本');
    await page.locator('button[data-folder]').filter({ hasText: 'すべて' }).click();
    await expect(page.locator('.book-card')).toHaveCount(2);

    // 5) View toggle (grid <-> list) with localStorage persistence and keyboard menu.
    await page.click('#view-list');
    await expect(page.locator('#book-list')).toBeVisible();
    await expect(page.locator('.book-row')).toHaveCount(2);
    expect(await page.evaluate(() => localStorage.getItem('nekono-library-view'))).toBe('list');
    const pdfRow = page.locator('.book-row').filter({ hasText: 'E2E PDF 本' });
    await expect(pdfRow).toContainText('E2E 著者');
    await expect(pdfRow).toContainText(/\d+ ページ/);
    await expect(pdfRow).toContainText('e2e-pdf');
    await expect(pdfRow.locator('img.book-thumb')).toBeVisible();
    const rowMenuBtn = pdfRow.locator('.book-menu-btn');
    await expect(rowMenuBtn).toHaveAttribute('aria-haspopup', 'menu');
    await rowMenuBtn.click();
    await expect(page.locator('#book-context-menu')).toBeVisible();
    await expect(page.locator('#book-context-menu [role="menuitem"]')).toHaveCount(4);
    await page.keyboard.press('ArrowDown');
    expect(await page.evaluate(() => document.activeElement?.getAttribute('data-action'))).toBe('edit');
    await page.keyboard.press('Escape');
    await expect(page.locator('#book-context-menu')).toHaveCount(0);
    await page.click('#view-grid');
    await expect(page.locator('#book-grid')).toBeVisible();
    expect(await page.evaluate(() => localStorage.getItem('nekono-library-view'))).toBe('grid');

    // Search via /api/v1/search, showing snippet and viewer_url.
    await page.fill('#search-input', 'e2e-searchterm');
    const searchResponsePromise = page.waitForResponse(
      (resp) => resp.url().includes('/api/v1/search') && resp.request().method() === 'GET',
    );
    await page.click('#search-button');
    const searchResponse = await searchResponsePromise;
    expect(searchResponse.status()).toBe(200);
    const hit = page.locator('.search-hit').first();
    await expect(hit).toBeVisible();
    await expect(hit.locator('.search-snippet')).toContainText('e2e-searchterm');
    const href = await hit.getAttribute('href');
    expect(href).toContain('#/doc/');
    await expect(hit).toContainText('#/doc/');
    await hit.click();

    // Viewer: page image, text, outline, page navigation.
    await page.waitForURL(/#\/doc\/.+\/0$/);
    await waitForPageImage(page, 1);
    await expect(page.locator('.page-text').first()).toContainText('e2e-searchterm');
    await expect(page.locator('.viewer-side [data-page="0"]')).toContainText('第1章 検索対象');
    await expect(page.locator('.viewer-side [data-page="1"]')).toContainText('第2章 次のページ');

    await page.click('#next-btn');
    await waitForPageImage(page, 2);
    await expect(page.locator('.page-text').first()).toContainText('2ページ目の本文');

    await page.locator('.viewer-side [data-page="0"]').click();
    await waitForPageImage(page, 1);
    await expect(page.locator('.page-text').first()).toContainText('e2e-searchterm');

    // 4b) Annotation UI: pen, marker, text, reload persistence, eraser, undo/redo.
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await page.evaluate(() => window.scrollTo(0, 0));
    const canvas = page.locator('#annot-drawing');
    const box = await canvas.boundingBox();
    expect(box).toBeTruthy();
    const b = box!;

    await page.click('[data-tool="pen"]');
    await page.locator('#annot-color').evaluate((el: HTMLInputElement) => {
      el.value = '#1f4e8c';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await page.locator('#annot-width').evaluate((el: HTMLInputElement) => {
      el.value = '3';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    let opsPromise = waitOpsResponse(page);
    await page.mouse.move(b.x + b.width * 0.2, b.y + b.height * 0.06);
    await page.mouse.down();
    await page.mouse.move(b.x + b.width * 0.27, b.y + b.height * 0.08, { steps: 4 });
    await page.mouse.move(b.x + b.width * 0.34, b.y + b.height * 0.10, { steps: 4 });
    await page.mouse.up();
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '1');

    await page.click('[data-tool="marker"]');
    await page.locator('#annot-color').evaluate((el: HTMLInputElement) => {
      el.value = '#e0a800';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await page.locator('#annot-width').evaluate((el: HTMLInputElement) => {
      el.value = '14';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    opsPromise = waitOpsResponse(page);
    await page.mouse.move(b.x + b.width * 0.25, b.y + b.height * 0.14);
    await page.mouse.down();
    await page.mouse.move(b.x + b.width * 0.5, b.y + b.height * 0.15, { steps: 5 });
    await page.mouse.up();
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '2');

    await page.click('[data-tool="text"]');
    await page.mouse.click(b.x + b.width * 0.5, b.y + b.height * 0.22);
    await expect(page.locator('#annot-text-panel')).toBeVisible();
    await page.fill('#annot-text-content', 'E2E 注釈テキスト');
    await page.fill('#annot-text-font-size', '18');
    await page.locator('#annot-text-color').evaluate((el: HTMLInputElement) => {
      el.value = '#a33a2c';
    });
    opsPromise = waitOpsResponse(page);
    await page.click('#annot-text-save');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
    expect(await paintedPixels(page)).toBeGreaterThan(100);

    // Reload and confirm annotations are restored from the page snapshot.
    await page.reload();
    await waitForPageImage(page, 1);
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.waitForFunction(() => document.getElementById('annot-count')?.getAttribute('data-count') === '3');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    expect(await paintedPixels(page)).toBeGreaterThan(100);

    const boxAfterReload = await page.locator('#annot-drawing').boundingBox();
    expect(boxAfterReload).toBeTruthy();
    const b2 = boxAfterReload!;

    // An operation from another device is merged through GET /changes?since=<cursor>.
    const urlMatch = page.url().match(/#\/doc\/([^/]+)\/(\d+)/);
    expect(urlMatch).toBeTruthy();
    const bookId = decodeURIComponent(urlMatch![1]);
    const currentPage = Number(urlMatch![2]);
    const otherDevice = `e2e-other-${Date.now()}`;
    const devResp = await page.request.post(`${BASE_URL}/api/v1/devices`, {
      data: { id: otherDevice, name: 'Other device' },
    });
    expect([200, 201]).toContain(devResp.status());
    const remoteElemId = randomUUID();
    const opResp = await page.request.post(`${BASE_URL}/api/v1/books/${bookId}/ops`, {
      data: {
        op_id: randomUUID(),
        page_idx: currentPage,
        elem_id: remoteElemId,
        kind: 'upsert',
        element: {
          id: remoteElemId,
          type: 'stroke',
          tool: 'pen',
          color: [0.2, 0.6, 0.4, 1],
          width: 2,
          points: [[20, 20, 1], [60, 40, 1], [90, 30, 1]],
        },
        lww: { counter: 1, hash: 'remote-1' },
        device_id: otherDevice,
      },
    });
    expect(opResp.status()).toBe(200);
    const changesResponse = page.waitForResponse(
      (resp) => resp.url().includes('/changes?since=') && resp.request().method() === 'GET' && resp.status() === 200,
    );
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    await changesResponse;
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '4');

    // Eraser deletes an element; undo restores it; redo deletes it again.
    await page.click('[data-tool="eraser"]');
    opsPromise = waitOpsResponse(page);
    await page.mouse.click(b2.x + b2.width * 0.2, b2.y + b2.height * 0.06);
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');

    opsPromise = waitOpsResponse(page);
    await page.click('#annot-undo');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '4');

    opsPromise = waitOpsResponse(page);
    await page.click('#annot-redo');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');

    await page.reload();
    await waitForPageImage(page, 1);
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.waitForFunction(() => document.getElementById('annot-count')?.getAttribute('data-count') === '3');
    expect(await paintedPixels(page)).toBeGreaterThan(100);

    // 6) Export annotated-free PDF from the viewer and verify the download.
    const downloadPromise = page.waitForEvent('download', { timeout: 60_000 });
    await page.click('#export-btn');
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toMatch(/\.pdf$/);
    const downloadedPath = await download.path();
    expect(downloadedPath).toBeTruthy();
    const bytes = await fs.readFile(downloadedPath as string);
    expect(bytes.subarray(0, 5).toString()).toBe('%PDF-');
    expect(bytes.length).toBeGreaterThan(300);

    // 7) Back to the library and use the card context menu to edit metadata.
    await page.goto('/');
    await expect(page.locator('#book-grid')).toBeVisible();
    const pdfCard = page.locator('.book-card').filter({ hasText: 'E2E PDF 本' });
    await expect(pdfCard).toBeVisible();
    const pdfId = await pdfCard.getAttribute('data-book-id');
    expect(pdfId).toBeTruthy();
    await pdfCard.click({ button: 'right', position: { x: 40, y: 40 } });
    await expect(page.locator('#book-context-menu')).toBeVisible();
    await page.locator('#book-context-menu [data-action="edit"]').click();
    await expect(page.locator('.edit-modal')).toBeVisible();
    await expect(page.locator('#edit-source-kind')).toHaveText('pdf');
    await expect(page.locator('#edit-page-count')).toHaveText(/\d+/);
    await expect(page.locator('#edit-created-at')).not.toHaveText('—');
    await expect(page.locator('#edit-folder option').filter({ hasText: 'E2E / PDF' })).toHaveCount(1);
    await page.fill('#edit-title', 'E2E PDF 本 改');
    await page.fill('#edit-author', 'E2E 著者 改');
    await page.selectOption('#edit-folder', '');
    await page.fill('#edit-tags', 'e2e-pdf, 編集済み');
    await page.click('#edit-save');
    await expect(page.locator('.edit-modal')).toHaveCount(0);
    const updatedCard = page.locator('.book-card').filter({ hasText: 'E2E PDF 本 改' });
    await expect(updatedCard).toBeVisible();
    const updatedBook = await page.request.get(`${BASE_URL}/api/v1/books/${pdfId}`);
    expect(updatedBook.status()).toBe(200);
    const updatedBody = await updatedBook.json();
    expect(updatedBody.title).toBe('E2E PDF 本 改');
    expect(updatedBody.author).toBe('E2E 著者 改');
    expect(updatedBody.folder_id).toBeNull();
    expect(updatedBody.tags).toEqual(['e2e-pdf', '編集済み']);

    // Edit modal closes on Escape and outside click.
    await updatedCard.locator('.book-menu-btn').click();
    await page.locator('#book-context-menu [data-action="edit"]').click();
    await expect(page.locator('.edit-modal')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.locator('.edit-modal')).toHaveCount(0);
    await updatedCard.locator('.book-menu-btn').click();
    await page.locator('#book-context-menu [data-action="edit"]').click();
    await expect(page.locator('.edit-modal')).toBeVisible();
    await page.locator('.modal-backdrop').click({ position: { x: 5, y: 5 } });
    await expect(page.locator('.edit-modal')).toHaveCount(0);

    // 8) Context menu export (progress -> download) and delete from list mode.
    await page.click('#view-list');
    await expect(page.locator('#book-list')).toBeVisible();
    const updatedRow = page.locator('.book-row').filter({ hasText: 'E2E PDF 本 改' });
    await expect(updatedRow).toBeVisible();
    await updatedRow.click({ button: 'right' });
    const contextDownloadPromise = page.waitForEvent('download', { timeout: 60_000 });
    await page.locator('#book-context-menu [data-action="export"]').click();
    await expect(page.locator('#export-status')).toBeVisible();
    const contextDownload = await contextDownloadPromise;
    expect(contextDownload.suggestedFilename()).toMatch(/\.pdf$/);
    const contextPath = await contextDownload.path();
    expect(contextPath).toBeTruthy();
    const contextBytes = await fs.readFile(contextPath as string);
    expect(contextBytes.subarray(0, 5).toString()).toBe('%PDF-');
    await expect(page.locator('#export-status')).toContainText('完了');
    await page.click('#export-close');
    await expect(page.locator('#export-close')).toHaveCount(0);

    await updatedRow.click({ button: 'right' });
    await page.locator('#book-context-menu [data-action="delete"]').click();
    await expect(page.locator('.confirm-modal')).toBeVisible();
    await page.click('#confirm-ok');
    await expect(page.locator('.book-card')).toHaveCount(1);
    await expect(page.locator('.book-card').filter({ hasText: 'E2E PDF 本 改' })).toHaveCount(0);
    const deletedBook = await page.request.get(`${BASE_URL}/api/v1/books/${pdfId}`);
    expect(deletedBook.status()).toBe(404);

    // 9) Settings passkey deletion after all passkey-login assertions are done.
    await page.click('#settings-button');
    await expect(page.locator('#settings-username')).toHaveText(USERNAME);
    const keyItem = page.locator('.passkey-item').filter({ hasText: 'E2E Key' });
    await expect(keyItem).toBeVisible();
    await keyItem.locator('[data-delete-passkey]').click();
    await expect(page.locator('.confirm-modal')).toBeVisible();
    await page.click('#confirm-ok');
    await expect(page.locator('.passkey-item')).toHaveCount(0);
    await expect(page.locator('#passkey-list')).not.toContainText('E2E Key');
    await expect(page.locator('#passkey-status')).toContainText('削除しました');

    // 10) Logout from the viewer must tear down annotation polling and listeners.
    await page.click('#settings-back');
    await expect(page.locator('.book-card')).toHaveCount(1);
    const scanCard = page.locator('.book-card').filter({ hasText: 'E2E スキャン本' });
    await scanCard.locator('.book-card-link').click();
    await page.waitForURL(/#\/doc\/.+\/0$/);
    await waitForPageImage(page, 1);
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    const bookRequests: string[] = [];
    let trackRequests = false;
    page.on('request', (req) => {
      if (trackRequests && req.url().includes('/api/v1/books/')) bookRequests.push(req.url());
    });
    await page.click('#logout');
    await expect(page.locator('#passkey-login')).toBeVisible();
    trackRequests = true;
    await page.evaluate(() => {
      window.dispatchEvent(new Event('focus'));
      window.dispatchEvent(new Event('online'));
    });
    await page.waitForTimeout(8_500);
    expect(bookRequests).toEqual([]);
  });
});
