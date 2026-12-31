import { test, expect, Page } from '@playwright/test';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block' });

function buildPdf(pageTexts: string[]): Buffer {
  const objects: Array<{ num: number; body: string; stream?: string }> = [];
  const n = pageTexts.length;
  const fontNum = 3 + 2 * n;
  const kids = pageTexts.map((_, i) => `${3 + 2 * i} 0 R`).join(' ');
  objects.push({ num: 1, body: '<< /Type /Catalog /Pages 2 0 R >>' });
  objects.push({ num: 2, body: `<< /Type /Pages /Kids [${kids}] /Count ${n} >>` });
  pageTexts.forEach((text, i) => {
    const pageNum = 3 + 2 * i;
    const contentNum = 4 + 2 * i;
    objects.push({
      num: pageNum,
      body: `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents ${contentNum} 0 R /Resources << /Font << /F1 ${fontNum} 0 R >> >> >>`,
    });
    objects.push({
      num: contentNum,
      body: '',
      stream: `BT /F1 24 Tf 72 700 Td (${text}) Tj ET\n`,
    });
  });
  objects.push({ num: fontNum, body: '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>' });
  objects.sort((a, b) => a.num - b.num);

  const chunks: string[] = ['%PDF-1.4\n'];
  let offset = chunks[0].length;
  const offsets = new Map<number, number>();
  for (const obj of objects) {
    offsets.set(obj.num, offset);
    let part = `${obj.num} 0 obj\n`;
    if (obj.stream !== undefined) {
      part += `<< /Length ${obj.stream.length} >>\nstream\n${obj.stream}endstream`;
    } else {
      part += obj.body;
    }
    part += '\nendobj\n';
    chunks.push(part);
    offset += part.length;
  }
  const xref = offset;
  chunks.push(`xref\n0 ${fontNum + 1}\n0000000000 65535 f \n`);
  for (let num = 1; num <= fontNum; num++) {
    chunks.push(`${String(offsets.get(num) || 0).padStart(10, '0')} 00000 n \n`);
  }
  chunks.push(`trailer\n<< /Size ${fontNum + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`);
  return Buffer.from(chunks.join(''), 'latin1');
}

async function login(page: Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

async function uploadFile(page: Page, filePath: string, title: string, tag: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(filePath);
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Permalink E2E');
  await page.fill('#up-tags', tag);
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
}

async function waitViewerReady(page: Page, pageNumber: number, total: number) {
  await expect(page.locator('#page-input')).toHaveValue(String(pageNumber));
  await expect(page.locator('#page-indicator')).toHaveText(`${pageNumber} / ${total}`);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/, { timeout: 15_000 });
  await page.waitForFunction(() => document.getElementById('annot-drawing')?.getAttribute('data-ready') === '1');
}

async function deleteBook(page: Page, bookId: string) {
  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
}

