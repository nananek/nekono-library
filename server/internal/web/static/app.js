import { initAnnotationEditor, isEditableTarget, configureAnnotationSync, suspendAnnotationSync, flushPendingAnnotationOps } from './annotations.js';

const root = document.getElementById('app');
let currentAnnotationEditor = null;
let currentViewerUiAbort = null;

const INPUT_STALL_THRESHOLD_MS = 150;
const INPUT_STALL_DRAIN_MS = 120;
const INPUT_STALL_HEARTBEAT_MS = 40;
let inputStallLastBeat = 0;
let inputStallDetectedAt = -1e9;

function startInputStallHeartbeat() {
  inputStallLastBeat = performance.now();
  window.setInterval(() => {
    const now = performance.now();
    if (now - inputStallLastBeat > INPUT_STALL_THRESHOLD_MS) inputStallDetectedAt = now;
    inputStallLastBeat = now;
  }, INPUT_STALL_HEARTBEAT_MS);
}

function acceptInputEvent(ev) {
  const now = performance.now();
  if (inputStallLastBeat > 0 && now - inputStallLastBeat > INPUT_STALL_THRESHOLD_MS) return false;
  if (now - inputStallDetectedAt < INPUT_STALL_DRAIN_MS) return false;
  const ts = Number(ev?.timeStamp);
  if (Number.isFinite(ts) && ts > 0) {
    const lag = now - ts;
    if (lag > INPUT_STALL_THRESHOLD_MS && lag < 60000) return false;
  }
  inputStallLastBeat = now;
  return true;
}

function destroyAnnotationEditor() {
  if (!currentAnnotationEditor) return;
  currentAnnotationEditor.destroy();
  currentAnnotationEditor = null;
}
const VIEW_KEY = 'nekono-library-view';
function loadView() {
  try { return localStorage.getItem(VIEW_KEY) === 'list' ? 'list' : 'grid'; } catch { return 'grid'; }
}
let renderSeq = 0;
const state = {
  me: null,
  route: null,
  folder: null,
  tag: null,
  q: '',
  view: loadView(),
  books: [],
  folders: [],
  tags: [],
  hits: [],
};

const ICON = {
  settings: `<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .34 1.87l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.7 1.7 0 0 0-1.87-.34 1.7 1.7 0 0 0-1.03 1.56V21a2 2 0 1 1-4 0v-.09A1.7 1.7 0 0 0 9 19.34a1.7 1.7 0 0 0-1.87.34l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.7 1.7 0 0 0 .34-1.87 1.7 1.7 0 0 0-1.56-1.03H3a2 2 0 1 1 0-4h.09A1.7 1.7 0 0 0 4.66 9a1.7 1.7 0 0 0-.34-1.87l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06A1.7 1.7 0 0 0 9 4.66a1.7 1.7 0 0 0 1.03-1.56V3a2 2 0 1 1 4 0v.09A1.7 1.7 0 0 0 15 4.66a1.7 1.7 0 0 0 1.87-.34l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06A1.7 1.7 0 0 0 19.34 9c.14.6.68 1.03 1.56 1.03H21a2 2 0 1 1 0 4h-.09a1.7 1.7 0 0 0-1.51 1z"/></svg>`,
  logout: `<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" y1="12" x2="9" y2="12"/></svg>`,
  grid: `<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/></svg>`,
  list: `<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="8" y1="6" x2="21" y2="6"/><line x1="8" y1="12" x2="21" y2="12"/><line x1="8" y1="18" x2="21" y2="18"/><line x1="3" y1="6" x2="3.01" y2="6"/><line x1="3" y1="12" x2="3.01" y2="12"/><line x1="3" y1="18" x2="3.01" y2="18"/></svg>`,
};

const escapeHtml = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

function blockViewerTextSelection(ev) {
  if (!document.body.classList.contains('viewer-open')) return;
  if (isEditableTarget(ev.target)) return;
  const el = ev.target?.nodeType === 1 ? ev.target : ev.target?.parentElement;
  if (!el || typeof el.closest !== 'function' || !el.closest('.viewer, .topbar-viewer')) return;
  ev.preventDefault();
}

document.addEventListener('selectstart', blockViewerTextSelection, true);
document.addEventListener('dragstart', blockViewerTextSelection, true);
let localTokenSeq = 0;
function safeViewerHref(value) {
  const href = String(value ?? '');
  return /^#\/doc\/[^/]+\/\d+(?:\?.*)?$/.test(href) ? href : '#/';
}

function randomToken() {
  try {
    if (typeof globalThis.crypto?.getRandomValues === 'function') {
      const bytes = new Uint8Array(8);
      globalThis.crypto.getRandomValues(bytes);
      return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
    }
  } catch { /* fall through to a non-secret uniqueness token */ }
  localTokenSeq += 1;
  return `${Date.now().toString(36)}-${localTokenSeq}`;
}

const CLIENT_APP_VERSION = (document.querySelector('meta[name="app-version"]')?.getAttribute('content') || '').trim();
const VERSION_POLL_MS = 60_000;
const SHELL_CACHE_PREFIX = 'nekono-shell-';
let versionCheckInFlight = false;
let versionPollTimer = 0;
let shellReloadInFlight = false;

function normalizeAppVersion(value) {
  return typeof value === 'string' ? value.trim() : '';
}

function shouldShowUpdateBanner(clientVersion, serverVersion) {
  if (!clientVersion || !serverVersion) return false;
  if (clientVersion === serverVersion) return false;
  if (clientVersion === 'dev' || serverVersion === 'dev') return false;
  return true;
}

function updateBannerHtml(serverVersion) {
  const existing = document.querySelector('[data-update-banner]');
  if (!shouldShowUpdateBanner(CLIENT_APP_VERSION, serverVersion)) {
    existing?.remove();
    return;
  }
  if (!existing) {
    const banner = document.createElement('div');
    banner.className = 'update-banner';
    banner.setAttribute('data-update-banner', '');
    banner.setAttribute('role', 'status');
    banner.setAttribute('aria-live', 'polite');
    const message = document.createElement('span');
    message.className = 'update-banner-message';
    message.textContent = '新しいバージョンが利用可能です';
    const versions = document.createElement('span');
    versions.className = 'update-banner-versions';
    const reload = document.createElement('button');
    reload.type = 'button';
    reload.className = 'update-banner-reload';
    reload.textContent = 'リロード';
    reload.addEventListener('click', reloadWithUpdatedShell);
    banner.append(message, versions, reload);
    document.body.prepend(banner);
  }
  const versions = document.querySelector('[data-update-banner] .update-banner-versions');
  if (versions) versions.textContent = `${CLIENT_APP_VERSION} → ${serverVersion}`;
}

function observeServerVersion(value) {
  const version = normalizeAppVersion(value);
  if (!version) return;
  updateBannerHtml(version);
}

function observeVersionResponse(res) {
  if (!res?.headers) return;
  observeServerVersion(res.headers.get('X-App-Version'));
}

async function deleteShellCaches() {
  if (typeof caches === 'undefined') return;
  let keys = [];
  try { keys = await caches.keys(); } catch { return; }
  await Promise.all(keys.filter((key) => key.startsWith(SHELL_CACHE_PREFIX)).map(async (key) => {
    try { await caches.delete(key); } catch { /* ignore */ }
  }));
}

async function reloadWithUpdatedShell() {
  if (shellReloadInFlight) return;
  shellReloadInFlight = true;
  const btn = document.querySelector('[data-update-banner] .update-banner-reload');
  if (btn) {
    btn.disabled = true;
    btn.setAttribute('aria-busy', 'true');
  }
  try {
    if ('serviceWorker' in navigator) {
      try {
        const reg = await navigator.serviceWorker.getRegistration();
        if (reg) {
          try { await reg.update(); } catch { /* ignore */ }
          try { await reg.unregister(); } catch { /* ignore */ }
        }
      } catch { /* ignore */ }
    }
    await deleteShellCaches();
  } finally {
    const nextUrl = new URL(location.href);
    nextUrl.searchParams.set('_v', String(Date.now()));
    location.replace(nextUrl.toString());
  }
}

function refreshServiceWorkerRegistration() {
  if (!('serviceWorker' in navigator)) return;
  navigator.serviceWorker.getRegistration()
    .then((reg) => reg?.update())
    .catch(() => {});
}

async function checkAppVersion() {
  if (versionCheckInFlight) return;
  versionCheckInFlight = true;
  try {
    const res = await fetch('/api/v1/version', { credentials: 'same-origin', cache: 'no-store' });
    observeVersionResponse(res);
  } catch {
    // Offline or transient failure: retry on the next interval/event.
  } finally {
    versionCheckInFlight = false;
  }
}

function startVersionWatcher() {
  if (!versionPollTimer) versionPollTimer = window.setInterval(checkAppVersion, VERSION_POLL_MS);
  const onFocus = () => { checkAppVersion(); refreshServiceWorkerRegistration(); };
  const onOnline = () => { checkAppVersion(); refreshServiceWorkerRegistration(); };
  window.addEventListener('focus', onFocus);
  window.addEventListener('online', onOnline);
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      checkAppVersion();
      refreshServiceWorkerRegistration();
    }
  });
  void checkAppVersion();
}

function formatDate(value) {
  if (!value) return '—';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return String(value);
  return d.toLocaleString('ja-JP', {
    year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  });
}

function formatByteSize(bytes) {
  const n = Math.max(0, Number(bytes) || 0);
  if (n < 1024) return `${Math.round(n)} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

function splitTags(value) {
  return String(value || '').split(/[,、]/).map((s) => s.trim()).filter(Boolean);
}

function triggerDownload(url) {
  const a = document.createElement('a');
  a.href = url;
  a.download = 'nekono-library.pdf';
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  a.remove();
}

async function api(path, opts = {}) {
  const init = {
    method: opts.method || 'GET',
    credentials: 'same-origin',
    headers: { ...(opts.headers || {}) },
  };
  if (opts.signal) init.signal = opts.signal;
  if ((init.method || 'GET') === 'GET') init.cache = 'no-store';
  if (opts.body !== undefined) {
    if (opts.body instanceof Blob || typeof opts.body === 'string' && opts.raw) {
      init.body = opts.body;
    } else {
      init.headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(opts.body);
    }
  }
  const res = await fetch(path, init);
  observeVersionResponse(res);
  if (res.status === 204) return null;
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = { raw: text }; }
  if (!res.ok) {
    const err = new Error(data?.error?.message || `HTTP ${res.status}`);
    err.code = data?.error?.code || String(res.status);
    err.status = res.status;
    throw err;
  }
  return data;
}

function b64urlToBuf(s) {
  const pad = '='.repeat((4 - (s.length % 4)) % 4);
  const b64 = (s + pad).replace(/-/g, '+').replace(/_/g, '/');
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}
function bufToB64url(buf) {
  const bytes = new Uint8Array(buf);
  let bin = '';
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}
function prepareCreationOptions(pk) {
  const o = JSON.parse(JSON.stringify(pk));
  o.challenge = b64urlToBuf(o.challenge);
  if (o.user?.id) o.user.id = b64urlToBuf(o.user.id);
  if (o.excludeCredentials) o.excludeCredentials.forEach((c) => { c.id = b64urlToBuf(c.id); });
  if (o.allowCredentials) o.allowCredentials.forEach((c) => { c.id = b64urlToBuf(c.id); });
  return o;
}
function serializeCredential(cred) {
  const r = cred.response;
  const out = {
    id: cred.id,
    rawId: bufToB64url(cred.rawId),
    type: cred.type,
    clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
  };
  if (r.attestationObject) {
    out.response = {
      clientDataJSON: bufToB64url(r.clientDataJSON),
      attestationObject: bufToB64url(r.attestationObject),
      transports: r.getTransports ? r.getTransports() : undefined,
    };
  } else {
    out.response = {
      clientDataJSON: bufToB64url(r.clientDataJSON),
      authenticatorData: bufToB64url(r.authenticatorData),
      signature: bufToB64url(r.signature),
      userHandle: r.userHandle ? bufToB64url(r.userHandle) : undefined,
    };
  }
  return out;
}

let bootOnlineRetry = null;
function clearBootOnlineRetry() {
  if (!bootOnlineRetry) return;
  window.removeEventListener('online', bootOnlineRetry);
  bootOnlineRetry = null;
}

async function boot() {
  clearBootOnlineRetry();
  try {
    state.me = await api('/api/v1/auth/me');
  } catch (e) {
    root.innerHTML = `<div class="loading">起動に失敗しました: ${escapeHtml(e.message)}</div>`;
    if (!bootOnlineRetry) {
      bootOnlineRetry = () => {
        bootOnlineRetry = null;
        if (!state.me?.authenticated) void boot();
      };
      window.addEventListener('online', bootOnlineRetry);
    }
    return;
  }
  if (!state.me.authenticated) {
    renderLogin();
    return;
  }
  configureAnnotationSync({ api, userId: state.me.user_id || state.me.username || '' });
  route();
}

function renderLogin() {
  const hasPasskeys = !!state.me.has_passkeys;
  root.innerHTML = `
    <div class="login-wrap">
      <div class="login-card">
        <h1>nekono-library</h1>
        <p>${hasPasskeys ? 'パスキーでログインしてください。' : 'ユーザー名とパスワードでログインしてください。'}</p>
        ${hasPasskeys ? `
          <button class="primary" id="passkey-login" style="width:100%">パスキーでログイン</button>
        ` : `
          <form id="login-form" autocomplete="on">
            <label for="username">ユーザー名</label>
            <input id="username" name="username" type="text" autocomplete="username" required>
            <label for="password">パスワード</label>
            <input id="password" name="password" type="password" autocomplete="current-password" required>
            <button class="primary" type="submit">ログイン</button>
          </form>
        `}
        <div class="error" id="login-error"></div>
        <p class="muted" style="margin-top:16px">初回ログイン後にパスキーを登録すると、以降はパスキーが必須になります。</p>
      </div>
    </div>`;
  const errEl = document.getElementById('login-error');
  if (hasPasskeys) {
    document.getElementById('passkey-login').addEventListener('click', async () => {
      errEl.textContent = '';
      try {
        const data = await api('/api/v1/auth/passkeys/login/options', { method: 'POST' });
        const cred = await navigator.credentials.get({ publicKey: prepareCreationOptions(data.options.publicKey) });
        await api(`/api/v1/auth/passkeys/login/verify?challenge_id=${encodeURIComponent(data.challenge_id)}`, {
          method: 'POST', body: serializeCredential(cred),
        });
        await boot();
      } catch (e) {
        errEl.textContent = e.message || 'パスキーログインに失敗しました';
      }
    });
  }
  const form = document.getElementById('login-form');
  if (form) {
    form.addEventListener('submit', async (ev) => {
      ev.preventDefault();
      errEl.textContent = '';
      const fd = new FormData(form);
      try {
        await api('/api/v1/auth/password/login', {
          method: 'POST',
          body: { username: fd.get('username'), password: fd.get('password') },
        });
        await boot();
      } catch (e) {
        errEl.textContent = e.code === 'passkey_required' ? 'パスキーでログインしてください' : (e.message || 'ログインに失敗しました');
        if (e.code === 'passkey_required') {
          state.me.has_passkeys = true;
          renderLogin();
        }
      }
    });
  }
}

async function registerPasskey(label) {
  const data = await api('/api/v1/auth/passkeys/register/options', { method: 'POST' });
  const cred = await navigator.credentials.create({ publicKey: prepareCreationOptions(data.options.publicKey) });
  if (!cred) throw new Error('パスキーの作成がキャンセルされました');
  const pk = await api(`/api/v1/auth/passkeys/register/verify?challenge_id=${encodeURIComponent(data.challenge_id)}&label=${encodeURIComponent(label || '')}`, {
    method: 'POST', body: serializeCredential(cred),
  });
  state.me.has_passkeys = true;
  return pk;
}

function normalizePageNumberValue(number) {
  const n = Math.trunc(Number(number));
  if (Number.isNaN(n) || n < 1) return 1;
  return n;
}

function clampPageNumber(number, total = 0) {
  const n = normalizePageNumberValue(number);
  if (n === Infinity) return total > 0 ? Math.trunc(total) : Infinity;
  if (total > 0 && n > total) return Math.trunc(total);
  return n;
}

function pageNumberFromIndex(index) {
  const idx = Math.trunc(Number(index));
  if (Number.isNaN(idx) || idx < 0) return 1;
  if (idx === Infinity) return Infinity;
  return idx + 1;
}

function pageIndexFromNumber(number, total = 0) {
  const clamped = clampPageNumber(number, total);
  return clamped === 1 ? 0 : clamped - 1;
}

function displayPageNumber(number) {
  return pageNumberFromIndex(pageIndexFromNumber(number));
}

function viewerDocHash(bookId, pageIndex, query = '') {
  const suffix = query ? (query.startsWith('?') ? query : `?${query}`) : '';
  return `#/doc/${encodeURIComponent(bookId)}/${pageNumberFromIndex(pageIndex)}${suffix}`;
}

function decodeHashSegment(segment, fallback = segment) {
  try { return decodeURIComponent(segment); } catch { return fallback; }
}

