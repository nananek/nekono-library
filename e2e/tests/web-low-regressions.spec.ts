import { test, expect } from '@playwright/test';
import fs from 'node:fs/promises';
import path from 'node:path';

const BASE_URL = process.env.E2E_BASE_URL || 'http://localhost:8080';
const USERNAME = process.env.E2E_USERNAME || 'owner';
const PASSWORD = process.env.E2E_PASSWORD || 'e2e-password';
const FIXTURES = path.resolve(__dirname, '..', 'fixtures');

test.use({ serviceWorkers: 'block' });

function padPdfToSize(sample: Buffer, minSize: number): Buffer {
  const xrefIndex = sample.indexOf(Buffer.from('xref\n'));
  expect(xrefIndex).toBeGreaterThan(0);
  const line = Buffer.from(`%${'A'.repeat(1022)}\n`);
  const lines = Math.ceil(Math.max(0, minSize - sample.length) / line.length);
  const padding = Buffer.concat(Array.from({ length: lines }, () => line));
  const xrefOffset = xrefIndex + padding.length;
  const tail = sample.subarray(xrefIndex).toString('latin1').replace(
    /startxref\n\d+\n/,
    `startxref\n${xrefOffset}\n`,
  );
  return Buffer.concat([sample.subarray(0, xrefIndex), padding, Buffer.from(tail, 'latin1')]);
}

async function login(page: import('@playwright/test').Page) {
  await page.goto('/');
  await page.fill('input[name="username"]', USERNAME);
  await page.fill('input[name="password"]', PASSWORD);
  await page.click('#login-form button[type="submit"]');
  await expect(page.locator('#upload-button')).toBeVisible();
}

test('upload retry after failure restarts the new session from offset zero', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const title = `Upload Retry ${Date.now()}`;
  const sample = await fs.readFile(path.join(FIXTURES, 'sample.pdf'));
  const chunkSize = 16 * 1024 * 1024;
  const bigPdf = padPdfToSize(sample, chunkSize + 1024 * 1024);
  const putOffsets: string[] = [];
  const deletedUploads: string[] = [];
  let failedUploadId = '';
  let failedOnce = false;
  await page.route('**/api/v1/uploads/**', async (route) => {
    const req = route.request();
    const uploadId = decodeURIComponent(new URL(req.url()).pathname.split('/').pop() || '');
    if (req.method() === 'DELETE') {
      deletedUploads.push(uploadId);
    }
    if (req.method() === 'PUT') {
      if (!failedUploadId) failedUploadId = uploadId;
      const offset = new URL(req.url()).searchParams.get('offset') || '';
      putOffsets.push(offset);
      if (offset !== '0' && !failedOnce) {
        failedOnce = true;
        await route.fulfill({
          status: 500,
          contentType: 'application/json',
          body: JSON.stringify({ error: { code: 'storage_error', message: 'injected upload failure' } }),
        });
        return;
      }
    }
    await route.continue();
  });
  try {
    const chooserPromise = page.waitForEvent('filechooser');
    await page.click('#upload-button');
    const chooser = await chooserPromise;
    await chooser.setFiles({ name: 'retry.pdf', mimeType: 'application/pdf', buffer: bigPdf });
    await expect(page.locator('.modal')).toBeVisible();
    await page.fill('#up-title', title);
    await page.fill('#up-tags', 'upload-retry');
    await page.click('#up-start');
    await expect(page.locator('#up-error')).toContainText('injected upload failure', { timeout: 60_000 });
    await expect(page.locator('#up-start')).toBeEnabled();
    expect(putOffsets).toEqual(['0', String(chunkSize)]);
    expect(failedUploadId).not.toBe('');
    const retryStart = putOffsets.length;
    await page.click('#up-start');
    await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
    expect(deletedUploads).toContain(failedUploadId);
    expect(putOffsets.slice(retryStart)).toEqual(['0', String(chunkSize)]);
    await expect(page.locator('#up-complete')).toBeVisible();
  } finally {
    await page.unroute('**/api/v1/uploads/**');
    const listResp = await page.request.get(`${BASE_URL}/api/v1/books`).catch(() => null);
    if (listResp && listResp.ok()) {
      const body = await listResp.json() as { books?: Array<{ id: string; title?: string }> };
      for (const book of body.books || []) {
        if (book.title === title) {
          await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(book.id)}`).catch(() => {});
        }
      }
    }
  }
});

test('malformed library hash percent-encoding falls back to the library root', async ({ page, context }) => {
  await login(page);
  const malformed = await context.newPage();
  const pageErrors: string[] = [];
  malformed.on('pageerror', (error) => pageErrors.push(error.message));
  try {
    await malformed.goto(`${BASE_URL}/#/lib/%E0%A4%A`);
    await expect(malformed.locator('#upload-button')).toBeVisible();
    await expect(malformed.locator('.library-toolbar')).toBeVisible();
    await expect(malformed.locator('button[data-folder]').filter({ hasText: 'すべて' })).toHaveClass(/active/);
    expect(pageErrors).toEqual([]);
  } finally {
    await malformed.close();
  }
});
