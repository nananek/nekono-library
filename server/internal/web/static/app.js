import { initAnnotationEditor } from './annotations.js';

const root = document.getElementById('app');
let currentAnnotationEditor = null;
let currentViewerUiAbort = null;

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

const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const CLIENT_APP_VERSION = (document.querySelector('meta[name="app-version"]')?.getAttribute('content') || '').trim();
const VERSION_POLL_MS = 60_000;
let versionCheckInFlight = false;
let versionPollTimer = 0;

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

async function reloadWithUpdatedShell() {
  const btn = document.querySelector('[data-update-banner] .update-banner-reload');
  if (btn) btn.disabled = true;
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
  } finally {
    location.reload();
  }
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
  window.addEventListener('focus', checkAppVersion);
  window.addEventListener('online', checkAppVersion);
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') checkAppVersion();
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

async function boot() {
  try {
    state.me = await api('/api/v1/auth/me');
  } catch (e) {
    root.innerHTML = `<div class="loading">起動に失敗しました: ${esc(e.message)}</div>`;
    return;
  }
  if (!state.me.authenticated) {
    renderLogin();
    return;
  }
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

function parseHash() {
  const h = location.hash || '#/';
  let m = h.match(/^#\/settings(?:\/|$)/);
  if (m) return { name: 'settings' };
  m = h.match(/^#\/doc\/([^/]+)(?:\/(\d+))?/);
  if (m) return { name: 'viewer', bookId: decodeURIComponent(m[1]), page: Math.max(0, parseInt(m[2] || '0', 10)) };
  m = h.match(/^#\/lib\/(.+)$/);
  if (m) return { name: 'library', folder: decodeURIComponent(m[1]) };
  return { name: 'library', folder: null };
}

async function route() {
  if (!state.me?.authenticated) { renderLogin(); return; }
  const r = parseHash();
  const keepViewerShell = r.name === 'viewer' && viewerShell && viewerShell.bookId === r.bookId && document.getElementById('page-stage');
  state.route = r;
  if (!keepViewerShell) {
    destroyAnnotationEditor();
    currentViewerUiAbort?.abort();
    currentViewerUiAbort = null;
    viewerShell = null;
  }
  if (r.name !== 'viewer') {
    clearPagePrefetch();
    clearPageDataCache();
  }
  if (r.name === 'settings') {
    await renderSettings();
  } else if (r.name === 'viewer') {
    await renderViewer(r.bookId, r.page);
  } else {
    state.folder = r.folder || null;
    await renderLibrary();
  }
}

function topbarHtml() {
  return `
    <header class="topbar">
      <div class="topbar-brand"><h1><a class="brand" href="#/" aria-label="nekono-library" title="nekono-library"><img src="/icon.svg" alt="" width="36" height="36"></a></h1></div>
      <div class="topbar-title"></div>
      <div class="topbar-actions">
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
        <a class="open-book-link" href="#/doc/${encodeURIComponent(b.id)}/0"${active ? ' aria-current="page"' : ''}>
          <span class="open-book-title">${esc(title)}</span>
          ${b.author ? `<span class="open-book-author">${esc(b.author)}</span>` : ''}
        </a>
        <button type="button" class="open-book-close" data-close-open-book="${esc(b.id)}" aria-label="「${esc(title)}」を閉じる" title="「${esc(title)}」を閉じる">×</button>
      </li>`;
  }).join('');
  return `
    <header class="topbar topbar-viewer">
      <div class="topbar-brand"><a class="icon-button" id="close-viewer" href="#/" aria-label="蔵書一覧へ" title="蔵書一覧へ">${ICON.chevronLeft}</a></div>
      <div class="topbar-center">
        <button type="button" class="viewer-title-btn" id="open-books-btn" aria-haspopup="menu" aria-expanded="false" aria-controls="open-books-menu" title="${esc(book.title)}">
          <span class="viewer-title-text" id="topbar-title">${esc(book.title)}</span>
          ${ICON.chevronDown}
        </button>
        <div class="open-books-menu hidden" id="open-books-menu" role="menu" aria-label="開いている本">
          <ul class="open-books-list">${items || '<li class="muted open-books-empty">開いている本はありません</li>'}</ul>
        </div>
      </div>
      <div class="topbar-actions"></div>
    </header>`;
}
function bindTopbar() {
  document.getElementById('settings-button')?.addEventListener('click', () => {
    closeContextMenu();
    location.hash = '#/settings';
  });
  document.getElementById('logout')?.addEventListener('click', async () => {
    closeContextMenu();
    try {
      await api('/api/v1/auth/logout', { method: 'POST' });
    } finally {
      destroyAnnotationEditor();
      state.me = { authenticated: false, has_passkeys: state.me.has_passkeys };
      renderLogin();
    }
  });
}

function folderTreeHtml(nodes, activeId, depth = 0) {
  return (nodes || []).map((f) => `
    <li>
      <button class="${f.id === activeId ? 'active' : ''}" data-folder="${esc(f.id)}">${esc(f.name)}</button>
      ${f.children?.length ? `<ul class="folder-list folder-children">${folderTreeHtml(f.children, activeId, depth + 1)}</ul>` : ''}
    </li>`).join('');
}

function passkeyListHtml(passkeys) {
  if (!passkeys.length) return '<div class="empty-inline">パスキーはまだ登録されていません。</div>';
  return `<ul class="passkey-list">${passkeys.map((p) => `
    <li class="passkey-item" data-passkey-id="${esc(p.id)}">
      <div class="passkey-info">
        <div class="passkey-label">${esc(p.label || '名称未設定')}</div>
        <div class="muted">登録: ${esc(formatDate(p.created_at))}</div>
      </div>
      <button type="button" class="danger" data-delete-passkey="${esc(p.id)}">削除</button>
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
    root.innerHTML = `${topbarHtml()}<div class="loading">読み込みに失敗しました: ${esc(e.message)}</div>`;
    bindTopbar();
    return;
  }
  if (version !== renderSeq) return;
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
          <button type="button" class="settings-tab" id="settings-tab-license" role="tab" aria-selected="false" aria-controls="settings-panel-license" data-settings-tab="license" tabindex="-1">ライセンス表記</button>
        </div>
        <section class="settings-panel" id="settings-panel-general" role="tabpanel" aria-labelledby="settings-tab-general" tabindex="0">
          <section class="settings-section" aria-labelledby="editor-heading">
            <h3 id="editor-heading">エディタ</h3>
            <label for="settings-default-text-font">テキストの既定フォント</label>
            <select id="settings-default-text-font" style="max-width:260px">
              <option value="sans">Noto Sans</option>
              <option value="serif">Noto Serif</option>
            </select>
          </section>
        </section>
        <section class="settings-panel" id="settings-panel-passkeys" role="tabpanel" aria-labelledby="settings-tab-passkeys" tabindex="0" hidden>
          <section class="settings-section" aria-labelledby="account-heading">
            <h3 id="account-heading">アカウント</h3>
            <dl class="info-list">
              <div><dt>ユーザー名</dt><dd id="settings-username">${esc(state.me.username || '')}</dd></div>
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
  const defaultFontSelect = document.getElementById('settings-default-text-font');
  if (defaultFontSelect) {
    defaultFontSelect.value = loadDefaultTextFont();
    defaultFontSelect.addEventListener('change', () => saveDefaultTextFont(defaultFontSelect.value));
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
  const settingsTabs = Array.from(document.querySelectorAll('[role="tab"][data-settings-tab]'));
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
    if (focus) selectedTab.focus();
    if (selectedTab.dataset.settingsTab === 'license' && !licenseLoaded) void loadLicenseTexts();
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
  return tags?.length ? `<div class="book-tags">${tags.map((t) => `<span class="badge">${esc(t)}</span>`).join(' ')}</div>` : '';
}

function bookCardHtml(b) {
  const href = `#/doc/${encodeURIComponent(b.id)}/0`;
  const menuButton = `<button type="button" class="book-menu-btn" aria-label="${esc(b.title)} の操作メニュー" title="操作メニュー" aria-haspopup="menu" aria-expanded="false" data-book-menu="${esc(b.id)}">⋯</button>`;
  if (state.view === 'list') {
    return `
      <article class="book-card book-row" data-book-id="${esc(b.id)}">
        <a class="book-card-link" href="${href}">
          <img class="book-thumb" loading="lazy" src="/api/v1/books/${encodeURIComponent(b.id)}/pages/0/image?w=120" alt="">
          <div class="row-main">
            <div class="title">${esc(b.title)}</div>
            <div class="row-meta">
              <span>${esc(b.author || '著者不明')}</span>
              <span>${b.page_count} ページ</span>
            </div>
            ${tagsHtml(b.tags)}
          </div>
        </a>
        ${menuButton}
      </article>`;
  }
  return `
    <article class="book-card" data-book-id="${esc(b.id)}">
      <a class="book-card-link" href="${href}">
        <img loading="lazy" src="/api/v1/books/${encodeURIComponent(b.id)}/pages/0/image?w=400" alt="">
        <div class="meta">
          <div class="title">${esc(b.title)}</div>
          <div class="sub">${esc(b.author || '著者不明')} · ${b.page_count} ページ</div>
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
    root.innerHTML = `${topbarHtml()}<div class="loading">読み込みに失敗しました: ${esc(e.message)}</div>`;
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
            ${tags.map((t) => `<button class="${state.tag === t.name ? 'active' : ''}" data-tag="${esc(t.name)}">${esc(t.name)} <span class="muted">${t.count}</span></button>`).join('') || '<span class="muted">タグはありません</span>'}
          </div>
        </div>
      </aside>
      <main>
        <div class="library-toolbar">
          <div class="search-box">
            <input id="search-input" type="search" placeholder="蔵書・本文を検索" value="${esc(state.q)}">
            <button id="search-button" type="button">検索</button>
          </div>
          <div class="view-toggle" role="group" aria-label="表示切替">
            <button type="button" id="view-grid" class="icon-button ${gridPressed ? 'active' : ''}" aria-label="書影グリッド表示" title="書影グリッド表示" aria-pressed="${gridPressed}">${ICON.grid}</button>
            <button type="button" id="view-list" class="icon-button ${!gridPressed ? 'active' : ''}" aria-label="リスト表示" title="リスト表示" aria-pressed="${!gridPressed}">${ICON.list}</button>
          </div>
        </div>
        <div class="drophint" id="dropzone">ここに PDF / .goodnotes / スキャン本 ZIP をドロップしてアップロード</div>
        ${state.q ? `
          <h2>検索結果: ${hits.length} 件</h2>
          ${hits.length ? `<div class="search-results">${hits.map((h) => `
            <a class="search-hit" href="${esc(h.viewer_url)}">
              <div class="search-title">${esc(h.book_title)} <span class="muted">p.${h.page + 1}</span></div>
              <div class="search-snippet">${esc(h.snippet || h.text || '')}</div>
              <div class="muted">${esc(h.viewer_url)}</div>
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
    card.addEventListener('contextmenu', (ev) => {
      const book = getBook();
      if (!book) return;
      ev.preventDefault();
      openContextMenu(book, { x: ev.clientX, y: ev.clientY, anchorEl: menuBtn });
    });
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
    <button type="button" role="menuitem" class="menu-danger" data-action="delete">削除</button>`;
  document.body.appendChild(menu);
  const items = [...menu.querySelectorAll('[role="menuitem"]')];
  const anchor = opts.anchorEl || null;
  const mw = menu.offsetWidth;
  const mh = menu.offsetHeight;
  const pad = 8;
  let left = opts.x ?? 0;
  let top = opts.y ?? 0;
  if (opts.anchorPosition && anchor) {
    const r = anchor.getBoundingClientRect();
    left = r.right - mw;
    top = r.bottom + 4;
  }
  left = Math.min(Math.max(pad, left), Math.max(pad, window.innerWidth - mw - pad));
  top = Math.min(Math.max(pad, top), Math.max(pad, window.innerHeight - mh - pad));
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
      location.hash = `#/doc/${encodeURIComponent(book.id)}/0`;
    } else if (action === 'edit') {
      openBookEditModal(book);
    } else if (action === 'export') {
      openExportModal(book);
    } else if (action === 'delete') {
      openConfirmModal({
        title: '蔵書を削除',
        message: `「${book.title}」を削除しますか？この操作は取り消せません。`,
        confirmLabel: '削除する',
        onConfirm: async () => {
          await api(`/api/v1/books/${encodeURIComponent(book.id)}`, { method: 'DELETE' });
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
    return `<option value="${esc(f.id)}"${selected}>${esc(indent + path)}</option>${folderOptionsHtml(f.children, selectedId, depth + 1, path)}`;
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
        <input id="edit-title" type="text" required value="${esc(book.title)}">
        <label for="edit-author">著者</label>
        <input id="edit-author" type="text" value="${esc(book.author || '')}">
        <label for="edit-folder">フォルダ</label>
        <select id="edit-folder">
          <option value=""${!book.folder_id ? ' selected' : ''}>ルート（フォルダなし）</option>
          ${folderOptionsHtml(state.folders, book.folder_id)}
        </select>
        <label for="edit-tags">タグ（カンマ区切り）</label>
        <input id="edit-tags" type="text" value="${esc((book.tags || []).join(', '))}">
        <dl class="info-list readonly-info">
          <div><dt>ページ数</dt><dd id="edit-page-count">${book.page_count}</dd></div>
          <div><dt>source_kind</dt><dd id="edit-source-kind">${esc(book.source_kind || '—')}</dd></div>
          <div><dt>作成日時</dt><dd id="edit-created-at" title="${esc(book.created_at || '')}">${esc(formatDate(book.created_at))}</dd></div>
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
      <p>${esc(book.title)}</p>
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
        method: 'POST', body: { annotations: false },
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
      <h2 id="confirm-title">${esc(title)}</h2>
      <p class="confirm-message">${esc(message)}</p>
      <div class="error" id="confirm-error" role="alert"></div>
      <div class="actions">
        <button id="confirm-cancel" type="button">キャンセル</button>
        <button id="confirm-ok" type="button" class="danger">${esc(confirmLabel)}</button>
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
      <div class="muted">${esc(file.name)} (${(file.size / 1024 / 1024).toFixed(2)} MB)</div>
      <label for="up-title">タイトル</label>
      <input id="up-title" type="text" value="${esc(defaultTitle)}">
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
  const setProgress = (done, total) => {
    const pct = total ? Math.min(100, Math.round(done / total * 100)) : 0;
    $('up-progress').style.width = pct + '%';
  };
  const closeModal = async ({ deleteUpload = true } = {}) => {
    if (closed) return;
    closed = true;
    aborted = true;
    paused = false;
    resumeWaiters.forEach((r) => r());
    document.removeEventListener('keydown', onKey, true);
    backdrop.remove();
    if (deleteUpload && uploadId && !completedBookId) {
      try { await api(`/api/v1/uploads/${encodeURIComponent(uploadId)}`, { method: 'DELETE' }); } catch {}
    }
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
    if (bookId) location.hash = `#/doc/${encodeURIComponent(bookId)}/0`;
  });
  $('up-pause').addEventListener('click', () => {
    paused = !paused;
    $('up-pause').textContent = paused ? '再開' : '一時停止';
    if (!paused) { resumeWaiters.forEach((r) => r()); resumeWaiters = []; }
  });
  $('up-start').addEventListener('click', async () => {
    $('up-start').disabled = true;
    $('up-error').textContent = '';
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
      const chunkSize = sess.chunk_size;
      $('up-pause').classList.remove('hidden');
      $('up-status').textContent = 'アップロード中…';
      while (offset < file.size) {
        await waitIfPaused();
        if (aborted) return;
        const end = Math.min(offset + chunkSize, file.size);
        const chunk = file.slice(offset, end);
        $('up-status').textContent = `アップロード中… ${(offset / 1024 / 1024).toFixed(2)} / ${(file.size / 1024 / 1024).toFixed(2)} MB`;
        const res = await fetch(`/api/v1/uploads/${encodeURIComponent(uploadId)}?offset=${offset}`, {
          method: 'PUT', credentials: 'same-origin', body: chunk,
        });
        observeVersionResponse(res);
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          throw new Error(err?.error?.message || `アップロード失敗 (${res.status})`);
        }
        offset = end;
        setProgress(offset, file.size);
      }
      if (aborted) return;
      $('up-status').textContent = '取り込みを開始しています…';
      const comp = await api(`/api/v1/uploads/${encodeURIComponent(uploadId)}/complete`, {
        method: 'POST', body: meta,
      });
      $('up-pause').classList.add('hidden');
      $('up-status').textContent = '取り込みジョブを待っています…';
      const jobId = comp.job_id;
      let job = null;
      for (;;) {
        await new Promise((r) => setTimeout(r, 1000));
        if (aborted) return;
        job = await api(`/api/v1/jobs/${encodeURIComponent(jobId)}`);
        if (job.state === 'done') break;
        if (job.state === 'failed') throw new Error(job.error || '取り込みに失敗しました');
        $('up-status').textContent = `取り込み中… ${job.progress || 0}%`;
      }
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

function loadDefaultTextFont() {
  try { return localStorage.getItem(TEXT_FONT_KEY) === 'serif' ? 'serif' : 'sans'; } catch { return 'sans'; }
}

function saveDefaultTextFont(font) {
  try { localStorage.setItem(TEXT_FONT_KEY, font === 'serif' ? 'serif' : 'sans'); } catch { /* storage can be unavailable */ }
}

Object.assign(ICON, (() => {
  const wrap = (body) => `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">${body}</svg>`;
  return {
    pen: wrap('<path d="M3 21l3.5-1 11-11a2.1 2.1 0 0 0-3-3l-11 11L3 21z"/><path d="M14 6l4 4"/>'),
    marker: wrap('<path d="M9 11l-4 4v4h4l4-4"/><path d="M14 4l6 6-8 8-6-6z"/>'),
    text: wrap('<path d="M4 6h16"/><path d="M12 6v13"/><path d="M8 19h8"/>'),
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
  };
})());

const pagePrefetchCache = new Map();
const MAX_PREFETCH_IMAGES = 8;
const pageDataCache = new Map();
const MAX_PAGE_DATA_CACHE = 6;
let viewerShell = null;

function clearPagePrefetch() {
  pagePrefetchCache.clear();
}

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
  const data = await api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}`, { signal });
  return { data, cached: false };
}

function prefetchPageData(bookId, page, total) {
  if (page < 0 || page >= total) return;
  const key = pageDataKey(bookId, page);
  if (pageDataCache.has(key)) return;
  if (viewerShell?.bookId === bookId && viewerShell.page === page) return;
  api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}`).then((data) => {
    if (viewerShell?.bookId === bookId && viewerShell.page === page) return;
    if (!pageDataCache.has(key)) cachePageData(bookId, page, data);
  }).catch(() => { /* prefetch failures are harmless */ });
}

function prefetchImage(url, meta) {
  const existing = pagePrefetchCache.get(url);
  if (existing) return existing;
  const img = new Image();
  img.decoding = 'async';
  img.fetchPriority = meta.fetchPriority || 'low';
  img.src = url;
  const entry = { ...meta, img };
  pagePrefetchCache.set(url, entry);
  while (pagePrefetchCache.size > MAX_PREFETCH_IMAGES) {
    const oldest = pagePrefetchCache.keys().next().value;
    pagePrefetchCache.delete(oldest);
  }
  return entry;
}

function prefetchAdjacentPages(bookId, page, total, direction, signal) {
  if (!bookId || !(total > 1)) return;
  for (const [url, entry] of pagePrefetchCache) {
    if (entry.bookId !== bookId || Math.abs(entry.page - page) > 2) pagePrefetchCache.delete(url);
  }
  const dir = direction < 0 ? -1 : 1;
  const nearDirs = [page + dir, page - dir].filter((idx, i, arr) => idx >= 0 && idx < total && arr.indexOf(idx) === i);
  const farDirs = [page + 2 * dir, page - 2 * dir].filter((idx, i, arr) => idx >= 0 && idx < total && arr.indexOf(idx) === i && !nearDirs.includes(idx));
  const lowOrder = [...nearDirs, ...farDirs];
  const highOrder = nearDirs;
  const base = `/api/v1/books/${encodeURIComponent(bookId)}/pages`;
  if (signal?.aborted) return;
  // Issue low-res prefetches in priority order without waiting for earlier
  // image loads; page data and high-res preloads run concurrently too.
  for (const idx of lowOrder) {
    if (signal?.aborted) return;
    prefetchImage(`${base}/${idx}/image?w=450`, { bookId, page: idx, quality: 'low', fetchPriority: 'low' });
  }
  for (const idx of lowOrder) {
    if (signal?.aborted) return;
    prefetchPageData(bookId, idx, total);
  }
  for (const idx of highOrder) {
    if (signal?.aborted) return;
    prefetchImage(`${base}/${idx}/image?w=1600`, { bookId, page: idx, quality: 'high', fetchPriority: 'low' });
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
  return (nodes || []).map((n) => `
    <li>
      <button data-page="${n.page_idx}" class="${n.page_idx === current ? 'active' : ''}">${esc(n.title)} <span class="muted">${n.page_idx + 1}</span></button>
      ${n.children?.length ? `<ul class="outline-list outline-children">${outlineHtml(n.children, current)}</ul>` : ''}
    </li>`).join('');
}

async function renderViewer(bookId, page) {
  if (viewerShell && viewerShell.bookId === bookId && viewerShell.updatePage) {
    return viewerShell.updatePage(page);
  }
  const version = ++renderSeq;
  let book, pageData, outline;
  try {
    [book, pageData, outline] = await Promise.all([
      api(`/api/v1/books/${encodeURIComponent(bookId)}`),
      api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}`),
      api(`/api/v1/books/${encodeURIComponent(bookId)}/outline`),
    ]);
  } catch (e) {
    if (version !== renderSeq) return;
    root.innerHTML = `${topbarHtml()}<div class="loading">ページを開けません: ${esc(e.message)} <a href="#/">蔵書一覧へ</a></div>`;
    bindTopbar();
    return;
  }
  if (version !== renderSeq) return;
  document.title = `${book.title} - nekono-library`;
  const total = book.page_count;
  const lowResImgUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}/image?w=450`;
  const highResImgUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}/image?w=1600`;
  const annotations = pageData.elements || [];
  const outlineCollapsed = storedOutlineCollapsed();
  const outlineToggleLabel = outlineCollapsed ? '目次を表示' : '目次を隠す';
  const openBooks = rememberOpenBook({ id: book.id || bookId, title: book.title, author: book.author || '' });
  currentViewerUiAbort?.abort();
  const viewerUiAc = new AbortController();
  currentViewerUiAbort = viewerUiAc;
  const viewerUiSignal = viewerUiAc.signal;
  let currentPage = page;
  let targetPage = page;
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
        <div class="viewer-toolrow" id="viewer-toolrow">
          <div class="annot-toolbar" id="annot-toolbar" role="toolbar" aria-label="注釈ツール">
            <div class="annot-tool-group annot-tools" role="group" aria-label="ツール">
              <button type="button" class="annot-tool" data-tool="pen" aria-label="ペン" title="ペン" aria-pressed="false">${ICON.pen}</button>
              <button type="button" class="annot-tool" data-tool="marker" aria-label="マーカー" title="マーカー" aria-pressed="false">${ICON.marker}</button>
              <button type="button" class="annot-tool" data-tool="text" aria-label="テキスト" title="テキスト" aria-pressed="false">${ICON.text}</button>
              <button type="button" class="annot-tool" data-tool="eraser" aria-label="消しゴム" title="消しゴム" aria-pressed="false">${ICON.eraser}</button>
              <button type="button" class="annot-tool active" data-tool="hand" aria-label="手のひらモード" title="手のひらモード" aria-pressed="true">${ICON.hand}</button>
            </div>
            <span class="annot-divider annot-options-divider hidden" aria-hidden="true"></span>
            <div class="annot-tool-group annot-palette-group hidden" id="annot-palette-group">
              <div class="annot-palette" id="annot-palette" role="group" aria-label="色"></div>
            </div>
            <span class="annot-divider annot-options-divider hidden" aria-hidden="true"></span>
            <div class="annot-tool-group annot-width-presets hidden" id="annot-width-presets" role="group" aria-label="太さ"></div>
            <div class="annot-tool-group annot-text-options hidden" id="annot-text-size-control" role="group" aria-label="テキスト設定">
              <select id="annot-font-family" aria-label="フォント" title="フォント">
                <option value="sans">Noto Sans</option>
                <option value="serif">Noto Serif</option>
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
            <div class="annot-tool-group annot-history" role="group" aria-label="履歴">
              <button type="button" class="annot-icon-btn" id="annot-undo" aria-label="取り消し" title="取り消し" disabled>${ICON.undo}</button>
              <button type="button" class="annot-icon-btn" id="annot-redo" aria-label="やり直し" title="やり直し" disabled>${ICON.redo}</button>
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
            <span class="page-indicator" id="page-indicator" aria-live="polite">${page + 1} / ${total}</span>
            <button type="button" id="next-btn" class="icon-button page-nav-btn" aria-label="次のページ" title="次のページ" ${page >= total - 1 ? 'disabled' : ''}>${ICON.chevronRight}</button>
            <input id="page-input" type="number" min="1" max="${total}" value="${page + 1}" aria-label="ページ番号">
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
              <img id="page-image" src="${lowResImgUrl}" data-high-src="${highResImgUrl}" alt="ページ ${page + 1}" decoding="async" fetchpriority="high">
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
        location.hash = next ? `#/doc/${encodeURIComponent(next.id)}/0` : '#/';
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
  const go = (n) => {
    if (n < 0 || n >= total) return;
    if (n === targetPage && (n === currentPage || loadingTargetPage === n)) return;
    const hash = `#/doc/${encodeURIComponent(bookId)}/${n}`;
    if (location.hash !== hash) location.hash = hash;
    void loadViewerPage(n);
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
  document.getElementById('prev-btn')?.addEventListener('click', () => go(targetPage - 1));
  document.getElementById('next-btn')?.addEventListener('click', () => go(targetPage + 1));
  document.getElementById('page-input')?.addEventListener('change', (ev) => {
    const n = parseInt(ev.target.value, 10) - 1;
    if (!Number.isNaN(n)) go(Math.max(0, Math.min(total - 1, n)));
  });
  document.querySelectorAll('.viewer-side [data-page]').forEach((el) => {
    el.addEventListener('click', () => go(parseInt(el.getAttribute('data-page'), 10)));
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
  const applyLayout = () => {
    if (!stage || !pageWrap) return;
    const rect = stage.getBoundingClientRect();
    if (rect.width < 2 || rect.height < 2) return;
    const availW = Math.max(40, rect.width - 33);
    const availH = Math.max(40, rect.height - 33);
    const prevScrollW = Math.max(1, stage.scrollWidth);
    const prevScrollH = Math.max(1, stage.scrollHeight);
    const centerX = (stage.scrollLeft + stage.clientWidth / 2) / prevScrollW;
    const centerY = (stage.scrollTop + stage.clientHeight / 2) / prevScrollH;
    const fitScale = Math.min(availW / pageWidthPt, availH / pageHeightPt);
    const width = Math.max(1, Math.floor(pageWidthPt * fitScale * zoomFactor));
    const height = Math.max(1, Math.floor(pageHeightPt * fitScale * zoomFactor));
    pageWrap.style.width = `${width}px`;
    pageWrap.style.height = `${height}px`;
    if (zoomIndicator) zoomIndicator.textContent = `${Math.round(zoomFactor * 100)}%`;
    if (zoomInBtn) zoomInBtn.disabled = zoomFactor >= ZOOM_MAX - 0.001;
    if (zoomOutBtn) zoomOutBtn.disabled = zoomFactor <= ZOOM_MIN + 0.001;
    if (zoomFactor > 1.0001) {
      stage.scrollLeft = Math.max(0, centerX * stage.scrollWidth - stage.clientWidth / 2);
      stage.scrollTop = Math.max(0, centerY * stage.scrollHeight - stage.clientHeight / 2);
    } else {
      stage.scrollLeft = 0;
      stage.scrollTop = 0;
    }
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
  const touchDistance = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
  stage?.addEventListener('pointerdown', (ev) => {
    if (ev.pointerType !== 'touch') return;
    activeTouches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    if (activeTouches.size >= 2) {
      currentAnnotationEditor?.cancelActive?.();
      if (activeTouches.size === 2) {
        const [a, b] = Array.from(activeTouches.values());
        pinchState = { dist: Math.max(1, touchDistance(a, b)), zoom: zoomFactor };
      }
      ev.preventDefault();
      ev.stopPropagation();
    }
  }, { capture: true, signal: viewerUiSignal });
  stage?.addEventListener('pointermove', (ev) => {
    if (!activeTouches.has(ev.pointerId)) return;
    activeTouches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    if (activeTouches.size >= 2 && pinchState) {
      const [a, b] = Array.from(activeTouches.values());
      const dist = Math.max(1, touchDistance(a, b));
      ev.preventDefault();
      ev.stopPropagation();
      setZoomFactor(pinchState.zoom * (dist / pinchState.dist));
    }
  }, { capture: true, signal: viewerUiSignal });
  const endTouch = (ev) => {
    if (!activeTouches.has(ev.pointerId)) return;
    activeTouches.delete(ev.pointerId);
    if (activeTouches.size < 2) pinchState = null;
  };
  stage?.addEventListener('pointerup', endTouch, { capture: true, signal: viewerUiSignal });
  stage?.addEventListener('pointercancel', endTouch, { capture: true, signal: viewerUiSignal });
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
    pageAbort.abort();
    pagePrefetchAbort.abort();
    if (loadingTimer) {
      clearTimeout(loadingTimer);
      loadingTimer = 0;
    }
    pageLoadingEl?.classList.add('hidden');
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
  const setupPageImage = (idx, signal, onLowReady) => {
    let currentImage = document.getElementById('page-image');
    if (!currentImage) {
      onLowReady?.();
      return;
    }
    const base = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${idx}/image`;
    const lowUrl = `${base}?w=450`;
    const highUrl = `${base}?w=1600`;
    let lowState = 'pending';
    let highState = 'pending';
    let highShown = false;
    let highSwapping = false;
    let lowHandled = false;
    let readySignaled = false;
    let loadingActive = true;
    const active = () => !signal.aborted;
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

    // Show the low-res image in the current <img>. When the high-res element
    // is ready it replaces this node, so the high-res URL is fetched once.
    const lowImage = currentImage;
    const markLow = (ok) => {
      if (!active() || lowHandled) return;
      lowHandled = true;
      if (ok) {
        lowState = 'loaded';
        finishLoading();
        signalReady();
        if (highShown || highSwapping) return;
        if (highState === 'failed') {
          currentImage.dataset.quality = 'low-fallback';
          currentImage.title = '高画質画像を読み込めませんでした';
        } else {
          currentImage.dataset.quality = 'low';
        }
        return;
      }
      lowState = 'failed';
      if (highState === 'pending') return;
      if (highState === 'loaded' || highShown) return;
      maybeShowError();
    };
    const onLowLoad = () => {
      if (lowImage.getAttribute('src') === lowUrl) markLow(true);
    };
    const onLowError = () => {
      if (lowImage.getAttribute('src') === lowUrl) markLow(false);
    };
    lowImage.addEventListener('load', onLowLoad, { signal });
    lowImage.addEventListener('error', onLowError, { signal });
    if (lowImage.getAttribute('src') !== lowUrl) lowImage.src = lowUrl;
    if (lowImage.complete && lowImage.getAttribute('src') === lowUrl) {
      if (lowImage.naturalWidth > 0) markLow(true);
      else markLow(false);
    }

    const highImage = new Image();
    highImage.decoding = 'async';
    highImage.alt = lowImage.alt || `ページ ${idx + 1}`;
    highImage.setAttribute('decoding', 'async');
    highImage.setAttribute('fetchpriority', 'high');
    let highHandled = false;
    const handleHighFailure = () => {
      highState = 'failed';
      if (!active() || highShown || highSwapping) return;
      if (lowState === 'loaded') {
        currentImage.dataset.quality = 'low-fallback';
        currentImage.title = '高画質画像を読み込めませんでした';
        finishLoading();
      } else if (lowState === 'failed') {
        maybeShowError();
      }
    };
    const onHighError = () => {
      if (!active() || highHandled) return;
      highHandled = true;
      handleHighFailure();
    };
    const onHighLoad = async () => {
      if (!active() || highHandled || highShown) return;
      highHandled = true;
      highState = 'loaded';
      finishLoading();
      signalReady();
      highSwapping = true;
      try { await highImage.decode(); } catch { /* load event already confirmed the image */ }
      highSwapping = false;
      if (!active() || highShown) return;
      if (highImage.naturalWidth < 1) {
        highState = 'pending';
        highHandled = false;
        handleHighFailure();
        return;
      }
      highImage.id = 'page-image';
      highImage.dataset.quality = 'high';
      highImage.dataset.highSrc = highUrl;
      highImage.classList.remove('fade-in');
      highImage.removeAttribute('title');
      if (currentImage.isConnected) {
        currentImage.replaceWith(highImage);
      } else {
        const live = document.getElementById('page-image');
        if (live) live.replaceWith(highImage);
        else wrap?.prepend(highImage);
      }
      currentImage = highImage;
      highShown = true;
      void highImage.offsetWidth;
      highImage.classList.add('fade-in');
    };
    highImage.addEventListener('load', onHighLoad, { signal });
    highImage.addEventListener('error', onHighError, { signal });
    highImage.src = highUrl;

    signal.addEventListener('abort', () => {
      if (loadingActive) finishLoading();
    }, { once: true });
  };
  function updatePageTargetUI(idx) {
    if (pageIndicatorEl) pageIndicatorEl.textContent = `${idx + 1} / ${total}`;
    if (pageInputEl) pageInputEl.value = String(idx + 1);
    if (prevBtnEl) prevBtnEl.disabled = idx <= 0;
    if (nextBtnEl) nextBtnEl.disabled = idx >= total - 1;
    outlinePageButtons.forEach((btn) => btn.classList.toggle('active', Number(btn.getAttribute('data-page')) === idx));
  }
  const mountPage = (idx, data, usedCache) => {
    currentPage = idx;
    targetPage = idx;
    currentPageData = data;
    if (viewerShell) viewerShell.page = idx;
    const elements = data.elements || [];
    updatePageTargetUI(idx);
    pageWidthPt = Number(data?.width_pt) > 0 ? Number(data.width_pt) : 595;
    pageHeightPt = Number(data?.height_pt) > 0 ? Number(data.height_pt) : 842;
    applyLayout();
    if (stage) {
      stage.scrollLeft = 0;
      stage.scrollTop = 0;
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
      onDataChanged: () => invalidatePageData(bookId, idx),
      onToolChange: (tool) => {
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
      pagePrefetchAbort.abort();
      pagePrefetchAbort = new AbortController();
      prefetchAdjacentPages(bookId, idx, total, readDirection, pagePrefetchAbort.signal);
    });
  };
  async function loadViewerPage(nextPage) {
    if (nextPage < 0 || nextPage >= total) return;
    const prevTarget = targetPage;
    if (nextPage !== prevTarget) readDirection = nextPage > prevTarget ? 1 : -1;
    targetPage = nextPage;
    loadingTargetPage = nextPage;
    updatePageTargetUI(nextPage);
    const seq = ++pageLoadSeq;
    pageAbort.abort();
    pagePrefetchAbort.abort();
    pageAbort = new AbortController();
    pagePrefetchAbort = new AbortController();
    beginLoading();
    let result;
    try {
      result = await takePageData(bookId, nextPage, pageAbort.signal);
    } catch (e) {
      endLoading();
      if (seq === pageLoadSeq) loadingTargetPage = null;
      if (seq === pageLoadSeq && !viewerUiSignal.aborted && pageErrorEl) {
        pageErrorEl.textContent = 'ページを読み込めませんでした';
        pageErrorEl.classList.remove('hidden');
      }
      return;
    }
    endLoading();
    if (seq !== pageLoadSeq || viewerUiSignal.aborted) return;
    loadingTargetPage = null;
    mountPage(nextPage, result.data, result.cached);
  }
  const updateViewerPage = async (nextPage) => {
    if (nextPage < 0 || nextPage >= total) return;
    if (nextPage === targetPage && (nextPage === currentPage || loadingTargetPage === nextPage)) return;
    await loadViewerPage(nextPage);
  };
  viewerShell = { bookId, page, updatePage: updateViewerPage, tool: 'hand' };
  mountPage(page, currentPageData, false);
  requestAnimationFrame(() => {
    if (!viewerUiSignal.aborted) applyLayout();
  });

  window.addEventListener('keydown', (ev) => {
    if (!location.hash.startsWith('#/doc/')) return;
    if (['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) return;
    const menu = document.getElementById('open-books-menu');
    if (menu && !menu.classList.contains('hidden')) return;
    if (ev.key === 'ArrowRight' || ev.key === 'PageDown') go(targetPage + 1);
    if (ev.key === 'ArrowLeft' || ev.key === 'PageUp') go(targetPage - 1);
  }, { signal: viewerUiSignal });
}

window.addEventListener('hashchange', () => {
  closeContextMenu();
  if (state.me?.authenticated) route();
});
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => navigator.serviceWorker.register('/sw.js').catch(() => {}));
}
boot();
startVersionWatcher();