function parseHash() {
  const h = location.hash || '#/';
  const settingsMatch = h.match(/^#\/settings(?:\/|\?|$)/);
  if (settingsMatch) return { name: 'settings' };
  const viewerMatch = h.match(/^#\/doc\/([^/?#]+)(?:\/([^/?#]*))?(\?.*)?$/);
  if (viewerMatch) {
    const bookId = decodeHashSegment(viewerMatch[1]);
    const rawPage = viewerMatch[2] ?? '';
    const pageNum = /^\d+$/.test(rawPage) ? Number(rawPage) : 1;
    return {
      name: 'viewer',
      bookId,
      page: pageIndexFromNumber(pageNum),
      query: viewerMatch[3] || '',
    };
  }
  const libMatch = h.match(/^#\/lib\/([^?#]+)(?:\?.*)?$/);
  if (libMatch) return { name: 'library', folder: decodeHashSegment(libMatch[1], null) };
  return { name: 'library', folder: null };
}

async function route() {
  if (!state.me?.authenticated) { renderLogin(); return; }
  const r = parseHash();
  document.body.classList.toggle('viewer-open', r.name === 'viewer');
  const keepViewerShell = r.name === 'viewer' && viewerShell && viewerShell.bookId === r.bookId && document.getElementById('page-stage');
  state.route = r;
  if (!keepViewerShell) {
    destroyAnnotationEditor();
    currentViewerUiAbort?.abort();
    currentViewerUiAbort = null;
    viewerShell = null;
    clearHighResDecodedCache();
  }
  if (r.name !== 'viewer') {
    clearPageDataCache();
  }
  if (r.name === 'settings') {
    await renderSettings();
  } else if (r.name === 'viewer') {
    await renderViewer(r.bookId, r.page, r.query);
  } else {
    state.folder = r.folder || null;
    await renderLibrary();
  }
  void flushPendingAnnotationOps();
}

function notificationButtonHtml() {
  return `<button id="notification-button" type="button" class="icon-button notification-button" data-notification-button aria-label="通知" title="通知" aria-expanded="false" aria-controls="notification-panel" popovertarget="notification-panel">${ICON.bell}<span class="notification-badge hidden" data-notification-badge aria-hidden="true">0</span></button>`;
}

function topbarHtml() {
  return `
    <header class="topbar">
      <div class="topbar-brand"><h1><a class="brand" href="#/" aria-label="nekono-library" title="nekono-library"><img src="/icon.svg" alt="" width="36" height="36"></a></h1></div>
      <div class="topbar-title"></div>
      <div class="topbar-actions">
        ${notificationButtonHtml()}
        <button id="settings-button" type="button" class="icon-button" aria-label="設定" title="設定">${ICON.settings}</button>
        <button id="logout" type="button" class="icon-button" aria-label="ログアウト" title="ログアウト">${ICON.logout}</button>
      </div>
    </header>`;
}

function viewerTopbarHtml(bookId, book, openBooks) {
  const items = openBooks.map((b) => {
    const title = b.title || '無題';
    const active = b.id === bookId;
    return `
      <li class="open-book-item${active ? ' active' : ''}">
        <a class="open-book-link" href="${escapeHtml(viewerDocHash(b.id, 0))}"${active ? ' aria-current="page"' : ''}>
          <span class="open-book-title">${escapeHtml(title)}</span>
          ${b.author ? `<span class="open-book-author">${escapeHtml(b.author)}</span>` : ''}
        </a>
        <button type="button" class="open-book-close" data-close-open-book="${escapeHtml(b.id)}" aria-label="「${escapeHtml(title)}」を閉じる" title="「${escapeHtml(title)}」を閉じる">×</button>
      </li>`;
  }).join('');
  return `
    <header class="topbar topbar-viewer">
      <div class="topbar-brand"><a class="icon-button" id="close-viewer" href="#/" aria-label="蔵書一覧へ" title="蔵書一覧へ">${ICON.chevronLeft}</a></div>
      <div class="topbar-center">
        <button type="button" class="viewer-title-btn" id="open-books-btn" aria-haspopup="menu" aria-expanded="false" aria-controls="open-books-menu" title="${escapeHtml(book.title)}">
          <span class="viewer-title-text" id="topbar-title">${escapeHtml(book.title)}</span>
          ${ICON.chevronDown}
        </button>
        <div class="open-books-menu hidden" id="open-books-menu" role="menu" aria-label="開いている本">
          <ul class="open-books-list">${items || '<li class="muted open-books-empty">開いている本はありません</li>'}</ul>
        </div>
      </div>
      <div class="topbar-actions">
        <button type="button" id="viewer-search-btn" class="icon-button" aria-label="この本を検索" title="この本を検索" aria-expanded="false" aria-controls="viewer-search-bar">${ICON.search}</button>
        ${notificationButtonHtml()}
      </div>
    </header>`;
}
function bindTopbar() {
  closeContextMenu();
  ensureNotificationPanel();
  syncNotificationUi();
  document.querySelectorAll('[data-notification-button]').forEach((btn) => {
    if (!supportsPopover) {
      btn.addEventListener('click', () => toggleNotificationPanel());
    }
  });
  document.getElementById('settings-button')?.addEventListener('click', () => {
    closeContextMenu();
    location.hash = '#/settings';
  });
  document.getElementById('logout')?.addEventListener('click', async () => {
    closeContextMenu();
    closeNotificationPanel();
    try {
      await api('/api/v1/auth/logout', { method: 'POST' });
    } finally {
      destroyAnnotationEditor();
      suspendAnnotationSync();
      state.me = { authenticated: false, has_passkeys: state.me.has_passkeys };
      renderLogin();
    }
  });
}

function folderTreeHtml(nodes, activeId, depth = 0) {
  return (nodes || []).map((f) => `
    <li>
      <button class="${f.id === activeId ? 'active' : ''}" data-folder="${escapeHtml(f.id)}">${escapeHtml(f.name)}</button>
      ${f.children?.length ? `<ul class="folder-list folder-children">${folderTreeHtml(f.children, activeId, depth + 1)}</ul>` : ''}
    </li>`).join('');
}

function passkeyListHtml(passkeys) {
  if (!passkeys.length) return '<div class="empty-inline">パスキーはまだ登録されていません。</div>';
  return `<ul class="passkey-list">${passkeys.map((p) => `
    <li class="passkey-item" data-passkey-id="${escapeHtml(p.id)}">
      <div class="passkey-info">
        <div class="passkey-label">${escapeHtml(p.label || '名称未設定')}</div>
        <div class="muted">登録: ${escapeHtml(formatDate(p.created_at))}</div>
      </div>
      <button type="button" class="danger" data-delete-passkey="${escapeHtml(p.id)}">削除</button>
    </li>`).join('')}</ul>`;
}

async function renderSettings() {
  const version = ++renderSeq;
  document.title = '設定 - nekono-library';
  let passkeys = [];
  try {
    const data = await api('/api/v1/auth/passkeys');
    passkeys = data.passkeys || [];
  } catch (e) {
    if (version !== renderSeq) return;
    root.innerHTML = `${topbarHtml()}<div class="loading">読み込みに失敗しました: ${escapeHtml(e.message)}</div>`;
    bindTopbar();
    return;
  }
  if (version !== renderSeq) return;
  const cacheSettings = loadLowResCacheSettings();
  root.innerHTML = `
    ${topbarHtml()}
    <main class="settings-page">
      <div class="settings-card panel">
        <div class="settings-head">
          <div>
            <h2>設定</h2>
            <p class="muted">アプリの設定を管理します。</p>
          </div>
          <a href="#/" class="back-link" id="settings-back">← 蔵書一覧へ戻る</a>
        </div>
        <div class="settings-tabs" role="tablist" aria-label="設定">
          <button type="button" class="settings-tab" id="settings-tab-general" role="tab" aria-selected="true" aria-controls="settings-panel-general" data-settings-tab="general" tabindex="0">一般</button>
          <button type="button" class="settings-tab" id="settings-tab-passkeys" role="tab" aria-selected="false" aria-controls="settings-panel-passkeys" data-settings-tab="passkeys" tabindex="-1">パスキー</button>
          <button type="button" class="settings-tab" id="settings-tab-cache" role="tab" aria-selected="false" aria-controls="settings-panel-cache" data-settings-tab="cache" tabindex="-1">キャッシュ</button>
          <button type="button" class="settings-tab" id="settings-tab-license" role="tab" aria-selected="false" aria-controls="settings-panel-license" data-settings-tab="license" tabindex="-1">ライセンス表記</button>
        </div>
        <section class="settings-panel" id="settings-panel-general" role="tabpanel" aria-labelledby="settings-tab-general" tabindex="0">
          <section class="settings-section" aria-labelledby="editor-heading">
            <h3 id="editor-heading">エディタ</h3>
            <label for="settings-default-text-font">テキストの既定フォント</label>
            <select id="settings-default-text-font" style="max-width:260px">
              <option value="sans">Noto Sans</option>
              <option value="serif">Noto Serif</option>
              <option value="rounded">M PLUS Rounded 1c</option>
            </select>
            <label class="checkbox-row" for="settings-stylus-priority">
              <input id="settings-stylus-priority" type="checkbox" ${loadStylusPriority() ? 'checked' : ''}>
              <span>ペン使用時は指で描かない（スタイラス優先）</span>
            </label>
            <p class="muted settings-hint">Apple Pencil / S Pen は pointerType=pen で区別し、最初のペン入力後に指での描画・消去を止めます。汎用静電容量式ペンは指と区別できません。</p>
          </section>
          <section class="settings-section" aria-labelledby="version-heading">
            <h3 id="version-heading">バージョン</h3>
            <dl class="info-list">
              <div><dt>アプリ</dt><dd id="settings-app-version">${escapeHtml(CLIENT_APP_VERSION || '不明')}</dd></div>
              <div><dt>サーバー</dt><dd id="settings-server-version">確認中…</dd></div>
            </dl>
          </section>
        </section>
        <section class="settings-panel" id="settings-panel-passkeys" role="tabpanel" aria-labelledby="settings-tab-passkeys" tabindex="0" hidden>
          <section class="settings-section" aria-labelledby="account-heading">
            <h3 id="account-heading">アカウント</h3>
            <dl class="info-list">
              <div><dt>ユーザー名</dt><dd id="settings-username">${escapeHtml(state.me.username || '')}</dd></div>
            </dl>
          </section>
          <section class="settings-section" aria-labelledby="passkeys-heading">
            <h3 id="passkeys-heading">パスキー</h3>
            <div id="passkey-list">${passkeyListHtml(passkeys)}</div>
            <form id="passkey-form" class="passkey-add">
              <label for="passkey-label">新しいパスキーの名前</label>
              <div class="row">
                <input id="passkey-label" type="text" placeholder="例: この端末" maxlength="100">
                <button id="register-passkey" type="submit" class="primary">パスキーを追加</button>
              </div>
            </form>
            <div class="error" id="passkey-error" role="alert"></div>
            <div class="muted" id="passkey-status" role="status"></div>
          </section>
        </section>
        <section class="settings-panel" id="settings-panel-cache" role="tabpanel" aria-labelledby="settings-tab-cache" tabindex="0" hidden>
          <section class="settings-section" aria-labelledby="cache-settings-heading">
            <h3 id="cache-settings-heading">低画質キャッシュ設定</h3>
            <form id="cache-settings-form" class="cache-settings-form">
              <label for="cache-max-mib">最大サイズ (MiB)
                <input id="cache-max-mib" type="number" min="${MIN_LOWRES_MAX_MIB}" max="${MAX_LOWRES_MAX_MIB}" step="1" value="${escapeHtml(cacheSettings.maxMiB)}">
              </label>
              <label for="cache-stale-days">未使用削除のしきい値 (日)
                <input id="cache-stale-days" type="number" min="${MIN_LOWRES_STALE_DAYS}" max="${MAX_LOWRES_STALE_DAYS}" step="1" value="${escapeHtml(cacheSettings.staleDays)}">
              </label>
              <button id="cache-settings-save" class="primary" type="submit">保存</button>
            </form>
            <div class="muted" id="cache-settings-status" role="status"></div>
          </section>
          <section class="settings-section" aria-labelledby="cache-storage-heading">
            <h3 id="cache-storage-heading">ブラウザの保存領域</h3>
            <div class="muted" id="cache-storage-estimate">確認中…</div>
            <div class="row cache-persist-row">
              <button id="cache-persist-btn" type="button">永続化をリクエスト</button>
              <span class="muted" id="cache-persist-status" role="status"></span>
            </div>
          </section>
          <section class="settings-section" aria-labelledby="cache-list-heading">
            <h3 id="cache-list-heading">キャッシュされた本</h3>
            <div class="muted" id="cache-summary"></div>
            <div class="row cache-actions">
              <button id="cache-delete-stale" type="button">最近使っていない本のキャッシュを削除（${escapeHtml(cacheSettings.staleDays)}日以上）</button>
              <button id="cache-clear-all" type="button" class="danger">すべてのキャッシュを削除</button>
            </div>
            <div id="cache-book-list" class="cache-book-list"></div>
            <div class="muted" id="cache-status" role="status"></div>
          </section>
          <section class="settings-section" aria-labelledby="benchmark-heading">
            <h3 id="benchmark-heading">サーバーとの疎通速度</h3>
            <p class="muted">API の応答時間と 1MiB の連続転送を計測します。ページ画像の取得は参考値です。</p>
            <button id="benchmark-run" type="button" class="primary">計測する</button>
            <div class="muted" id="benchmark-status" role="status"></div>
            <div class="error" id="benchmark-error" role="alert"></div>
            <div class="benchmark-results hidden" id="benchmark-results">
              <div class="benchmark-card">
                <h4>API RTT（/api/v1/version × 10）</h4>
                <dl class="info-list">
                  <div><dt>最小</dt><dd id="bench-api-min">—</dd></div>
                  <div><dt>中央値</dt><dd id="bench-api-median">—</dd></div>
                  <div><dt>平均</dt><dd id="bench-api-avg">—</dd></div>
                  <div><dt>最大</dt><dd id="bench-api-max">—</dd></div>
                  <div><dt>ジッター（最大−最小）</dt><dd id="bench-api-jitter">—</dd></div>
                </dl>
              </div>
              <div class="benchmark-card">
                <h4>1MiB ペイロード（3回取得・初回ウォームアップ除外）</h4>
                <dl class="info-list">
                  <div><dt>状態</dt><dd id="bench-payload-status">—</dd></div>
                  <div><dt>TTFB 中央値</dt><dd id="bench-payload-ttfb-median">—</dd></div>
                  <div><dt>TTFB 最小</dt><dd id="bench-payload-ttfb-min">—</dd></div>
                  <div><dt>TTFB 最大</dt><dd id="bench-payload-ttfb-max">—</dd></div>
                  <div><dt>本文転送 中央値</dt><dd id="bench-payload-transfer-median">—</dd></div>
                  <div><dt>本文転送 最小</dt><dd id="bench-payload-transfer-min">—</dd></div>
                  <div><dt>本文転送 最大</dt><dd id="bench-payload-transfer-max">—</dd></div>
                  <div><dt>合計 中央値</dt><dd id="bench-payload-total-median">—</dd></div>
                  <div><dt>合計 最小</dt><dd id="bench-payload-total-min">—</dd></div>
                  <div><dt>合計 最大</dt><dd id="bench-payload-total-max">—</dd></div>
                  <div><dt>転送速度（本文転送の中央値）</dt><dd id="bench-payload-speed">—</dd></div>
                </dl>
              </div>
              <div class="benchmark-card">
                <h4>参考: ページ画像（レンダー込み）</h4>
                <p class="muted">サーバーで画像を縮小・エンコードする時間を含むため、回線速度の目安には使えません。</p>
                <dl class="info-list">
                  <div><dt>状態</dt><dd id="bench-image-status">—</dd></div>
                  <div><dt>初回応答 (TTFB)</dt><dd id="bench-image-ttfb">—</dd></div>
                  <div><dt>本文転送</dt><dd id="bench-image-transfer">—</dd></div>
                  <div><dt>時間（合計）</dt><dd id="bench-image-time">—</dd></div>
                  <div><dt>サイズ</dt><dd id="bench-image-size">—</dd></div>
                  <div><dt>転送速度</dt><dd id="bench-image-speed">—</dd></div>
                </dl>
              </div>
            </div>
          </section>
        </section>
        <section class="settings-panel" id="settings-panel-license" role="tabpanel" aria-labelledby="settings-tab-license" tabindex="0" hidden>
          <div class="license-sections">
            <section class="license-section" aria-labelledby="license-noto-sans-heading">
              <h4 id="license-noto-sans-heading">Noto Sans JP</h4>
              <div class="license-meta">
                <div class="license-meta-info">Copyright 2014-2021 Adobe (http://www.adobe.com/), with Reserved Font Name 'Source' · SIL Open Font License 1.1</div>
                <div class="license-meta-links">
                  <a href="https://github.com/google/fonts/blob/d50d12f162efc7bde4ce60f64b03949c56c9f317/ofl/notosansjp/OFL.txt" target="_blank" rel="noopener noreferrer">元ファイル</a>
                  <a href="/licenses/OFL-NotoSansJP.txt" target="_blank" rel="noopener">OFL-NotoSansJP.txt</a>
                  <a href="/fonts/OFL-NotoSansJP.txt" target="_blank" rel="noopener">イメージ同梱</a>
                </div>
              </div>
              <pre class="license-text" id="license-noto-sans" data-license-url="/licenses/OFL-NotoSansJP.txt" tabindex="0" aria-label="Noto Sans JP の SIL Open Font License 1.1 全文">読み込み中…</pre>
            </section>
            <section class="license-section" aria-labelledby="license-noto-serif-heading">
              <h4 id="license-noto-serif-heading">Noto Serif JP</h4>
              <div class="license-meta">
                <div class="license-meta-info">Copyright 2012 Google Inc. All Rights Reserved. · SIL Open Font License 1.1</div>
                <div class="license-meta-links">
                  <a href="https://github.com/google/fonts/blob/d50d12f162efc7bde4ce60f64b03949c56c9f317/ofl/notoserifjp/OFL.txt" target="_blank" rel="noopener noreferrer">元ファイル</a>
                  <a href="/licenses/OFL-NotoSerifJP.txt" target="_blank" rel="noopener">OFL-NotoSerifJP.txt</a>
                  <a href="/fonts/OFL-NotoSerifJP.txt" target="_blank" rel="noopener">イメージ同梱</a>
                </div>
              </div>
              <pre class="license-text" id="license-noto-serif" data-license-url="/licenses/OFL-NotoSerifJP.txt" tabindex="0" aria-label="Noto Serif JP の SIL Open Font License 1.1 全文">読み込み中…</pre>
            </section>
            <section class="license-section" aria-labelledby="license-mplus-rounded-heading">
              <h4 id="license-mplus-rounded-heading">M PLUS Rounded 1c</h4>
              <div class="license-meta">
                <div class="license-meta-info">Copyright 2021 The M+ FONTS Project Authors (https://github.com/coz-m/MPLUS_FONTS) · SIL Open Font License 1.1</div>
                <div class="license-meta-links">
                  <a href="https://github.com/coz-m/MPLUS_FONTS/blob/eb604901d6f04b6f7f2a84b0378c58df84a9dba6/OFL.txt" target="_blank" rel="noopener noreferrer">元ファイル</a>
                  <a href="/licenses/OFL-MPLUSRounded1c.txt" target="_blank" rel="noopener">OFL-MPLUSRounded1c.txt</a>
                  <a href="/fonts/OFL-MPLUSRounded1c.txt" target="_blank" rel="noopener">イメージ同梱</a>
                </div>
              </div>
              <pre class="license-text" id="license-mplus-rounded" data-license-url="/licenses/OFL-MPLUSRounded1c.txt" tabindex="0" aria-label="M PLUS Rounded 1c の SIL Open Font License 1.1 全文">読み込み中…</pre>
            </section>
            <section class="license-section" aria-labelledby="license-agpl-heading">
              <h4 id="license-agpl-heading">nekono-library</h4>
              <div class="license-meta">
                <div class="license-meta-info">GNU Affero General Public License v3.0（AGPL-3.0）</div>
                <div class="license-meta-links">
                  <a href="https://github.com/nananek/nekono-library" target="_blank" rel="noopener noreferrer">リポジトリ</a>
                  <a href="/licenses/AGPL-3.0.txt" target="_blank" rel="noopener">AGPL-3.0.txt</a>
                </div>
              </div>
              <pre class="license-text" id="license-agpl" data-license-url="/licenses/AGPL-3.0.txt" tabindex="0" aria-label="GNU Affero General Public License v3.0 全文">読み込み中…</pre>
            </section>
          </div>
        </section>
      </div>
    </main>`;
  bindTopbar();
  const settingsServerVersionEl = document.getElementById('settings-server-version');
  if (settingsServerVersionEl) {
    fetch('/api/v1/version', { credentials: 'same-origin', cache: 'no-store' })
      .then(async (res) => {
        observeVersionResponse(res);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const data = await res.json();
        const serverVersion = normalizeAppVersion(data?.version) || normalizeAppVersion(res.headers.get('X-App-Version'));
        if (version !== renderSeq) return;
        settingsServerVersionEl.textContent = serverVersion || '不明';
      })
      .catch(() => {
        if (version !== renderSeq) return;
        settingsServerVersionEl.textContent = '取得できません';
      });
  }
  const defaultFontSelect = document.getElementById('settings-default-text-font');
  if (defaultFontSelect) {
    defaultFontSelect.value = loadDefaultTextFont();
    defaultFontSelect.addEventListener('change', () => saveDefaultTextFont(defaultFontSelect.value));
  }
  const stylusPriorityInput = document.getElementById('settings-stylus-priority');
  if (stylusPriorityInput) {
    stylusPriorityInput.addEventListener('change', () => saveStylusPriority(stylusPriorityInput.checked));
  }
  const licensePanel = document.getElementById('settings-panel-license');
  let licenseLoadStarted = false;
  let licenseLoaded = false;
  const loadLicenseTexts = async () => {
    if (!licensePanel || licenseLoadStarted) return;
    licenseLoadStarted = true;
    const blocks = Array.from(licensePanel.querySelectorAll('.license-text[data-license-url]'));
    await Promise.all(blocks.map(async (pre) => {
      try {
        const res = await fetch(pre.dataset.licenseUrl, { credentials: 'same-origin' });
        observeVersionResponse(res);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        pre.textContent = await res.text();
      } catch (e) {
        pre.textContent = `ライセンス文を読み込めませんでした: ${e.message || e}`;
      }
    }));
    licenseLoaded = true;
  };
  const benchmarkBtn = document.getElementById('benchmark-run');
  const benchmarkStatus = document.getElementById('benchmark-status');
  const benchmarkError = document.getElementById('benchmark-error');
  const benchmarkResults = document.getElementById('benchmark-results');
  const summarizeDurations = (values) => {
    const sorted = [...values].sort((a, b) => a - b);
    const min = sorted[0];
    const max = sorted[sorted.length - 1];
    const avg = sorted.reduce((sum, value) => sum + value, 0) / sorted.length;
    const median = sorted.length % 2
      ? sorted[(sorted.length - 1) / 2]
      : (sorted[sorted.length / 2 - 1] + sorted[sorted.length / 2]) / 2;
    return { min, median, max, avg };
  };
  const measurePayload = async (url, expectedBytes) => {
    const start = performance.now();
    const res = await fetch(url, { credentials: 'same-origin', cache: 'no-store' });
    observeVersionResponse(res);
    const ttfb = Math.max(0.1, performance.now() - start);
    if (!res.ok) throw new Error(`ペイロード取得 HTTP ${res.status}`);
    let size = 0;
    if (res.body?.getReader) {
      const reader = res.body.getReader();
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        if (value?.byteLength) size += value.byteLength;
      }
    } else {
      const buffer = await res.arrayBuffer();
      size = buffer.byteLength;
    }
    const total = Math.max(0.1, performance.now() - start);
    if (size !== expectedBytes) throw new Error(`ペイロードサイズが不一致です: ${size} / ${expectedBytes}`);
    return { ttfb, transfer: Math.max(0.1, total - ttfb), total };
  };
  const runBenchmark = async () => {
    if (!benchmarkBtn) return;
    benchmarkBtn.disabled = true;
    if (benchmarkStatus) benchmarkStatus.textContent = '計測中…';
    if (benchmarkError) benchmarkError.textContent = '';
    benchmarkResults?.classList.add('hidden');
    try {
      const apiTimes = [];
      for (let i = 0; i < 10; i++) {
        const start = performance.now();
        const url = `/api/v1/version?_=${Date.now()}-${i}-${randomToken()}`;
        const res = await fetch(url, { credentials: 'same-origin', cache: 'no-store' });
        observeVersionResponse(res);
        await res.text();
        if (!res.ok) throw new Error(`API RTT HTTP ${res.status}`);
        apiTimes.push(performance.now() - start);
      }
      const api = summarizeDurations(apiTimes);
      const setText = (id, text) => {
        const el = document.getElementById(id);
        if (el) el.textContent = text;
      };
      setText('bench-api-min', `${api.min.toFixed(1)} ms`);
      setText('bench-api-median', `${api.median.toFixed(1)} ms`);
      setText('bench-api-avg', `${api.avg.toFixed(1)} ms`);
      setText('bench-api-max', `${api.max.toFixed(1)} ms`);
      setText('bench-api-jitter', `${(api.max - api.min).toFixed(1)} ms`);

      const payloadBytes = 1048576;
      const payloadSamples = [];
      for (let i = 0; i < 3; i++) {
        const url = `/api/v1/bench/payload?bytes=${payloadBytes}&_=${Date.now()}-${i}-${randomToken()}`;
        const sample = await measurePayload(url, payloadBytes);
        if (i > 0) payloadSamples.push(sample);
      }
      const ttfb = summarizeDurations(payloadSamples.map((sample) => sample.ttfb));
      const transfer = summarizeDurations(payloadSamples.map((sample) => sample.transfer));
      const total = summarizeDurations(payloadSamples.map((sample) => sample.total));
      const payloadSpeedKb = (payloadBytes / 1024) / (transfer.median / 1000);
      setText('bench-payload-status', '取得成功（3回中2回を集計）');
      setText('bench-payload-ttfb-median', `${ttfb.median.toFixed(1)} ms`);
      setText('bench-payload-ttfb-min', `${ttfb.min.toFixed(1)} ms`);
      setText('bench-payload-ttfb-max', `${ttfb.max.toFixed(1)} ms`);
      setText('bench-payload-transfer-median', `${transfer.median.toFixed(1)} ms`);
      setText('bench-payload-transfer-min', `${transfer.min.toFixed(1)} ms`);
      setText('bench-payload-transfer-max', `${transfer.max.toFixed(1)} ms`);
      setText('bench-payload-total-median', `${total.median.toFixed(1)} ms`);
      setText('bench-payload-total-min', `${total.min.toFixed(1)} ms`);
      setText('bench-payload-total-max', `${total.max.toFixed(1)} ms`);
      setText('bench-payload-speed', `${payloadSpeedKb.toFixed(1)} KB/s`);

      let books = state.books || [];
      if (!books.length) {
        try {
          const data = await api('/api/v1/books?sort=title');
          books = data.books || [];
        } catch { books = []; }
      }
      if (books.length) {
        const book = books[0];
        const imageUrl = `/api/v1/books/${encodeURIComponent(book.id)}/pages/${pageNumberFromIndex(0)}/image?w=400&_=${Date.now()}-${randomToken()}`;
        const start = performance.now();
        const res = await fetch(imageUrl, { credentials: 'same-origin', cache: 'no-store' });
        observeVersionResponse(res);
        if (!res.ok) throw new Error(`画像取得 HTTP ${res.status}`);
        const imageTtfb = Math.max(0.1, performance.now() - start);
        const blob = await res.blob();
        const elapsed = Math.max(0.1, performance.now() - start);
        const transfer = Math.max(0.1, elapsed - imageTtfb);
        const sizeKb = blob.size / 1024;
        const speedKb = sizeKb / (transfer / 1000);
        setText('bench-image-status', '取得成功');
        setText('bench-image-ttfb', `${imageTtfb.toFixed(1)} ms`);
        setText('bench-image-transfer', `${transfer.toFixed(1)} ms`);
        setText('bench-image-time', `${elapsed.toFixed(1)} ms`);
        setText('bench-image-size', `${sizeKb.toFixed(1)} KB`);
        setText('bench-image-speed', `${speedKb.toFixed(1)} KB/s`);
      } else {
        setText('bench-image-status', '蔵書がないためスキップ');
        setText('bench-image-ttfb', '—');
        setText('bench-image-transfer', '—');
        setText('bench-image-time', '—');
        setText('bench-image-size', '—');
        setText('bench-image-speed', '—');
      }
      benchmarkResults?.classList.remove('hidden');
      if (benchmarkStatus) benchmarkStatus.textContent = '計測完了';
    } catch (e) {
      if (benchmarkError) benchmarkError.textContent = `計測に失敗しました: ${e.message || e}`;
      if (benchmarkStatus) benchmarkStatus.textContent = '';
    } finally {
      benchmarkBtn.disabled = false;
    }
  };
  benchmarkBtn?.addEventListener('click', runBenchmark);

  const cacheListEl = document.getElementById('cache-book-list');
  const cacheSummaryEl = document.getElementById('cache-summary');
  const cacheStatusEl = document.getElementById('cache-status');
  const cacheSettingsStatusEl = document.getElementById('cache-settings-status');
  const cacheStorageEstimateEl = document.getElementById('cache-storage-estimate');
  const cachePersistStatusEl = document.getElementById('cache-persist-status');
  const updateStorageEstimate = async () => {
    if (!cacheStorageEstimateEl) return;
    if (!navigator.storage?.estimate) {
      cacheStorageEstimateEl.textContent = 'このブラウザは保存領域の推定に対応していません。';
      return;
    }
    try {
      const estimate = await navigator.storage.estimate();
      cacheStorageEstimateEl.textContent = `使用量 ${formatByteSize(estimate.usage || 0)} / 割当 ${formatByteSize(estimate.quota || 0)}`;
    } catch {
      cacheStorageEstimateEl.textContent = '保存領域を取得できませんでした。';
    }
  };
  const updatePersistedStatus = async () => {
    if (!cachePersistStatusEl) return;
    if (!navigator.storage?.persisted) {
      cachePersistStatusEl.textContent = '永続化状態を確認できません。';
      return;
    }
    try {
      const persisted = await navigator.storage.persisted();
      cachePersistStatusEl.textContent = persisted ? '現在: 永続化済み' : '現在: 未永続化';
    } catch {
      cachePersistStatusEl.textContent = '';
    }
  };
  const refreshCachePanel = () => {
    if (cacheListEl) {
      cacheListEl.innerHTML = '';
      const meta = loadLowResMeta();
      const books = Object.values(meta.books)
        .filter((book) => (cachedQualityCount(book, 'low') + cachedQualityCount(book, 'high')) > 0)
        .sort((a, b) => b.lastUsedAt - a.lastUsedAt);
      const totalBytes = books.reduce((sum, book) => sum + (Number(book.totalBytes) || 0), 0);
      const settings = loadLowResCacheSettings();
      if (cacheSummaryEl) {
        cacheSummaryEl.textContent = `合計 ${formatByteSize(totalBytes)} / ${books.length} 冊（上限 ${settings.maxMiB} MiB）`;
      }
      const staleBtn = document.getElementById('cache-delete-stale');
      if (staleBtn) staleBtn.textContent = `最近使っていない本のキャッシュを削除（${settings.staleDays}日以上）`;
      if (!books.length) {
        const empty = document.createElement('p');
        empty.className = 'muted empty-inline';
        empty.textContent = 'キャッシュされた本はありません。';
        cacheListEl.append(empty);
      } else {
        for (const book of books) {
          const row = document.createElement('div');
          row.className = 'cache-book-row';
          row.dataset.bookId = book.bookId;
          const main = document.createElement('div');
          main.className = 'cache-book-main';
          const title = document.createElement('div');
          title.className = 'cache-book-title';
          title.textContent = book.title || '無題';
          const metaLine = document.createElement('div');
          metaLine.className = 'muted cache-book-meta';
          metaLine.textContent = `最終使用 ${formatDate(new Date(book.lastUsedAt).toISOString())}`;
          main.append(title, metaLine);
          const qualities = document.createElement('div');
          qualities.className = 'cache-book-qualities';
          for (const quality of CACHE_QUALITIES) {
            const count = cachedQualityCount(book, quality);
            const bytes = cachedQualityBytes(book, quality);
            const qRow = document.createElement('div');
            qRow.className = 'cache-quality-row';
            qRow.dataset.cacheQuality = quality;
            const info = document.createElement('span');
            info.textContent = `${CACHE_QUALITY_LABEL[quality]}: ${count} / ${book.totalPages || count} ページ · ${formatByteSize(bytes)}`;
            const del = document.createElement('button');
            del.type = 'button';
            del.className = 'danger';
            del.setAttribute('data-delete-book-cache', book.bookId);
            del.setAttribute('data-cache-quality', quality);
            del.textContent = '削除';
            del.disabled = count === 0;
            qRow.append(info, del);
            qualities.append(qRow);
          }
          main.append(qualities);
          row.append(main);
          cacheListEl.append(row);
        }
      }
    }
    void updateStorageEstimate();
    void updatePersistedStatus();
  };
  cacheListEl?.addEventListener('click', (ev) => {
    const btn = ev.target.closest?.('[data-delete-book-cache]');
    if (!btn) return;
    const bookId = btn.getAttribute('data-delete-book-cache') || '';
    const quality = btn.getAttribute('data-cache-quality') || 'low';
    const book = loadLowResMeta().books[bookId];
    const label = CACHE_QUALITY_LABEL[quality] || quality;
    openConfirmModal({
      title: 'キャッシュを削除',
      message: `「${book?.title || '無題'}」の${label}キャッシュを削除しますか？`,
      confirmLabel: '削除する',
      onConfirm: async () => {
        await deleteQualityLowResCache(bookId, quality);
        refreshCachePanel();
        if (cacheStatusEl) cacheStatusEl.textContent = `${label}キャッシュを削除しました。`;
      },
    });
  });
  document.getElementById('cache-delete-stale')?.addEventListener('click', () => {
    const settings = loadLowResCacheSettings();
    openConfirmModal({
      title: '未使用キャッシュを削除',
      message: `${settings.staleDays}日以上使われていない本の低画質キャッシュを削除しますか？`,
      confirmLabel: '削除する',
      onConfirm: async () => {
        const count = await deleteStaleLowResCache();
        refreshCachePanel();
        if (cacheStatusEl) cacheStatusEl.textContent = count > 0 ? `${count} 冊のキャッシュを削除しました。` : '削除対象はありませんでした。';
      },
    });
  });
  document.getElementById('cache-clear-all')?.addEventListener('click', () => {
    openConfirmModal({
      title: 'すべてのキャッシュを削除',
      message: 'すべての低画質キャッシュとメタデータを削除しますか？',
      confirmLabel: 'すべて削除',
      onConfirm: async () => {
        await clearLowResCache();
        refreshCachePanel();
        if (cacheStatusEl) cacheStatusEl.textContent = 'すべてのキャッシュを削除しました。';
      },
    });
  });
  document.getElementById('cache-settings-form')?.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const maxInput = document.getElementById('cache-max-mib');
    const staleInput = document.getElementById('cache-stale-days');
    const maxMiB = Number(maxInput?.value);
    const staleDays = Number(staleInput?.value);
    if (!Number.isFinite(maxMiB) || maxMiB < MIN_LOWRES_MAX_MIB || maxMiB > MAX_LOWRES_MAX_MIB || !Number.isFinite(staleDays) || staleDays < MIN_LOWRES_STALE_DAYS || staleDays > MAX_LOWRES_STALE_DAYS) {
      if (cacheSettingsStatusEl) cacheSettingsStatusEl.textContent = `上限は ${MIN_LOWRES_MAX_MIB}〜${MAX_LOWRES_MAX_MIB} MiB、未使用日数は ${MIN_LOWRES_STALE_DAYS}〜${MAX_LOWRES_STALE_DAYS} 日で入力してください。`;
      return;
    }
    const saved = saveLowResCacheSettings({ maxMiB, staleDays: Math.round(staleDays) });
    if (maxInput) maxInput.value = String(saved.maxMiB);
    if (staleInput) staleInput.value = String(saved.staleDays);
    await evictLowResCache();
    refreshCachePanel();
    if (cacheSettingsStatusEl) cacheSettingsStatusEl.textContent = '保存しました。上限を再評価しました。';
  });
  document.getElementById('cache-persist-btn')?.addEventListener('click', async () => {
    const btn = document.getElementById('cache-persist-btn');
    if (btn) btn.disabled = true;
    try {
      if (!navigator.storage?.persist) {
        if (cachePersistStatusEl) cachePersistStatusEl.textContent = 'このブラウザは永続化 API に対応していません。';
        return;
      }
      const granted = await navigator.storage.persist();
      if (cachePersistStatusEl) cachePersistStatusEl.textContent = granted ? '永続化が許可されました。' : '永続化は許可されませんでした。';
    } catch (e) {
      if (cachePersistStatusEl) cachePersistStatusEl.textContent = `永続化のリクエストに失敗しました: ${e?.message || e}`;
    } finally {
      if (btn) btn.disabled = false;
    }
  });
  const onLowResCacheChanged = () => {
    if (!document.getElementById('cache-book-list')) {
      window.removeEventListener('nekono-lowres-cache-changed', onLowResCacheChanged);
      return;
    }
    refreshCachePanel();
  };
  window.addEventListener('nekono-lowres-cache-changed', onLowResCacheChanged);

  const settingsTabs = Array.from(document.querySelectorAll('[role="tab"][data-settings-tab]'));
  const scrollSettingsTabIntoView = (tab) => {
    const list = tab.closest('.settings-tabs');
    if (!list) return;
    const listRect = list.getBoundingClientRect();
    const tabRect = tab.getBoundingClientRect();
    const scrollLeft = list.scrollLeft;
    const contentLeft = tabRect.left - listRect.left + scrollLeft;
    const contentRight = tabRect.right - listRect.left + scrollLeft;
    const viewWidth = list.clientWidth;
    const margin = 6;
    const tabWidth = contentRight - contentLeft;
    let next = scrollLeft;
    if (tabWidth >= viewWidth - margin * 2) {
      next = contentLeft - margin;
    } else if (contentLeft < scrollLeft + margin) {
      next = contentLeft - margin;
    } else if (contentRight > scrollLeft + viewWidth - margin) {
      next = contentRight - viewWidth + margin;
    }
    const maxScroll = Math.max(0, list.scrollWidth - viewWidth);
    next = Math.max(0, Math.min(maxScroll, Math.round(next)));
    const previousBehavior = list.style.scrollBehavior;
    list.style.scrollBehavior = 'auto';
    list.scrollLeft = next;
    list.style.scrollBehavior = previousBehavior;
  };
  const selectSettingsTab = (name, { focus = false } = {}) => {
    const selectedTab = settingsTabs.find((tab) => tab.dataset.settingsTab === name) || settingsTabs[0];
    if (!selectedTab) return;
    for (const tab of settingsTabs) {
      const selected = tab === selectedTab;
      tab.setAttribute('aria-selected', String(selected));
      tab.tabIndex = selected ? 0 : -1;
      const panel = document.getElementById(tab.getAttribute('aria-controls') || '');
      if (panel) panel.hidden = !selected;
    }
    if (focus) selectedTab.focus({ preventScroll: true });
    scrollSettingsTabIntoView(selectedTab);
    if (selectedTab.dataset.settingsTab === 'license' && !licenseLoaded) void loadLicenseTexts();
    if (selectedTab.dataset.settingsTab === 'cache') {
      refreshCachePanel();
      void reconcileLowResCache().then(() => refreshCachePanel()).catch(() => {});
    }
  };
  settingsTabs.forEach((tab, index) => {
    tab.addEventListener('click', () => selectSettingsTab(tab.dataset.settingsTab));
    tab.addEventListener('keydown', (ev) => {
      let nextIndex = -1;
      if (ev.key === 'ArrowRight') nextIndex = (index + 1) % settingsTabs.length;
      else if (ev.key === 'ArrowLeft') nextIndex = (index - 1 + settingsTabs.length) % settingsTabs.length;
      else if (ev.key === 'Home') nextIndex = 0;
      else if (ev.key === 'End') nextIndex = settingsTabs.length - 1;
      if (nextIndex < 0) return;
      ev.preventDefault();
      selectSettingsTab(settingsTabs[nextIndex].dataset.settingsTab, { focus: true });
    });
  });
  selectSettingsTab('general');
  const errorEl = document.getElementById('passkey-error');
  const statusEl = document.getElementById('passkey-status');
  const renderList = () => {
    const listEl = document.getElementById('passkey-list');
    listEl.innerHTML = passkeyListHtml(passkeys);
    listEl.querySelectorAll('[data-delete-passkey]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('data-delete-passkey');
        const pk = passkeys.find((p) => p.id === id);
        openConfirmModal({
          title: 'パスキーを削除',
          message: `「${pk?.label || '名称未設定'}」を削除しますか？`,
          confirmLabel: '削除する',
          onConfirm: async () => {
            await api(`/api/v1/auth/passkeys/${encodeURIComponent(id)}`, { method: 'DELETE' });
            passkeys = passkeys.filter((p) => p.id !== id);
            renderList();
            statusEl.textContent = 'パスキーを削除しました。';
          },
        });
      });
    });
  };
  renderList();
  document.getElementById('passkey-form')?.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    errorEl.textContent = '';
    statusEl.textContent = '';
    const input = document.getElementById('passkey-label');
    const btn = document.getElementById('register-passkey');
    const label = input.value.trim();
    btn.disabled = true;
    try {
      await registerPasskey(label);
      const data = await api('/api/v1/auth/passkeys');
      passkeys = data.passkeys || [];
      renderList();
      input.value = '';
      statusEl.textContent = 'パスキーを追加しました。';
    } catch (e) {
      errorEl.textContent = e.message || 'パスキー登録に失敗しました';
    } finally {
      btn.disabled = false;
    }
  });
}