test('page permalinks use 1-based URLs, normalize invalid values, and preserve history/query', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const tempPdf = path.join(os.tmpdir(), `nekono-permalink-${Date.now()}.pdf`);
  fs.writeFileSync(tempPdf, buildPdf(Array.from({ length: 33 }, (_, i) => `Permalink page ${i + 1}`)));
  let bookId = '';
  try {
    await uploadFile(page, tempPdf, 'Permalink 33 Book', 'permalink-33');
    await page.click('#up-open');
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await waitViewerReady(page, 1, 33);
    bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)\//)![1]);

    // Card link is 1-based.
    await page.click('#close-viewer');
    const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
    await expect(card).toBeVisible();
    expect(await card.locator('.book-card-link').getAttribute('href')).toBe(`#/doc/${bookId}/1`);

    // `/33` opens page 33 and reload keeps it.
    await page.goto(`${BASE_URL}/#/doc/${bookId}/33`);
    await waitViewerReady(page, 33, 33);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/33`);
    await page.reload();
    await waitViewerReady(page, 33, 33);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/33`);

    // Omitted/invalid/zero page numbers normalize to page 1; over-range clamps to the last page.
    for (const suffix of ['', '/0', '/-1', '/abc', '/NaN']) {
      await page.goto(`${BASE_URL}/#/doc/${bookId}${suffix}`);
      await waitViewerReady(page, 1, 33);
      expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/1`);
    }
    await page.goto(`${BASE_URL}/#/doc/${bookId}/abc?q=x`);
    await waitViewerReady(page, 1, 33);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/1?q=x`);

    await page.goto(`${BASE_URL}/#/doc/${bookId}/999?q=keep`);
    await waitViewerReady(page, 33, 33);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/33?q=keep`);

    // Number overflow to +Infinity must still clamp to the last page and preserve the query.
    await page.goto(`${BASE_URL}/#/doc/${bookId}/${'9'.repeat(30)}?q=big`);
    await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/33?q=big`);
    await waitViewerReady(page, 33, 33);
    await page.goto(`${BASE_URL}/#/doc/${bookId}/${'9'.repeat(400)}?q=huge`);
    await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/33?q=huge`);
    await waitViewerReady(page, 33, 33);

    // Page turns update the URL with replaceState and keep query/history length.
    await page.goto(`${BASE_URL}/#/doc/${bookId}/1?q=keep`);
    await waitViewerReady(page, 1, 33);
    const historyBefore = await page.evaluate(() => history.length);
    await page.click('#next-btn');
    await waitViewerReady(page, 2, 33);
    await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/2?q=keep`);
    await page.click('#next-btn');
    await waitViewerReady(page, 3, 33);
    await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/3?q=keep`);
    expect(await page.evaluate(() => history.length)).toBe(historyBefore);

    // Open-books menu link is 1-based and returns to page 1.
    await page.click('#open-books-btn');
    const openBookLink = page.locator('#open-books-menu .open-book-item.active .open-book-link');
    await expect(openBookLink).toHaveAttribute('href', `#/doc/${bookId}/1`);
    await openBookLink.click();
    await waitViewerReady(page, 1, 33);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/1`);
  } finally {
    fs.rmSync(tempPdf, { force: true });
    if (bookId) await deleteBook(page, bookId);
  }
});

test('search results, outline links, and back navigation use 1-based pages', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  let bookId = '';
  try {
    await uploadFile(page, path.join(FIXTURES, 'scan-book.zip'), 'Permalink Search Book', 'permalink-search');
    await page.click('#up-open');
    await page.waitForURL(/#\/doc\/.+\/1$/);
    await waitViewerReady(page, 1, 2);
    bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)\//)![1]);

    // Outline buttons carry 1-based page numbers and navigate correctly.
    await expect(page.locator('.viewer-side [data-page="1"]')).toContainText('第1章 検索対象');
    await expect(page.locator('.viewer-side [data-page="2"]')).toContainText('第2章 次のページ');
    await page.locator('.viewer-side [data-page="2"]').click();
    await waitViewerReady(page, 2, 2);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/2`);

    await page.click('#close-viewer');
    await expect(page.locator('#upload-button')).toBeVisible();

    // Search API result page and viewer_url agree, both 1-based.
    const apiResp = await page.request.get(`${BASE_URL}/api/v1/search?q=e2e-searchterm`);
    expect(apiResp.status()).toBe(200);
    const apiBody = await apiResp.json();
    expect(apiBody.hits.length).toBeGreaterThan(0);
    const hit = apiBody.hits[0];
    expect(hit.page).toBe(1);
    expect(hit.viewer_url).toBe(`#/doc/${hit.book_id}/1`);
    expect(Number(String(hit.viewer_url).split('/').pop())).toBe(hit.page);

    // Search result link is 1-based; opening it and turning the page keeps history clean for Back.
    await page.fill('#search-input', 'e2e-searchterm');
    await page.click('#search-button');
    const searchHit = page.locator('.search-hit').first();
    await expect(searchHit).toBeVisible();
    expect(await searchHit.getAttribute('href')).toBe(`#/doc/${bookId}/1`);
    await searchHit.click();
    await waitViewerReady(page, 1, 2);
    expect(new URL(page.url()).hash).toBe(`#/doc/${bookId}/1`);

    const historyBefore = await page.evaluate(() => history.length);
    await page.click('#next-btn');
    await waitViewerReady(page, 2, 2);
    await expect.poll(() => new URL(page.url()).hash).toBe(`#/doc/${bookId}/2`);
    expect(await page.evaluate(() => history.length)).toBe(historyBefore);

    await page.goBack();
    await expect(page.locator('.search-hit').first()).toBeVisible();
    expect(new URL(page.url()).hash).toBe('#/');
    await expect(page.locator('.search-hit').first()).toHaveAttribute('href', `#/doc/${bookId}/1`);
  } finally {
    if (bookId) await deleteBook(page, bookId);
  }
});
