import { test, expect, Page, Route } from '@playwright/test';
import fs from 'node:fs/promises';
import path from 'node:path';
import { randomUUID } from 'node:crypto';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block' });

const M1_BOOK_TITLES = new Set(['E2E スキャン本', 'E2E PDF 本', 'E2E PDF 本 改']);
const M1_BOOK_TAGS = new Set(['e2e-scan', 'e2e-pdf']);

let scanBookId: string | null = null;
let pdfBookId: string | null = null;
let uploadMayExist = false;
let passkeyMayExist = false;
let passkeyCleared = false;
let pdfBookDeleted = false;
let scanBookDeleted = false;

async function uploadBook(
  page: Page,
  filePath: string,
  meta: { title: string; author?: string; folder: string; tags: string },
): Promise<string> {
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
  uploadMayExist = true;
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
  await page.waitForURL(/#\/doc\/.+\/1$/);
  const match = page.url().match(/#\/doc\/([^/]+)\//);
  expect(match).toBeTruthy();
  const bookId = decodeURIComponent(match![1]);
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
  await expect(page.locator('.book-card .title').filter({ hasText: meta.title })).toBeVisible();
  return bookId;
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

async function fitMetrics(page: Page) {
  return page.evaluate(() => {
    const stage = document.getElementById('page-stage')!;
    const wrap = document.getElementById('page-canvas-wrap')!;
    const pagebar = document.querySelector('.viewer-pagebar')!;
    const sr = stage.getBoundingClientRect();
    const wr = wrap.getBoundingClientRect();
    const pr = pagebar.getBoundingClientRect();
    return {
      stage: { left: sr.left, top: sr.top, width: sr.width, height: sr.height },
      wrap: { left: wr.left, top: wr.top, width: wr.width, height: wr.height },
      stageScrollWidth: stage.scrollWidth,
      stageClientWidth: stage.clientWidth,
      stageScrollHeight: stage.scrollHeight,
      stageClientHeight: stage.clientHeight,
      docScrollHeight: document.documentElement.scrollHeight,
      viewportHeight: window.innerHeight,
      pagebar: { top: pr.top, bottom: pr.bottom },
    };
  });
}

function expectFitsViewport(m: Awaited<ReturnType<typeof fitMetrics>>) {
  expect(m.wrap.left).toBeGreaterThanOrEqual(m.stage.left - 1);
  expect(m.wrap.top).toBeGreaterThanOrEqual(m.stage.top - 1);
  expect(m.wrap.left + m.wrap.width).toBeLessThanOrEqual(m.stage.left + m.stage.width + 1);
  expect(m.wrap.top + m.wrap.height).toBeLessThanOrEqual(m.stage.top + m.stage.height + 1);
  expect(m.stageScrollWidth).toBeLessThanOrEqual(m.stageClientWidth + 1);
  expect(m.stageScrollHeight).toBeLessThanOrEqual(m.stageClientHeight + 1);
  expect(m.docScrollHeight).toBeLessThanOrEqual(m.viewportHeight + 1);
  expect(Math.abs((m.wrap.left + m.wrap.width / 2) - (m.stage.left + m.stage.width / 2))).toBeLessThanOrEqual(2);
  expect(Math.abs((m.wrap.top + m.wrap.height / 2) - (m.stage.top + m.stage.height / 2))).toBeLessThanOrEqual(2);
  expect(m.pagebar.top).toBeGreaterThanOrEqual(60);
  expect(m.pagebar.bottom).toBeLessThanOrEqual(m.viewportHeight + 1);
}

async function paintedCenter(page: Page) {
  return page.locator('#annot-committed').evaluate((canvas: HTMLCanvasElement) => {
    const ctx = canvas.getContext('2d');
    if (!ctx) return { x: 0, y: 0, width: 0, height: 0 };
    const data = ctx.getImageData(0, 0, canvas.width, canvas.height).data;
    let sum = 0;
    let sx = 0;
    let sy = 0;
    for (let y = 0; y < canvas.height; y++) {
      for (let x = 0; x < canvas.width; x++) {
        const a = data[(y * canvas.width + x) * 4 + 3];
        if (a <= 0) continue;
        const w = a / 255;
        sum += w;
        sx += x * w;
        sy += y * w;
      }
    }
    return {
      x: sum ? (sx / sum) / canvas.width : 0,
      y: sum ? (sy / sum) / canvas.height : 0,
      width: canvas.width,
      height: canvas.height,
    };
  });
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
  test.beforeEach(() => {
    scanBookId = null;
    pdfBookId = null;
    uploadMayExist = false;
    passkeyMayExist = false;
    passkeyCleared = false;
    pdfBookDeleted = false;
    scanBookDeleted = false;
  });

  test.afterEach(async ({ page }) => {
    const hasTrackedBookToDelete = (!!scanBookId && !scanBookDeleted)
      || (!!pdfBookId && !pdfBookDeleted);
    const needsBookReconcile = uploadMayExist && !(scanBookDeleted && pdfBookDeleted);
    const needsPasskeyCleanup = passkeyMayExist && !passkeyCleared;
    if (!hasTrackedBookToDelete && !needsBookReconcile && !needsPasskeyCleanup) return;

    const needsAuth = hasTrackedBookToDelete || needsBookReconcile || needsPasskeyCleanup;
    if (needsAuth) {
      const meResp = await page.request.get(`${BASE_URL}/api/v1/auth/me`);
      expect(meResp.ok()).toBeTruthy();
      const me = await meResp.json() as { authenticated?: boolean };
      if (!me.authenticated) {
        await page.goto(`${BASE_URL}/`);
        if (await page.locator('#passkey-login').isVisible().catch(() => false)) {
          await page.click('#passkey-login');
        } else {
          await page.fill('input[name="username"]', USERNAME);
          await page.fill('input[name="password"]', PASSWORD);
          await page.click('#login-form button[type="submit"]');
        }
        await expect(page.locator('#upload-button')).toBeVisible();
      }
    }
    const booksToDelete = new Set<string>();
    if (scanBookId && !scanBookDeleted) booksToDelete.add(scanBookId);
    if (pdfBookId && !pdfBookDeleted) booksToDelete.add(pdfBookId);
    if (needsBookReconcile) {
      const listResp = await page.request.get(`${BASE_URL}/api/v1/books`);
      expect(listResp.ok(), 'cleanup GET books').toBeTruthy();
      const body = await listResp.json() as { books?: Array<{ id: string; title?: string; tags?: string[] }> };
      for (const book of body.books || []) {
        const matchesTitle = M1_BOOK_TITLES.has(book.title || '');
        const matchesTag = (book.tags || []).some((tag) => M1_BOOK_TAGS.has(tag));
        if (matchesTitle || matchesTag) booksToDelete.add(book.id);
      }
    }
    for (const bookId of booksToDelete) {
      const deleteResp = await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
      expect([204, 404], `cleanup DELETE book ${bookId}`).toContain(deleteResp.status());
    }
    if (passkeyMayExist && !passkeyCleared) {
      const listResp = await page.request.get(`${BASE_URL}/api/v1/auth/passkeys`);
      expect(listResp.ok()).toBeTruthy();
      const body = await listResp.json() as { passkeys?: Array<{ id: string }> };
      for (const passkey of body.passkeys || []) {
        const deleteResp = await page.request.delete(`${BASE_URL}/api/v1/auth/passkeys/${encodeURIComponent(passkey.id)}`);
        expect(deleteResp.status(), `cleanup DELETE passkey ${passkey.id}`).toBe(204);
      }
      passkeyCleared = true;
    }
  });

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
    await expect(page.locator('#settings-back')).toBeVisible();
    const settingsTabs = page.locator('[role="tab"]');
    await expect(settingsTabs).toHaveCount(4);
    await expect(settingsTabs).toHaveText(['一般', 'パスキー', 'キャッシュ', 'ライセンス表記']);
    await expect(page.locator('#settings-panel-general')).toBeVisible();
    await expect(page.locator('#settings-panel-passkeys')).toBeHidden();
    await expect(page.locator('#settings-panel-license')).toBeHidden();
    const defaultFontSelect = page.locator('#settings-default-text-font');
    await expect(defaultFontSelect).toBeVisible();
    await expect(defaultFontSelect.locator('option')).toHaveText(['Noto Sans', 'Noto Serif', 'M PLUS Rounded 1c']);
    await defaultFontSelect.selectOption('rounded');
    expect(await page.evaluate(() => localStorage.getItem('nekono-default-text-font'))).toBe('rounded');
    await defaultFontSelect.selectOption('serif');
    expect(await page.evaluate(() => localStorage.getItem('nekono-default-text-font'))).toBe('serif');
    // Tab keyboard navigation: general -> passkeys -> license.
    await page.locator('#settings-tab-general').focus();
    await page.keyboard.press('ArrowRight');
    await expect(page.locator('#settings-tab-passkeys')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#settings-panel-passkeys')).toBeVisible();
    await expect(page.locator('#settings-username')).toHaveText(USERNAME);
    await page.keyboard.press('ArrowRight');
    await expect(page.locator('#settings-tab-cache')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#settings-panel-cache')).toBeVisible();
    await page.keyboard.press('ArrowRight');
    await expect(page.locator('#settings-tab-license')).toHaveAttribute('aria-selected', 'true');
    await expect(page.locator('#settings-panel-license')).toBeVisible();
    await expect(page.locator('#settings-panel-passkeys')).toBeHidden();
    const licenseDetails = page.locator('#settings-panel-license');
    await expect(licenseDetails).toContainText('Noto Sans JP');
    await expect(licenseDetails).toContainText('Noto Serif JP');
    await expect(licenseDetails).toContainText('M PLUS Rounded 1c');
    await expect(licenseDetails).toContainText('SIL Open Font License 1.1');
    await expect(licenseDetails).toContainText('AGPL-3.0');
    await expect(licenseDetails.locator('a[href="/fonts/OFL-NotoSansJP.txt"]')).toBeVisible();
    await expect(licenseDetails.locator('a[href="/fonts/OFL-NotoSerifJP.txt"]')).toBeVisible();
    await expect(licenseDetails.locator('a[href="/fonts/OFL-MPLUSRounded1c.txt"]')).toBeVisible();
    await expect(licenseDetails.locator('a[href="https://github.com/nananek/nekono-library"]')).toBeVisible();
    const notoSansLicense = licenseDetails.locator('#license-noto-sans');
    const notoSerifLicense = licenseDetails.locator('#license-noto-serif');
    const mplusRoundedLicense = licenseDetails.locator('#license-mplus-rounded');
    const agplLicense = licenseDetails.locator('#license-agpl');
    await expect(notoSansLicense).toContainText('SIL OPEN FONT LICENSE Version 1.1');
    await expect(notoSansLicense).toContainText('Copyright 2014-2021 Adobe');
    await expect(notoSerifLicense).toContainText('SIL OPEN FONT LICENSE Version 1.1');
    await expect(notoSerifLicense).toContainText('Copyright 2012 Google Inc.');
    await expect(mplusRoundedLicense).toContainText('SIL OPEN FONT LICENSE Version 1.1');
    await expect(mplusRoundedLicense).toContainText('Copyright 2021 The M+ FONTS Project Authors');
    await expect(agplLicense).toContainText('GNU AFFERO GENERAL PUBLIC LICENSE');
    await expect(agplLicense).toContainText('Version 3, 19 November 2007');
    await expect(notoSansLicense).toContainText('DISCLAIMER');
    await expect(notoSerifLicense).toContainText('DISCLAIMER');
    await expect(agplLicense).toContainText('http://www.gnu.org/licenses/');
    const licenseLayout = await licenseDetails.locator('.license-text').evaluateAll((els) => els.map((el) => ({
      overflowY: getComputedStyle(el).overflowY,
      maxHeight: getComputedStyle(el).maxHeight,
      scrollHeight: el.scrollHeight,
      clientHeight: el.clientHeight,
      textLength: el.textContent?.length || 0,
    })));
    expect(licenseLayout).toHaveLength(4);
    for (const box of licenseLayout) {
      expect(box.overflowY).toBe('visible');
      expect(box.maxHeight).toBe('none');
      expect(box.scrollHeight).toBeLessThanOrEqual(box.clientHeight + 1);
      expect(box.textLength).toBeGreaterThan(500);
    }
    const licenseMetaLinks = await licenseDetails.locator('.license-meta-links a').evaluateAll((els) => els.map((el) => ({
      text: el.textContent || '',
      whiteSpace: getComputedStyle(el).whiteSpace,
      rects: el.getClientRects().length,
      height: el.getBoundingClientRect().height,
    })));
    expect(licenseMetaLinks.length).toBeGreaterThanOrEqual(11);
    for (const link of licenseMetaLinks) {
      expect(link.whiteSpace, link.text).toBe('nowrap');
      expect(link.rects, link.text).toBeLessThanOrEqual(1);
      expect(link.height, link.text).toBeLessThan(30);
    }
    const agplPageScroll = await page.evaluate(() => {
      const el = document.getElementById('license-agpl')!;
      el.scrollIntoView({ block: 'end' });
      const r = el.getBoundingClientRect();
      return {
        bottom: r.bottom,
        viewportHeight: window.innerHeight,
        scrollY: window.scrollY,
        docScrollHeight: document.documentElement.scrollHeight,
      };
    });
    expect(agplPageScroll.docScrollHeight).toBeGreaterThan(agplPageScroll.viewportHeight);
    expect(agplPageScroll.scrollY).toBeGreaterThan(0);
    expect(agplPageScroll.bottom).toBeLessThanOrEqual(agplPageScroll.viewportHeight + 2);
    expect(agplPageScroll.bottom).toBeGreaterThan(0);
    await page.locator('#settings-tab-passkeys').click();
    await expect(page.locator('#settings-panel-passkeys')).toBeVisible();
    await page.fill('#passkey-label', 'E2E Key');
    passkeyMayExist = true;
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
    scanBookId = await uploadBook(page, path.join(FIXTURES, 'scan-book.zip'), {
      title: 'E2E スキャン本',
      author: 'E2E 著者',
      folder: 'E2E/スキャン',
      tags: 'e2e-scan, スキャン',
    });
    pdfBookId = await uploadBook(page, path.join(FIXTURES, 'sample.pdf'), {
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
    const gridThumb = page.locator('#book-grid .book-card').filter({ hasText: 'E2E PDF 本' }).locator('img');
    await expect(gridThumb).toBeVisible();
    await expect.poll(() => gridThumb.evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0)).toBe(true);
    const gridThumbStyle = await gridThumb.evaluate((el: HTMLImageElement) => {
      const style = getComputedStyle(el);
      const rect = el.getBoundingClientRect();
      return {
        aspectRatio: style.aspectRatio,
        objectFit: style.objectFit,
        backgroundColor: style.backgroundColor,
        width: rect.width,
        height: rect.height,
        naturalWidth: el.naturalWidth,
      };
    });
    expect(gridThumbStyle.aspectRatio).toMatch(/^1 \/ 1\.4142/);
    expect(gridThumbStyle.objectFit).toBe('contain');
    expect(gridThumbStyle.backgroundColor).toBe('rgb(239, 230, 218)');
    expect(gridThumbStyle.naturalWidth).toBeGreaterThan(0);
    expect(gridThumbStyle.height / gridThumbStyle.width).toBeCloseTo(Math.SQRT2, 2);

    await page.click('#view-list');
    await expect(page.locator('#book-list')).toBeVisible();
    await expect(page.locator('.book-row')).toHaveCount(2);
    expect(await page.evaluate(() => localStorage.getItem('nekono-library-view'))).toBe('list');
    const pdfRow = page.locator('.book-row').filter({ hasText: 'E2E PDF 本' });
    await expect(pdfRow).toContainText('E2E 著者');
    await expect(pdfRow).toContainText(/\d+ ページ/);
    await expect(pdfRow).toContainText('e2e-pdf');
    const rowThumb = pdfRow.locator('img.book-thumb');
    await expect(rowThumb).toBeVisible();
    await expect.poll(() => rowThumb.evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0)).toBe(true);
    const rowThumbStyle = await rowThumb.evaluate((el: HTMLImageElement) => {
      const style = getComputedStyle(el);
      const rect = el.getBoundingClientRect();
      return {
        aspectRatio: style.aspectRatio,
        objectFit: style.objectFit,
        backgroundColor: style.backgroundColor,
        width: rect.width,
        height: rect.height,
        naturalWidth: el.naturalWidth,
      };
    });
    expect(rowThumbStyle.aspectRatio).toMatch(/^1 \/ 1\.4142/);
    expect(rowThumbStyle.objectFit).toBe('contain');
    expect(rowThumbStyle.backgroundColor).toBe('rgb(239, 230, 218)');
    expect(rowThumbStyle.naturalWidth).toBeGreaterThan(0);
    expect(rowThumbStyle.width).toBeCloseTo(52, 0);
    expect(rowThumbStyle.height / rowThumbStyle.width).toBeCloseTo(Math.SQRT2, 2);
    const rowOverflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(rowOverflow).toBeLessThanOrEqual(1);
    const rowMenuBtn = pdfRow.locator('.book-menu-btn');
    await expect(rowMenuBtn).toHaveAttribute('aria-haspopup', 'menu');
    await rowMenuBtn.click();
    await expect(page.locator('#book-context-menu')).toBeVisible();
    await expect(page.locator('#book-context-menu [role="menuitem"]')).toHaveCount(6);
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

    // Progressive page image: low-res is shown immediately while delayed high-res loads.
    let releaseHighImage!: () => void;
    const highImageGate = new Promise<void>((resolve) => { releaseHighImage = resolve; });
    let highImageRequested = false;
    const highImagePattern = /\/api\/v1\/books\/[^/]+\/pages\/\d+\/image\?w=1600$/;
    const holdHighImage = async (route: Route) => {
      highImageRequested = true;
      await highImageGate;
      await route.continue();
    };
    await page.route(highImagePattern, holdHighImage);
    const prefetchPageDataPromise = page.waitForResponse(
      (resp) => /\/api\/v1\/books\/[^/]+\/pages\/2$/.test(resp.url()) && resp.request().method() === 'GET' && resp.status() === 200,
      { timeout: 20_000 },
    );
    await hit.click();

    // Viewer: title and close button only, page image, outline, page navigation.
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await waitForPageImage(page, 1);
    const pageImage = page.locator('#page-image');
    await expect(pageImage).toHaveAttribute('decoding', 'async');
    await expect(pageImage).toHaveAttribute('data-quality', 'low');
    expect(await pageImage.getAttribute('src')).toMatch(/^(blob:|.*\/pages\/1\/image\?w=450$)/);
    const lowNaturalWidth = await pageImage.evaluate((el: HTMLImageElement) => el.naturalWidth);
    expect(lowNaturalWidth).toBeGreaterThan(0);
    expect(lowNaturalWidth).toBeLessThan(1600);
    await expect.poll(() => highImageRequested).toBe(true);
    const prefetchPageDataResponse = await prefetchPageDataPromise;
    expect(prefetchPageDataResponse.status()).toBe(200);
    await expect.poll(async () => page.evaluate(() => {
      const meta = JSON.parse(localStorage.getItem('nekono-lowres-cache-meta-v1') || '{"books":{}}');
      return Object.values(meta.books).some((book: any) => Object.keys(book?.qualities?.low?.pages || {}).includes('1'));
    })).toBe(true);
    const layoutBeforeHigh = await fitMetrics(page);
    releaseHighImage();
    await expect(pageImage).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
    await expect(pageImage).toHaveAttribute('data-high-src', /\/pages\/1\/image\?w=1600$/);
    await expect(pageImage).toHaveAttribute('src', /^blob:/);
    await expect.poll(async () => pageImage.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThanOrEqual(1590);
    const highNaturalWidth = await pageImage.evaluate((el: HTMLImageElement) => el.naturalWidth);
    expect(highNaturalWidth).toBeLessThanOrEqual(1610);
    const layoutAfterHigh = await fitMetrics(page);
    expect(Math.abs(layoutAfterHigh.wrap.width - layoutBeforeHigh.wrap.width)).toBeLessThanOrEqual(1);
    expect(Math.abs(layoutAfterHigh.wrap.height - layoutBeforeHigh.wrap.height)).toBeLessThanOrEqual(1);
    expect(Math.abs(layoutAfterHigh.wrap.left - layoutBeforeHigh.wrap.left)).toBeLessThanOrEqual(1);
    expect(Math.abs(layoutAfterHigh.wrap.top - layoutBeforeHigh.wrap.top)).toBeLessThanOrEqual(1);
    await page.unroute(highImagePattern, holdHighImage);
    await expect(page.locator('.topbar .brand')).toHaveCount(0);
    await expect(page.locator('#settings-button')).toHaveCount(0);
    await expect(page.locator('#logout')).toHaveCount(0);
    await expect(page.locator('#close-viewer')).toHaveAttribute('aria-label', '蔵書一覧へ');
    await expect(page.locator('#close-viewer')).toHaveAttribute('title', '蔵書一覧へ');
    await expect(page.locator('#open-books-btn')).toBeVisible();
    await expect(page.locator('#open-books-btn')).toHaveAttribute('aria-haspopup', 'menu');
    await expect(page.locator('#topbar-title')).toHaveText('E2E スキャン本');
    await expect(page.locator('body')).not.toHaveClass(/viewer-mode/);
    expect(await page.locator('#annot-toolbar').evaluate((el) => getComputedStyle(el).backgroundColor)).toBe('rgb(255, 253, 249)');
    expect(await page.locator('#viewer-side').evaluate((el) => getComputedStyle(el).backgroundColor)).toBe('rgb(255, 253, 249)');
    expect(await page.locator('#page-stage').evaluate((el) => getComputedStyle(el).backgroundColor)).toBe('rgb(207, 210, 213)');
    await expect(page.locator('.viewer-toolbar')).toHaveCount(0);
    await expect(page.locator('#export-btn')).toHaveCount(0);
    await expect(page.locator('.page-text')).toHaveCount(0);
    await expect(page.locator('.viewer-side [data-page="1"]')).toContainText('第1章 検索対象');
    await expect(page.locator('.viewer-side [data-page="2"]')).toContainText('第2章 次のページ');

    const urlMatch = page.url().match(/#\/doc\/([^/]+)\/(\d+)/);
    expect(urlMatch).toBeTruthy();
    const bookId = decodeURIComponent(urlMatch![1]);
    const currentPage = Number(urlMatch![2]);

    // Compact page navigation lives in the viewer body, not under the outline.
    await expect(page.locator('.viewer-main .viewer-pagebar')).toBeVisible();
    await expect(page.locator('.viewer-side #page-input')).toHaveCount(0);
    await expect(page.locator('.viewer-main #page-input')).toBeVisible();
    await expect(page.locator('#page-indicator')).toHaveText('1 / 2');
    await expect(page.locator('#prev-btn')).toBeDisabled();
    await expect(page.locator('#prev-btn')).toHaveAttribute('aria-label', '前のページ');
    await expect(page.locator('#next-btn')).toBeEnabled();
    await expect(page.locator('#next-btn')).toHaveAttribute('aria-label', '次のページ');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await expect(page.locator('#zoom-in-btn')).toHaveAttribute('aria-label', '拡大');
    await expect(page.locator('#zoom-out-btn')).toHaveAttribute('aria-label', '縮小');
    await expect(page.locator('#zoom-fit-btn')).toHaveAttribute('aria-label', 'フィットに戻す');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect.poll(async () => (await fitMetrics(page)).wrap.width).toBeGreaterThan(50);
    expectFitsViewport(await fitMetrics(page));

    await page.evaluate(() => {
      document.getElementById('annot-toolbar')!.dataset.shellMarker = 'kept';
      document.getElementById('viewer-side')!.dataset.shellMarker = 'kept';
      document.getElementById('page-stage')!.dataset.shellMarker = 'kept';
    });
    const unexpectedPageNavRequests: string[] = [];
    const trackPageNavRequest = (req: import('@playwright/test').Request) => {
      const u = req.url();
      if (/\/api\/v1\/books\/[^/]+$/.test(u) || /\/api\/v1\/books\/[^/]+\/outline$/.test(u) || /\/api\/v1\/books\/[^/]+\/pages\/2$/.test(u)) {
        unexpectedPageNavRequests.push(u);
      }
    };
    page.on('request', trackPageNavRequest);
    await page.click('#next-btn');
    await waitForPageImage(page, 2);
    await expect(page.locator('#page-indicator')).toHaveText('2 / 2');
    expect(unexpectedPageNavRequests).toEqual([]);
    await expect(page.locator('#annot-toolbar')).toHaveAttribute('data-shell-marker', 'kept');
    await expect(page.locator('#viewer-side')).toHaveAttribute('data-shell-marker', 'kept');
    await expect(page.locator('#page-stage')).toHaveAttribute('data-shell-marker', 'kept');
    page.off('request', trackPageNavRequest);
    await expect(page.locator('#next-btn')).toBeDisabled();
    await expect(page.locator('#prev-btn')).toBeEnabled();
    await page.click('#prev-btn');
    await waitForPageImage(page, 1);
    await expect(page.locator('#page-indicator')).toHaveText('1 / 2');
    await page.click('#next-btn');
    await waitForPageImage(page, 2);
    await page.locator('.viewer-side [data-page="1"]').click();
    await waitForPageImage(page, 1);

    // The outline sidebar stays within the viewport and only its list scrolls.
    const sidebarMetrics = await page.evaluate(() => {
      const side = document.getElementById('viewer-side')!;
      const scroll = document.getElementById('outline-scroll')!;
      const list = scroll.querySelector('.outline-list')!;
      const added: HTMLElement[] = [];
      for (let i = 0; i < 120; i++) {
        const li = document.createElement('li');
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.textContent = `長い目次 ${i}`;
        li.appendChild(btn);
        list.appendChild(li);
        added.push(li);
      }
      const sideRect = side.getBoundingClientRect();
      const result = {
        sideHeight: sideRect.height,
        sideTop: sideRect.top,
        sideBottom: sideRect.bottom,
        viewportHeight: window.innerHeight,
        overflowY: getComputedStyle(scroll).overflowY,
        flexDirection: getComputedStyle(side).flexDirection,
        scrollHeight: scroll.scrollHeight,
        clientHeight: scroll.clientHeight,
        pagebarTop: document.querySelector('.viewer-pagebar')!.getBoundingClientRect().top,
      };
      for (const li of added) li.remove();
      return result;
    });
    expect(sidebarMetrics.flexDirection).toBe('column');
    expect(sidebarMetrics.overflowY).toBe('auto');
    expect(sidebarMetrics.scrollHeight).toBeGreaterThan(sidebarMetrics.clientHeight);
    expect(sidebarMetrics.sideBottom).toBeLessThanOrEqual(sidebarMetrics.viewportHeight + 1);
    expect(sidebarMetrics.sideTop).toBeGreaterThanOrEqual(60);
    expect(sidebarMetrics.pagebarTop).toBeLessThan(sidebarMetrics.viewportHeight);

    // Collapsing/expanding the outline persists and the fitted page follows the stage size.
    await expect(page.locator('#outline-toggle')).toHaveAttribute('aria-expanded', 'true');
    const stageWidthBefore = await page.locator('#page-stage').evaluate((el) => el.getBoundingClientRect().width);
    await page.click('#outline-toggle');
    await expect(page.locator('#outline-toggle')).toHaveAttribute('aria-expanded', 'false');
    await expect(page.locator('#viewer-side')).toBeHidden();
    expect(await page.evaluate(() => localStorage.getItem('nekono-viewer-outline-collapsed'))).toBe('1');
    await expect.poll(async () => page.locator('#page-stage').evaluate((el) => el.getBoundingClientRect().width)).toBeGreaterThan(stageWidthBefore);
    await expect.poll(async () => (await fitMetrics(page)).wrap.width).toBeGreaterThan(50);
    expectFitsViewport(await fitMetrics(page));
    await page.reload();
    await waitForPageImage(page, 1);
    await expect(page.locator('#outline-toggle')).toHaveAttribute('aria-expanded', 'false');
    await expect(page.locator('#viewer-side')).toBeHidden();
    await page.click('#outline-toggle');
    await expect(page.locator('#outline-toggle')).toHaveAttribute('aria-expanded', 'true');
    await expect(page.locator('#viewer-side')).toBeVisible();
    expect(await page.evaluate(() => localStorage.getItem('nekono-viewer-outline-collapsed'))).toBe('0');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect.poll(async () => (await fitMetrics(page)).wrap.width).toBeGreaterThan(50);
    expectFitsViewport(await fitMetrics(page));

    // Fit view fills no scrollbars; zoom in/out and reset update only the page stage scale.
    const fit0 = await fitMetrics(page);
    const fitWidth = fit0.wrap.width;
    const fitHeight = fit0.wrap.height;
    await page.click('#zoom-in-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('125%');
    await expect.poll(async () => (await fitMetrics(page)).wrap.width).toBeGreaterThan(fitWidth * 1.2);
    const zoomed = await fitMetrics(page);
    expect(zoomed.wrap.height).toBeGreaterThan(fitHeight * 1.2);
    expect(zoomed.stageScrollHeight).toBeGreaterThan(zoomed.stageClientHeight);
    expect(zoomed.pagebar.top).toBeGreaterThanOrEqual(60);
    expect(zoomed.pagebar.bottom).toBeLessThanOrEqual(zoomed.viewportHeight + 1);
    expect(zoomed.docScrollHeight).toBeLessThanOrEqual(zoomed.viewportHeight + 1);
    await page.click('#zoom-fit-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await expect.poll(async () => Math.abs((await fitMetrics(page)).wrap.width - fitWidth)).toBeLessThanOrEqual(1);
    expectFitsViewport(await fitMetrics(page));
    await page.click('#zoom-out-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('80%');
    await expect.poll(async () => (await fitMetrics(page)).wrap.width).toBeLessThan(fitWidth * 0.85);
    await page.click('#zoom-fit-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await page.keyboard.press('=');
    await expect(page.locator('#zoom-indicator')).toHaveText('125%');
    await page.keyboard.press('0');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await expect.poll(async () => Math.abs((await fitMetrics(page)).wrap.width - fitWidth)).toBeLessThanOrEqual(1);
    await page.locator('#page-stage').hover();
    await page.keyboard.down('Control');
    await page.mouse.wheel(0, -120);
    await page.keyboard.up('Control');
    await expect.poll(async () => Number((await page.locator('#zoom-indicator').textContent())?.replace('%', '') || 0)).toBeGreaterThan(100);
    await page.click('#zoom-fit-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await expect(page.locator('#page-indicator')).toHaveText('1 / 2');
    await expect.poll(async () => Math.abs((await fitMetrics(page)).wrap.width - fitWidth)).toBeLessThanOrEqual(1);
    expectFitsViewport(await fitMetrics(page));

    // 4b) Annotation UI: icon toolbar, pen, marker, text, reload persistence, eraser, undo/redo.
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await page.evaluate(() => window.scrollTo(0, 0));
    const canvas = page.locator('#annot-drawing');
    const box = await canvas.boundingBox();
    expect(box).toBeTruthy();
    const b = box!;

    // Toolbar buttons are icons with accessible labels; colors/widths are compact slots.
    for (const [tool, label] of [['pen', 'ペン'], ['marker', 'マーカー'], ['text', 'テキスト'], ['eraser', '消しゴム'], ['hand', '手のひらモード']] as const) {
      const btn = page.locator(`[data-tool="${tool}"]`);
      await expect(btn).toHaveAttribute('aria-label', label);
      await expect(btn).toHaveAttribute('title', label);
      await expect(btn.locator('svg')).toHaveCount(1);
      await expect(btn).toHaveText('');
    }
    await expect(page.locator('#annot-undo')).toHaveAttribute('aria-label', '取り消し');
    await expect(page.locator('#annot-undo')).toHaveAttribute('title', '取り消し');
    await expect(page.locator('#annot-undo svg')).toHaveCount(1);
    await expect(page.locator('#annot-redo')).toHaveAttribute('aria-label', 'やり直し');
    await expect(page.locator('#annot-redo')).toHaveAttribute('title', 'やり直し');
    await expect(page.locator('#annot-redo svg')).toHaveCount(1);
    await expect(page.locator('#annot-text-size-control')).toBeHidden();
    await expect(page.locator('#annot-count')).toHaveCSS('position', 'absolute');
    await expect(page.locator('#annot-status')).toHaveAttribute('role', 'status');
    await expect(page.locator('#annot-status')).toHaveAttribute('aria-live', 'polite');
    expect(await page.locator('#annot-count').evaluate((el) => el.getBoundingClientRect().width)).toBeLessThanOrEqual(1);
    expect(await page.locator('#annot-status').evaluate((el) => el.getBoundingClientRect().width)).toBeLessThanOrEqual(1);
    await expect(page.locator('#annot-sync-dot')).toBeHidden();
    await expect(page.locator('#annot-toolbar')).not.toContainText('色');
    await expect(page.locator('#annot-toolbar')).not.toContainText('太さ');

    await page.click('[data-tool="pen"]');
    await expect(page.locator('[data-tool="pen"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(3);
    await expect(page.locator('#annot-palette [data-color-slot="0"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot]')).toHaveCount(3);
    await expect(page.locator('#annot-width-presets [data-width-slot="1"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="0"]')).toHaveAttribute('data-width-value', '2');
    await expect(page.locator('#annot-width-presets [data-width-slot="1"]')).toHaveAttribute('data-width-value', '4');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '8');
    await page.click('#annot-palette [data-color-slot="1"]');
    await expect(page.locator('#annot-palette [data-color-slot="1"]')).toHaveAttribute('aria-pressed', 'true');

    // Right-click on a width slot opens its slider popover and saves on close.
    await page.locator('#annot-width-presets [data-width-slot="2"]').click({ button: 'right' });
    const slotPopover = page.locator('#annot-slot-popover');
    await expect(slotPopover).toBeVisible();
    await expect(slotPopover.locator('#slot-width-range')).toBeVisible();
    await slotPopover.locator('#slot-width-range').evaluate((el: HTMLInputElement) => {
      el.value = '10';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await expect(slotPopover.locator('#slot-width-value')).toHaveText('10');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '10');
    await page.keyboard.press('Escape');
    await expect(slotPopover).toBeHidden();
    expect(await page.evaluate(() => JSON.parse(localStorage.getItem('nekono-annotation-settings') || '{}').widths?.pen?.[2])).toBe(10);

    // Long-press on a color slot opens its color input; short click selects.
    const colorSlot2 = page.locator('#annot-palette [data-color-slot="2"]');
    const colorSlot2Box = await colorSlot2.boundingBox();
    expect(colorSlot2Box).toBeTruthy();
    const cs = colorSlot2Box!;
    await page.mouse.move(cs.x + cs.width / 2, cs.y + cs.height / 2);
    await page.mouse.down();
    await page.waitForTimeout(550);
    await page.mouse.up();
    await expect(slotPopover).toBeVisible();
    await expect(slotPopover.locator('#slot-color-input')).toBeVisible();
    await slotPopover.locator('#slot-color-input').evaluate((el: HTMLInputElement) => {
      el.value = '#7a4b2a';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await expect(colorSlot2).toHaveAttribute('data-color', '#7a4b2a');
    expect(await page.locator('#annot-palette [data-color-slot="1"]').getAttribute('aria-pressed')).toBe('true');
    await page.keyboard.press('Escape');
    await expect(slotPopover).toBeHidden();
    expect(await page.evaluate(() => JSON.parse(localStorage.getItem('nekono-annotation-settings') || '{}').colors?.pen?.[2])).toBe('#7a4b2a');

    // Right-click is prevented and opens the slot editor; outside click closes it.
    const contextPrevented = await page.locator('#annot-palette [data-color-slot="2"]').evaluate((el) => {
      const ev = new MouseEvent('contextmenu', { bubbles: true, cancelable: true });
      el.dispatchEvent(ev);
      return ev.defaultPrevented;
    });
    expect(contextPrevented).toBe(true);
    await expect(slotPopover).toBeVisible();
    await page.locator('#topbar-title').click();
    await expect(slotPopover).toBeHidden();
    await page.keyboard.press('Escape');
    await expect(page.locator('#open-books-menu')).toBeHidden();

    // Brush cursor overlay follows the pointer and uses the effective stroke width.
    await page.click('#annot-width-presets [data-width-slot="0"]');
    await page.mouse.move(b.x + b.width * 0.4, b.y + b.height * 0.3);
    const brushCursor = page.locator('#brush-cursor');
    await expect(brushCursor).toBeVisible();
    await expect(brushCursor).toHaveCSS('pointer-events', 'none');
    await expect(brushCursor).toHaveCSS('border-top-style', 'dashed');
    await expect(page.locator('#annot-drawing')).toHaveCSS('cursor', 'none');
    await expect(brushCursor).toHaveCSS('color', 'rgb(31, 78, 140)');
    const smallCursorWidth = await brushCursor.evaluate((el) => el.getBoundingClientRect().width);
    await page.click('#annot-width-presets [data-width-slot="2"]');
    await page.mouse.move(b.x + b.width * 0.42, b.y + b.height * 0.3);
    await expect(brushCursor).toBeVisible();
    const largeCursorWidth = await brushCursor.evaluate((el) => el.getBoundingClientRect().width);
    expect(largeCursorWidth).toBeGreaterThan(smallCursorWidth * 3);
    await page.click('#annot-width-presets [data-width-slot="1"]');
    await page.mouse.move(4, 4);
    await expect(brushCursor).toBeHidden();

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
    await expect(page.locator('[data-tool="marker"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(5);
    await expect(page.locator('#annot-palette [data-color-slot="0"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette [data-color-slot="0"]')).toHaveAttribute('data-color', '#ffe45c');
    await expect(page.locator('#annot-palette [data-color-slot="1"]')).toHaveAttribute('data-color', '#8ddb8d');
    await expect(page.locator('#annot-palette [data-color-slot="2"]')).toHaveAttribute('data-color', '#79d7e3');
    await expect(page.locator('#annot-palette [data-color-slot="3"]')).toHaveAttribute('data-color', '#ffb05c');
    await expect(page.locator('#annot-palette [data-color-slot="4"]')).toHaveAttribute('data-color', '#e78bc4');
    await expect(page.locator('#annot-width-presets [data-width-slot="1"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="0"]')).toHaveAttribute('data-width-value', '3.5');
    await expect(page.locator('#annot-width-presets [data-width-slot="1"]')).toHaveAttribute('data-width-value', '9');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '14');
    await expect(page.locator('#annot-text-size-control')).toBeHidden();
    // Per-tool color and width memory: select magenta + thick, then check pen still has blue + medium.
    await page.click('#annot-palette [data-color-slot="4"]');
    await page.click('#annot-width-presets [data-width-slot="2"]');
    await page.click('[data-tool="pen"]');
    await expect(page.locator('#annot-palette [data-color-slot]')).toHaveCount(3);
    await expect(page.locator('#annot-palette [data-color-slot="1"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="1"]')).toHaveAttribute('aria-pressed', 'true');
    await page.click('[data-tool="marker"]');
    await expect(page.locator('#annot-palette [data-color-slot="4"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('aria-pressed', 'true');
    await page.click('#annot-width-presets [data-width-slot="1"]');
    await page.mouse.move(b.x + b.width * 0.3, b.y + b.height * 0.16);
    await expect(brushCursor).toBeVisible();
    await expect(brushCursor).toHaveCSS('color', 'rgb(231, 139, 196)');
    opsPromise = waitOpsResponse(page);
    await page.mouse.move(b.x + b.width * 0.25, b.y + b.height * 0.14);
    await page.mouse.down();
    await page.mouse.move(b.x + b.width * 0.5, b.y + b.height * 0.15, { steps: 5 });
    await page.mouse.up();
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '2');

    // Markers are single-path, multiply-blended, and remain translucent (alpha 0.5).
    expect(await page.locator('#annot-committed').evaluate((el) => getComputedStyle(el).mixBlendMode)).toBe('multiply');
    const markerSample = await page.locator('#annot-committed').evaluate((canvasEl: HTMLCanvasElement) => {
      const ctx = canvasEl.getContext('2d');
      if (!ctx) return { painted: 0, maxAlpha: 0 };
      const x0 = Math.floor(canvasEl.width * 0.39);
      const x1 = Math.ceil(canvasEl.width * 0.49);
      const y0 = Math.floor(canvasEl.height * 0.135);
      const y1 = Math.ceil(canvasEl.height * 0.16);
      const data = ctx.getImageData(x0, y0, Math.max(1, x1 - x0), Math.max(1, y1 - y0)).data;
      let painted = 0;
      let maxAlpha = 0;
      for (let i = 3; i < data.length; i += 4) {
        if (data[i] > 0) painted++;
        if (data[i] > maxAlpha) maxAlpha = data[i];
      }
      return { painted, maxAlpha };
    });
    expect(markerSample.painted).toBeGreaterThan(100);
    expect(markerSample.maxAlpha).toBeGreaterThan(100);
    expect(markerSample.maxAlpha).toBeLessThanOrEqual(140);

    const snapshotResp = await page.request.get(`${BASE_URL}/api/v1/books/${bookId}/pages/${currentPage}`);
    expect(snapshotResp.status()).toBe(200);
    const snapshot = await snapshotResp.json();
    const penEl = snapshot.elements.find((el: any) => el.type === 'stroke' && el.tool === 'pen');
    const markerEl = snapshot.elements.find((el: any) => el.type === 'stroke' && el.tool === 'marker');
    expect(penEl).toBeTruthy();
    expect(penEl.color[3]).toBe(1);
    expect(penEl.color[0]).toBeCloseTo(0x1f / 255, 2);
    expect(penEl.color[1]).toBeCloseTo(0x4e / 255, 2);
    expect(penEl.color[2]).toBeCloseTo(0x8c / 255, 2);
    expect(markerEl).toBeTruthy();
    expect(markerEl.color[3]).toBeCloseTo(0.5, 3);
    expect(markerEl.color[0]).toBeCloseTo(0xe7 / 255, 2);
    expect(markerEl.color[1]).toBeCloseTo(0x8b / 255, 2);
    expect(markerEl.color[2]).toBeCloseTo(0xc4 / 255, 2);

    await page.click('[data-tool="text"]');
    await expect(page.locator('#annot-text-size-control')).toBeVisible();
    await expect(page.locator('#annot-drawing')).toHaveCSS('cursor', 'text');
    await expect(page.locator('#annot-font-family')).toHaveValue('serif');
    await expect(page.locator('#annot-font-family option')).toHaveText(['Noto Sans', 'Noto Serif', 'M PLUS Rounded 1c']);
    await page.fill('#annot-font-size', '18');
    await page.selectOption('#annot-font-align', 'center');
    await page.locator('#annot-text-toolbar-color').evaluate((el: HTMLInputElement) => {
      el.value = '#a33a2c';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await page.mouse.click(b.x + b.width * 0.5, b.y + b.height * 0.22);
    const inlineEditor = page.locator('#text-inline-editor');
    await expect(inlineEditor).toBeVisible();
    await expect(inlineEditor).toBeFocused();
    expect(await inlineEditor.evaluate((el) => getComputedStyle(el).fontFamily)).toContain('Noto Serif JP');
    await page.fill('#text-inline-editor', 'E2E 注釈テキスト');
    opsPromise = waitOpsResponse(page);
    await page.keyboard.press('Escape');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(inlineEditor).toBeHidden();
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
    expect(await paintedPixels(page)).toBeGreaterThan(100);

    // Selected text shows frame and edit/delete buttons; drag moves it.
    const selectionBox = page.locator('#text-selection-box');
    await expect(selectionBox).toBeVisible();
    await expect(page.locator('#text-edit-btn')).toHaveAttribute('aria-label', 'テキストを編集');
    await expect(page.locator('#text-delete-btn')).toHaveAttribute('aria-label', 'テキストを削除');
    const box1 = await selectionBox.boundingBox();
    expect(box1).toBeTruthy();
    const sb1 = box1!;
    opsPromise = waitOpsResponse(page);
    await page.mouse.move(sb1.x + sb1.width / 2, sb1.y + sb1.height / 2);
    await page.mouse.down();
    await page.mouse.move(sb1.x + sb1.width / 2 - 30, sb1.y + sb1.height / 2 + 24, { steps: 5 });
    await page.mouse.up();
    await opsPromise;
    await waitAnnotationSaved(page);
    const box2 = await selectionBox.boundingBox();
    expect(box2).toBeTruthy();
    expect(box2!.x).toBeLessThan(sb1.x - 5);
    expect(box2!.y).toBeGreaterThan(sb1.y + 5);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');

    // Clicking the selected text again opens inline editing; change font and text, save outside click.
    await page.mouse.click(box2!.x + box2!.width / 2, box2!.y + box2!.height / 2);
    await expect(inlineEditor).toBeVisible();
    await expect(inlineEditor).toHaveValue('E2E 注釈テキスト');
    await page.selectOption('#annot-font-family', 'rounded');
    await expect.poll(() => inlineEditor.evaluate((el) => getComputedStyle(el).fontFamily)).toContain('M PLUS Rounded 1c');
    await page.fill('#text-inline-editor', 'E2E 注釈テキスト 編集');
    opsPromise = waitOpsResponse(page);
    await page.click('.viewer-side-head h2');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(inlineEditor).toBeHidden();
    await expect(selectionBox).toBeVisible();

    // The edit button opens inline editing too, and the delete button removes with undo.
    await page.click('#text-edit-btn');
    await expect(inlineEditor).toBeVisible();
    await page.click('.viewer-side-head h2');
    await expect(inlineEditor).toBeHidden();
    opsPromise = waitOpsResponse(page);
    await page.click('#text-delete-btn');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '2');
    opsPromise = waitOpsResponse(page);
    await page.click('#annot-undo');
    await opsPromise;
    await waitAnnotationSaved(page);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');

    const textResp = await page.request.get(`${BASE_URL}/api/v1/books/${bookId}/pages/${currentPage}`);
    expect(textResp.status()).toBe(200);
    const textSnapshot = await textResp.json();
    const textEl = textSnapshot.elements.find((el: any) => el.type === 'text');
    expect(textEl).toBeTruthy();
    expect(textEl.text).toBe('E2E 注釈テキスト 編集');
    expect(textEl.font).toBe('rounded');
    expect(textEl.font_size).toBe(18);
    expect(textEl.align).toBe('center');
    expect(textEl.color[0]).toBeCloseTo(0xa3 / 255, 2);
    expect(textEl.color[3]).toBe(1);
    expect(textEl.frame[0]).toBeGreaterThan(0);
    expect(textEl.frame[1]).toBeGreaterThan(0);

    // Reload and confirm annotations are restored from the page snapshot.
    await page.reload();
    await waitForPageImage(page, 1);
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.waitForFunction(() => document.getElementById('annot-count')?.getAttribute('data-count') === '3');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    expect(await paintedPixels(page)).toBeGreaterThan(100);
    await expect(page.locator('[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-palette-group')).toBeHidden();
    await page.click('[data-tool="pen"]');
    await expect(page.locator('#annot-palette [data-color-slot="1"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '10');

    const boxAfterReload = await page.locator('#annot-drawing').boundingBox();
    expect(boxAfterReload).toBeTruthy();
    const b2 = boxAfterReload!;

    // An operation from another device is merged through GET /changes?since=<cursor>.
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
    await expect(page.locator('#annot-text-size-control')).toBeHidden();
    await expect(page.locator('[data-tool="eraser"]')).toHaveAttribute('aria-pressed', 'true');
    await page.mouse.move(b2.x + b2.width * 0.3, b2.y + b2.height * 0.2);
    await expect(page.locator('#brush-cursor')).toHaveClass(/eraser/);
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
    await page.waitForFunction(() => document.getElementById('annot-count')?.getAttribute('data-count') === '3');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    expect(await paintedPixels(page)).toBeGreaterThan(100);
    expectFitsViewport(await fitMetrics(page));

    // Zooming rescales the page and canvases without shifting annotation positions.
    const centerBeforeZoom = await paintedCenter(page);
    await page.click('#zoom-in-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('125%');
    await expect.poll(async () => (await paintedCenter(page)).width).toBeGreaterThan(centerBeforeZoom.width * 1.2);
    const centerAfterZoom = await paintedCenter(page);
    expect(centerAfterZoom.width).toBeGreaterThan(centerBeforeZoom.width * 1.2);
    expect(centerAfterZoom.height).toBeGreaterThan(centerBeforeZoom.height * 1.2);
    expect(Math.abs(centerAfterZoom.x - centerBeforeZoom.x)).toBeLessThan(0.02);
    expect(Math.abs(centerAfterZoom.y - centerBeforeZoom.y)).toBeLessThan(0.02);
    await page.click('#zoom-fit-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');
    await expect.poll(async () => Math.abs((await paintedCenter(page)).width - centerBeforeZoom.width)).toBeLessThanOrEqual(1);
    const centerAfterReset = await paintedCenter(page);
    expect(Math.abs(centerAfterReset.x - centerBeforeZoom.x)).toBeLessThan(0.02);
    expect(Math.abs(centerAfterReset.y - centerBeforeZoom.y)).toBeLessThan(0.02);

    // Legacy marker width defaults migrate, while custom pen widths are preserved.
    await page.evaluate(() => {
      const key = 'nekono-annotation-settings';
      const s = JSON.parse(localStorage.getItem(key) || '{}');
      s.widths = { ...(s.widths || {}), pen: [2, 4, 10], marker: [12, 24, 36] };
      s.widthSlots = { ...(s.widthSlots || {}), pen: 1, marker: 1 };
      localStorage.setItem(key, JSON.stringify(s));
    });
    await page.reload();
    await waitForPageImage(page, 1);
    await page.waitForFunction(() => document.getElementById('annot-count')?.getAttribute('data-count') === '3');
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await page.click('[data-tool="marker"]');
    await expect(page.locator('#annot-width-presets [data-width-slot="0"]')).toHaveAttribute('data-width-value', '3.5');
    await expect(page.locator('#annot-width-presets [data-width-slot="1"]')).toHaveAttribute('data-width-value', '9');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '14');
    expect(await page.evaluate(() => JSON.parse(localStorage.getItem('nekono-annotation-settings') || '{}').widths)).toEqual({ pen: [2, 4, 10], marker: [3.5, 9, 14] });
    await page.click('[data-tool="pen"]');
    await expect(page.locator('#annot-width-presets [data-width-slot="2"]')).toHaveAttribute('data-width-value', '10');

    // 5b) Hand/palm mode pans the zoomed page stage without creating annotation elements.
    await page.click('#zoom-in-btn');
    await page.click('#zoom-in-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('156%');
    await expect.poll(async () => (await fitMetrics(page)).stageScrollHeight).toBeGreaterThan((await fitMetrics(page)).stageClientHeight);
    await page.click('[data-tool="hand"]');
    await expect(page.locator('[data-tool="hand"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('#annot-drawing')).toHaveCSS('cursor', 'grab');
    await expect(page.locator('#brush-cursor')).toBeHidden();
    const stageBox = await page.locator('#page-stage').boundingBox();
    expect(stageBox).toBeTruthy();
    const stb = stageBox!;
    const scrollTopBefore = await page.locator('#page-stage').evaluate((el) => el.scrollTop);
    const handStartX = stb.x + stb.width / 2;
    const handStartY = stb.y + stb.height / 2;
    await page.mouse.move(handStartX, handStartY);
    await page.mouse.down();
    await page.mouse.move(handStartX, handStartY - 160, { steps: 6 });
    await page.mouse.up();
    await expect.poll(() => page.locator('#page-stage').evaluate((el) => el.scrollTop)).toBeGreaterThan(scrollTopBefore);
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');
    await page.click('#zoom-fit-btn');
    await expect(page.locator('#zoom-indicator')).toHaveText('100%');

    // 6) Open-books dropdown: switch between two books and close items from the list.
    await page.click('#close-viewer');
    await page.waitForURL(/#\/$/);
    await expect(page.locator('#book-grid')).toBeVisible();
    const pdfCardOpen = page.locator('.book-card').filter({ hasText: 'E2E PDF 本' });
    // Regression: high-res resolving before low-res must win and not be overwritten later.
    // Clear the local low-res cache so page 1 must go through the delayed network path.
    await page.evaluate(async () => {
      await caches.delete('nekono-lowres-pages-v1');
      localStorage.removeItem('nekono-lowres-cache-meta-v1');
    });
    await page.reload();
    await expect(page.locator('#book-grid')).toBeVisible();
    let releaseSlowLow!: () => void;
    const slowLowGate = new Promise<void>((resolve) => { releaseSlowLow = resolve; });
    let slowLowRequests = 0;
    const slowLowPattern = /\/api\/v1\/books\/[^/]+\/pages\/2\/image\?w=450$/;
    const holdSlowLow = async (route: Route) => {
      slowLowRequests++;
      await slowLowGate;
      await route.continue();
    };
    await page.route(slowLowPattern, holdSlowLow);
    await pdfCardOpen.locator('.book-card-link').click();
    await expect(page.locator('#topbar-title')).toHaveText('E2E PDF 本');
    await waitForPageImage(page, 1);
    await page.click('#next-btn');
    await waitForPageImage(page, 2);
    await expect.poll(() => slowLowRequests).toBeGreaterThan(0);
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high');
    await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/2\/image\?w=1600$/);
    await expect(page.locator('#page-image')).toHaveAttribute('src', /^blob:/);
    releaseSlowLow();
    await page.waitForTimeout(350);
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high');
    await expect(page.locator('#page-image')).toHaveAttribute('data-high-src', /\/pages\/2\/image\?w=1600$/);
    await expect(page.locator('#page-image')).toHaveAttribute('src', /^blob:/);
    await page.unroute(slowLowPattern, holdSlowLow);
    await page.click('#open-books-btn');
    await expect(page.locator('#open-books-menu')).toBeVisible();
    await expect(page.locator('#open-books-menu .open-book-item')).toHaveCount(2);
    await expect(page.locator('#open-books-menu .open-book-item.active')).toContainText('E2E PDF 本');
    await expect(page.locator('#open-books-menu .open-book-item').first()).toContainText('E2E PDF 本');
    expect(await page.evaluate(() => JSON.parse(localStorage.getItem('nekono-open-books') || '[]').map((b: any) => b.title))).toEqual(['E2E PDF 本', 'E2E スキャン本']);
    await page.keyboard.press('Escape');
    await expect(page.locator('#open-books-menu')).toBeHidden();

    await page.locator('#open-books-btn').focus();
    await page.keyboard.press('Enter');
    await expect(page.locator('#open-books-menu')).toBeVisible();
    await page.locator('#open-books-menu .open-book-link').filter({ hasText: 'E2E スキャン本' }).click();
    await page.waitForURL(new RegExp(`#/doc/${bookId}/1$`));
    await waitForPageImage(page, 1);
    await expect(page.locator('#topbar-title')).toHaveText('E2E スキャン本');
    await expect(page.locator('#annot-count')).toHaveAttribute('data-count', '3');

    await page.click('#open-books-btn');
    await expect(page.locator('#open-books-menu .open-book-item.active')).toContainText('E2E スキャン本');
    await page.locator('#open-books-menu .open-book-item.active .open-book-close').click();
    await expect(page.locator('#topbar-title')).toHaveText('E2E PDF 本');
    await waitForPageImage(page, 1);
    await page.click('#open-books-btn');
    await expect(page.locator('#open-books-menu .open-book-item')).toHaveCount(1);
    await expect(page.locator('#open-books-menu .open-book-item.active')).toContainText('E2E PDF 本');
    await page.locator('#open-books-menu .open-book-item.active .open-book-close').click();
    await page.waitForURL(/#\/$/);
    await expect(page.locator('#book-grid')).toBeVisible();
    expect(await page.evaluate(() => JSON.parse(localStorage.getItem('nekono-open-books') || '[]'))).toEqual([]);

    // 7) Back to the library and use the card context menu to edit metadata.
    await page.goto('/');
    await expect(page.locator('#book-grid')).toBeVisible();
    await expect(page.locator('body')).not.toHaveClass(/viewer-mode/);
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
    await expect(page.locator('.modal')).toContainText('注釈を含めて書き出します');
    const contextDownload = await contextDownloadPromise;
    expect(contextDownload.suggestedFilename()).toMatch(/\.pdf$/);
    const contextPath = await contextDownload.path();
    expect(contextPath).toBeTruthy();
    const contextBytes = await fs.readFile(contextPath as string);
    expect(contextBytes.subarray(0, 5).toString()).toBe('%PDF-');
    await expect(page.locator('#export-status')).toContainText('完了');
    await page.click('#export-close');
    await expect(page.locator('#export-close')).toHaveCount(0);

    // Export the scan book that has pen/marker/text annotations. The embedded
    // font stream (/Length1) and PDF header prove the annotated export path ran.
    const annotatedRow = page.locator('.book-row').filter({ hasText: 'E2E スキャン本' });
    await expect(annotatedRow).toBeVisible();
    await annotatedRow.click({ button: 'right' });
    const annotatedDownloadPromise = page.waitForEvent('download', { timeout: 60_000 });
    await page.locator('#book-context-menu [data-action="export"]').click();
    await expect(page.locator('#export-status')).toBeVisible();
    const annotatedDownload = await annotatedDownloadPromise;
    expect(annotatedDownload.suggestedFilename()).toMatch(/\.pdf$/);
    const annotatedPath = await annotatedDownload.path();
    expect(annotatedPath).toBeTruthy();
    const annotatedBytes = await fs.readFile(annotatedPath as string);
    expect(annotatedBytes.subarray(0, 5).toString()).toBe('%PDF-');
    expect(annotatedBytes.includes(Buffer.from('/Length1'))).toBe(true);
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
    pdfBookDeleted = true;

    // 9) Settings passkey deletion after all passkey-login assertions are done.
    await page.click('#settings-button');
    await expect(page.locator('#settings-panel-general')).toBeVisible();
    await page.locator('#settings-tab-passkeys').click();
    await expect(page.locator('#settings-username')).toHaveText(USERNAME);
    const keyItem = page.locator('.passkey-item').filter({ hasText: 'E2E Key' });
    await expect(keyItem).toBeVisible();
    await keyItem.locator('[data-delete-passkey]').click();
    await expect(page.locator('.confirm-modal')).toBeVisible();
    await page.click('#confirm-ok');
    await expect(page.locator('.passkey-item')).toHaveCount(0);
    await expect(page.locator('#passkey-list')).not.toContainText('E2E Key');
    await expect(page.locator('#passkey-status')).toContainText('削除しました');
    passkeyCleared = true;

    // 10) Viewer topbar has only close + title; logout tears down annotation polling and listeners.
    await page.click('#settings-back');
    await expect(page.locator('.book-card')).toHaveCount(1);
    const scanCard = page.locator('.book-card').filter({ hasText: 'E2E スキャン本' });
    const scanCardBookId = await scanCard.getAttribute('data-book-id');
    expect(scanCardBookId).toBe(scanBookId);
    await scanCard.locator('.book-card-link').click();
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await waitForPageImage(page, 1);
    await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
    await expect(page.locator('.topbar .brand')).toHaveCount(0);
    await expect(page.locator('#settings-button')).toHaveCount(0);
    await expect(page.locator('#logout')).toHaveCount(0);
    await expect(page.locator('#topbar-title')).toHaveText('E2E スキャン本');
    await expect(page.locator('#close-viewer')).toHaveAttribute('aria-label', '蔵書一覧へ');
    await expect(page.locator('#close-viewer')).toHaveAttribute('title', '蔵書一覧へ');
    await expect(page.locator('#open-books-btn')).toBeVisible();
    await expect(page.locator('#open-books-btn')).toHaveAttribute('aria-haspopup', 'menu');
    const bookRequests: string[] = [];
    let trackRequests = false;
    page.on('request', (req) => {
      if (trackRequests && req.url().includes('/api/v1/books/')) bookRequests.push(req.url());
    });
    await page.click('#close-viewer');
    await page.waitForURL(/#\/$/);
    await expect(page.locator('.book-card')).toHaveCount(1);
    await expect(page.locator('#logout')).toBeVisible();
    expect(scanBookId).toBeTruthy();
    const deleteScanBook = await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(scanBookId!)}`);
    expect(deleteScanBook.status()).toBe(204);
    scanBookDeleted = true;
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