function setView(view) {
  state.view = view === 'list' ? 'list' : 'grid';
  try { localStorage.setItem(VIEW_KEY, state.view); } catch {}
  renderLibrary();
}

function tagsHtml(tags) {
  return tags?.length ? `<div class="book-tags">${tags.map((t) => `<span class="badge">${escapeHtml(t)}</span>`).join(' ')}</div>` : '';
}

function bookCardHtml(b) {
  const href = viewerDocHash(b.id, 0);
  const legacy = !!b.legacy_pdf_background;
  const legacyNotice = legacy ? '<div class="legacy-notice" role="note">旧形式の本です。削除して取り込み直してください</div>' : '';
  const menuButton = `<button type="button" class="book-menu-btn" aria-label="${escapeHtml(b.title)} の操作メニュー" title="操作メニュー" aria-haspopup="menu" aria-expanded="false" data-book-menu="${escapeHtml(b.id)}">⋯</button>`;
  if (state.view === 'list') {
    return `
      <article class="book-card book-row${legacy ? ' book-legacy' : ''}" data-book-id="${escapeHtml(b.id)}"${legacy ? ' data-legacy-pdf="true"' : ''}>
        <a class="book-card-link" href="${escapeHtml(href)}">
          ${legacy ? '<div class="book-thumb book-thumb-legacy" aria-hidden="true">旧形式</div>' : `<img class="book-thumb" loading="lazy" src="${escapeHtml(`/api/v1/books/${encodeURIComponent(b.id)}/pages/${pageNumberFromIndex(0)}/image?w=120`)}" alt="">`}
          <div class="row-main">
            <div class="title">${escapeHtml(b.title)}</div>
            <div class="row-meta">
              <span>${escapeHtml(b.author || '著者不明')}</span>
              <span>${escapeHtml(b.page_count)} ページ</span>
            </div>
            ${legacyNotice}
            ${tagsHtml(b.tags)}
          </div>
        </a>
        ${menuButton}
      </article>`;
  }
  return `
    <article class="book-card${legacy ? ' book-legacy' : ''}" data-book-id="${escapeHtml(b.id)}"${legacy ? ' data-legacy-pdf="true"' : ''}>
      <a class="book-card-link" href="${escapeHtml(href)}">
        ${legacy ? '<div class="book-thumb book-thumb-legacy" aria-hidden="true">旧形式</div>' : `<img loading="lazy" src="${escapeHtml(`/api/v1/books/${encodeURIComponent(b.id)}/pages/${pageNumberFromIndex(0)}/image?w=400`)}" alt="">`}
        <div class="meta">
          <div class="title">${escapeHtml(b.title)}</div>
          <div class="sub">${escapeHtml(b.author || '著者不明')} · ${escapeHtml(b.page_count)} ページ</div>
          ${legacyNotice}
          ${tagsHtml(b.tags)}
        </div>
      </a>
      ${menuButton}
    </article>`;
}

async function renderLibrary() {
  const version = ++renderSeq;
  document.title = 'nekono-library';
  closeContextMenu();
  const params = new URLSearchParams();
  if (state.folder) params.set('folder', state.folder);
  if (state.tag) params.set('tag', state.tag);
  let books = [], folders = [], tags = [], hits = [];
  try {
    if (state.q) {
      const sp = new URLSearchParams();
      sp.set('q', state.q);
      sp.set('limit', '50');
      if (state.folder) sp.set('folder', state.folder);
      if (state.tag) sp.set('tag', state.tag);
      const [sr, f, t] = await Promise.all([
        api(`/api/v1/search?${sp.toString()}`),
        api('/api/v1/folders'),
        api('/api/v1/tags'),
      ]);
      hits = sr.hits || [];
      folders = f.folders || [];
      tags = t.tags || [];
    } else {
      params.set('sort', 'title');
      const [b, f, t] = await Promise.all([
        api(`/api/v1/books?${params.toString()}`),
        api('/api/v1/folders'),
        api('/api/v1/tags'),
      ]);
      books = b.books || [];
      folders = f.folders || [];
      tags = t.tags || [];
    }
  } catch (e) {
    if (version !== renderSeq) return;
    root.innerHTML = `${topbarHtml()}<div class="loading">読み込みに失敗しました: ${escapeHtml(e.message)}</div>`;
    bindTopbar();
    return;
  }
  if (version !== renderSeq) return;
  state.books = books; state.folders = folders; state.tags = tags; state.hits = hits;
  const gridPressed = state.view === 'grid';
  root.innerHTML = `
    ${topbarHtml()}
    <div class="layout">
      <aside class="sidebar">
        <h2>フォルダ</h2>
        <ul class="folder-list">
          <li><button class="${!state.folder ? 'active' : ''}" data-folder="">すべて</button></li>
          ${folderTreeHtml(folders, state.folder)}
        </ul>
        <div class="panel-section">
          <h2>タグ</h2>
          <div class="tag-cloud">
            ${tags.map((t) => `<button class="${state.tag === t.name ? 'active' : ''}" data-tag="${escapeHtml(t.name)}">${escapeHtml(t.name)} <span class="muted">${escapeHtml(t.count)}</span></button>`).join('') || '<span class="muted">タグはありません</span>'}
          </div>
        </div>
      </aside>
      <main>
        <div class="library-toolbar">
          <div class="search-box">
            <input id="search-input" type="search" placeholder="蔵書・本文を検索" value="${escapeHtml(state.q)}">
            <button id="search-button" type="button">検索</button>
          </div>
          <div class="view-toggle" role="group" aria-label="表示切替">
            <button type="button" id="view-grid" class="icon-button ${gridPressed ? 'active' : ''}" aria-label="書影グリッド表示" title="書影グリッド表示" aria-pressed="${gridPressed}">${ICON.grid}</button>
            <button type="button" id="view-list" class="icon-button ${!gridPressed ? 'active' : ''}" aria-label="リスト表示" title="リスト表示" aria-pressed="${!gridPressed}">${ICON.list}</button>
          </div>
        </div>
        <div class="drophint" id="dropzone">ここに PDF / .goodnotes / スキャン本 ZIP をドロップしてアップロード</div>
        ${state.q ? `
          <h2>検索結果: ${escapeHtml(hits.length)} 件</h2>
          ${hits.length ? `<div class="search-results">${hits.map((h) => `
            <a class="search-hit" href="${escapeHtml(safeViewerHref(h.viewer_url))}">
              <div class="search-title">${escapeHtml(h.book_title)} <span class="muted">p.${escapeHtml(displayPageNumber(h.page))}</span></div>
              <div class="search-snippet">${escapeHtml(h.snippet || h.text || '')}</div>
              <div class="muted">${escapeHtml(h.viewer_url)}</div>
            </a>`).join('')}</div>` : '<div class="empty">一致する本文はありません。</div>'}
        ` : (books.length ? (state.view === 'list'
          ? `<div class="book-list" id="book-list">${books.map(bookCardHtml).join('')}</div>`
          : `<div class="book-grid" id="book-grid">${books.map(bookCardHtml).join('')}</div>`)
          : '<div class="empty">該当する蔵書はありません。アップロードするか条件を変えてください。</div>')}
      </main>
    </div>
    <button id="upload-button" type="button" class="fab" aria-label="アップロード" title="アップロード">+</button>`;
  bindTopbar();
  document.querySelectorAll('[data-folder]').forEach((el) => {
    el.addEventListener('click', () => {
      const id = el.getAttribute('data-folder');
      if (id) location.hash = `#/lib/${encodeURIComponent(id)}`;
      else location.hash = '#/';
    });
  });
  document.querySelectorAll('[data-tag]').forEach((el) => {
    el.addEventListener('click', () => {
      const name = el.getAttribute('data-tag');
      state.tag = state.tag === name ? null : name;
      renderLibrary();
    });
  });
  const search = document.getElementById('search-input');
  const runSearch = () => { state.q = search.value.trim(); renderLibrary(); };
  search?.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter') runSearch();
  });
  document.getElementById('search-button')?.addEventListener('click', runSearch);
  document.getElementById('view-grid')?.addEventListener('click', () => {
    if (state.view !== 'grid') setView('grid');
  });
  document.getElementById('view-list')?.addEventListener('click', () => {
    if (state.view !== 'list') setView('list');
  });
  document.getElementById('upload-button')?.addEventListener('click', () => {
    const input = document.createElement('input');
    input.type = 'file';
    input.accept = '.pdf,.goodnotes,.zip,application/pdf';
    input.addEventListener('change', () => { if (input.files[0]) openUploadModal(input.files[0]); });
    input.click();
  });
  document.querySelectorAll('.book-card').forEach((card) => {
    const bookId = card.getAttribute('data-book-id');
    const getBook = () => state.books.find((b) => b.id === bookId);
    const menuBtn = card.querySelector('.book-menu-btn');
    let longPressGesture = null;
    let longPressSeq = 0;
    let suppressClickUntil = 0;
    const endLongPress = (gesture = null) => {
      if (!longPressGesture) return;
      if (gesture && longPressGesture !== gesture) return;
      const current = longPressGesture;
      longPressGesture = null;
      if (current.timer) clearTimeout(current.timer);
      current.controller.abort();
    };
    card.addEventListener('contextmenu', (ev) => {
      const book = getBook();
      if (!book) return;
      ev.preventDefault();
      endLongPress();
      openContextMenu(book, { x: ev.clientX, y: ev.clientY, anchorEl: menuBtn });
    });
    card.addEventListener('pointerdown', (ev) => {
      if (ev.pointerType !== 'touch' && ev.pointerType !== 'pen') return;
      const book = getBook();
      if (!book) return;
      endLongPress();
      const startX = ev.clientX;
      const startY = ev.clientY;
      const controller = new AbortController();
      const gesture = { id: ++longPressSeq, controller, timer: 0, startX, startY };
      longPressGesture = gesture;
      gesture.timer = setTimeout(() => {
        if (longPressGesture !== gesture) return;
        longPressGesture = null;
        gesture.controller.abort();
        suppressClickUntil = Date.now() + 700;
        openContextMenu(book, { x: startX, y: startY, anchorEl: menuBtn });
      }, 500);
      const signal = controller.signal;
      card.addEventListener('pointermove', (moveEv) => {
        if (longPressGesture !== gesture) return;
        if (Math.hypot(moveEv.clientX - startX, moveEv.clientY - startY) > 10) endLongPress(gesture);
      }, { passive: true, signal });
      card.addEventListener('pointerup', () => endLongPress(gesture), { signal });
      card.addEventListener('pointercancel', () => endLongPress(gesture), { signal });
      card.addEventListener('pointerleave', () => endLongPress(gesture), { signal });
    });
    card.addEventListener('click', (ev) => {
      if (Date.now() < suppressClickUntil) {
        ev.preventDefault();
        ev.stopPropagation();
      }
    }, true);
    menuBtn?.addEventListener('click', (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      const book = getBook();
      if (!book) return;
      openContextMenu(book, { anchorEl: menuBtn, anchorPosition: true });
    });
  });
  const dz = document.getElementById('dropzone');
  ['dragenter', 'dragover'].forEach((ev) => dz?.addEventListener(ev, (e) => { e.preventDefault(); dz.classList.add('drag'); }));
  ['dragleave', 'drop'].forEach((ev) => dz?.addEventListener(ev, (e) => { e.preventDefault(); dz.classList.remove('drag'); }));
  dz?.addEventListener('drop', (e) => {
    const f = e.dataTransfer?.files?.[0];
    if (f) openUploadModal(f);
  });
}

let ctxMenu = null;
function closeContextMenu() {
  if (!ctxMenu) return;
  const { el, cleanup } = ctxMenu;
  ctxMenu = null;
  cleanup();
  el.remove();
}

function openContextMenu(book, opts = {}) {
  closeContextMenu();
  const menu = document.createElement('div');
  menu.className = 'context-menu';
  menu.id = 'book-context-menu';
  menu.setAttribute('role', 'menu');
  menu.setAttribute('aria-label', `${book.title} の操作`);
  menu.innerHTML = `
    <button type="button" role="menuitem" data-action="open">開く</button>
    <button type="button" role="menuitem" data-action="edit">情報を編集</button>
    <button type="button" role="menuitem" data-action="export">PDF を書き出す</button>
    <div class="menu-sep" role="separator"></div>
    <button type="button" role="menuitem" data-action="cache-low">低画質をすべてキャッシュ</button>
    <button type="button" role="menuitem" data-action="cache-high">高画質をすべてキャッシュ</button>
    <div class="menu-sep" role="separator"></div>
    <button type="button" role="menuitem" class="menu-danger" data-action="delete">削除</button>`;
  document.body.appendChild(menu);
  const items = [...menu.querySelectorAll('[role="menuitem"]')];
  const anchor = opts.anchorEl || null;
  const rootStyle = getComputedStyle(document.documentElement);
  const safe = (name) => {
    const value = parseFloat(rootStyle.getPropertyValue(name));
    return Number.isFinite(value) ? value : 0;
  };
  const bounds = {
    left: safe('--safe-left') + 8,
    right: window.innerWidth - safe('--safe-right') - 8,
    top: safe('--safe-top') + 8,
    bottom: window.innerHeight - safe('--safe-bottom') - 8,
  };
  const maxW = Math.max(120, bounds.right - bounds.left);
  const maxH = Math.max(120, bounds.bottom - bounds.top);
  menu.style.maxWidth = `${maxW}px`;
  menu.style.maxHeight = `${maxH}px`;
  const mw = Math.min(menu.offsetWidth, maxW);
  const mh = Math.min(menu.offsetHeight, maxH);
  let left = opts.x ?? 0;
  let top = opts.y ?? 0;
  if (opts.anchorPosition && anchor) {
    const r = anchor.getBoundingClientRect();
    left = r.right - mw;
    top = r.bottom + 4;
    if (top + mh > bounds.bottom) top = r.top - mh - 4;
    if (left < bounds.left) left = r.left;
  } else {
    if (left + mw > bounds.right) left = left - mw;
    if (top + mh > bounds.bottom) top = top - mh;
  }
  left = Math.min(Math.max(bounds.left, left), Math.max(bounds.left, bounds.right - mw));
  top = Math.min(Math.max(bounds.top, top), Math.max(bounds.top, bounds.bottom - mh));
  menu.style.left = `${left}px`;
  menu.style.top = `${top}px`;
  if (anchor) anchor.setAttribute('aria-expanded', 'true');
  const onDocPointer = (ev) => { if (!menu.contains(ev.target)) closeContextMenu(); };
  const onDocKey = (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      closeContextMenu();
      anchor?.focus();
    }
  };
  const onResize = () => closeContextMenu();
  const cleanup = () => {
    document.removeEventListener('pointerdown', onDocPointer, true);
    document.removeEventListener('keydown', onDocKey, true);
    window.removeEventListener('resize', onResize);
    if (anchor && anchor.isConnected) anchor.setAttribute('aria-expanded', 'false');
  };
  ctxMenu = { el: menu, cleanup };
  document.addEventListener('pointerdown', onDocPointer, true);
  document.addEventListener('keydown', onDocKey, true);
  window.addEventListener('resize', onResize);
  menu.addEventListener('keydown', (ev) => {
    const idx = items.indexOf(document.activeElement);
    if (ev.key === 'ArrowDown') {
      ev.preventDefault();
      items[(idx + 1 + items.length) % items.length]?.focus();
    } else if (ev.key === 'ArrowUp') {
      ev.preventDefault();
      items[(idx - 1 + items.length) % items.length]?.focus();
    } else if (ev.key === 'Home') {
      ev.preventDefault();
      items[0]?.focus();
    } else if (ev.key === 'End') {
      ev.preventDefault();
      items[items.length - 1]?.focus();
    } else if (ev.key === 'Tab') {
      closeContextMenu();
    }
  });
  menu.addEventListener('click', (ev) => {
    const btn = ev.target.closest('[role="menuitem"]');
    if (!btn) return;
    const action = btn.getAttribute('data-action');
    closeContextMenu();
    if (action === 'open') {
      location.hash = viewerDocHash(book.id, 0);
    } else if (action === 'edit') {
      openBookEditModal(book);
    } else if (action === 'export') {
      openExportModal(book);
    } else if (action === 'cache-low') {
      void ensureBookPageCache(book.id, book.title, book.page_count, 'low', { notifyCached: true });
    } else if (action === 'cache-high') {
      openConfirmModal({
        title: '高画質をすべてキャッシュ',
        message: `「${book.title}」の全 ${book.page_count} ページを高画質（w=1600）でキャッシュします。容量を多く使います。よろしいですか？`,
        confirmLabel: 'キャッシュする',
        onConfirm: async () => {
          void ensureBookPageCache(book.id, book.title, book.page_count, 'high', { notifyCached: true });
        },
      });
    } else if (action === 'delete') {
      openConfirmModal({
        title: '蔵書を削除',
        message: `「${book.title}」を削除しますか？この操作は取り消せません。`,
        confirmLabel: '削除する',
        onConfirm: async () => {
          await deleteBookAndLocalData(book.id);
          state.books = state.books.filter((b) => b.id !== book.id);
          state.hits = state.hits.filter((h) => h.book_id !== book.id);
          await renderLibrary();
        },
      });
    }
  });
  items[0]?.focus({ preventScroll: true });
}

function folderOptionsHtml(nodes, selectedId, depth = 0, parentPath = '') {
  return (nodes || []).map((f) => {
    const path = parentPath ? `${parentPath} / ${f.name}` : f.name;
    const indent = depth ? '\u3000'.repeat(depth) : '';
    const selected = f.id === selectedId ? ' selected' : '';
    return `<option value="${escapeHtml(f.id)}"${selected}>${escapeHtml(indent + path)}</option>${folderOptionsHtml(f.children, selectedId, depth + 1, path)}`;
  }).join('');
}

function openBookEditModal(book) {
  const backdrop = document.createElement('div');
  backdrop.className = 'modal-backdrop';
  backdrop.innerHTML = `
    <div class="modal edit-modal" role="dialog" aria-modal="true" aria-labelledby="edit-modal-title">
      <h2 id="edit-modal-title">情報を編集</h2>
      <form id="edit-book-form">
        <label for="edit-title">タイトル（必須）</label>
        <input id="edit-title" type="text" required value="${escapeHtml(book.title)}">
        <label for="edit-author">著者</label>
        <input id="edit-author" type="text" value="${escapeHtml(book.author || '')}">
        <label for="edit-folder">フォルダ</label>
        <select id="edit-folder">
          <option value=""${!book.folder_id ? ' selected' : ''}>ルート（フォルダなし）</option>
          ${folderOptionsHtml(state.folders, book.folder_id)}
        </select>
        <label for="edit-tags">タグ（カンマ区切り）</label>
        <input id="edit-tags" type="text" value="${escapeHtml((book.tags || []).join(', '))}">
        <dl class="info-list readonly-info">
          <div><dt>ページ数</dt><dd id="edit-page-count">${escapeHtml(book.page_count)}</dd></div>
          <div><dt>source_kind</dt><dd id="edit-source-kind">${escapeHtml(book.source_kind || '—')}</dd></div>
          <div><dt>作成日時</dt><dd id="edit-created-at" title="${escapeHtml(book.created_at || '')}">${escapeHtml(formatDate(book.created_at))}</dd></div>
        </dl>
        <div class="error" id="edit-error" role="alert"></div>
        <div class="actions">
          <button id="edit-cancel" type="button">キャンセル</button>
          <button id="edit-save" type="submit" class="primary">保存</button>
        </div>
      </form>
    </div>`;
  document.body.appendChild(backdrop);
  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    document.removeEventListener('keydown', onKey, true);
    backdrop.remove();
  };
  const onKey = (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      close();
    }
  };
  document.addEventListener('keydown', onKey, true);
  backdrop.addEventListener('click', (ev) => { if (ev.target === backdrop) close(); });
  document.getElementById('edit-cancel').addEventListener('click', close);
  document.getElementById('edit-book-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const errEl = document.getElementById('edit-error');
    errEl.textContent = '';
    const title = document.getElementById('edit-title').value.trim();
    const author = document.getElementById('edit-author').value.trim();
    const folderId = document.getElementById('edit-folder').value || null;
    const tags = splitTags(document.getElementById('edit-tags').value);
    if (!title) {
      errEl.textContent = 'タイトルを入力してください';
      document.getElementById('edit-title').focus();
      return;
    }
    const saveBtn = document.getElementById('edit-save');
    saveBtn.disabled = true;
    try {
      await api(`/api/v1/books/${encodeURIComponent(book.id)}`, {
        method: 'PATCH',
        body: { title, author, folder_id: folderId, tags },
      });
      close();
      await renderLibrary();
    } catch (e) {
      errEl.textContent = e.message || '保存に失敗しました';
      saveBtn.disabled = false;
    }
  });
  document.getElementById('edit-title').focus();
}

