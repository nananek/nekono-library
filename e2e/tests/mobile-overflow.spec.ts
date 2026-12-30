import { test, expect, Page, Route } from '@playwright/test';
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

async function uploadBook(page: Page, title: string) {
  const chooserPromise = page.waitForEvent('filechooser');
  await page.click('#upload-button');
  const chooser = await chooserPromise;
  await chooser.setFiles(path.join(FIXTURES, 'sample.pdf'));
  await expect(page.locator('.modal')).toBeVisible();
  await page.fill('#up-title', title);
  await page.fill('#up-folder', 'Mobile Overflow');
  await page.fill('#up-tags', 'mobile-overflow');
  await page.click('#up-start');
  await expect(page.locator('#up-status')).toContainText('取り込み完了', { timeout: 90_000 });
  await page.click('#up-open');
  await page.waitForURL(/#\/doc\/.+\/0$/);
  await expect(page.locator('#page-image')).toHaveAttribute('data-quality', 'high', { timeout: 15_000 });
  const bookId = decodeURIComponent(page.url().match(/#\/doc\/([^/]+)/)![1]);
  await page.click('#close-viewer');
  await expect(page.locator('#upload-button')).toBeVisible();
  return bookId;
}

async function checkNoHorizontalOverflow(page: Page, label: string) {
  const result = await page.evaluate(() => {
    const vw = window.innerWidth;
    const scrollable = (el: Element) => !!el.closest('.settings-tabs, .page-stage, .open-books-menu, .notification-list, .context-menu, .cache-book-list');
    const offenders: string[] = [];
    for (const el of Array.from(document.querySelectorAll('body *'))) {
      const style = getComputedStyle(el);
      if (style.display === 'none' || style.visibility === 'hidden') continue;
      const r = el.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) continue;
      if (r.right > vw + 1 || r.left < -1) {
        if (scrollable(el)) continue;
        const cls = typeof (el as HTMLElement).className === 'string' ? (el as HTMLElement).className : '';
        offenders.push(`${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''}${cls ? '.' + cls.trim().split(/\s+/).join('.') : ''} left=${Math.round(r.left)} right=${Math.round(r.right)} vw=${vw}`);
      }
    }
    return {
      vw,
      docScrollWidth: document.documentElement.scrollWidth,
      bodyScrollWidth: document.body.scrollWidth,
      offenders: offenders.slice(0, 20),
    };
  });
  expect(result.docScrollWidth, `${label}: document scrollWidth=${result.docScrollWidth} > viewport ${result.vw}; offenders=${result.offenders.join(' | ')}`).toBeLessThanOrEqual(result.vw);
  expect(result.bodyScrollWidth, `${label}: body scrollWidth=${result.bodyScrollWidth} > viewport ${result.vw}; offenders=${result.offenders.join(' | ')}`).toBeLessThanOrEqual(result.vw);
  expect(result.offenders, `${label}: elements outside viewport`).toEqual([]);
}

async function expectRectsInsideViewport(page: Page, selectors: string[], label: string) {
  const bad = await page.evaluate((sels) => {
    const vw = window.innerWidth;
    const out: string[] = [];
    for (const sel of sels) {
      for (const el of Array.from(document.querySelectorAll(sel))) {
        const style = getComputedStyle(el);
        if (style.display === 'none' || style.visibility === 'hidden') continue;
        const r = el.getBoundingClientRect();
        if (r.width <= 0 || r.height <= 0) continue;
        if (r.left < -1 || r.right > vw + 1) out.push(`${sel} left=${Math.round(r.left)} right=${Math.round(r.right)} vw=${vw}`);
      }
    }
    return out;
  }, selectors);
  expect(bad, `${label}: controls outside viewport`).toEqual([]);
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

test('library, settings tabs, modals, viewer, and notifications fit at 320/360/390px', async ({ page }) => {
  test.setTimeout(180_000);
  await login(page);
  const bookId = await uploadBook(page, 'Mobile Overflow Book');

  for (const viewport of [
    { width: 320, height: 640 },
    { width: 360, height: 640 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(viewport);
    const tag = `${viewport.width}x${viewport.height}`;

    // Library
    await page.goto('/');
    await expect(page.locator(`.book-card[data-book-id="${bookId}"]`)).toBeVisible();
    await checkNoHorizontalOverflow(page, `library ${tag}`);
    await expectRectsInsideViewport(page, ['#notification-button', '#settings-button', '#logout', '#upload-button', `.book-card[data-book-id="${bookId}"]`], `library ${tag}`);

    await page.click('#notification-button');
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

    // Settings tabs
    await page.click('#settings-button');
    await expect(page.locator('#settings-panel-general')).toBeVisible();
    for (const tab of ['general', 'passkeys', 'cache', 'license']) {
      await page.click(`#settings-tab-${tab}`);
      await expect(page.locator(`#settings-panel-${tab}`)).toBeVisible();
      if (tab === 'license') await expect(page.locator('#license-agpl')).toContainText('GNU AFFERO GENERAL PUBLIC LICENSE', { timeout: 15_000 });
      await waitSettingsTabSettled(page, tab);
      await checkNoHorizontalOverflow(page, `settings/${tab} ${tag}`);
      const tabVisible = await page.evaluate((name) => {
        const list = document.querySelector('.settings-tabs') as HTMLElement;
        const tab = document.getElementById(`settings-tab-${name}`)!;
        const lr = list.getBoundingClientRect();
        const tr = tab.getBoundingClientRect();
        return { left: tr.left, right: tr.right, listLeft: lr.left, listRight: lr.right };
      }, tab);
      expect(tabVisible.left).toBeGreaterThanOrEqual(tabVisible.listLeft + 4);
      expect(tabVisible.right).toBeLessThanOrEqual(tabVisible.listRight - 4);
      const selectors: Record<string, string[]> = {
        general: ['#settings-back', '#settings-default-text-font', '#settings-tab-general'],
        passkeys: ['#passkey-label', '#register-passkey'],
        cache: ['#cache-max-mib', '#cache-stale-days', '#cache-settings-save', '#cache-persist-btn', '#cache-delete-stale', '#cache-clear-all', '#benchmark-run'],
        license: ['#settings-back', '.license-section h4', '.license-meta-links a'],
      };
      await expectRectsInsideViewport(page, selectors[tab], `settings/${tab} ${tag}`);
    }

    // Modal
    await page.click('#settings-back');
    await expect(page.locator('#upload-button')).toBeVisible();
    const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
    if (viewport.width <= 360) {
      // keep list overflow check at narrow width too
      await checkNoHorizontalOverflow(page, `library-again ${tag}`);
    }
    await card.locator('.book-menu-btn').click();
    await page.locator('#book-context-menu [data-action="edit"]').click();
    await expect(page.locator('.modal')).toBeVisible();
    await checkNoHorizontalOverflow(page, `edit-modal ${tag}`);
    await expectRectsInsideViewport(page, ['.modal', '#edit-cancel', '#edit-save'], `edit-modal ${tag}`);
    await page.click('#edit-cancel');

    // Viewer
    await card.locator('.book-card-link').click();
    await page.waitForURL(new RegExp(`#/doc/${bookId}/0$`));
    await expect(page.locator('#page-image')).toHaveAttribute('data-quality', /^(low|high|low-fallback)$/);
    await checkNoHorizontalOverflow(page, `viewer ${tag}`);
    await expectRectsInsideViewport(page, ['#close-viewer', '#notification-button', '#page-stage', '#viewer-toolrow', '.viewer-pagebar'], `viewer ${tag}`);
    await page.click('#open-books-btn');
    const openMenu = page.locator('#open-books-menu');
    await expect(openMenu).toBeVisible();
    const openMenuRect = await openMenu.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: window.innerWidth, vh: window.innerHeight };
    });
    expect(openMenuRect.left).toBeGreaterThanOrEqual(0);
    expect(openMenuRect.right).toBeLessThanOrEqual(openMenuRect.vw + 1);
    expect(openMenuRect.top).toBeGreaterThanOrEqual(0);
    expect(openMenuRect.bottom).toBeLessThanOrEqual(openMenuRect.vh + 1);
    await page.click('#open-books-btn');
    await page.click('#notification-button');
    await expect(panel).toBeVisible();
    await page.keyboard.press('Escape');
    await page.click('#close-viewer');
    await expect(page.locator('#upload-button')).toBeVisible();
  }

  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});

test('context menu stays inside viewport near bottom/right edges and on long press', async ({ page }) => {
  test.setTimeout(120_000);
  await login(page);
  const bookId = await uploadBook(page, 'Context Menu Edge Book');

  for (const viewport of [
    { width: 390, height: 844 },
    { width: 360, height: 640 },
    { width: 844, height: 390 },
  ]) {
    await page.setViewportSize(viewport);
    await page.goto('/');
    const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
    await expect(card).toBeVisible();
    await card.dispatchEvent('contextmenu', {
      bubbles: true,
      cancelable: true,
      clientX: viewport.width - 2,
      clientY: viewport.height - 2,
      button: 2,
    });
    const menu = page.locator('#book-context-menu');
    await expect(menu).toBeVisible();
    const result = await menu.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const items = Array.from(el.querySelectorAll('[role="menuitem"]'));
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const badItems: string[] = [];
      for (const item of items) {
        item.scrollIntoView({ block: 'nearest' });
        const ir = item.getBoundingClientRect();
        if (ir.left < r.left - 1 || ir.right > r.right + 1 || ir.top < r.top - 1 || ir.bottom > r.bottom + 1) {
          badItems.push(`${item.textContent}: ${ir.left},${ir.top}-${ir.right},${ir.bottom} menu=${r.left},${r.top}-${r.right},${r.bottom}`);
        }
      }
      return {
        left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw, vh,
        itemCount: items.length,
        badItems,
        docScrollWidth: document.documentElement.scrollWidth,
      };
    });
    expect(result.left, `menu left ${JSON.stringify(result)}`).toBeGreaterThanOrEqual(0);
    expect(result.right, `menu right ${JSON.stringify(result)}`).toBeLessThanOrEqual(result.vw + 1);
    expect(result.top, `menu top ${JSON.stringify(result)}`).toBeGreaterThanOrEqual(0);
    expect(result.bottom, `menu bottom ${JSON.stringify(result)}`).toBeLessThanOrEqual(result.vh + 1);
    expect(result.itemCount).toBe(6);
    expect(result.badItems).toEqual([]);
    expect(result.docScrollWidth).toBeLessThanOrEqual(result.vw);
    const last = menu.locator('[role="menuitem"]').last();
    await last.scrollIntoViewIfNeeded();
    await last.click();
    await expect(page.locator('.confirm-modal')).toBeVisible();
    await page.click('#confirm-cancel');
  }

  // Touch long-press near the bottom-right should open the same clamped menu.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/');
  const card = page.locator(`.book-card[data-book-id="${bookId}"]`);
  await expect(card).toBeVisible();
  await card.dispatchEvent('pointerdown', {
    bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 7, isPrimary: true,
    clientX: 388, clientY: 842,
  });
  await page.waitForTimeout(650);
  const menu = page.locator('#book-context-menu');
  await expect(menu).toBeVisible();
  const longPressRect = await menu.evaluate((el) => {
    const r = el.getBoundingClientRect();
    return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: window.innerWidth, vh: window.innerHeight };
  });
  expect(longPressRect.left).toBeGreaterThanOrEqual(0);
  expect(longPressRect.right).toBeLessThanOrEqual(longPressRect.vw + 1);
  expect(longPressRect.top).toBeGreaterThanOrEqual(0);
  expect(longPressRect.bottom).toBeLessThanOrEqual(longPressRect.vh + 1);
  await page.keyboard.press('Escape');

  // A second long-press at a different position with slight finger jitter still opens the menu.
  await card.dispatchEvent('pointerdown', {
    bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 9, isPrimary: true,
    clientX: 160, clientY: 420,
  });
  await page.waitForTimeout(100);
  await card.dispatchEvent('pointermove', {
    bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 9, isPrimary: true,
    clientX: 162, clientY: 421,
  });
  await page.waitForTimeout(500);
  await expect(menu).toBeVisible();
  const secondRect = await menu.evaluate((el) => {
    const r = el.getBoundingClientRect();
    return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, vw: window.innerWidth, vh: window.innerHeight };
  });
  expect(secondRect.left).toBeGreaterThanOrEqual(0);
  expect(secondRect.right).toBeLessThanOrEqual(secondRect.vw + 1);
  expect(secondRect.top).toBeGreaterThanOrEqual(0);
  expect(secondRect.bottom).toBeLessThanOrEqual(secondRect.vh + 1);
  await page.keyboard.press('Escape');

  await page.request.delete(`${BASE_URL}/api/v1/books/${encodeURIComponent(bookId)}`);
});
