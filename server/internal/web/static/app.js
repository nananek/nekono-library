import { initAnnotationEditor } from './annotations.js';

const root = document.getElementById('app');
let currentAnnotationEditor = null;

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
  if (opts.body !== undefined) {
    if (opts.body instanceof Blob || typeof opts.body === 'string' && opts.raw) {
      init.body = opts.body;
    } else {
      init.headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(opts.body);
    }
  }
  const res = await fetch(path, init);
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
  state.route = r;
  destroyAnnotationEditor();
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
      <h1><a class="brand" href="#/" aria-label="nekono-library" title="nekono-library"><img src="/icon.svg" alt="" width="36" height="36"></a></h1>
      <div class="spacer"></div>
      <button id="settings-button" type="button" class="icon-button" aria-label="設定" title="設定">${ICON.settings}</button>
      <button id="logout" type="button" class="icon-button" aria-label="ログアウト" title="ログアウト">${ICON.logout}</button>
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
            <p class="muted">アカウントとパスキーを管理します。</p>
          </div>
          <a href="#/" class="back-link" id="settings-back">← 蔵書一覧へ戻る</a>
        </div>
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
      </div>
    </main>`;
  bindTopbar();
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

function outlineHtml(nodes, current) {
  return (nodes || []).map((n) => `
    <li>
      <button data-page="${n.page_idx}" class="${n.page_idx === current ? 'active' : ''}">${esc(n.title)} <span class="muted">${n.page_idx + 1}</span></button>
      ${n.children?.length ? `<ul class="outline-list outline-children">${outlineHtml(n.children, current)}</ul>` : ''}
    </li>`).join('');
}

async function renderViewer(bookId, page) {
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
  const imgUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}/image?w=1600`;
  const annotations = pageData.elements || [];
  root.innerHTML = `
    ${topbarHtml()}
    <div class="viewer-toolbar">
      <a href="#/" class="back-link">← 蔵書一覧</a>
      <span class="viewer-title">${esc(book.title)}</span>
      <span class="spacer"></span>
      <button id="export-btn">書き出し PDF</button>
    </div>
    <div class="viewer">
      <aside class="viewer-side">
        <h2>目次</h2>
        <ul class="outline-list">${outline.outline?.length ? outlineHtml(outline.outline, page) : '<li class="muted">目次はありません</li>'}</ul>
        <div class="panel-section">
          <h2>ページ</h2>
          <div class="pager">
            <button id="prev-btn" ${page <= 0 ? 'disabled' : ''}>前へ</button>
            <input id="page-input" type="number" min="1" max="${total}" value="${page + 1}" style="width:90px">
            <span class="muted">/ ${total}</span>
            <button id="next-btn" ${page >= total - 1 ? 'disabled' : ''}>次へ</button>
          </div>
        </div>
      </aside>
      <main class="viewer-main">
        <div class="annot-toolbar" id="annot-toolbar" role="toolbar" aria-label="注釈ツール">
          <div class="annot-tool-group" role="group" aria-label="ツール">
            <button type="button" class="annot-tool active" data-tool="pen" aria-pressed="true">ペン</button>
            <button type="button" class="annot-tool" data-tool="marker" aria-pressed="false">マーカー</button>
            <button type="button" class="annot-tool" data-tool="text" aria-pressed="false">テキスト</button>
            <button type="button" class="annot-tool" data-tool="eraser" aria-pressed="false">消しゴム</button>
          </div>
          <label class="annot-control">色 <input id="annot-color" type="color" value="#24221f"></label>
          <label class="annot-control">太さ <input id="annot-width" type="range" min="0.5" max="40" step="0.5" value="2"> <span id="annot-width-value">2</span> pt</label>
          <label class="annot-control">文字 <input id="annot-font-size" type="number" min="4" max="200" step="0.5" value="16"> pt</label>
          <button type="button" id="annot-undo" disabled>取り消し</button>
          <button type="button" id="annot-redo" disabled>やり直し</button>
          <span class="muted annot-count" id="annot-count" data-count="0">0 件</span>
          <span class="muted annot-status" id="annot-status" data-pending="0">準備中…</span>
        </div>
        <div class="annot-text-panel hidden" id="annot-text-panel">
          <div class="annot-text-row">
            <label for="annot-text-content">テキスト</label>
            <textarea id="annot-text-content" rows="2" placeholder="テキストを入力"></textarea>
          </div>
          <div class="annot-text-grid">
            <label>文字サイズ <input id="annot-text-font-size" type="number" min="4" max="200" step="0.5" value="16"> pt</label>
            <label>色 <input id="annot-text-color" type="color" value="#24221f"></label>
            <label>配置 <select id="annot-text-align"><option value="left">左</option><option value="center">中央</option><option value="right">右</option></select></label>
            <label>X <input id="annot-text-x" type="number" step="0.5"> pt</label>
            <label>Y <input id="annot-text-y" type="number" step="0.5"> pt</label>
            <label>幅 <input id="annot-text-w" type="number" step="0.5" min="0.5"> pt</label>
            <label>高さ <input id="annot-text-h" type="number" step="0.5" min="0.5"> pt</label>
          </div>
          <div class="row annot-text-actions">
            <button type="button" id="annot-text-save" class="primary">保存</button>
            <button type="button" id="annot-text-cancel">キャンセル</button>
            <button type="button" id="annot-text-delete" class="danger">削除</button>
          </div>
        </div>
        <div class="page-stage" id="page-stage">
          <div class="page-canvas-wrap" id="page-canvas-wrap">
            <img id="page-image" src="${imgUrl}" alt="ページ ${page + 1}">
            <canvas id="annot-committed" class="annot-canvas" aria-hidden="true"></canvas>
            <canvas id="annot-drawing" class="annot-canvas" aria-label="注釈キャンバス"></canvas>
          </div>
        </div>
        <div class="panel" style="width:100%">
          <div class="panel-section" style="margin-top:0">
            <h2>本文</h2>
            <div class="page-text">${pageData.text ? esc(pageData.text) : '<span class="muted">このページにはテキストがありません</span>'}</div>
          </div>
          <div class="panel-section">
            <h2>注釈</h2>
            ${annotations.length ? `<pre class="page-text">${esc(JSON.stringify(annotations, null, 2))}</pre>` : '<div class="muted">注釈はありません</div>'}
          </div>
        </div>
      </main>
    </div>`;
  bindTopbar();
  const go = (n) => {
    if (n < 0 || n >= total) return;
    location.hash = `#/doc/${encodeURIComponent(bookId)}/${n}`;
  };
  document.getElementById('prev-btn')?.addEventListener('click', () => go(page - 1));
  document.getElementById('next-btn')?.addEventListener('click', () => go(page + 1));
  document.getElementById('page-input')?.addEventListener('change', (ev) => {
    const n = parseInt(ev.target.value, 10) - 1;
    if (!Number.isNaN(n)) go(Math.max(0, Math.min(total - 1, n)));
  });
  document.querySelectorAll('.viewer-side [data-page]').forEach((el) => {
    el.addEventListener('click', () => go(parseInt(el.getAttribute('data-page'), 10)));
  });
  destroyAnnotationEditor();
  currentAnnotationEditor = initAnnotationEditor({
    api,
    bookId,
    pageIdx: page,
    pageData,
    elements: annotations,
  });
  const stage = document.getElementById('page-stage');
  let touchX = null;
  stage?.addEventListener('touchstart', (e) => {
    if (e.target?.closest?.('canvas')) { touchX = null; return; }
    touchX = e.changedTouches[0].clientX;
  }, { passive: true });
  stage?.addEventListener('touchend', (e) => {
    if (touchX === null) return;
    const dx = e.changedTouches[0].clientX - touchX;
    touchX = null;
    if (Math.abs(dx) > 60) go(dx < 0 ? page + 1 : page - 1);
  }, { passive: true });
  if (!window.__viewerKeyHandler) {
    window.__viewerKeyHandler = (ev) => {
      if (!location.hash.startsWith('#/doc/')) return;
      if (['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) return;
      const cur = parseHash();
      if (ev.key === 'ArrowRight' || ev.key === 'PageDown') go(cur.page + 1);
      if (ev.key === 'ArrowLeft' || ev.key === 'PageUp') go(cur.page - 1);
    };
    window.addEventListener('keydown', window.__viewerKeyHandler);
  }
  document.getElementById('export-btn')?.addEventListener('click', async (ev) => {
    const btn = ev.target;
    btn.disabled = true;
    btn.textContent = '書き出し中…';
    try {
      const job = await api(`/api/v1/books/${encodeURIComponent(bookId)}/exports`, {
        method: 'POST', body: { annotations: false },
      });
      for (;;) {
        await new Promise((r) => setTimeout(r, 1000));
        const j = await api(`/api/v1/jobs/${encodeURIComponent(job.job_id)}`);
        if (j.state === 'done') {
          triggerDownload(`/api/v1/exports/${encodeURIComponent(job.job_id)}/file`);
          break;
        }
        if (j.state === 'failed') throw new Error(j.error || '書き出しに失敗しました');
        btn.textContent = `書き出し中… ${j.progress || 0}%`;
      }
    } catch (e) {
      alert(e.message || '書き出しに失敗しました');
    } finally {
      btn.disabled = false;
      btn.textContent = '書き出し PDF';
    }
  });
}

window.addEventListener('hashchange', () => {
  closeContextMenu();
  if (state.me?.authenticated) route();
});
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => navigator.serviceWorker.register('/sw.js').catch(() => {}));
}
boot();