function openExportModal(book) {
  const backdrop = document.createElement('div');
  backdrop.className = 'modal-backdrop';
  backdrop.innerHTML = `
    <div class="modal" role="dialog" aria-modal="true" aria-labelledby="export-modal-title">
      <h2 id="export-modal-title">PDF を書き出す</h2>
      <p>${escapeHtml(book.title)}</p>
      <p class="muted">注釈を含めて書き出します</p>
      <div class="progress"><div id="export-progress"></div></div>
      <div class="muted" id="export-status">準備中…</div>
      <div class="error" id="export-error" role="alert"></div>
      <div class="actions">
        <button id="export-close" type="button">キャンセル</button>
      </div>
    </div>`;
  document.body.appendChild(backdrop);
  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    document.removeEventListener('keydown', onKey, true);
    backdrop.remove();
  };
  const onKey = (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      close();
    }
  };
  document.addEventListener('keydown', onKey, true);
  backdrop.addEventListener('click', (ev) => { if (ev.target === backdrop) close(); });
  document.getElementById('export-close').addEventListener('click', close);
  (async () => {
    try {
      const job = await api(`/api/v1/books/${encodeURIComponent(book.id)}/exports`, {
        method: 'POST', body: { annotations: true },
      });
      for (;;) {
        if (closed) return;
        const j = await api(`/api/v1/jobs/${encodeURIComponent(job.job_id)}`);
        if (closed) return;
        const pct = Number.isFinite(Number(j.progress)) ? Number(j.progress) : 0;
        document.getElementById('export-progress').style.width = `${Math.max(0, Math.min(100, pct))}%`;
        if (j.state === 'done') {
          document.getElementById('export-status').textContent = '完了しました';
          triggerDownload(`/api/v1/exports/${encodeURIComponent(job.job_id)}/file`);
          document.getElementById('export-close').textContent = '閉じる';
          break;
        }
        if (j.state === 'failed') throw new Error(j.error || '書き出しに失敗しました');
        document.getElementById('export-status').textContent = `書き出し中… ${pct}%`;
        await new Promise((r) => setTimeout(r, 1000));
      }
    } catch (e) {
      if (closed) return;
      document.getElementById('export-error').textContent = e.message || String(e);
      document.getElementById('export-status').textContent = '失敗しました';
      document.getElementById('export-close').textContent = '閉じる';
    }
  })();
}

function openConfirmModal({ title, message, confirmLabel = 'OK', onConfirm }) {
  const backdrop = document.createElement('div');
  backdrop.className = 'modal-backdrop';
  backdrop.innerHTML = `
    <div class="modal confirm-modal" role="dialog" aria-modal="true" aria-labelledby="confirm-title">
      <h2 id="confirm-title">${escapeHtml(title)}</h2>
      <p class="confirm-message">${escapeHtml(message)}</p>
      <div class="error" id="confirm-error" role="alert"></div>
      <div class="actions">
        <button id="confirm-cancel" type="button">キャンセル</button>
        <button id="confirm-ok" type="button" class="danger">${escapeHtml(confirmLabel)}</button>
      </div>
    </div>`;
  document.body.appendChild(backdrop);
  const cancelBtn = document.getElementById('confirm-cancel');
  const okBtn = document.getElementById('confirm-ok');
  const errEl = document.getElementById('confirm-error');
  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    document.removeEventListener('keydown', onKey, true);
    backdrop.remove();
  };
  const onKey = (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      close();
    }
  };
  document.addEventListener('keydown', onKey, true);
  backdrop.addEventListener('click', (ev) => { if (ev.target === backdrop) close(); });
  cancelBtn.addEventListener('click', close);
  okBtn.addEventListener('click', async () => {
    errEl.textContent = '';
    okBtn.disabled = true;
    cancelBtn.disabled = true;
    try {
      await onConfirm();
      close();
    } catch (e) {
      errEl.textContent = e.message || String(e);
      okBtn.disabled = false;
      cancelBtn.disabled = false;
    }
  });
  cancelBtn.focus();
}

function openUploadModal(file) {
  const defaultTitle = file.name.replace(/\.[^.]+$/, '');
  const backdrop = document.createElement('div');
  backdrop.className = 'modal-backdrop';
  backdrop.innerHTML = `
    <div class="modal">
      <h2>アップロード</h2>
      <div class="muted">${escapeHtml(file.name)} (${(file.size / 1024 / 1024).toFixed(2)} MB)</div>
      <label for="up-title">タイトル</label>
      <input id="up-title" type="text" value="${escapeHtml(defaultTitle)}">
      <label for="up-author">著者</label>
      <input id="up-author" type="text">
      <label for="up-folder">取り込み先フォルダ（例: 演習/民事）</label>
      <input id="up-folder" type="text" placeholder="空ならルート">
      <label for="up-tags">タグ（カンマ区切り）</label>
      <input id="up-tags" type="text">
      <div class="progress"><div id="up-progress"></div></div>
      <div class="muted" id="up-status" role="status" aria-live="polite">準備中…</div>
      <div class="error" id="up-error"></div>
      <div class="modal-footer">
        <div class="upload-complete hidden" id="up-complete" role="status" aria-live="polite">✅ アップロード完了！</div>
        <div class="actions">
          <button id="up-cancel" type="button">キャンセル</button>
          <button id="up-pause" type="button" class="hidden">一時停止</button>
          <button id="up-start" class="primary" type="button">アップロード開始</button>
          <button id="up-open" class="primary hidden" type="button">開く</button>
        </div>
      </div>
    </div>`;
  document.body.appendChild(backdrop);
  const $ = (id) => document.getElementById(id);
  let aborted = false, paused = false, uploadId = null, offset = 0, closed = false;
  let completedBookId = null;
  let resumeWaiters = [];
  const waitIfPaused = () => new Promise((resolve) => {
    const check = () => { if (!paused || aborted) resolve(); else resumeWaiters.push(resolve); };
    check();
  });
  const setPaused = (next) => {
    paused = next;
    const pauseBtn = $('up-pause');
    if (pauseBtn) pauseBtn.textContent = paused ? '再開' : '一時停止';
    if (!paused) { resumeWaiters.forEach((r) => r()); resumeWaiters = []; }
  };
  const setProgress = (done, total) => {
    const bar = $('up-progress');
    if (!bar) return;
    const pct = total ? Math.min(100, Math.round(done / total * 100)) : 0;
    bar.style.width = pct + '%';
  };
  const discardUpload = async () => {
    const id = uploadId;
    uploadId = null;
    if (!id || completedBookId) return;
    try { await api(`/api/v1/uploads/${encodeURIComponent(id)}`, { method: 'DELETE' }); } catch {}
  };
  const closeModal = async ({ deleteUpload = true } = {}) => {
    if (closed) return;
    closed = true;
    aborted = true;
    paused = false;
    resumeWaiters.forEach((r) => r());
    document.removeEventListener('keydown', onKey, true);
    backdrop.remove();
    if (deleteUpload) await discardUpload();
  };
  const onKey = (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      closeModal();
    }
  };
  document.addEventListener('keydown', onKey, true);
  backdrop.addEventListener('click', (ev) => { if (ev.target === backdrop) closeModal(); });
  $('up-cancel').addEventListener('click', () => closeModal());
  $('up-open').addEventListener('click', () => {
    const bookId = completedBookId;
    closeModal({ deleteUpload: false });
    if (bookId) location.hash = viewerDocHash(bookId, 0);
  });
  $('up-pause').addEventListener('click', () => setPaused(!paused));
  $('up-start').addEventListener('click', async () => {
    $('up-start').disabled = true;
    $('up-error').textContent = '';
    await discardUpload();
    if (aborted || closed) return;
    setPaused(false);
    offset = 0;
    setProgress(0, file.size);
    try {
      const meta = {
        title: $('up-title').value.trim(),
        author: $('up-author').value.trim(),
        folder_path: $('up-folder').value.trim(),
        tags: $('up-tags').value.split(',').map((s) => s.trim()).filter(Boolean),
      };
      if (!meta.title) throw new Error('タイトルを入力してください');
      $('up-status').textContent = 'アップロードセッションを作成中…';
      const sess = await api('/api/v1/uploads', {
        method: 'POST',
        body: { filename: file.name, size: file.size },
      });
      uploadId = sess.upload_id;
      if (aborted || closed) {
        await discardUpload();
        return;
      }
      const chunkSize = sess.chunk_size;
      $('up-pause').classList.remove('hidden');
      $('up-status').textContent = 'アップロード中…';
      while (offset < file.size) {
        await waitIfPaused();
        if (aborted || closed) return;
        const end = Math.min(offset + chunkSize, file.size);
        const chunk = file.slice(offset, end);
        $('up-status').textContent = `アップロード中… ${(offset / 1024 / 1024).toFixed(2)} / ${(file.size / 1024 / 1024).toFixed(2)} MB`;
        const res = await fetch(`/api/v1/uploads/${encodeURIComponent(uploadId)}?offset=${offset}`, {
          method: 'PUT', credentials: 'same-origin', body: chunk,
        });
        if (aborted || closed) return;
        observeVersionResponse(res);
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          throw new Error(err?.error?.message || `アップロード失敗 (${res.status})`);
        }
        offset = end;
        setProgress(offset, file.size);
      }
      if (aborted || closed) return;
      $('up-status').textContent = '取り込みを開始しています…';
      const comp = await api(`/api/v1/uploads/${encodeURIComponent(uploadId)}/complete`, {
        method: 'POST', body: meta,
      });
      if (aborted || closed) return;
      $('up-pause').classList.add('hidden');
      $('up-status').textContent = '取り込みジョブを待っています…';
      const jobId = comp.job_id;
      let job = null;
      for (;;) {
        await new Promise((r) => setTimeout(r, 1000));
        if (aborted || closed) return;
        job = await api(`/api/v1/jobs/${encodeURIComponent(jobId)}`);
        if (aborted || closed) return;
        if (job.state === 'done') break;
        if (job.state === 'failed') throw new Error(job.error || '取り込みに失敗しました');
        $('up-status').textContent = `取り込み中… ${job.progress || 0}%`;
      }
      if (aborted || closed) return;
      const bookId = job.result?.book_id;
      completedBookId = bookId || null;
      $('up-progress').style.width = '100%';
      $('up-status').textContent = `取り込み完了${job.result?.duplicate ? '（既存の蔵書と重複）' : ''}`;
      $('up-start').classList.add('hidden');
      $('up-pause').classList.add('hidden');
      $('up-cancel').classList.add('hidden');
      $('up-open').classList.remove('hidden');
      $('up-complete').classList.remove('hidden');
      $('up-open').focus();
      if (location.hash.startsWith('#/doc/')) route(); else renderLibrary();
    } catch (e) {
      if (aborted || closed) return;
      $('up-error').textContent = e.message || String(e);
      $('up-status').textContent = '失敗しました';
      $('up-start').disabled = false;
    }
  });
}

const OUTLINE_STORAGE_KEY = 'nekono-viewer-outline-collapsed';
const OPEN_BOOKS_KEY = 'nekono-open-books';
const OPEN_BOOKS_LIMIT = 30;

function loadOpenBooks() {
  try {
    const raw = localStorage.getItem(OPEN_BOOKS_KEY);
    const parsed = raw ? JSON.parse(raw) : [];
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter((b) => b && typeof b.id === 'string' && b.id)
      .map((b) => ({ id: b.id, title: String(b.title ?? ''), author: String(b.author ?? '') }));
  } catch {
    return [];
  }
}

function saveOpenBooks(list) {
  try { localStorage.setItem(OPEN_BOOKS_KEY, JSON.stringify(list)); } catch { /* storage can be unavailable */ }
}

function rememberOpenBook(book) {
  const list = loadOpenBooks().filter((b) => b.id !== book.id);
  list.unshift({ id: book.id, title: String(book.title ?? ''), author: String(book.author ?? '') });
  const limited = list.slice(0, OPEN_BOOKS_LIMIT);
  saveOpenBooks(limited);
  return limited;
}

function removeOpenBook(id) {
  const list = loadOpenBooks().filter((b) => b.id !== id);
  saveOpenBooks(list);
  return list;
}

const TEXT_FONT_KEY = 'nekono-default-text-font';
const STYLUS_PRIORITY_KEY = 'nekono-stylus-priority';

function normalizeDefaultTextFont(font) {
  return font === 'serif' || font === 'rounded' ? font : 'sans';
}

function loadDefaultTextFont() {
  try { return normalizeDefaultTextFont(localStorage.getItem(TEXT_FONT_KEY)); } catch { return 'sans'; }
}

function saveDefaultTextFont(font) {
  try { localStorage.setItem(TEXT_FONT_KEY, normalizeDefaultTextFont(font)); } catch { /* storage can be unavailable */ }
}

function loadStylusPriority() {
  try { return localStorage.getItem(STYLUS_PRIORITY_KEY) !== '0'; } catch { return true; }
}

function saveStylusPriority(enabled) {
  try { localStorage.setItem(STYLUS_PRIORITY_KEY, enabled ? '1' : '0'); } catch { /* storage can be unavailable */ }
}

Object.assign(ICON, (() => {
  const wrap = (body) => `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">${body}</svg>`;
  return {
    pen: wrap('<path d="M3 21l3.5-1 11-11a2.1 2.1 0 0 0-3-3l-11 11L3 21z"/><path d="M14 6l4 4"/>'),
    marker: wrap('<path d="M9 11l-4 4v4h4l4-4"/><path d="M14 4l6 6-8 8-6-6z"/>'),
    text: wrap('<path d="M4 6h16"/><path d="M12 6v13"/><path d="M8 19h8"/>'),
    image: wrap('<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="M21 16l-5-5-6 6-2-2-5 5"/>'),
    paste: wrap('<rect x="6" y="4" width="12" height="16" rx="2"/><path d="M9 4V3h6v1"/><path d="M9 10h6"/><path d="M9 14h6"/>'),
    eraser: wrap('<path d="M4 16l9-9 6 6-9 9H7l-3-3z"/><path d="M9 11l6 6"/>'),
    undo: wrap('<path d="M9 14l-5-5 5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/>'),
    redo: wrap('<path d="M15 14l5-5-5-5"/><path d="M20 9H10a6 6 0 0 0 0 12h3"/>'),
    width: wrap('<circle cx="12" cy="12" r="6"/><circle cx="12" cy="12" r="1.5"/>'),
    chevronLeft: wrap('<path d="M15 5l-7 7 7 7"/>'),
    chevronRight: wrap('<path d="M9 5l7 7-7 7"/>'),
    chevronDown: wrap('<path d="M6 9l6 6 6-6"/>'),
    panelLeft: wrap('<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>'),
    hand: wrap('<path d="M8 13V5a1.5 1.5 0 0 1 3 0v6"/><path d="M11 11V4a1.5 1.5 0 0 1 3 0v7"/><path d="M14 11V6a1.5 1.5 0 0 1 3 0v8"/><path d="M17 14a1.5 1.5 0 0 1 3 0v1a6 6 0 0 1-6 6h-2a6 6 0 0 1-5-2l-3-4a1.5 1.5 0 0 1 2.4-1.8L8 15"/>'),
    edit: wrap('<path d="M4 20l3.5-.8 10.2-10.2a2.1 2.1 0 0 0-3-3L4.5 16.2 4 20z"/><path d="M13.5 6.5l3 3"/>'),
    trash: wrap('<path d="M4 7h16"/><path d="M9 7V4h6v3"/><path d="M6 7l1 13h10l1-13"/><path d="M10 11v5"/><path d="M14 11v5"/>'),
    plus: wrap('<path d="M12 5v14"/><path d="M5 12h14"/>'),
    minus: wrap('<path d="M5 12h14"/>'),
    fit: wrap('<path d="M4 9V4h5"/><path d="M20 9V4h-5"/><path d="M4 15v5h5"/><path d="M20 15v5h-5"/>'),
    bell: wrap('<path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9"/><path d="M13.73 21a2 2 0 0 1-3.46 0"/>'),
    search: wrap('<circle cx="11" cy="11" r="6"/><path d="M20 20l-4.2-4.2"/>'),
    close: wrap('<path d="M6 6l12 12"/><path d="M18 6L6 18"/>'),
  };
})());

const supportsPopover = typeof HTMLElement !== 'undefined' && 'popover' in HTMLElement.prototype;
const NOTIFICATION_STATUS_LABEL = {
  running: '実行中',
  done: '完了',
  failed: '失敗',
  cached: 'キャッシュ済み',
  cancelled: 'キャンセル',
  pending: '待機中',
  info: '情報',
};
const FINISHED_NOTIFICATION_STATUSES = new Set(['done', 'failed', 'cached', 'cancelled']);
const notifications = [];
const dismissedNotificationIds = new Set();
let notificationSeq = 0;
let notificationPanelEl = null;

function runningNotificationCount() {
  return notifications.filter((n) => n.status === 'running').length;
}

function createNotification(input = {}) {
  const notification = {
    id: input.id || `notification-${++notificationSeq}`,
    type: input.type || 'info',
    title: String(input.title || ''),
    detail: String(input.detail || ''),
    status: input.status || 'info',
    progress: input.progress || null,
    actions: Array.isArray(input.actions) ? input.actions : [],
    createdAt: Number(input.createdAt) || Date.now(),
    read: !!input.read,
  };
  if (input.cache) notification.cache = { ...input.cache };
  notifications.unshift(notification);
  renderNotificationPanel();
  syncNotificationUi();
  return notification;
}

function updateNotification(id, patch = {}) {
  const existing = notifications.find((n) => n.id === id);
  if (!existing) return false;
  const { cache, ...rest } = patch;
  Object.assign(existing, rest);
  if (patch.actions) existing.actions = Array.isArray(patch.actions) ? patch.actions : [];
  if (cache) existing.cache = { ...existing.cache, ...cache };
  existing.updatedAt = Date.now();
  renderNotificationPanel();
  syncNotificationUi();
  return true;
}

function removeNotification(id) {
  const idx = notifications.findIndex((n) => n.id === id);
  if (idx < 0) return false;
  notifications.splice(idx, 1);
  dismissedNotificationIds.add(id);
  renderNotificationPanel();
  syncNotificationUi();
  return true;
}

function removeCacheJobNotifications(bookId = '', quality = '') {
  let changed = false;
  for (let i = notifications.length - 1; i >= 0; i--) {
    const n = notifications[i];
    if (n.type !== 'cache-job') continue;
    if (bookId && n.cache?.bookId !== bookId) continue;
    if (quality && n.cache?.quality !== quality) continue;
    dismissedNotificationIds.add(n.id);
    notifications.splice(i, 1);
    changed = true;
  }
  if (changed) {
    renderNotificationPanel();
    syncNotificationUi();
  }
  return changed;
}

function clearFinishedNotifications() {
  let changed = false;
  for (let i = notifications.length - 1; i >= 0; i--) {
    const n = notifications[i];
    if (!FINISHED_NOTIFICATION_STATUSES.has(n.status)) continue;
    dismissedNotificationIds.add(n.id);
    notifications.splice(i, 1);
    changed = true;
  }
  if (changed) {
    renderNotificationPanel();
    syncNotificationUi();
  }
  return changed;
}

function markAllNotificationsRead() {
  let changed = false;
  for (const n of notifications) {
    if (!n.read) {
      n.read = true;
      changed = true;
    }
  }
  return changed;
}

function notificationItemHtml(n) {
  const statusLabel = NOTIFICATION_STATUS_LABEL[n.status] || n.status || '';
  const progress = n.progress && Number(n.progress.total) > 0 ? n.progress : null;
  const current = progress ? Math.max(0, Math.min(Number(progress.current) || 0, Number(progress.total))) : 0;
  const total = progress ? Number(progress.total) : 0;
  const percent = progress ? Math.max(0, Math.min(100, Math.round((current / total) * 100))) : 0;
  const failed = progress ? Math.max(0, Number(progress.failed) || 0) : 0;
  const qualityLabel = n.cache?.label || CACHE_QUALITY_LABEL[n.cache?.quality] || '';
  const detailParts = [];
  if (qualityLabel && n.type === 'cache-job') detailParts.push(`<span class="notification-quality" data-notification-quality>${escapeHtml(qualityLabel)}</span>`);
  if (n.detail) detailParts.push(`<span class="notification-detail-text">${escapeHtml(n.detail)}</span>`);
  let progressHtml = '';
  if (progress) {
    progressHtml = `
      <div class="notification-progress-row">
        <span class="notification-pages" data-notification-pages>${current}/${total} ページ</span>
        <span class="notification-percent" data-notification-percent>${percent}%</span>
        <span class="notification-failed" data-notification-failed>失敗 ${failed}</span>
      </div>
      <div class="notification-progress" role="progressbar" aria-label="${escapeHtml(n.title || '通知')} ${escapeHtml(qualityLabel || '進捗')}" aria-valuemin="0" aria-valuemax="${total}" aria-valuenow="${current}" aria-valuetext="${current}/${total} ページ (${percent}%)">
        <div class="notification-progress-bar" style="width:${percent}%"></div>
      </div>`;
  }
  const actions = (n.actions || []).map((a) => `<button type="button" class="notification-action" data-notification-action="${escapeHtml(a.id)}" data-notification-id="${escapeHtml(n.id)}" data-focus-key="action:${escapeHtml(n.id)}:${escapeHtml(a.id)}">${escapeHtml(a.label || a.id)}</button>`).join('');
  return `
    <article class="notification-item" role="listitem" data-notification-id="${escapeHtml(n.id)}" data-notification-type="${escapeHtml(n.type)}" data-status="${escapeHtml(n.status)}" data-read="${n.read ? 'true' : 'false'}">
      <div class="notification-item-head">
        <div class="notification-item-titles">
          <div class="notification-title">${escapeHtml(n.title || '通知')}</div>
          ${detailParts.length ? `<div class="notification-detail">${detailParts.join('')}</div>` : ''}
        </div>
        <span class="notification-status status-${escapeHtml(n.status)}" data-notification-status>${escapeHtml(statusLabel)}</span>
        <button type="button" class="notification-dismiss" data-notification-dismiss="${escapeHtml(n.id)}" data-focus-key="dismiss:${escapeHtml(n.id)}" aria-label="「${escapeHtml(n.title || '通知')}」の通知を閉じる" title="通知を閉じる">×</button>
      </div>
      ${progressHtml}
      ${actions ? `<div class="notification-actions">${actions}</div>` : ''}
    </article>`;
}

function isNotificationPanelOpen() {
  if (!notificationPanelEl) return false;
  if (supportsPopover) return notificationPanelEl.matches(':popover-open');
  return notificationPanelEl.hasAttribute('open');
}

function currentNotificationButton() {
  return document.querySelector('[data-notification-button]');
}

function syncNotificationUi() {
  ensureNotificationPanel();
  const count = runningNotificationCount();
  document.querySelectorAll('[data-notification-button]').forEach((btn) => {
    btn.setAttribute('aria-expanded', isNotificationPanelOpen() ? 'true' : 'false');
    const badge = btn.querySelector('[data-notification-badge]');
    if (!badge) return;
    badge.textContent = String(count);
    badge.classList.toggle('hidden', count === 0);
  });
}

function onNotificationDocPointer(ev) {
  if (!notificationPanelEl) return;
  if (notificationPanelEl.contains(ev.target)) return;
  if (ev.target.closest?.('[data-notification-button]')) return;
  closeNotificationPanel();
}

function onNotificationDocKey(ev) {
  if (ev.key !== 'Escape') return;
  ev.preventDefault();
  closeNotificationPanel();
}

function handleNotificationPanelState(open) {
  syncNotificationUi();
  if (open) {
    if (markAllNotificationsRead()) renderNotificationPanel();
    const heading = notificationPanelEl?.querySelector('#notification-panel-title');
    heading?.focus?.({ preventScroll: true });
    if (!supportsPopover) {
      document.addEventListener('pointerdown', onNotificationDocPointer, true);
      document.addEventListener('keydown', onNotificationDocKey, true);
    }
  } else {
    if (!supportsPopover) {
      document.removeEventListener('pointerdown', onNotificationDocPointer, true);
      document.removeEventListener('keydown', onNotificationDocKey, true);
    }
    const active = document.activeElement;
    if (!active || active === document.body || notificationPanelEl?.contains(active)) {
      currentNotificationButton()?.focus?.({ preventScroll: true });
    }
  }
}

function renderNotificationPanel() {
  const panel = ensureNotificationPanel();
  const list = panel.querySelector('#notification-list');
  const running = runningNotificationCount();
  const summary = panel.querySelector('[data-notification-running-count]');
  if (summary) summary.textContent = running > 0 ? `実行中 ${running} 件` : '';
  const clearBtn = panel.querySelector('[data-clear-finished-notifications]');
  if (clearBtn) clearBtn.disabled = !notifications.some((n) => FINISHED_NOTIFICATION_STATUSES.has(n.status));
  const active = document.activeElement;
  const focusKey = panel.contains(active) ? active.getAttribute('data-focus-key') : '';
  if (!notifications.length) {
    list.innerHTML = '<p class="muted empty-inline notification-empty">通知はありません。</p>';
  } else {
    list.innerHTML = notifications.map(notificationItemHtml).join('');
  }
  if (focusKey) {
    const target = Array.from(panel.querySelectorAll('[data-focus-key]')).find((el) => el.getAttribute('data-focus-key') === focusKey);
    if (target) target.focus({ preventScroll: true });
    else panel.querySelector('#notification-panel-title')?.focus?.({ preventScroll: true });
  }
}

function onNotificationPanelClick(ev) {
  const closeBtn = ev.target.closest?.('[data-notification-close]');
  if (closeBtn) {
    closeNotificationPanel();
    return;
  }
  if (ev.target.closest?.('[data-clear-finished-notifications]')) {
    clearFinishedNotifications();
    return;
  }
  const dismissBtn = ev.target.closest?.('[data-notification-dismiss]');
  if (dismissBtn) {
    removeNotification(dismissBtn.getAttribute('data-notification-dismiss') || '');
    return;
  }
  const actionBtn = ev.target.closest?.('[data-notification-action]');
  if (actionBtn) {
    const id = actionBtn.getAttribute('data-notification-id') || '';
    const actionId = actionBtn.getAttribute('data-notification-action') || '';
    const notification = notifications.find((n) => n.id === id);
    if (!notification) return;
    const action = (notification.actions || []).find((a) => a.id === actionId);
    if (typeof action?.onSelect === 'function') {
      action.onSelect(notification);
    } else if (notification.type === 'cache-job' && actionId === 'cancel') {
      cancelPageCacheJob(notification.cache?.bookId || '', notification.cache?.quality || 'low');
    }
  }
}

function ensureNotificationPanel() {
  if (notificationPanelEl) return notificationPanelEl;
  const panel = document.createElement('dialog');
  panel.id = 'notification-panel';
  panel.className = 'notification-panel';
  panel.setAttribute('role', 'dialog');
  panel.setAttribute('aria-labelledby', 'notification-panel-title');
  if (supportsPopover) panel.setAttribute('popover', 'auto');
  else panel.hidden = true;
  panel.innerHTML = `
    <div class="notification-panel-head">
      <div class="notification-panel-heading">
        <h2 id="notification-panel-title" tabindex="-1">通知</h2>
        <span class="notification-running-count" data-notification-running-count role="status" aria-live="polite"></span>
      </div>
      <button type="button" class="notification-panel-close" data-notification-close data-focus-key="close" aria-label="通知パネルを閉じる" title="通知パネルを閉じる">×</button>
    </div>
    <div class="notification-panel-tools">
      <button type="button" data-clear-finished-notifications data-focus-key="clear">完了した通知を消す</button>
    </div>
    <div class="notification-list" id="notification-list" role="list"></div>`;
  document.body.append(panel);
  notificationPanelEl = panel;
  panel.addEventListener('click', onNotificationPanelClick);
  panel.addEventListener('toggle', (ev) => {
    if (!supportsPopover) return;
    const open = ev.newState ? ev.newState === 'open' : panel.matches(':popover-open');
    handleNotificationPanelState(open);
  });
  panel.addEventListener('close', () => {
    if (!supportsPopover) handleNotificationPanelState(false);
  });
  if (!supportsPopover) {
    panel.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape') {
        ev.preventDefault();
        closeNotificationPanel();
      }
    });
  }
  return panel;
}

function openNotificationPanel() {
  const panel = ensureNotificationPanel();
  if (supportsPopover) {
    if (!panel.matches(':popover-open')) panel.showPopover();
  } else {
    panel.hidden = false;
    if (!panel.hasAttribute('open')) panel.show();
    handleNotificationPanelState(true);
  }
}

function closeNotificationPanel() {
  const panel = ensureNotificationPanel();
  if (supportsPopover) {
    if (panel.matches(':popover-open')) panel.hidePopover();
  } else if (panel.hasAttribute('open')) {
    panel.close();
  }
}

function toggleNotificationPanel() {
  if (isNotificationPanelOpen()) closeNotificationPanel();
  else openNotificationPanel();
}

function updateCacheJobNotification(info) {
  const id = `cache-job:${info.bookId}:${info.quality}`;
  if (dismissedNotificationIds.has(id)) return;
  const label = CACHE_QUALITY_LABEL[info.quality] || info.quality || '';
  const total = Math.max(0, Number(info.totalPages) || 0);
  const current = Math.max(0, Number(info.cached) || 0);
  const failed = Math.max(0, Number(info.failed) || 0);
  const initialCached = Math.max(0, Number(info.initialCached) || 0);
  let status = 'running';
  if (info.done) {
    if (info.cancelled) status = 'cancelled';
    else if (failed > 0 || current < total) status = 'failed';
    else if (initialCached >= total) status = 'cached';
    else status = 'done';
  }
  const actions = status === 'running' ? [{ id: 'cancel', label: 'キャンセル' }] : [];
  const patch = {
    type: 'cache-job',
    title: info.title || '無題',
    detail: `全 ${total} ページ`,
    status,
    progress: { current, total, failed, percent: total > 0 ? Math.round((current / total) * 100) : 0 },
    actions,
    cache: { bookId: info.bookId, quality: info.quality, label },
  };
  if (!updateNotification(id, patch)) {
    createNotification({ id, ...patch });
  }
}

const LOWRES_CACHE_NAME = 'nekono-lowres-pages-v1';
const LOWRES_META_KEY = 'nekono-lowres-cache-meta-v1';
const LOWRES_SETTINGS_KEY = 'nekono-lowres-cache-settings-v1';
const DEFAULT_LOWRES_MAX_MIB = 1024;
const DEFAULT_LOWRES_STALE_DAYS = 30;
const MIN_LOWRES_MAX_MIB = 1;
const MAX_LOWRES_MAX_MIB = 20480;
const MIN_LOWRES_STALE_DAYS = 1;
const MAX_LOWRES_STALE_DAYS = 3650;
const LOWRES_CACHE_CONCURRENCY = 3;
const BACKGROUND_LOWRES_CACHE_CONCURRENCY = 1;
const BACKGROUND_CACHE_RESUME_DELAY_MS = 500;
const CACHE_QUALITIES = ['low', 'high'];
const CACHE_QUALITY_LABEL = { low: '低画質', high: '高画質' };
const CACHE_QUALITY_WIDTH = { low: 450, high: 1600 };
const pageImageFetches = new Map();
let backgroundCacheHoldCount = 0;
let backgroundCacheActivity = new AbortController();
const backgroundCacheWaiters = new Set();
const lowResJobs = new Map();
const lowResObjectUrls = new Set();
const CACHE_SYNC_LOCK_NAME = 'nekono-page-cache-sync-v1';
const CACHE_GENERATION_KEY = 'nekono-page-cache-generation-v1';
const CACHE_FALLBACK_LOCK_KEY = 'nekono-page-cache-lock-v1';
const pageCacheLocks = new Map();
let lowResMetaCache = null;
let lowResSettingsCache = null;

function invalidateLowResMetaCache() {
  lowResMetaCache = null;
}

function loadPageCacheGeneration() {
  try {
    const raw = localStorage.getItem(CACHE_GENERATION_KEY);
    if (raw) {
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed === 'object') {
        return {
          epoch: Number(parsed.epoch) || 0,
          books: parsed.books && typeof parsed.books === 'object' ? parsed.books : {},
        };
      }
    }
  } catch { /* storage can be unavailable */ }
  return { epoch: 0, books: {} };
}

function savePageCacheGeneration(gen) {
  try { localStorage.setItem(CACHE_GENERATION_KEY, JSON.stringify(gen)); } catch { /* ignore */ }
}

function pageCacheToken(bookId, quality) {
  const gen = loadPageCacheGeneration();
  return `${gen.epoch}:${Number(gen.books[bookId]) || 0}:${Number(gen.books[`${bookId}:${quality}`]) || 0}`;
}

function bumpPageCacheGenerationLocked(bookId, quality = '') {
  const gen = loadPageCacheGeneration();
  if (!bookId) {
    gen.epoch += 1;
  } else {
    gen.books[bookId] = (Number(gen.books[bookId]) || 0) + 1;
    const qualities = quality ? [quality] : CACHE_QUALITIES;
    for (const q of qualities) {
      const key = `${bookId}:${q}`;
      gen.books[key] = (Number(gen.books[key]) || 0) + 1;
    }
  }
  savePageCacheGeneration(gen);
}

function withPageCacheLock(bookId, fn) {
  const key = bookId || '*';
  const previous = pageCacheLocks.get(key) || Promise.resolve();
  const run = previous.catch(() => {}).then(fn);
  let tracked;
  tracked = run.catch(() => {}).finally(() => {
    if (pageCacheLocks.get(key) === tracked) pageCacheLocks.delete(key);
  });
  pageCacheLocks.set(key, tracked);
  return run;
}

async function withFallbackCacheLock(fn) {
  const token = `${Date.now()}-${randomToken()}`;
  const tryAcquire = () => {
    try {
      const raw = localStorage.getItem(CACHE_FALLBACK_LOCK_KEY);
      if (raw) {
        const parsed = JSON.parse(raw);
        if (parsed && Number(parsed.expires) > Date.now() && parsed.token !== token) return false;
      }
      localStorage.setItem(CACHE_FALLBACK_LOCK_KEY, JSON.stringify({ token, expires: Date.now() + 5000 }));
      return true;
    } catch {
      return true;
    }
  };
  for (let i = 0; i < 200; i++) {
    if (tryAcquire()) {
      try {
        return await fn();
      } finally {
        try {
          const raw = localStorage.getItem(CACHE_FALLBACK_LOCK_KEY);
          if (raw && JSON.parse(raw).token === token) localStorage.removeItem(CACHE_FALLBACK_LOCK_KEY);
        } catch { /* ignore */ }
      }
    }
    await new Promise((resolve) => setTimeout(resolve, 25));
  }
  return fn();
}

function withCrossTabCacheLock(fn) {
  if (typeof navigator !== 'undefined' && navigator.locks?.request) {
    return navigator.locks.request(CACHE_SYNC_LOCK_NAME, fn);
  }
  return withFallbackCacheLock(fn);
}

function withCacheTransaction(bookId, fn) {
  return withPageCacheLock(bookId || '*', () => withCrossTabCacheLock(fn));
}

function withCacheGlobalTransaction(fn) {
  return withPageCacheLock('*', () => withCrossTabCacheLock(fn));
}

async function removeCacheKeysByPrefix(prefix) {
  const cache = await openLowResCache();
  if (!cache) return false;
  try {
    const requests = await cache.keys();
    const targets = requests.filter((req) => req.url.startsWith(prefix));
    const results = await Promise.all(targets.map((req) => cache.delete(req)));
    return results.every(Boolean);
  } catch {
    return false;
  }
}

function lowResCachesAvailable() {
  return typeof caches !== 'undefined' && typeof caches.open === 'function';
}

function createEmptyLowResMeta() {
  return { version: 1, books: {} };
}

function normalizeLowResSettings(value) {
  const maxMiB = Number(value?.maxMiB);
  const staleDays = Number(value?.staleDays);
  return {
    maxMiB: Number.isFinite(maxMiB) && maxMiB > 0
      ? Math.max(MIN_LOWRES_MAX_MIB, Math.min(MAX_LOWRES_MAX_MIB, Math.round(maxMiB * 100) / 100))
      : DEFAULT_LOWRES_MAX_MIB,
    staleDays: Number.isFinite(staleDays) && staleDays > 0
      ? Math.max(MIN_LOWRES_STALE_DAYS, Math.min(MAX_LOWRES_STALE_DAYS, Math.round(staleDays)))
      : DEFAULT_LOWRES_STALE_DAYS,
  };
}

function loadLowResCacheSettings() {
  if (lowResSettingsCache) return { ...lowResSettingsCache };
  let parsed = null;
  try {
    const raw = localStorage.getItem(LOWRES_SETTINGS_KEY);
    if (raw) parsed = JSON.parse(raw);
  } catch { parsed = null; }
  lowResSettingsCache = normalizeLowResSettings(parsed);
  return { ...lowResSettingsCache };
}

function saveLowResCacheSettings(settings) {
  lowResSettingsCache = normalizeLowResSettings(settings);
  try { localStorage.setItem(LOWRES_SETTINGS_KEY, JSON.stringify(lowResSettingsCache)); } catch { /* ignore */ }
  return { ...lowResSettingsCache };
}

function lowResMaxBytes() {
  return loadLowResCacheSettings().maxMiB * 1024 * 1024;
}

function lowResStaleMs() {
  return loadLowResCacheSettings().staleDays * 24 * 60 * 60 * 1000;
}

function normalizeQualityState(entry) {
  const pages = {};
  let totalBytes = 0;
  for (const [key, rawSize] of Object.entries(entry?.pages || {})) {
    const page = Number(key);
    const size = Number(rawSize);
    if (Number.isInteger(page) && page >= 0 && Number.isFinite(size) && size >= 0) {
      pages[page] = size;
      totalBytes += size;
    }
  }
  return {
    pages,
    totalBytes,
    lastUsedAt: Number(entry?.lastUsedAt) || 0,
  };
}

function normalizeLowResBook(bookId, entry) {
  let lowEntry = entry?.qualities?.low;
  if (!lowEntry && entry?.pages) lowEntry = { pages: entry.pages, lastUsedAt: entry.lastUsedAt };
  const low = normalizeQualityState(lowEntry);
  const high = normalizeQualityState(entry?.qualities?.high);
  const lastUsedAt = Number(entry?.lastUsedAt) || Math.max(low.lastUsedAt, high.lastUsedAt) || Date.now();
  return {
    bookId: String(bookId),
    title: String(entry?.title || ''),
    totalPages: Math.max(0, Number(entry?.totalPages) || 0),
    lastUsedAt,
    qualities: { low, high },
    totalBytes: low.totalBytes + high.totalBytes,
  };
}

function loadLowResMeta() {
  if (lowResMetaCache) return lowResMetaCache;
  let meta = createEmptyLowResMeta();
  try {
    const raw = localStorage.getItem(LOWRES_META_KEY);
    if (raw) {
      const parsed = JSON.parse(raw);
      if (parsed?.version === 1 && parsed.books && typeof parsed.books === 'object') {
        meta = { version: 1, books: {} };
        for (const [bookId, entry] of Object.entries(parsed.books)) {
          meta.books[bookId] = normalizeLowResBook(bookId, entry);
        }
      }
    }
  } catch {
    meta = createEmptyLowResMeta();
  }
  lowResMetaCache = meta;
  return meta;
}

function notifyLowResCacheChanged() {
  window.dispatchEvent(new CustomEvent('nekono-lowres-cache-changed'));
}

function saveLowResMeta(meta = loadLowResMeta(), { notify = true } = {}) {
  for (const book of Object.values(meta.books)) {
    for (const quality of CACHE_QUALITIES) {
      const qualityState = book.qualities?.[quality];
      if (!qualityState) continue;
      qualityState.totalBytes = Object.values(qualityState.pages || {}).reduce((sum, size) => sum + (Number(size) || 0), 0);
    }
    book.totalBytes = CACHE_QUALITIES.reduce((sum, quality) => sum + (Number(book.qualities?.[quality]?.totalBytes) || 0), 0);
  }
  try {
    localStorage.setItem(LOWRES_META_KEY, JSON.stringify(meta));
  } catch {
    return false;
  }
  lowResMetaCache = meta;
  if (notify) notifyLowResCacheChanged();
  return true;
}

function ensureQualityState(book, quality) {
  if (!book.qualities) book.qualities = {};
  if (!book.qualities[quality]) {
    book.qualities[quality] = { pages: {}, totalBytes: 0, lastUsedAt: 0 };
  }
  return book.qualities[quality];
}

async function recordCacheUsage(bookId, title, totalPages, quality = 'low', { signal } = {}) {
  if (!bookId) return;
  throwIfAborted(signal);
  await withCacheTransaction(bookId, async () => {
    throwIfAborted(signal);
    invalidateLowResMetaCache();
    const meta = loadLowResMeta();
    const book = meta.books[bookId];
    if (!book) return;
    if (title) book.title = String(title);
    if (Number(totalPages) > 0) book.totalPages = Number(totalPages);
    const now = Date.now();
    book.lastUsedAt = now;
    ensureQualityState(book, quality).lastUsedAt = now;
    saveLowResMeta(meta, { notify: false });
  });
}

function cachedQualityCount(book, quality) {
  return Object.keys(book?.qualities?.[quality]?.pages || {}).length;
}

function cachedQualityBytes(book, quality) {
  return Number(book?.qualities?.[quality]?.totalBytes) || 0;
}

function lowResCacheKey(bookId, quality, page) {
  const width = CACHE_QUALITY_WIDTH[quality] || 450;
  return new URL(`/__page-cache/${encodeURIComponent(bookId)}/w=${width}/${page}`, location.origin).toString();
}

function lowResBookKeyPrefix(bookId, quality = '') {
  const suffix = quality ? `w=${CACHE_QUALITY_WIDTH[quality] || 450}/` : '';
  return new URL(`/__page-cache/${encodeURIComponent(bookId)}/${suffix}`, location.origin).toString();
}

async function openLowResCache() {
  if (!lowResCachesAvailable()) return null;
  try { return await caches.open(LOWRES_CACHE_NAME); } catch { return null; }
}

async function readLowResBlobFromCache(bookId, quality, page) {
  const cache = await openLowResCache();
  if (!cache) return null;
  try {
    const res = await cache.match(lowResCacheKey(bookId, quality, page));
    if (!res) return null;
    const blob = await res.blob();
    return blob.size > 0 ? blob : null;
  } catch {
    return null;
  }
}

function isPageInCacheMeta(bookId, quality, page) {
  const book = loadLowResMeta().books[bookId];
  return !!book && Object.prototype.hasOwnProperty.call(book.qualities?.[quality]?.pages || {}, page);
}

function cancelLocalCacheJob(bookId, quality = '') {
  const qualities = quality ? [quality] : CACHE_QUALITIES;
  for (const q of qualities) {
    const jobKey = `${bookId}:${q}`;
    const job = lowResJobs.get(jobKey);
    if (job) {
      job.cancelled = true;
      job.controller.abort();
      lowResJobs.delete(jobKey);
    }
  }
}

async function deleteQualityCacheLocked(bookId, quality, { notify = true } = {}) {
  invalidateLowResMetaCache();
  bumpPageCacheGenerationLocked(bookId, quality);
  cancelLocalCacheJob(bookId, quality);
  removeCacheJobNotifications(bookId, quality);
  const removed = await removeCacheKeysByPrefix(lowResBookKeyPrefix(bookId, quality));
  if (!removed) return false;
  const meta = loadLowResMeta();
  if (meta.books[bookId]) {
    const nextMeta = JSON.parse(JSON.stringify(meta));
    const nextBook = nextMeta.books[bookId];
    if (nextBook) {
      const state = ensureQualityState(nextBook, quality);
      state.pages = {};
      state.totalBytes = 0;
      state.lastUsedAt = 0;
      if (cachedQualityCount(nextBook, 'low') === 0 && cachedQualityCount(nextBook, 'high') === 0) {
        delete nextMeta.books[bookId];
      }
      if (!saveLowResMeta(nextMeta, { notify })) return false;
    }
  }
  return true;
}

async function deleteQualityLowResCache(bookId, quality, { notify = true } = {}) {
  return withCacheTransaction(bookId, () => deleteQualityCacheLocked(bookId, quality, { notify }));
}

async function deleteBookCacheLocked(bookId, { notify = true } = {}) {
  invalidateLowResMetaCache();
  bumpPageCacheGenerationLocked(bookId);
  cancelLocalCacheJob(bookId);
  removeCacheJobNotifications(bookId);
  const removed = await removeCacheKeysByPrefix(lowResBookKeyPrefix(bookId));
  if (!removed) return false;
  const meta = loadLowResMeta();
  if (meta.books[bookId]) {
    const nextMeta = JSON.parse(JSON.stringify(meta));
    delete nextMeta.books[bookId];
    if (!saveLowResMeta(nextMeta, { notify })) return false;
  }
  return true;
}

async function deleteBookLowResCache(bookId, { notify = true } = {}) {
  return withCacheTransaction(bookId, () => deleteBookCacheLocked(bookId, { notify }));
}

async function deleteBookAndLocalData(bookId) {
  await api(`/api/v1/books/${encodeURIComponent(bookId)}`, { method: 'DELETE' });
  try {
    await deleteBookLowResCache(bookId, { notify: false });
  } finally {
    removeCacheJobNotifications(bookId);
    removeOpenBook(bookId);
  }
}

function totalCacheBytes() {
  const meta = loadLowResMeta();
  return Object.values(meta.books).reduce((sum, book) => sum + (Number(book.totalBytes) || 0), 0);
}

async function evictLowResCache(protectedBookId = '', protectedQuality = '') {
  await withCacheGlobalTransaction(async () => {
    invalidateLowResMetaCache();
    const maxBytes = lowResMaxBytes();
    if (totalCacheBytes() <= maxBytes) return;
    const candidates = () => {
      const meta = loadLowResMeta();
      const list = [];
      for (const book of Object.values(meta.books)) {
        for (const quality of CACHE_QUALITIES) {
          const state = book.qualities?.[quality];
          const bytes = Number(state?.totalBytes) || 0;
          if (!state || cachedQualityCount(book, quality) === 0 || bytes <= 0) continue;
          list.push({
            bookId: book.bookId,
            quality,
            bytes,
            lastUsedAt: Number(state.lastUsedAt) || Number(book.lastUsedAt) || 0,
          });
        }
      }
      return list.sort((a, b) => a.lastUsedAt - b.lastUsedAt);
    };
    let changed = false;
    for (const candidate of candidates()) {
      if (totalCacheBytes() <= maxBytes) break;
      if (candidate.bookId === protectedBookId && candidate.quality === protectedQuality) continue;
      if (await deleteQualityCacheLocked(candidate.bookId, candidate.quality, { notify: false })) changed = true;
    }
    for (const candidate of candidates()) {
      if (totalCacheBytes() <= maxBytes) break;
      if (await deleteQualityCacheLocked(candidate.bookId, candidate.quality, { notify: false })) changed = true;
    }
    if (changed) notifyLowResCacheChanged();
  });
}

async function writeLowResPageToCache(bookId, quality, page, blob, { title = '', totalPages = 0, token = '', signal } = {}) {
  throwIfAborted(signal);
  return withCacheTransaction(bookId, async () => {
    throwIfAborted(signal);
    invalidateLowResMetaCache();
    if (token && token !== pageCacheToken(bookId, quality)) return false;
    const cache = await openLowResCache();
    if (!cache) return false;
    throwIfAborted(signal);
    const key = lowResCacheKey(bookId, quality, page);
    try {
      const headers = { 'Content-Type': blob.type || 'image/jpeg' };
      await cache.put(key, new Response(blob, { headers }));
    } catch {
      return false;
    }
    if (signal?.aborted) {
      try { await cache.delete(key); } catch { /* ignore */ }
      throw new DOMException('Aborted', 'AbortError');
    }
    throwIfAborted(signal);
    const meta = loadLowResMeta();
    const nextMeta = JSON.parse(JSON.stringify(meta));
    const nextBook = nextMeta.books[bookId] || normalizeLowResBook(bookId, {});
    if (title) nextBook.title = String(title);
    if (Number(totalPages) > 0) nextBook.totalPages = Number(totalPages);
    const now = Date.now();
    nextBook.lastUsedAt = now;
    const state = ensureQualityState(nextBook, quality);
    state.pages[page] = blob.size;
    state.lastUsedAt = now;
    nextMeta.books[bookId] = nextBook;
    if (!saveLowResMeta(nextMeta, { notify: true })) {
      try { await cache.delete(key); } catch { /* ignore */ }
      return false;
    }
    return true;
  });
}

async function deleteStaleLowResCache(maxAgeMs = lowResStaleMs()) {
  let removed = 0;
  await withCacheGlobalTransaction(async () => {
    invalidateLowResMetaCache();
    const cutoff = Date.now() - maxAgeMs;
    const meta = loadLowResMeta();
    const staleIds = Object.values(meta.books)
      .filter((book) => (cachedQualityCount(book, 'low') + cachedQualityCount(book, 'high')) > 0 && book.lastUsedAt < cutoff)
      .map((book) => book.bookId);
    for (const bookId of staleIds) {
      if (await deleteBookCacheLocked(bookId, { notify: false })) removed++;
    }
    notifyLowResCacheChanged();
  });
  return removed;
}

async function clearLowResCache() {
  for (const job of lowResJobs.values()) {
    job.cancelled = true;
    job.controller.abort();
  }
  lowResJobs.clear();
  removeCacheJobNotifications();
  await withCacheGlobalTransaction(async () => {
    invalidateLowResMetaCache();
    bumpPageCacheGenerationLocked('');
    if (lowResCachesAvailable()) {
      try { await caches.delete(LOWRES_CACHE_NAME); } catch { /* ignore */ }
    }
    try { localStorage.removeItem(LOWRES_META_KEY); } catch { /* ignore */ }
    lowResMetaCache = createEmptyLowResMeta();
  });
  for (const url of lowResObjectUrls) {
    try { URL.revokeObjectURL(url); } catch { /* ignore */ }
  }
  lowResObjectUrls.clear();
  notifyLowResCacheChanged();
}

async function reconcileLowResCache({ notify = true } = {}) {
  const result = { orphansRemoved: 0, pagesRepaired: 0 };
  await withCacheGlobalTransaction(async () => {
    invalidateLowResMetaCache();
    const cache = await openLowResCache();
    if (!cache) return;
    let requests;
    try { requests = await cache.keys(); } catch { return; }
    const actualSet = new Set(requests.map((req) => req.url));
    const meta = loadLowResMeta();
    const nextMeta = JSON.parse(JSON.stringify(meta));
    let metaChanged = false;
    for (const bookId of Object.keys(nextMeta.books)) {
      const book = nextMeta.books[bookId];
      for (const quality of CACHE_QUALITIES) {
        const pages = book?.qualities?.[quality]?.pages;
        if (!pages) continue;
        for (const page of Object.keys(pages)) {
          if (!actualSet.has(lowResCacheKey(bookId, quality, Number(page)))) {
            delete pages[page];
            result.pagesRepaired++;
            metaChanged = true;
          }
        }
      }
      if ((cachedQualityCount(book, 'low') + cachedQualityCount(book, 'high')) === 0) {
        delete nextMeta.books[bookId];
        metaChanged = true;
      }
    }
    if (metaChanged && !saveLowResMeta(nextMeta, { notify: false })) return;
    const finalMeta = loadLowResMeta();
    const expected = new Set();
    for (const [bookId, book] of Object.entries(finalMeta.books)) {
      for (const quality of CACHE_QUALITIES) {
        for (const page of Object.keys(book?.qualities?.[quality]?.pages || {})) {
          expected.add(lowResCacheKey(bookId, quality, Number(page)));
        }
      }
    }
    for (const req of requests) {
      if (expected.has(req.url)) continue;
      try {
        if (await cache.delete(req)) result.orphansRemoved++;
      } catch { /* ignore */ }
    }
    if (notify && (metaChanged || result.orphansRemoved > 0)) notifyLowResCacheChanged();
  });
  return result;
}

function createLowResObjectUrl(blob) {
  const url = URL.createObjectURL(blob);
  lowResObjectUrls.add(url);
  return url;
}

function releaseLowResObjectUrl(url) {
  if (!url) return;
  if (lowResObjectUrls.delete(url)) {
    try { URL.revokeObjectURL(url); } catch { /* ignore */ }
  }
}

const highResDecodedCache = new Map();
const highResCachedImages = new WeakSet();
const highResCacheStats = {
  hits: 0,
  misses: 0,
  decodes: 0,
  evictions: 0,
  lowSkips: 0,
  bytes: 0,
  maxPages: 0,
  maxBytes: 0,
  deviceMemory: null,
};
window.__nekonoHighResCache = {
  stats: () => ({ ...highResCacheStats, entries: highResDecodedCache.size }),
  clear: () => clearHighResDecodedCache(),
};

function highResCacheKey(bookId, page) {
  return `${bookId}:${page}`;
}

function highResCacheLimits() {
  let deviceMemory = null;
  try {
    const raw = Number(navigator.deviceMemory);
    if (Number.isFinite(raw) && raw > 0) deviceMemory = raw;
  } catch { /* deviceMemory can be unavailable */ }
  let maxPages = 24;
  if (deviceMemory !== null) {
    if (deviceMemory <= 1) maxPages = 6;
    else if (deviceMemory <= 2) maxPages = 8;
    else if (deviceMemory <= 4) maxPages = 12;
    else if (deviceMemory >= 16) maxPages = 28;
  }
  return { maxPages, maxBytes: maxPages * 16 * 1024 * 1024, deviceMemory };
}

function updateHighResCacheStats() {
  const limits = highResCacheLimits();
  let bytes = 0;
  for (const entry of highResDecodedCache.values()) bytes += entry.bytes;
  highResCacheStats.bytes = bytes;
  highResCacheStats.maxPages = limits.maxPages;
  highResCacheStats.maxBytes = limits.maxBytes;
  highResCacheStats.deviceMemory = limits.deviceMemory;
}

function hasHighResDecodedPage(bookId, page) {
  return highResDecodedCache.has(highResCacheKey(bookId, page));
}

function hasHighResPageAvailable(bookId, page) {
  return hasHighResDecodedPage(bookId, page) || isPageInCacheMeta(bookId, 'high', page);
}

function takeHighResDecodedPage(bookId, page) {
  const key = highResCacheKey(bookId, page);
  const entry = highResDecodedCache.get(key);
  if (!entry) return null;
  highResDecodedCache.delete(key);
  entry.lastUsed = Date.now();
  highResDecodedCache.set(key, entry);
  highResCacheStats.hits++;
  updateHighResCacheStats();
  return entry;
}

function releaseHighResObjectUrl(url) {
  if (!url) return;
  try { URL.revokeObjectURL(url); } catch { /* ignore */ }
}

function storeHighResDecodedPage(bookId, page, img, objectUrl) {
  const key = highResCacheKey(bookId, page);
  const existing = highResDecodedCache.get(key);
  if (existing) {
    highResDecodedCache.delete(key);
    if (existing.objectUrl !== objectUrl) releaseHighResObjectUrl(existing.objectUrl);
  }
  const width = Number(img.naturalWidth) || 0;
  const height = Number(img.naturalHeight) || 0;
  const bytes = Math.max(0, width * height * 4);
  const limits = highResCacheLimits();
  let totalBytes = 0;
  for (const entry of highResDecodedCache.values()) totalBytes += entry.bytes;
  const activeImage = document.getElementById('page-image');
  while (highResDecodedCache.size > 0 && (highResDecodedCache.size + 1 > limits.maxPages || totalBytes + bytes > limits.maxBytes)) {
    let victimKey = null;
    for (const [candidateKey, candidate] of highResDecodedCache) {
      if (candidate.img === activeImage) continue;
      victimKey = candidateKey;
      break;
    }
    if (!victimKey) break;
    const victim = highResDecodedCache.get(victimKey);
    highResDecodedCache.delete(victimKey);
    totalBytes -= victim.bytes;
    highResCacheStats.evictions++;
    releaseHighResObjectUrl(victim.objectUrl);
  }
  highResCachedImages.add(img);
  highResDecodedCache.set(key, { img, objectUrl, bytes, lastUsed: Date.now() });
  highResCacheStats.decodes++;
  updateHighResCacheStats();
}

function clearHighResDecodedCache() {
  for (const entry of highResDecodedCache.values()) {
    releaseHighResObjectUrl(entry.objectUrl);
  }
  highResDecodedCache.clear();
  highResCacheStats.hits = 0;
  highResCacheStats.misses = 0;
  highResCacheStats.decodes = 0;
  highResCacheStats.evictions = 0;
  highResCacheStats.lowSkips = 0;
  updateHighResCacheStats();
}

window.addEventListener('pagehide', clearHighResDecodedCache);
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'hidden') clearHighResDecodedCache();
});

function delayWithSignal(ms, signal) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new DOMException('Aborted', 'AbortError'));
      return;
    }
    const timer = window.setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      reject(new DOMException('Aborted', 'AbortError'));
    };
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

function throwIfAborted(signal) {
  if (signal?.aborted) throw new DOMException('Aborted', 'AbortError');
}

function acquireBackgroundCacheHold() {
  if (backgroundCacheHoldCount === 0) backgroundCacheActivity.abort();
  backgroundCacheHoldCount++;
  let released = false;
  return () => {
    if (released) return;
    released = true;
    backgroundCacheHoldCount = Math.max(0, backgroundCacheHoldCount - 1);
    if (backgroundCacheHoldCount === 0) {
      backgroundCacheActivity = new AbortController();
      wakeBackgroundCacheWaiters();
    }
  };
}

function wakeBackgroundCacheWaiters() {
  const waiters = [...backgroundCacheWaiters];
  backgroundCacheWaiters.clear();
  for (const wake of waiters) wake();
}

function waitForBackgroundCacheIdle(signal) {
  if (backgroundCacheHoldCount === 0) return Promise.resolve();
  if (signal?.aborted) return Promise.reject(new DOMException('Aborted', 'AbortError'));
  return new Promise((resolve, reject) => {
    const cleanup = () => {
      backgroundCacheWaiters.delete(onResume);
      signal?.removeEventListener('abort', onAbort);
    };
    const onResume = () => {
      cleanup();
      resolve();
    };
    const onAbort = () => {
      cleanup();
      reject(new DOMException('Aborted', 'AbortError'));
    };
    backgroundCacheWaiters.add(onResume);
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

function fetchPageImageBlob(bookId, quality, page, signal) {
  throwIfAborted(signal);
  const key = `${bookId}:${quality}:${page}`;
  let entry = pageImageFetches.get(key);
  if (!entry) {
    const controller = new AbortController();
    const width = CACHE_QUALITY_WIDTH[quality] || 450;
    const url = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(page)}/image?w=${width}`;
    const options = { credentials: 'same-origin', signal: controller.signal };
    if (quality === 'low') options.priority = 'low';
    entry = { controller, waiters: 0, promise: null };
    entry.promise = (async () => {
      const res = await fetch(url, options);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const blob = await res.blob();
      if (!blob.size) throw new Error('empty page image');
      return blob;
    })().finally(() => {
      if (pageImageFetches.get(key) === entry) pageImageFetches.delete(key);
    });
    entry.promise.catch(() => {});
    pageImageFetches.set(key, entry);
  }
  entry.waiters++;
  return new Promise((resolve, reject) => {
    let done = false;
    const onAbort = () => {
      if (done) return;
      done = true;
      entry.waiters = Math.max(0, entry.waiters - 1);
      if (entry.waiters === 0) {
        if (pageImageFetches.get(key) === entry) pageImageFetches.delete(key);
        entry.controller.abort();
      }
      reject(new DOMException('Aborted', 'AbortError'));
    };
    const finish = () => {
      if (done) return;
      done = true;
      signal?.removeEventListener('abort', onAbort);
      entry.waiters = Math.max(0, entry.waiters - 1);
    };
    signal?.addEventListener('abort', onAbort, { once: true });
    entry.promise.then(
      (blob) => {
        if (done) return;
        finish();
        resolve(blob);
      },
      (error) => {
        if (done) return;
        finish();
        reject(error);
      },
    );
  });
}

async function getPageCacheResource(bookId, quality, page, { title = '', totalPages = 0, signal } = {}) {
  throwIfAborted(signal);
  let blob = null;
  try { blob = await readLowResBlobFromCache(bookId, quality, page); } catch { blob = null; }
  throwIfAborted(signal);
  if (blob) {
    await recordCacheUsage(bookId, title, totalPages, quality, { signal });
    throwIfAborted(signal);
    return { blob, fromCache: true };
  }
  const token = pageCacheToken(bookId, quality);
  const fetched = await fetchPageImageBlob(bookId, quality, page, signal);
  throwIfAborted(signal);
  const written = await writeLowResPageToCache(bookId, quality, page, fetched, { title, totalPages, token, signal });
  throwIfAborted(signal);
  if (written) await evictLowResCache(bookId, quality);
  return { blob: fetched, fromCache: false };
}

function getLowResPageResource(bookId, page, options = {}) {
  return getPageCacheResource(bookId, 'low', page, options);
}

async function ensurePageCached(bookId, quality, page, { title = '', totalPages = 0, signal, retries = 2 } = {}) {
  throwIfAborted(signal);
  if (isPageInCacheMeta(bookId, quality, page)) return true;
  const token = pageCacheToken(bookId, quality);
  const attempt = async () => {
    throwIfAborted(signal);
    if (token !== pageCacheToken(bookId, quality)) throw new DOMException('Aborted', 'AbortError');
    const cached = await readLowResBlobFromCache(bookId, quality, page);
    throwIfAborted(signal);
    if (cached) {
      await recordCacheUsage(bookId, title, totalPages, quality, { signal });
      throwIfAborted(signal);
      return true;
    }
    const blob = await fetchPageImageBlob(bookId, quality, page, signal);
    throwIfAborted(signal);
    if (token !== pageCacheToken(bookId, quality)) throw new DOMException('Aborted', 'AbortError');
    const written = await writeLowResPageToCache(bookId, quality, page, blob, { title, totalPages, token, signal });
    throwIfAborted(signal);
    if (!written) {
      if (token !== pageCacheToken(bookId, quality)) throw new DOMException('Aborted', 'AbortError');
      throw new Error('failed to persist page cache');
    }
    await evictLowResCache(bookId, quality);
    return true;
  };
  for (let i = 0; i <= retries; i++) {
    if (signal?.aborted) throw new DOMException('Aborted', 'AbortError');
    try {
      return await attempt();
    } catch (error) {
      if (signal?.aborted || navigator.onLine === false || i === retries) throw error;
      await delayWithSignal((i + 1) * 300, signal);
    }
  }
  return false;
}

function ensureLowResPageCached(bookId, page, { title = '', totalPages = 0, signal, retries = 2 } = {}) {
  return ensurePageCached(bookId, 'low', page, { title, totalPages, signal, retries });
}

function cancelPageCacheJob(bookId, quality = 'low') {
  const job = lowResJobs.get(`${bookId}:${quality}`);
  if (!job) return false;
  job.cancelled = true;
  job.controller.abort();
  return true;
}

let cacheJobSeq = 0;
function ensureBookPageCache(bookId, title = '', totalPages = 0, quality = 'low', { onProgress, notifyCached = false, background = false } = {}) {
  if (!bookId || !(totalPages > 0)) return Promise.resolve();
  const jobKey = `${bookId}:${quality}`;
  const existing = lowResJobs.get(jobKey);
  if (existing) {
    if (!background && existing.background) {
      existing.background = false;
      wakeBackgroundCacheWaiters();
    }
    existing.listeners.add(updateCacheJobNotification);
    try { updateCacheJobNotification(existing.snapshot(existing.done)); } catch { /* ignore progress callback errors */ }
    if (onProgress) {
      existing.listeners.add(onProgress);
      try { onProgress(existing.snapshot(existing.done)); } catch { /* ignore progress callback errors */ }
    }
    return existing.promise;
  }
  const controller = new AbortController();
  invalidateLowResMetaCache();
  const existingBook = loadLowResMeta().books[bookId];
  const existingPages = existingBook?.qualities?.[quality]?.pages || {};
  const queue = [];
  for (let page = 0; page < totalPages; page++) {
    if (!Object.prototype.hasOwnProperty.call(existingPages, page)) queue.push(page);
  }
  const initialCached = totalPages - queue.length;
  const cacheNotificationId = `cache-job:${bookId}:${quality}`;
  if (!queue.length) {
    const snapshot = {
      bookId, quality, title, totalPages, initialCached,
      cached: totalPages, failed: 0, done: true, cancelled: false,
      jobId: `${jobKey}:noop`,
    };
    if (notifyCached) {
      dismissedNotificationIds.delete(cacheNotificationId);
      updateCacheJobNotification(snapshot);
    }
    if (onProgress) {
      try { onProgress(snapshot); } catch { /* ignore progress callback errors */ }
    }
    return Promise.resolve();
  }
  dismissedNotificationIds.delete(cacheNotificationId);
  const job = {
    controller,
    promise: null,
    cancelled: false,
    done: false,
    background: !!background,
    listeners: new Set(),
    jobId: `${jobKey}:${Date.now()}:${++cacheJobSeq}`,
    bookId,
    quality,
    title,
    totalPages,
    initialCached,
    cachedCount: initialCached,
    failedCount: 0,
    snapshot(done = this.done) {
      return {
        jobId: this.jobId,
        bookId: this.bookId,
        quality: this.quality,
        title: this.title,
        totalPages: this.totalPages,
        initialCached: this.initialCached,
        cached: this.cachedCount,
        failed: this.failedCount,
        done,
        cancelled: this.cancelled,
      };
    },
    broadcast(done = this.done) {
      const info = this.snapshot(done);
      for (const listener of this.listeners) {
        try { listener(info); } catch { /* ignore progress callback errors */ }
      }
    },
  };
  job.listeners.add(updateCacheJobNotification);
  if (onProgress) job.listeners.add(onProgress);
  lowResJobs.set(jobKey, job);
  job.broadcast(false);
  if (!queue.length) {
    job.done = true;
    job.broadcast(true);
    job.promise = Promise.resolve();
    if (lowResJobs.get(jobKey) === job) lowResJobs.delete(jobKey);
    return job.promise;
  }
  const run = async () => {
    let cursor = 0;
    const worker = async () => {
      while (!controller.signal.aborted && navigator.onLine !== false) {
        if (job.background) {
          try {
            while (job.background && backgroundCacheHoldCount > 0) {
              await waitForBackgroundCacheIdle(controller.signal);
            }
          } catch {
            return;
          }
        }
        if (controller.signal.aborted || navigator.onLine === false) return;
        const page = queue[cursor++];
        if (page === undefined) return;
        const activitySignal = job.background ? backgroundCacheActivity.signal : null;
        const attemptController = new AbortController();
        let pausedAttempt = false;
        const onJobAbort = () => attemptController.abort();
        const onActivityAbort = () => {
          if (job.background) {
            pausedAttempt = true;
            attemptController.abort();
          }
        };
        controller.signal.addEventListener('abort', onJobAbort, { once: true });
        activitySignal?.addEventListener('abort', onActivityAbort, { once: true });
        try {
          await ensurePageCached(bookId, quality, page, { title, totalPages, signal: attemptController.signal });
          if (controller.signal.aborted) return;
          job.cachedCount++;
          job.broadcast(false);
        } catch (error) {
          if (controller.signal.aborted || navigator.onLine === false) {
            controller.abort();
            return;
          }
          if (pausedAttempt) {
            queue.splice(cursor, 0, page);
            continue;
          }
          if (error?.name === 'AbortError') {
            controller.abort();
            return;
          }
          job.failedCount++;
          job.broadcast(false);
        } finally {
          controller.signal.removeEventListener('abort', onJobAbort);
          activitySignal?.removeEventListener('abort', onActivityAbort);
        }
      }
    };
    const workerCount = Math.min(job.background ? BACKGROUND_LOWRES_CACHE_CONCURRENCY : LOWRES_CACHE_CONCURRENCY, queue.length);
    await Promise.all(Array.from({ length: workerCount }, () => worker()));
  };
  job.promise = run().catch(() => {}).finally(() => {
    job.done = true;
    job.broadcast(true);
    if (lowResJobs.get(jobKey) === job) lowResJobs.delete(jobKey);
  });
  return job.promise;
}

function ensureBookLowResCached(bookId, title = '', totalPages = 0) {
  return ensureBookPageCache(bookId, title, totalPages, 'low', { background: true });
}

const HIGH_RES_PRELOAD_DELAY_MS = 180;
let highResPreloadSeq = 0;

function cancelReader(reader) {
  if (!reader) return;
  try {
    const pending = reader.cancel();
    if (pending && typeof pending.catch === 'function') pending.catch(() => {});
  } catch { /* ignore */ }
}

function startHighResPreload(bookId, page, signal, { delayMs } = {}) {
  const highUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(page)}/image?w=1600`;
  const seq = ++highResPreloadSeq;
  const cached = signal?.aborted ? null : takeHighResDecodedPage(bookId, page);
  if (cached) {
    return {
      img: cached.img,
      ready: Promise.resolve('loaded'),
      state: () => 'loaded',
      url: highUrl,
      getObjectUrl: () => cached.objectUrl,
      abort: () => {},
      releaseObjectUrl: () => {},
      cached: true,
      decoded: true,
      highOnly: true,
    };
  }
  highResCacheStats.misses++;
  updateHighResCacheStats();
  const highCachedInStorage = isPageInCacheMeta(bookId, 'high', page);
  const effectiveDelayMs = delayMs === undefined
    ? (highCachedInStorage ? 0 : HIGH_RES_PRELOAD_DELAY_MS)
    : delayMs;
  const img = new Image();
  img.decoding = 'async';
  img.alt = `ページ ${pageNumberFromIndex(page)}`;
  img.setAttribute('decoding', 'async');
  img.setAttribute('fetchpriority', 'high');
  let state = 'pending';
  let objectUrl = null;
  let storedInCache = false;
  let timer = 0;
  let fetchController = null;
  let reader = null;
  let resolveReady;
  let onAbort = null;
  const ready = new Promise((resolve) => { resolveReady = resolve; });
  const isStale = () => seq !== highResPreloadSeq || !!signal?.aborted;
  const cancelInFlight = () => {
    if (timer) {
      clearTimeout(timer);
      timer = 0;
    }
    if (fetchController) {
      fetchController.abort();
      fetchController = null;
    }
    if (reader) {
      cancelReader(reader);
      reader = null;
    }
  };
  const settle = (next) => {
    if (state !== 'pending') return;
    state = next;
    if (timer) {
      clearTimeout(timer);
      timer = 0;
    }
    if (signal && onAbort) signal.removeEventListener('abort', onAbort);
    resolveReady(next);
  };
  onAbort = () => {
    cancelInFlight();
    if (state === 'pending') {
      if (objectUrl && !storedInCache) {
        releaseHighResObjectUrl(objectUrl);
        objectUrl = null;
      }
      settle('aborted');
    }
  };
  img.addEventListener('load', () => {
    if (state !== 'pending') return;
    const finalize = () => {
      if (state !== 'pending') return;
      if (isStale()) {
        if (objectUrl && !storedInCache) {
          releaseHighResObjectUrl(objectUrl);
          objectUrl = null;
        }
        settle('aborted');
        return;
      }
      storeHighResDecodedPage(bookId, page, img, objectUrl);
      storedInCache = true;
      handle.decoded = true;
      settle('loaded');
    };
    if (typeof img.decode === 'function') img.decode().then(finalize, finalize);
    else finalize();
  }, { once: true });
  img.addEventListener('error', () => {
    if (state === 'pending' && objectUrl && !storedInCache) {
      releaseHighResObjectUrl(objectUrl);
      objectUrl = null;
    }
    settle(isStale() ? 'aborted' : 'failed');
  }, { once: true });
  const run = async () => {
    timer = 0;
    if (isStale()) {
      settle('aborted');
      return;
    }
    let blob = null;
    try { blob = await readLowResBlobFromCache(bookId, 'high', page); } catch { blob = null; }
    if (isStale()) {
      settle('aborted');
      return;
    }
    if (blob) {
      await recordCacheUsage(bookId, '', 0, 'high');
      if (isStale()) {
        settle('aborted');
        return;
      }
      objectUrl = URL.createObjectURL(blob);
    } else {
      fetchController = new AbortController();
      try {
        const res = await fetch(highUrl, {
          credentials: 'same-origin',
          signal: fetchController.signal,
          priority: 'high',
        });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const chunks = [];
        let total = 0;
        if (res.body?.getReader) {
          reader = res.body.getReader();
          while (true) {
            if (isStale()) throw new DOMException('Aborted', 'AbortError');
            const { done, value } = await reader.read();
            if (done) break;
            if (value?.byteLength) {
              chunks.push(value);
              total += value.byteLength;
            }
          }
          reader = null;
        } else {
          const buffer = await res.arrayBuffer();
          if (isStale()) throw new DOMException('Aborted', 'AbortError');
          chunks.push(new Uint8Array(buffer));
          total = buffer.byteLength;
        }
        if (isStale()) throw new DOMException('Aborted', 'AbortError');
        if (!total) throw new Error('empty page image');
        const contentType = res.headers.get('content-type') || 'image/jpeg';
        blob = new Blob(chunks, { type: contentType });
        objectUrl = URL.createObjectURL(blob);
      } catch (e) {
        if (reader) {
          cancelReader(reader);
          reader = null;
        }
        fetchController = null;
        if (objectUrl && !storedInCache) {
          releaseHighResObjectUrl(objectUrl);
          objectUrl = null;
        }
        if (e?.name === 'AbortError' || isStale()) {
          settle('aborted');
          return;
        }
        settle('failed');
        return;
      }
    }
    if (isStale()) {
      if (objectUrl && !storedInCache) {
        releaseHighResObjectUrl(objectUrl);
        objectUrl = null;
      }
      settle('aborted');
      return;
    }
    img.src = objectUrl;
  };
  const handle = {
    img,
    ready,
    state: () => state,
    url: highUrl,
    getObjectUrl: () => objectUrl,
    abort: () => onAbort(),
    releaseObjectUrl: () => {
      if (storedInCache) return;
      if (objectUrl) {
        releaseHighResObjectUrl(objectUrl);
        objectUrl = null;
      }
    },
    cached: false,
    decoded: false,
    highOnly: highCachedInStorage,
  };
  if (isStale()) {
    settle('aborted');
    return handle;
  }
  signal?.addEventListener('abort', onAbort, { once: true });
  if (effectiveDelayMs > 0) timer = window.setTimeout(() => { void run(); }, effectiveDelayMs);
  else void run();
  return handle;
}

function waitForFirstPageImage(lowPromise, highPreload, signal) {
  return new Promise((resolve) => {
    let settled = false;
    let lowResource = null;
    let lowFailed = !lowPromise;
    let highState = 'pending';
    const finish = (value) => {
      if (settled) return;
      settled = true;
      resolve(value);
    };
    const check = () => {
      if (settled) return;
      if (highState === 'loaded') { finish({ kind: 'high' }); return; }
      if (lowResource) { finish({ kind: 'low', resource: lowResource }); return; }
      if (lowFailed && (highState === 'failed' || highState === 'aborted')) finish({ kind: 'error' });
    };
    highPreload.ready.then((state) => { highState = state; check(); });
    if (lowPromise) {
      lowPromise.then((resource) => {
        lowResource = resource;
        check();
      }, () => {
        lowFailed = true;
        check();
      });
    }
    signal?.addEventListener('abort', () => finish({ kind: 'aborted' }), { once: true });
  });
}

window.addEventListener('online', () => {
  if (!viewerShell?.bookId) return;
  const book = loadLowResMeta().books[viewerShell.bookId];
  if (book) void ensureBookLowResCached(viewerShell.bookId, book.title, book.totalPages);
});

window.addEventListener('storage', (event) => {
  if (event.key !== LOWRES_META_KEY && event.key !== LOWRES_SETTINGS_KEY && event.key !== null) return;
  invalidateLowResMetaCache();
  if (event.key === LOWRES_SETTINGS_KEY || event.key === null) lowResSettingsCache = null;
  notifyLowResCacheChanged();
});

const pageDataCache = new Map();
const MAX_PAGE_DATA_CACHE = 6;
let viewerShell = null;

function clearPageDataCache() {
  pageDataCache.clear();
}

function pageDataKey(bookId, page) {
  return `${bookId}:${page}`;
}

function invalidatePageData(bookId, page) {
  pageDataCache.delete(pageDataKey(bookId, page));
}

function cachePageData(bookId, page, data) {
  const key = pageDataKey(bookId, page);
  pageDataCache.delete(key);
  pageDataCache.set(key, data);
  while (pageDataCache.size > MAX_PAGE_DATA_CACHE) {
    const oldest = pageDataCache.keys().next().value;
    pageDataCache.delete(oldest);
  }
}

async function takePageData(bookId, page, signal) {
  const key = pageDataKey(bookId, page);
  if (pageDataCache.has(key)) {
    const data = pageDataCache.get(key);
    pageDataCache.delete(key);
    return { data, cached: true };
  }
  const data = await api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(page)}`, { signal });
  return { data, cached: false };
}

function prefetchPageData(bookId, page, total) {
  if (page < 0 || page >= total) return;
  const key = pageDataKey(bookId, page);
  if (pageDataCache.has(key)) return;
  if (viewerShell?.bookId === bookId && viewerShell.page === page) return;
  api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(page)}`).then((data) => {
    if (viewerShell?.bookId === bookId && viewerShell.page === page) return;
    if (!pageDataCache.has(key)) cachePageData(bookId, page, data);
  }).catch(() => { /* prefetch failures are harmless */ });
}

function prefetchAdjacentPages(bookId, page, total, direction, signal, bookTitle = '') {
  if (!bookId || !(total > 1)) return;
  const dir = direction < 0 ? -1 : 1;
  const nearDirs = [page + dir, page - dir].filter((idx, i, arr) => idx >= 0 && idx < total && arr.indexOf(idx) === i);
  const farDirs = [page + 2 * dir, page - 2 * dir].filter((idx, i, arr) => idx >= 0 && idx < total && arr.indexOf(idx) === i && !nearDirs.includes(idx));
  const lowOrder = [...nearDirs, ...farDirs];
  if (signal?.aborted) return;
  for (const idx of lowOrder) {
    if (signal?.aborted) return;
    void ensureLowResPageCached(bookId, idx, { title: bookTitle, totalPages: total, signal }).catch(() => {});
  }
  for (const idx of lowOrder) {
    if (signal?.aborted) return;
    prefetchPageData(bookId, idx, total);
  }
}

function storedOutlineCollapsed() {
  try {
    const v = localStorage.getItem(OUTLINE_STORAGE_KEY);
    if (v === '1') return true;
    if (v === '0') return false;
  } catch { /* storage can be unavailable */ }
  return !!window.matchMedia?.('(max-width: 900px)')?.matches;
}

function outlineHtml(nodes, current) {
  return (nodes || []).map((n) => {
    const pageIdx = pageIndexFromNumber(n.page_idx);
    const pageNum = pageNumberFromIndex(pageIdx);
    return `
    <li>
      <button data-page="${escapeHtml(pageNum)}" class="${pageIdx === current ? 'active' : ''}">${escapeHtml(n.title)} <span class="muted">${escapeHtml(pageNum)}</span></button>
      ${n.children?.length ? `<ul class="outline-list outline-children">${outlineHtml(n.children, current)}</ul>` : ''}
    </li>`}).join('');
}

async function renderViewer(bookId, requestedPage, query = '') {
  if (viewerShell && viewerShell.bookId === bookId && viewerShell.updatePage) {
    return viewerShell.updatePage(requestedPage, query);
  }
  const version = ++renderSeq;
  let book, pageData, outline;
  try {
    book = await api(`/api/v1/books/${encodeURIComponent(bookId)}`);
    if (version !== renderSeq) return;
    const resolvedPage = pageIndexFromNumber(pageNumberFromIndex(requestedPage), book.page_count);
    const canonicalHash = viewerDocHash(bookId, resolvedPage, query);
    if (location.hash !== canonicalHash) history.replaceState(null, '', canonicalHash);
    [pageData, outline] = await Promise.all([
      api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(resolvedPage)}`),
      api(`/api/v1/books/${encodeURIComponent(bookId)}/outline`),
    ]);
  } catch (e) {
    if (version !== renderSeq) return;
    if (e?.code === 'legacy_pdf_background' || /旧形式の本です/.test(e?.message || '')) {
      root.innerHTML = `${topbarHtml()}<div class="loading legacy-viewer-error" role="alert">
        <p class="legacy-viewer-message">旧形式の本です。削除して取り込み直してください。</p>
        <div class="row legacy-viewer-actions">
          <button type="button" class="danger" id="legacy-delete-book">この本を削除</button>
          <a href="#/" class="back-link">蔵書一覧へ戻る</a>
        </div>
      </div>`;
      bindTopbar();
      document.getElementById('legacy-delete-book')?.addEventListener('click', async () => {
        try {
          await deleteBookAndLocalData(bookId);
          location.hash = '#/';
        } catch (err) {
          alert(`削除に失敗しました: ${err.message || err}`);
        }
      });
      return;
    }
    root.innerHTML = `${topbarHtml()}<div class="loading">ページを開けません: ${escapeHtml(e.message)} <a href="#/">蔵書一覧へ</a></div>`;
    bindTopbar();
    return;
  }
  if (version !== renderSeq) return;
  document.title = `${book.title} - nekono-library`;
  const total = book.page_count;
  const page = pageIndexFromNumber(pageNumberFromIndex(requestedPage), total);
  let viewerQuery = query;
  const highResImgUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(page)}/image?w=1600`;
  const annotations = pageData.elements || [];
  const outlineCollapsed = storedOutlineCollapsed();
  const outlineToggleLabel = outlineCollapsed ? '目次を表示' : '目次を隠す';
  const openBooks = rememberOpenBook({ id: book.id || bookId, title: book.title, author: book.author || '' });
  currentViewerUiAbort?.abort();
  const viewerUiAc = new AbortController();
  currentViewerUiAbort = viewerUiAc;
  const viewerUiSignal = viewerUiAc.signal;
  const viewerBlobUrls = new Set();
  let currentPage = page;
  let targetPage = page;
  let mountedPageIndex = page;
  let readDirection = 1;
  root.innerHTML = `
    ${viewerTopbarHtml(book.id || bookId, book, openBooks)}
    <div class="viewer${outlineCollapsed ? ' outline-collapsed' : ''}">
      <aside class="viewer-side" id="viewer-side" aria-label="目次">
        <div class="viewer-side-head">
          <h2>目次</h2>
        </div>
        <div class="viewer-side-scroll" id="outline-scroll">
          <ul class="outline-list">${outline.outline?.length ? outlineHtml(outline.outline, page) : '<li class="muted">目次はありません</li>'}</ul>
        </div>
      </aside>
      <main class="viewer-main">
        <div class="viewer-search-bar hidden" id="viewer-search-bar" role="search" aria-label="この本を検索">
          <input id="viewer-search-input" type="search" placeholder="この本を検索" aria-label="この本を検索" autocomplete="off" spellcheck="false">
          <span class="viewer-search-count" id="viewer-search-count" role="status" aria-live="polite"></span>
          <button type="button" id="viewer-search-prev" class="icon-button viewer-search-nav" aria-label="前のヒット" title="前のヒット（Shift+Enter）" disabled>${ICON.chevronLeft}</button>
          <button type="button" id="viewer-search-next" class="icon-button viewer-search-nav" aria-label="次のヒット" title="次のヒット（Enter）" disabled>${ICON.chevronRight}</button>
          <button type="button" id="viewer-search-close" class="icon-button viewer-search-close" aria-label="検索を閉じる" title="検索を閉じる（Esc）">${ICON.close}</button>
        </div>
        <div class="viewer-toolrow" id="viewer-toolrow">
          <div class="annot-toolbar" id="annot-toolbar" role="toolbar" aria-label="注釈ツール">
            <div class="annot-tool-group annot-tools" role="group" aria-label="ツール">
              <button type="button" class="annot-tool" data-tool="pen" aria-label="ペン" title="ペン" aria-pressed="false">${ICON.pen}</button>
              <button type="button" class="annot-tool" data-tool="marker" aria-label="マーカー" title="マーカー" aria-pressed="false">${ICON.marker}</button>
              <button type="button" class="annot-tool" data-tool="text" aria-label="テキスト" title="テキスト" aria-pressed="false">${ICON.text}</button>
              <button type="button" class="annot-tool" data-tool="eraser" aria-label="消しゴム" title="消しゴム" aria-pressed="false">${ICON.eraser}</button>
              <button type="button" class="annot-tool active" data-tool="hand" aria-label="手のひらモード" title="手のひらモード" aria-pressed="true">${ICON.hand}</button>
            </div>
            <div class="annot-tool-group annot-insert" role="group" aria-label="画像と貼り付け">
              <button type="button" class="annot-tool" id="annot-image-btn" data-tool="image" aria-label="画像" title="画像を追加" aria-pressed="false">${ICON.image}</button>
              <button type="button" class="annot-icon-btn" id="annot-paste-btn" aria-label="貼り付け" title="クリップボードから貼り付け">${ICON.paste}</button>
              <input id="annot-image-input" type="file" accept="image/png,image/jpeg,image/webp" multiple hidden>
            </div>
            <div class="annot-tool-group annot-history" role="group" aria-label="履歴">
              <button type="button" class="annot-icon-btn" id="annot-undo" aria-label="取り消し" title="取り消し" disabled>${ICON.undo}</button>
              <button type="button" class="annot-icon-btn" id="annot-redo" aria-label="やり直し" title="やり直し" disabled>${ICON.redo}</button>
            </div>
            <div class="annot-options-slot" id="annot-options-slot">
              <div class="annot-tool-group annot-palette-group hidden" id="annot-palette-group">
                <div class="annot-palette" id="annot-palette" role="group" aria-label="色"></div>
              </div>
              <div class="annot-tool-group annot-width-presets hidden" id="annot-width-presets" role="group" aria-label="太さ"></div>
              <div class="annot-tool-group annot-text-options hidden" id="annot-text-size-control" role="group" aria-label="テキスト設定">
                <select id="annot-font-family" aria-label="フォント" title="フォント">
                  <option value="sans">Noto Sans</option>
                  <option value="serif">Noto Serif</option>
                  <option value="rounded">M PLUS Rounded 1c</option>
                </select>
                <input id="annot-font-size" type="number" min="4" max="200" step="0.5" value="16" aria-label="文字サイズ" title="文字サイズ">
                <span class="annot-unit" aria-hidden="true">pt</span>
                <input id="annot-text-toolbar-color" type="color" value="#24221f" aria-label="文字色" title="文字色">
                <select id="annot-font-align" aria-label="文字配置" title="文字配置">
                  <option value="left">左</option>
                  <option value="center">中央</option>
                  <option value="right">右</option>
                </select>
              </div>
            </div>
            <span class="annot-meta">
              <span class="sr-only annot-count" id="annot-count" data-count="0">0 件</span>
              <span class="sr-only annot-status" id="annot-status" data-pending="0" role="status" aria-live="polite">準備中…</span>
              <span class="annot-sync-dot hidden" id="annot-sync-dot" aria-hidden="true"></span>
            </span>
          </div>
          <div class="viewer-pagebar" aria-label="ページ移動">
            <button type="button" id="outline-toggle" class="icon-button${outlineCollapsed ? '' : ' active'}" aria-label="${outlineToggleLabel}" title="${outlineToggleLabel}" aria-expanded="${!outlineCollapsed}" aria-controls="viewer-side">${ICON.panelLeft}</button>
            <span class="pagebar-sep" aria-hidden="true"></span>
            <button type="button" id="prev-btn" class="icon-button page-nav-btn" aria-label="前のページ" title="前のページ" ${page <= 0 ? 'disabled' : ''}>${ICON.chevronLeft}</button>
            <span class="page-indicator" id="page-indicator" aria-live="polite">${escapeHtml(pageNumberFromIndex(page))} / ${escapeHtml(total)}</span>
            <button type="button" id="next-btn" class="icon-button page-nav-btn" aria-label="次のページ" title="次のページ" ${page >= total - 1 ? 'disabled' : ''}>${ICON.chevronRight}</button>
            <input id="page-input" type="number" min="1" max="${escapeHtml(total)}" value="${escapeHtml(pageNumberFromIndex(page))}" aria-label="ページ番号">
            <span class="pagebar-sep" aria-hidden="true"></span>
            <div class="zoom-controls" role="group" aria-label="ズーム">
              <button type="button" id="zoom-out-btn" class="icon-button" aria-label="縮小" title="縮小">${ICON.minus}</button>
              <span class="zoom-indicator" id="zoom-indicator" aria-live="polite">100%</span>
              <button type="button" id="zoom-in-btn" class="icon-button" aria-label="拡大" title="拡大">${ICON.plus}</button>
              <button type="button" id="zoom-fit-btn" class="icon-button" aria-label="フィットに戻す" title="フィットに戻す">${ICON.fit}</button>
            </div>
          </div>
        </div>
        <div class="annot-slot-popover hidden" id="annot-slot-popover" role="dialog" aria-label="スロット調整"></div>
        <div class="page-stage-wrap" id="page-stage-wrap">
          <div class="page-stage" id="page-stage">
            <div class="page-stage-inner">
            <div class="page-canvas-wrap" id="page-canvas-wrap">
              <img id="page-image" data-high-src="${escapeHtml(highResImgUrl)}" alt="ページ ${escapeHtml(pageNumberFromIndex(page))}" decoding="async" fetchpriority="high">
              <div id="search-highlights" class="search-highlights" aria-hidden="true"></div>
              <canvas id="annot-committed" class="annot-canvas" aria-hidden="true"></canvas>
              <canvas id="annot-drawing" class="annot-canvas" aria-label="注釈キャンバス"></canvas>
              <div id="text-selection-box" class="text-selection-box hidden">
                <div class="text-selection-actions">
                  <button type="button" id="text-edit-btn" class="text-overlay-btn" aria-label="テキストを編集" title="テキストを編集">${ICON.edit}</button>
                  <button type="button" id="text-delete-btn" class="text-overlay-btn danger" aria-label="テキストを削除" title="テキストを削除">${ICON.trash}</button>
                </div>
              </div>
              <textarea id="text-inline-editor" class="text-inline-editor hidden" aria-label="テキストを入力" spellcheck="false"></textarea>
              <div id="brush-cursor" class="brush-cursor hidden" aria-hidden="true"></div>
            </div>
            </div>
            <div id="page-error" class="page-error hidden" role="alert">ページ画像を読み込めませんでした</div>
          </div>
          <span class="page-loading hidden" id="page-loading" role="status" aria-label="読み込み中"></span>
        </div>
      </main>
    </div>`;
  bindTopbar();
  const openBooksBtn = document.getElementById('open-books-btn');
  const openBooksMenu = document.getElementById('open-books-menu');
  const setOpenBooksOpen = (open, { focusFirst = false } = {}) => {
    if (!openBooksBtn || !openBooksMenu) return;
    openBooksMenu.classList.toggle('hidden', !open);
    openBooksBtn.setAttribute('aria-expanded', String(open));
    if (open && focusFirst) {
      const target = openBooksMenu.querySelector('.open-book-item.active .open-book-link') ||
        openBooksMenu.querySelector('.open-book-link, .open-book-close');
      target?.focus();
    }
  };
  openBooksBtn?.addEventListener('click', (ev) => {
    const willOpen = openBooksMenu?.classList.contains('hidden');
    setOpenBooksOpen(!!willOpen, { focusFirst: ev.detail === 0 });
  }, { signal: viewerUiSignal });
  openBooksMenu?.addEventListener('click', (ev) => {
    const closeBtn = ev.target.closest?.('[data-close-open-book]');
    if (closeBtn) {
      ev.preventDefault();
      ev.stopPropagation();
      const id = closeBtn.dataset.closeOpenBook;
      const remaining = removeOpenBook(id);
      if (id === (book.id || bookId)) {
        const next = remaining[0];
        location.hash = next ? viewerDocHash(next.id, 0) : '#/';
        return;
      }
      closeBtn.closest('.open-book-item')?.remove();
      const list = openBooksMenu.querySelector('.open-books-list');
      if (list && !list.querySelector('.open-book-item')) {
        list.innerHTML = '<li class="muted open-books-empty">開いている本はありません</li>';
      }
      return;
    }
    if (ev.target.closest?.('.open-book-link')) setOpenBooksOpen(false);
  }, { signal: viewerUiSignal });
  document.addEventListener('pointerdown', (ev) => {
    if (!openBooksMenu || openBooksMenu.classList.contains('hidden')) return;
    if (openBooksBtn?.contains(ev.target) || openBooksMenu.contains(ev.target)) return;
    setOpenBooksOpen(false);
  }, { signal: viewerUiSignal });
  document.addEventListener('keydown', (ev) => {
    if (!openBooksMenu || openBooksMenu.classList.contains('hidden')) return;
    if (ev.key === 'Escape') {
      ev.preventDefault();
      setOpenBooksOpen(false);
      openBooksBtn?.focus();
      return;
    }
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      const nodes = Array.from(openBooksMenu.querySelectorAll('a, button'));
      if (!nodes.length) return;
      ev.preventDefault();
      const idx = nodes.indexOf(document.activeElement);
      const nextIdx = ev.key === 'ArrowDown'
        ? (idx + 1 + nodes.length) % nodes.length
        : (idx - 1 + nodes.length) % nodes.length;
      nodes[nextIdx].focus();
    }
  }, { signal: viewerUiSignal });
  const clearPagebarSelectionIfNeeded = () => {
    const sel = window.getSelection?.();
    if (!sel || sel.rangeCount === 0) return;
    if (isEditableTarget(document.activeElement)) return;
    const node = sel.anchorNode;
    const el = node && (node.nodeType === 1 ? node : node.parentElement);
    if (!el || isEditableTarget(el)) return;
    if (!el.closest('.viewer-pagebar, .annot-toolbar')) return;
    sel.removeAllRanges();
  };
  const go = (n) => {
    clearPagebarSelectionIfNeeded();
    const bounded = pageIndexFromNumber(pageNumberFromIndex(n), total);
    if (bounded === targetPage && (bounded === currentPage || loadingTargetPage === bounded)) return;
    if (bounded === targetPage && loadingTargetPage !== null) return;
    void loadViewerPage(bounded);
  };
  let outlineCollapsedState = outlineCollapsed;
  const viewerEl = root.querySelector('.viewer');
  const outlineToggle = document.getElementById('outline-toggle');
  const updateOutlineToggle = () => {
    if (!outlineToggle) return;
    const label = outlineCollapsedState ? '目次を表示' : '目次を隠す';
    outlineToggle.setAttribute('aria-expanded', String(!outlineCollapsedState));
    outlineToggle.setAttribute('aria-label', label);
    outlineToggle.title = label;
    outlineToggle.classList.toggle('active', !outlineCollapsedState);
  };
  outlineToggle?.addEventListener('click', () => {
    outlineCollapsedState = !outlineCollapsedState;
    viewerEl?.classList.toggle('outline-collapsed', outlineCollapsedState);
    try { localStorage.setItem(OUTLINE_STORAGE_KEY, outlineCollapsedState ? '1' : '0'); } catch { /* ignore */ }
    updateOutlineToggle();
    window.dispatchEvent(new Event('resize'));
  });
  updateOutlineToggle();
  document.getElementById('prev-btn')?.addEventListener('click', (ev) => {
    if (!acceptInputEvent(ev)) return;
    go(targetPage - 1);
  });
  document.getElementById('next-btn')?.addEventListener('click', (ev) => {
    if (!acceptInputEvent(ev)) return;
    go(targetPage + 1);
  });
  document.getElementById('page-input')?.addEventListener('change', (ev) => {
    if (!acceptInputEvent(ev)) {
      ev.target.value = String(pageNumberFromIndex(targetPage));
      return;
    }
    const pageNumber = Number.parseInt(ev.target.value, 10);
    if (Number.isNaN(pageNumber)) {
      ev.target.value = String(pageNumberFromIndex(targetPage));
      return;
    }
    go(pageIndexFromNumber(pageNumber, total));
  });
  document.querySelectorAll('.viewer-side [data-page]').forEach((el) => {
    el.addEventListener('click', (ev) => {
      if (!acceptInputEvent(ev)) return;
      const pageNumber = Number.parseInt(el.getAttribute('data-page') || '', 10);
      if (!Number.isNaN(pageNumber)) go(pageIndexFromNumber(pageNumber, total));
    });
  });

  // Fit page to the stage viewport and support zoom (buttons, ctrl+wheel, pinch, keys).
  const stage = document.getElementById('page-stage');
  const pageWrap = document.getElementById('page-canvas-wrap');
  const zoomIndicator = document.getElementById('zoom-indicator');
  const zoomInBtn = document.getElementById('zoom-in-btn');
  const zoomOutBtn = document.getElementById('zoom-out-btn');
  const zoomFitBtn = document.getElementById('zoom-fit-btn');
  let pageWidthPt = Number(pageData?.width_pt) > 0 ? Number(pageData.width_pt) : 595;
  let pageHeightPt = Number(pageData?.height_pt) > 0 ? Number(pageData.height_pt) : 842;
  const ZOOM_MIN = 0.5;
  const ZOOM_MAX = 4;
  const ZOOM_STEP = 1.25;
  let zoomFactor = 1;
  const updatePageSize = () => {
    if (!stage || !pageWrap) return null;
    const rect = stage.getBoundingClientRect();
    if (rect.width < 2 || rect.height < 2) return null;
    const availW = Math.max(40, rect.width - 33);
    const availH = Math.max(40, rect.height - 33);
    const fitScale = Math.min(availW / pageWidthPt, availH / pageHeightPt);
    const width = Math.max(1, Math.floor(pageWidthPt * fitScale * zoomFactor));
    const height = Math.max(1, Math.floor(pageHeightPt * fitScale * zoomFactor));
    pageWrap.style.width = `${width}px`;
    pageWrap.style.height = `${height}px`;
    if (zoomIndicator) zoomIndicator.textContent = `${Math.round(zoomFactor * 100)}%`;
    if (zoomInBtn) zoomInBtn.disabled = zoomFactor >= ZOOM_MAX - 0.001;
    if (zoomOutBtn) zoomOutBtn.disabled = zoomFactor <= ZOOM_MIN + 0.001;
    return { rect, width, height, fitScale };
  };
  const applyLayout = () => {
    if (!stage || !pageWrap) return;
    const rect = stage.getBoundingClientRect();
    if (rect.width < 2 || rect.height < 2) return;
    const prevScrollW = Math.max(1, stage.scrollWidth);
    const prevScrollH = Math.max(1, stage.scrollHeight);
    const centerX = (stage.scrollLeft + stage.clientWidth / 2) / prevScrollW;
    const centerY = (stage.scrollTop + stage.clientHeight / 2) / prevScrollH;
    if (!updatePageSize()) return;
    if (zoomFactor > 1.0001) {
      stage.scrollLeft = Math.max(0, centerX * stage.scrollWidth - stage.clientWidth / 2);
      stage.scrollTop = Math.max(0, centerY * stage.scrollHeight - stage.clientHeight / 2);
    } else {
      stage.scrollLeft = 0;
      stage.scrollTop = 0;
    }
  };
  const applyPinchTransform = (nextZoom, startPoint, centroid) => {
    if (!stage || !pageWrap) return;
    const clamped = Math.max(ZOOM_MIN, Math.min(ZOOM_MAX, Number(nextZoom) || 1));
    zoomFactor = Math.round(clamped * 10000) / 10000;
    if (!updatePageSize()) return;
    const stageRect = stage.getBoundingClientRect();
    const wrapRect = pageWrap.getBoundingClientRect();
    const pageLeft = wrapRect.left - stageRect.left + stage.scrollLeft;
    const pageTop = wrapRect.top - stageRect.top + stage.scrollTop;
    const maxLeft = Math.max(0, stage.scrollWidth - stage.clientWidth);
    const maxTop = Math.max(0, stage.scrollHeight - stage.clientHeight);
    const desiredLeft = pageLeft + startPoint.nx * wrapRect.width - (centroid.x - stageRect.left);
    const desiredTop = pageTop + startPoint.ny * wrapRect.height - (centroid.y - stageRect.top);
    stage.scrollLeft = Math.max(0, Math.min(maxLeft, desiredLeft));
    stage.scrollTop = Math.max(0, Math.min(maxTop, desiredTop));
  };
  const setZoomFactor = (next) => {
    const clamped = Math.max(ZOOM_MIN, Math.min(ZOOM_MAX, Number(next) || 1));
    zoomFactor = Math.round(clamped * 10000) / 10000;
    applyLayout();
  };
  const resetZoom = () => {
    zoomFactor = 1;
    applyLayout();
    if (stage) {
      stage.scrollLeft = 0;
      stage.scrollTop = 0;
    }
  };
  zoomInBtn?.addEventListener('click', () => setZoomFactor(zoomFactor * ZOOM_STEP), { signal: viewerUiSignal });
  zoomOutBtn?.addEventListener('click', () => setZoomFactor(zoomFactor / ZOOM_STEP), { signal: viewerUiSignal });
  zoomFitBtn?.addEventListener('click', resetZoom, { signal: viewerUiSignal });
  stage?.addEventListener('wheel', (ev) => {
    if (!ev.ctrlKey && !ev.metaKey) return;
    ev.preventDefault();
    setZoomFactor(zoomFactor * Math.exp(-ev.deltaY * 0.002));
  }, { passive: false, signal: viewerUiSignal });
  window.addEventListener('keydown', (ev) => {
    if (!location.hash.startsWith('#/doc/')) return;
    const active = document.activeElement;
    if (['INPUT', 'TEXTAREA', 'SELECT'].includes(active?.tagName) || active?.isContentEditable) return;
    const menu = document.getElementById('open-books-menu');
    if (menu && !menu.classList.contains('hidden')) return;
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
    if (ev.key === '+' || ev.key === '=') {
      ev.preventDefault();
      setZoomFactor(zoomFactor * ZOOM_STEP);
    } else if (ev.key === '-' || ev.key === '_') {
      ev.preventDefault();
      setZoomFactor(zoomFactor / ZOOM_STEP);
    } else if (ev.key === '0') {
      ev.preventDefault();
      resetZoom();
    }
  }, { signal: viewerUiSignal });
  if (stage && typeof ResizeObserver !== 'undefined') {
    const stageObserver = new ResizeObserver(() => applyLayout());
    stageObserver.observe(stage, { box: 'border-box' });
    viewerUiSignal.addEventListener('abort', () => stageObserver.disconnect());
  }
  window.addEventListener('resize', applyLayout, { signal: viewerUiSignal });
  const activeTouches = new Map();
  let pinchState = null;
  const clearActiveTouches = () => {
    activeTouches.clear();
    pinchState = null;
  };
  const touchDistance = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
  const touchCentroid = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });
  const beginPinchState = () => {
    const [a, b] = Array.from(activeTouches.values());
    if (!a || !b || !stage || !pageWrap) return null;
    const centroid = touchCentroid(a, b);
    const stageRect = stage.getBoundingClientRect();
    const wrapRect = pageWrap.getBoundingClientRect();
    const nx = Math.max(0, Math.min(1, (centroid.x - wrapRect.left) / Math.max(1, wrapRect.width)));
    const ny = Math.max(0, Math.min(1, (centroid.y - wrapRect.top) / Math.max(1, wrapRect.height)));
    return {
      dist: Math.max(1, touchDistance(a, b)),
      zoom: zoomFactor,
      point: { nx, ny },
    };
  };
  stage?.addEventListener('pointerdown', (ev) => {
    if (ev.pointerType !== 'touch') return;
    if (currentAnnotationEditor?.isPenActivityActive?.()) {
      clearActiveTouches();
      return;
    }
    activeTouches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    if (activeTouches.size < 2) {
      pinchState = null;
      return;
    }
    currentAnnotationEditor?.cancelActive?.();
    if (activeTouches.size === 2) pinchState = beginPinchState();
    ev.preventDefault();
    ev.stopPropagation();
  }, { capture: true, signal: viewerUiSignal });
  stage?.addEventListener('pointermove', (ev) => {
    if (!activeTouches.has(ev.pointerId)) return;
    activeTouches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    if (activeTouches.size >= 2 && pinchState) {
      const [a, b] = Array.from(activeTouches.values());
      const dist = Math.max(1, touchDistance(a, b));
      const centroid = touchCentroid(a, b);
      ev.preventDefault();
      ev.stopPropagation();
      applyPinchTransform(pinchState.zoom * (dist / pinchState.dist), pinchState.point, centroid);
    }
  }, { capture: true, signal: viewerUiSignal });
  const endTouch = (ev) => {
    if (!activeTouches.delete(ev.pointerId)) return;
    if (activeTouches.size < 2) pinchState = null;
  };
  window.addEventListener('pointerup', endTouch, { capture: true, signal: viewerUiSignal });
  window.addEventListener('pointercancel', endTouch, { capture: true, signal: viewerUiSignal });
  window.addEventListener('lostpointercapture', endTouch, { capture: true, signal: viewerUiSignal });
  window.addEventListener('blur', clearActiveTouches, { signal: viewerUiSignal });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') clearActiveTouches();
  }, { signal: viewerUiSignal });
  const pageLoadingEl = document.getElementById('page-loading');
  const pageErrorEl = document.getElementById('page-error');
  const pageIndicatorEl = document.getElementById('page-indicator');
  const pageInputEl = document.getElementById('page-input');
  const prevBtnEl = document.getElementById('prev-btn');
  const nextBtnEl = document.getElementById('next-btn');
  const outlinePageButtons = Array.from(document.querySelectorAll('.viewer-side [data-page]'));
  let pageAbort = new AbortController();
  let pagePrefetchAbort = new AbortController();
  let pageLoadSeq = 0;
  let loadingTargetPage = null;
  let currentPageData = pageData;
  let loadingCount = 0;
  let loadingTimer = 0;
  viewerUiSignal.addEventListener('abort', () => {
    clearActiveTouches();
    pageAbort.abort();
    pagePrefetchAbort.abort();
    if (loadingTimer) {
      clearTimeout(loadingTimer);
      loadingTimer = 0;
    }
    pageLoadingEl?.classList.add('hidden');
    for (const url of viewerBlobUrls) {
      releaseLowResObjectUrl(url);
    }
    viewerBlobUrls.clear();
  });
  const beginLoading = () => {
    loadingCount++;
    if (loadingCount === 1 && !loadingTimer) {
      loadingTimer = window.setTimeout(() => {
        loadingTimer = 0;
        if (loadingCount > 0) pageLoadingEl?.classList.remove('hidden');
      }, 150);
    }
  };
  const endLoading = () => {
    loadingCount = Math.max(0, loadingCount - 1);
    if (loadingCount === 0) {
      if (loadingTimer) {
        clearTimeout(loadingTimer);
        loadingTimer = 0;
      }
      pageLoadingEl?.classList.add('hidden');
    }
  };
  const setupPageImage = (idx, signal, onLowReady, options = {}) => {
    let currentImage = document.getElementById('page-image');
    if (!currentImage) {
      onLowReady?.();
      return;
    }
    const releaseBackgroundHold = signal.aborted ? () => {} : acquireBackgroundCacheHold();
    const highUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(idx)}/image?w=1600`;
    let lowState = 'pending';
    let highState = 'pending';
    let highShown = false;
    let displayed = false;
    let readySignaled = false;
    let loadingActive = true;
    let lowObjectUrl = null;
    let backgroundHoldReleased = false;
    let backgroundResumeTimer = 0;
    const releasePageBackgroundHold = () => {
      if (backgroundHoldReleased) return;
      backgroundHoldReleased = true;
      if (backgroundResumeTimer) {
        clearTimeout(backgroundResumeTimer);
        backgroundResumeTimer = 0;
      }
      releaseBackgroundHold();
    };
    const maybeReleaseBackgroundHold = () => {
      if (backgroundHoldReleased) return;
      if (signal.aborted) {
        releasePageBackgroundHold();
        return;
      }
      if (!highShown && (lowState === 'pending' || highState === 'pending')) return;
      if (backgroundResumeTimer) clearTimeout(backgroundResumeTimer);
      backgroundResumeTimer = window.setTimeout(() => {
        backgroundResumeTimer = 0;
        releasePageBackgroundHold();
      }, BACKGROUND_CACHE_RESUME_DELAY_MS);
    };
    const active = () => !signal.aborted;
    const highPreload = options.highPreload || startHighResPreload(bookId, idx, signal);
    const highOnly = !!highPreload.highOnly;
    let lowPromise = options.lowPromise || (highOnly ? null : getLowResPageResource(bookId, idx, { title: book.title, totalPages: total, signal }));
    if (!lowPromise) {
      highResCacheStats.lowSkips++;
      updateHighResCacheStats();
    }
    const finishLoading = () => {
      if (!loadingActive) return;
      loadingActive = false;
      endLoading();
    };
    const signalReady = () => {
      if (readySignaled) return;
      readySignaled = true;
      onLowReady?.();
    };
    const notifyDisplayed = () => {
      if (displayed) return;
      displayed = true;
      if (pageErrorEl) {
        pageErrorEl.classList.add('hidden');
        pageErrorEl.textContent = 'ページ画像を読み込めませんでした';
      }
      if (pageLoadingEl) pageLoadingEl.classList.add('hidden');
      try { options.onDisplayed?.(idx); } catch { /* ignore callback errors */ }
      finishLoading();
      signalReady();
      maybeReleaseBackgroundHold();
    };
    currentImage.dataset.quality = 'low';
    currentImage.dataset.highSrc = highUrl;
    currentImage.classList.remove('fade-in');
    currentImage.removeAttribute('title');
    if (pageErrorEl) {
      pageErrorEl.classList.add('hidden');
      pageErrorEl.textContent = 'ページ画像を読み込めませんでした';
    }
    loadingActive = true;
    beginLoading();

    const maybeShowError = () => {
      if (lowState === 'failed' && highState === 'failed') {
        if (active()) currentImage.dataset.quality = 'error';
        finishLoading();
        pageErrorEl?.classList.remove('hidden');
      }
    };

    const markLow = (ok) => {
      try {
        if (!active() || highShown) return;
        if (ok) {
          lowState = 'loaded';
          if (currentImage.dataset.quality !== 'high') {
            currentImage.dataset.quality = highState === 'failed' ? 'low-fallback' : 'low';
            if (highState === 'failed') currentImage.title = '高画質画像を読み込めませんでした';
          }
          notifyDisplayed();
          return;
        }
        lowState = 'failed';
        if (highState === 'pending') return;
        if (highState === 'loaded' || highShown) return;
        maybeShowError();
      } finally {
        maybeReleaseBackgroundHold();
      }
    };

    const prepareLow = async () => {
      if (!lowPromise) return;
      let resource;
      try {
        resource = await lowPromise;
      } catch {
        if (active() && !highShown) markLow(false);
        maybeReleaseBackgroundHold();
        return;
      }
      if (!active() || highShown || displayed || !resource?.blob) {
        maybeReleaseBackgroundHold();
        return;
      }
      const previousUrl = currentImage.dataset.lowResObjectUrl || '';
      lowObjectUrl = createLowResObjectUrl(resource.blob);
      viewerBlobUrls.add(lowObjectUrl);
      if (previousUrl && previousUrl !== lowObjectUrl) releaseLowResObjectUrl(previousUrl);
      currentImage.dataset.lowResObjectUrl = lowObjectUrl;
      const lowImage = currentImage;
      const lowSrc = lowObjectUrl;
      const onLowLoad = () => {
        if (!active() || highShown || currentImage !== lowImage) return;
        if (lowImage.getAttribute('src') === lowSrc || lowImage.src === lowSrc) markLow(true);
      };
      const onLowError = () => {
        if (!active() || highShown || currentImage !== lowImage) return;
        if (lowImage.getAttribute('src') === lowSrc || lowImage.src === lowSrc) markLow(false);
      };
      lowImage.addEventListener('load', onLowLoad, { once: true });
      lowImage.addEventListener('error', onLowError, { once: true });
      lowImage.src = lowSrc;
      if (lowImage.complete && lowImage.naturalWidth > 0) markLow(true);
    };

    const handleHighFailure = () => {
      highState = 'failed';
      if (active() && !highShown) {
        if (lowState === 'loaded') {
          currentImage.dataset.quality = 'low-fallback';
          currentImage.title = '高画質画像を読み込めませんでした';
        } else if (lowState === 'failed') {
          maybeShowError();
        } else if (!lowPromise) {
          lowPromise = getLowResPageResource(bookId, idx, { title: book.title, totalPages: total, signal });
          lowPromise.catch(() => {});
          void prepareLow();
        }
      }
      maybeReleaseBackgroundHold();
    };

    const showHigh = async () => {
      if (!active() || highShown || highState === 'failed') return;
      const highImage = highPreload.img;
      if (highPreload.state() !== 'loaded') return;
      highState = 'loaded';
      if (!highPreload.decoded) {
        try { await highImage.decode(); } catch { /* load event already confirmed the image */ }
      }
      if (!active() || highShown) return;
      if (highImage.naturalWidth < 1) {
        highState = 'pending';
        handleHighFailure();
        return;
      }
      highImage.id = 'page-image';
      highImage.dataset.quality = 'high';
      highImage.dataset.highSrc = highUrl;
      highImage.classList.remove('fade-in');
      highImage.removeAttribute('title');
      highImage.setAttribute('decoding', 'async');
      const replaced = currentImage;
      if (replaced.isConnected) {
        replaced.replaceWith(highImage);
      } else {
        const live = document.getElementById('page-image');
        if (live) live.replaceWith(highImage);
        else wrap?.prepend(highImage);
      }
      const oldLowUrl = lowObjectUrl || replaced.dataset.lowResObjectUrl || '';
      if (oldLowUrl) releaseLowResObjectUrl(oldLowUrl);
      delete replaced.dataset.lowResObjectUrl;
      currentImage = highImage;
      highShown = true;
      highImage.classList.add('fade-in');
      notifyDisplayed();
    };

    const handleHighReady = (state) => {
      if (!active()) {
        maybeReleaseBackgroundHold();
        return;
      }
      if (state === 'loaded') {
        highState = 'loaded';
        void showHigh();
      } else if (state === 'failed') {
        handleHighFailure();
      }
      maybeReleaseBackgroundHold();
    };

    if (highPreload.state() === 'loaded' || highPreload.state() === 'failed') {
      handleHighReady(highPreload.state());
    } else {
      highPreload.ready.then(handleHighReady);
    }
    if (lowPromise) void prepareLow();

    signal.addEventListener('abort', () => {
      releasePageBackgroundHold();
      if (loadingActive) finishLoading();
      const displayedUrl = currentImage.dataset.lowResObjectUrl || '';
      if (lowObjectUrl && lowObjectUrl !== displayedUrl) releaseLowResObjectUrl(lowObjectUrl);
      if (!highShown) highPreload.releaseObjectUrl?.();
    }, { once: true });
  };
  function updateNavButtons(idx) {
    if (prevBtnEl) prevBtnEl.disabled = idx <= 0;
    if (nextBtnEl) nextBtnEl.disabled = idx >= total - 1;
  }
  function commitDisplayedPage(idx) {
    currentPage = idx;
    if (loadingTargetPage === idx) loadingTargetPage = null;
    if (viewerShell && viewerShell.bookId === bookId) {
      viewerShell.page = idx;
      viewerShell.query = viewerQuery;
    }
    const pageNum = pageNumberFromIndex(idx);
    if (pageIndicatorEl) pageIndicatorEl.textContent = `${pageNum} / ${total}`;
    if (pageInputEl) pageInputEl.value = String(pageNum);
    outlinePageButtons.forEach((btn) => btn.classList.toggle('active', Number(btn.getAttribute('data-page')) === pageNum));
    const hash = viewerDocHash(bookId, idx, viewerQuery);
    if (location.hash !== hash) history.replaceState(null, '', hash);
  }
  const mountPage = (idx, data, usedCache, preload = {}) => {
    currentPageData = data;
    mountedPageIndex = idx;
    const elements = data.elements || [];
    pageWidthPt = Number(data?.width_pt) > 0 ? Number(data.width_pt) : 595;
    pageHeightPt = Number(data?.height_pt) > 0 ? Number(data.height_pt) : 842;
    applyLayout();
    renderSearchHighlights();
    if (stage) {
      stage.scrollLeft = 0;
      stage.scrollTop = 0;
    }
    const previousPageImage = document.getElementById('page-image');
    if (previousPageImage && highResCachedImages.has(previousPageImage)) {
      const placeholder = new Image();
      placeholder.id = 'page-image';
      placeholder.alt = `ページ ${pageNumberFromIndex(idx)}`;
      placeholder.decoding = 'async';
      placeholder.setAttribute('decoding', 'async');
      placeholder.setAttribute('fetchpriority', 'high');
      previousPageImage.replaceWith(placeholder);
    }
    destroyAnnotationEditor();
    const initialTool = viewerShell?.bookId === bookId ? (viewerShell.tool || 'hand') : 'hand';
    currentAnnotationEditor = initAnnotationEditor({
      api,
      bookId,
      pageIdx: idx,
      pageData: data,
      elements,
      initialTool,
      pageNumberFromIndex,
      pageIndexFromNumber,
      userId: state.me?.user_id || state.me?.username || '',
      onDataChanged: () => invalidatePageData(bookId, idx),
      onToolChange: (tool) => {
        clearActiveTouches();
        if (viewerShell?.bookId === bookId) viewerShell.tool = tool;
      },
      onSwipePage: (direction) => {
        const target = targetPage + direction;
        if (target >= 0 && target < total) go(target);
      },
    });
    if (usedCache) currentAnnotationEditor?.refresh?.();
    const signal = pageAbort.signal;
    setupPageImage(idx, signal, () => {
      if (signal.aborted || viewerUiSignal.aborted) return;
      void ensureBookLowResCached(bookId, book.title, total);
      pagePrefetchAbort.abort();
      pagePrefetchAbort = new AbortController();
      prefetchAdjacentPages(bookId, idx, total, readDirection, pagePrefetchAbort.signal, book.title);
    }, {
      lowPromise: preload.lowPromise,
      highPreload: preload.highPreload,
      onDisplayed: (shownIdx) => commitDisplayedPage(shownIdx),
    });
  };
  async function loadViewerPage(nextPage) {
    if (Number.isNaN(nextPage)) return;
    const bounded = pageIndexFromNumber(pageNumberFromIndex(nextPage), total);
    if (bounded === targetPage && (bounded === currentPage || loadingTargetPage === bounded)) return;
    clearActiveTouches();
    const releaseBackgroundHold = acquireBackgroundCacheHold();
    const prevTarget = targetPage;
    if (bounded !== prevTarget) readDirection = bounded > prevTarget ? 1 : -1;
    targetPage = bounded;
    loadingTargetPage = bounded;
    updateNavButtons(bounded);
    const seq = ++pageLoadSeq;
    pageAbort.abort();
    pagePrefetchAbort.abort();
    pageAbort = new AbortController();
    pagePrefetchAbort = new AbortController();
    const signal = pageAbort.signal;
    beginLoading();
    let highPreload = null;
    let mounted = false;
    const onLoadAbort = () => {
      if (!mounted) highPreload?.releaseObjectUrl?.();
    };
    signal.addEventListener('abort', onLoadAbort, { once: true });
    try {
      const highAvailable = hasHighResPageAvailable(bookId, bounded);
      const lowPromise = highAvailable ? null : getLowResPageResource(bookId, bounded, { title: book.title, totalPages: total, signal });
      lowPromise?.catch(() => {});
      highPreload = startHighResPreload(bookId, bounded, signal);
      const dataPromise = takePageData(bookId, bounded, signal);
      const [result, first] = await Promise.all([dataPromise, waitForFirstPageImage(lowPromise, highPreload, signal)]);
      if (seq !== pageLoadSeq || viewerUiSignal.aborted || first.kind === 'aborted') {
        highPreload.releaseObjectUrl?.();
        if (seq === pageLoadSeq) loadingTargetPage = null;
        return;
      }
      mountPage(bounded, result.data, result.cached, { lowPromise, highPreload });
      mounted = true;
      signal.removeEventListener('abort', onLoadAbort);
    } catch (e) {
      if (!mounted) highPreload?.releaseObjectUrl?.();
      if (seq === pageLoadSeq) loadingTargetPage = null;
      if (seq === pageLoadSeq && !viewerUiSignal.aborted && e?.name !== 'AbortError' && pageErrorEl) {
        pageErrorEl.textContent = 'ページを読み込めませんでした';
        pageErrorEl.classList.remove('hidden');
      }
    } finally {
      releaseBackgroundHold();
      endLoading();
    }
  }
  const updateViewerPage = async (nextPage, nextQuery = viewerQuery) => {
    viewerQuery = nextQuery || '';
    if (Number.isNaN(nextPage)) return;
    const bounded = pageIndexFromNumber(pageNumberFromIndex(nextPage), total);
    if (bounded === targetPage && (bounded === currentPage || loadingTargetPage === bounded)) {
      const hash = viewerDocHash(bookId, bounded, viewerQuery);
      if (location.hash !== hash) history.replaceState(null, '', hash);
      return;
    }
    await loadViewerPage(bounded);
  };

  const viewerSearchBtn = document.getElementById('viewer-search-btn');
  const viewerSearchBar = document.getElementById('viewer-search-bar');
  const viewerSearchInput = document.getElementById('viewer-search-input');
  const viewerSearchCount = document.getElementById('viewer-search-count');
  const viewerSearchPrev = document.getElementById('viewer-search-prev');
  const viewerSearchNext = document.getElementById('viewer-search-next');
  const viewerSearchClose = document.getElementById('viewer-search-close');
  const searchHighlightLayer = document.getElementById('search-highlights');
  const SEARCH_DEBOUNCE_MS = 250;
  let searchOpen = false;
  let searchTimer = 0;
  let searchAbort = null;
  let searchSeq = 0;
  let searchLoading = false;
  let searchError = '';
  let searchResults = [];
  let searchActiveIndex = -1;
  let searchQuery = '';
  let searchSearchedQuery = '';
  let searchRunPromise = null;
  let searchTotal = 0;
  let searchTotalTruncated = false;

  function updateSearchUi() {
    if (!viewerSearchCount || !viewerSearchPrev || !viewerSearchNext) return;
    viewerSearchCount.classList.toggle('error', !!searchError);
    viewerSearchCount.dataset.truncated = searchTotalTruncated ? 'true' : 'false';
    viewerSearchCount.title = searchTotalTruncated ? '検索結果は上限で打ち切られています' : '';
    const totalText = searchTotalTruncated
      ? `${Math.max(searchTotal, searchResults.length)}+`
      : String(searchResults.length);
    if (searchError) {
      viewerSearchCount.textContent = searchError;
    } else if (searchLoading) {
      viewerSearchCount.textContent = '検索中…';
    } else if (!searchOpen || !searchSearchedQuery) {
      viewerSearchCount.textContent = '';
    } else if (!searchResults.length) {
      viewerSearchCount.textContent = '0 件';
    } else if (searchActiveIndex >= 0) {
      viewerSearchCount.textContent = `${searchActiveIndex + 1} / ${totalText} 件`;
    } else {
      viewerSearchCount.textContent = `${totalText} 件`;
    }
    const navDisabled = searchLoading || !searchResults.length;
    viewerSearchPrev.disabled = navDisabled;
    viewerSearchNext.disabled = navDisabled;
  }

  function clearSearchHighlights() {
    searchHighlightLayer?.replaceChildren();
  }

  function renderSearchHighlights() {
    if (!searchHighlightLayer) return;
    searchHighlightLayer.replaceChildren();
    if (!searchOpen || !searchResults.length) return;
    const pageW = pageWidthPt > 0 ? pageWidthPt : 595;
    const pageH = pageHeightPt > 0 ? pageHeightPt : 842;
    const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
    const rendered = [];
    for (let i = 0; i < searchResults.length; i++) {
      const hit = searchResults[i];
      if (hit.pageIndex !== mountedPageIndex) continue;
      const boxes = hit.wordBoxes?.length
        ? hit.wordBoxes
        : [{ x: 0, y: 0, w: pageW, h: pageH }];
      for (const box of boxes) {
        const bx = Array.isArray(box) ? Number(box[2]) || 0 : Number(box?.x) || 0;
        const by = Array.isArray(box) ? Number(box[3]) || 0 : Number(box?.y) || 0;
        const bw = Array.isArray(box) ? Number(box[4]) || 0 : Number(box?.w) || 0;
        const bh = Array.isArray(box) ? Number(box[5]) || 0 : Number(box?.h) || 0;
        const x = clamp(bx, 0, pageW);
        const y = clamp(by, 0, pageH);
        const w = clamp(bw, 0, pageW - x);
        const h = clamp(bh, 0, pageH - y);
        if (w <= 0 || h <= 0) continue;
        const isCurrent = i === searchActiveIndex;
        const el = document.createElement('div');
        el.className = `search-highlight${isCurrent ? ' current' : ''}`;
        el.dataset.hitIndex = String(i);
        el.style.left = `${(x / pageW) * 100}%`;
        el.style.top = `${(y / pageH) * 100}%`;
        el.style.width = `${(w / pageW) * 100}%`;
        el.style.height = `${(h / pageH) * 100}%`;
        rendered.push({ el, isCurrent });
      }
    }
    for (const item of rendered) {
      if (!item.isCurrent) searchHighlightLayer.appendChild(item.el);
    }
    for (const item of rendered) {
      if (item.isCurrent) searchHighlightLayer.appendChild(item.el);
    }
  }

  function searchErrorMessage(err) {
    if (err?.status === 401 || err?.status === 403 || err?.code === 'unauthenticated') {
      return 'ログインし直してください';
    }
    if (navigator.onLine === false || err?.name === 'TypeError') {
      return 'オフラインのため検索できません';
    }
    return '検索できませんでした';
  }

  function cancelSearchRequest() {
    searchSeq++;
    if (searchTimer) {
      clearTimeout(searchTimer);
      searchTimer = 0;
    }
    if (searchAbort) {
      searchAbort.abort();
      searchAbort = null;
    }
    searchRunPromise = null;
  }

  async function selectSearchHit(index) {
    if (!searchOpen || !searchResults.length) return;
    const n = searchResults.length;
    const next = ((Math.trunc(index) % n) + n) % n;
    searchActiveIndex = next;
    updateSearchUi();
    const hit = searchResults[next];
    renderSearchHighlights();
    const needsLoad = hit.pageIndex !== mountedPageIndex ||
      targetPage !== hit.pageIndex ||
      (loadingTargetPage !== null && loadingTargetPage !== hit.pageIndex);
    if (needsLoad) {
      await loadViewerPage(hit.pageIndex);
    }
    if (searchOpen && searchActiveIndex === next) renderSearchHighlights();
  }

  async function runViewerSearch(rawQuery, { navigate = false, direction = 'next' } = {}) {
    if (!searchOpen) return false;
    const query = String(rawQuery || '').trim();
    if (searchTimer) {
      clearTimeout(searchTimer);
      searchTimer = 0;
    }
    if (searchAbort) {
      searchAbort.abort();
      searchAbort = null;
    }
    const seq = ++searchSeq;
    searchQuery = query;
    searchResults = [];
    searchActiveIndex = -1;
    searchError = '';
    searchSearchedQuery = '';
    searchTotal = 0;
    searchTotalTruncated = false;
    clearSearchHighlights();
    if (!query) {
      searchLoading = false;
      searchRunPromise = null;
      updateSearchUi();
      return false;
    }
    searchLoading = true;
    updateSearchUi();
    const ac = new AbortController();
    searchAbort = ac;
    const run = (async () => {
      try {
        const all = [];
        let offset = 0;
        let reportedTotal = 0;
        let totalTruncated = false;
        for (let guard = 0; guard < 100; guard++) {
          const sp = new URLSearchParams();
          sp.set('q', query);
          sp.set('doc_id', bookId);
          sp.set('limit', '100');
          sp.set('offset', String(offset));
          const data = await api(`/api/v1/search?${sp.toString()}`, { signal: ac.signal });
          if (seq !== searchSeq || !searchOpen) return false;
          if (typeof data?.total === 'number' && Number.isFinite(data.total)) {
            reportedTotal = Math.max(reportedTotal, data.total);
          }
          if (data?.total_truncated === true) totalTruncated = true;
          const hits = Array.isArray(data?.hits) ? data.hits : [];
          for (const h of hits) {
            const pageNumber = Number(h?.page) > 0 ? Math.trunc(Number(h.page)) : 1;
            const pageIndex = Math.max(0, pageNumber - 1);
            const occurrences = Array.isArray(h?.occurrences) && h.occurrences.length
              ? h.occurrences
              : [{ match_offset: h?.match_offset, match_len: h?.match_len, snippet: h?.snippet, word_boxes: h?.word_boxes }];
            for (const occ of occurrences) {
              all.push({
                pageIndex,
                pageNumber,
                matchOffset: Number(occ?.match_offset) || 0,
                matchLen: Number(occ?.match_len) || 0,
                snippet: String(occ?.snippet || ''),
                wordBoxes: Array.isArray(occ?.word_boxes) ? occ.word_boxes : [],
              });
            }
          }
          if (!data?.has_more || !hits.length) break;
          offset += hits.length;
        }
        if (seq !== searchSeq || !searchOpen) return false;
        all.sort((a, b) => a.pageIndex - b.pageIndex || a.matchOffset - b.matchOffset);
        searchResults = all;
        searchActiveIndex = -1;
        searchSearchedQuery = query;
        searchTotal = reportedTotal;
        searchTotalTruncated = totalTruncated;
        searchLoading = false;
        if (searchAbort === ac) searchAbort = null;
        updateSearchUi();
        renderSearchHighlights();
        if (navigate && all.length) {
          await selectSearchHit(direction === 'prev' ? all.length - 1 : 0);
          return true;
        }
        return all.length > 0;
      } catch (e) {
        if (seq !== searchSeq || !searchOpen) return false;
        if (e?.name === 'AbortError') return false;
        searchLoading = false;
        if (searchAbort === ac) searchAbort = null;
        searchError = searchErrorMessage(e);
        updateSearchUi();
        return false;
      } finally {
        if (searchRunPromise === run) searchRunPromise = null;
      }
    })();
    searchRunPromise = run;
    return run;
  }

  async function moveSearchHit(direction) {
    if (!searchOpen) return;
    const inputQuery = (viewerSearchInput?.value || '').trim();
    if (searchLoading && inputQuery === searchQuery && searchRunPromise) {
      await searchRunPromise.catch(() => false);
      if (!searchOpen) return;
    }
    if (inputQuery !== searchSearchedQuery) {
      await runViewerSearch(inputQuery, { navigate: true, direction: direction < 0 ? 'prev' : 'next' });
      return;
    }
    if (!searchResults.length) return;
    if (searchActiveIndex < 0) {
      await selectSearchHit(direction < 0 ? searchResults.length - 1 : 0);
      return;
    }
    await selectSearchHit(searchActiveIndex + direction);
  }

  function openSearch() {
    if (!viewerSearchBar || !viewerSearchInput) return;
    searchOpen = true;
    viewerSearchBar.classList.remove('hidden');
    viewerSearchBtn?.classList.add('active');
    viewerSearchBtn?.setAttribute('aria-expanded', 'true');
    updateSearchUi();
    viewerSearchInput.focus();
    viewerSearchInput.select();
  }

  function closeSearch({ focusButton = false } = {}) {
    searchOpen = false;
    cancelSearchRequest();
    searchResults = [];
    searchActiveIndex = -1;
    searchQuery = '';
    searchSearchedQuery = '';
    searchError = '';
    searchLoading = false;
    searchTotal = 0;
    searchTotalTruncated = false;
    if (viewerSearchInput) viewerSearchInput.value = '';
    viewerSearchBar?.classList.add('hidden');
    viewerSearchBtn?.classList.remove('active');
    viewerSearchBtn?.setAttribute('aria-expanded', 'false');
    clearSearchHighlights();
    updateSearchUi();
    if (focusButton) viewerSearchBtn?.focus();
  }

  viewerSearchBtn?.addEventListener('click', () => {
    if (!searchOpen) openSearch();
    else {
      viewerSearchInput?.focus();
      viewerSearchInput?.select();
    }
  }, { signal: viewerUiSignal });
  viewerSearchClose?.addEventListener('click', () => closeSearch({ focusButton: true }), { signal: viewerUiSignal });
  viewerSearchPrev?.addEventListener('click', (ev) => {
    if (!acceptInputEvent(ev)) return;
    void moveSearchHit(-1);
  }, { signal: viewerUiSignal });
  viewerSearchNext?.addEventListener('click', (ev) => {
    if (!acceptInputEvent(ev)) return;
    void moveSearchHit(1);
  }, { signal: viewerUiSignal });
  viewerSearchInput?.addEventListener('input', () => {
    if (searchTimer) {
      clearTimeout(searchTimer);
      searchTimer = 0;
    }
    const query = (viewerSearchInput.value || '').trim();
    if (!query) {
      void runViewerSearch('');
      return;
    }
    searchTimer = window.setTimeout(() => {
      searchTimer = 0;
      void runViewerSearch(query);
    }, SEARCH_DEBOUNCE_MS);
  }, { signal: viewerUiSignal });
  viewerSearchInput?.addEventListener('keydown', (ev) => {
    if (ev.isComposing || ev.keyCode === 229) return;
    if (ev.key === 'Enter') {
      ev.preventDefault();
      void moveSearchHit(ev.shiftKey ? -1 : 1);
    } else if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      closeSearch({ focusButton: true });
    }
  }, { signal: viewerUiSignal });
  document.addEventListener('keydown', (ev) => {
    if (!searchOpen || ev.key !== 'Escape') return;
    if (isEditableTarget(document.activeElement)) return;
    ev.preventDefault();
    closeSearch({ focusButton: true });
  }, { signal: viewerUiSignal });
  viewerUiSignal.addEventListener('abort', () => {
    if (searchTimer) {
      clearTimeout(searchTimer);
      searchTimer = 0;
    }
    if (searchAbort) {
      searchAbort.abort();
      searchAbort = null;
    }
    clearSearchHighlights();
  });

  viewerShell = { bookId, page, query: viewerQuery, updatePage: updateViewerPage, tool: 'hand' };
  mountPage(page, currentPageData, false);
  requestAnimationFrame(() => {
    if (!viewerUiSignal.aborted) applyLayout();
  });

  window.addEventListener('keydown', (ev) => {
    if (!location.hash.startsWith('#/doc/')) return;
    if (['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) return;
    const menu = document.getElementById('open-books-menu');
    if (menu && !menu.classList.contains('hidden')) return;
    if (!['ArrowRight', 'PageDown', 'ArrowLeft', 'PageUp'].includes(ev.key)) return;
    if (!acceptInputEvent(ev)) {
      ev.preventDefault();
      return;
    }
    if (ev.key === 'ArrowRight' || ev.key === 'PageDown') go(targetPage + 1);
    if (ev.key === 'ArrowLeft' || ev.key === 'PageUp') go(targetPage - 1);
  }, { signal: viewerUiSignal });
}

window.addEventListener('hashchange', () => {
  closeContextMenu();
  if (state.me?.authenticated) route();
});
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => navigator.serviceWorker.register('/sw.js', { updateViaCache: 'none' }).catch(() => {}));
}
startInputStallHeartbeat();
boot();
startVersionWatcher();
void reconcileLowResCache();
