import { initAnnotationEditor } from './annotations.js';

const root = document.getElementById('app');
let currentAnnotationEditor = null;

function destroyAnnotationEditor() {
  if (!currentAnnotationEditor) return;
  currentAnnotationEditor.destroy();
  currentAnnotationEditor = null;
}
const state = {
  me: null,
  route: null,
  folder: null,
  tag: null,
  q: '',
  books: [],
  folders: [],
  tags: [],
};

const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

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

async function registerPasskey() {
  const label = prompt('パスキーの名前（例: iPad）', 'この端末') || '';
  const data = await api('/api/v1/auth/passkeys/register/options', { method: 'POST' });
  const cred = await navigator.credentials.create({ publicKey: prepareCreationOptions(data.options.publicKey) });
  await api(`/api/v1/auth/passkeys/register/verify?challenge_id=${encodeURIComponent(data.challenge_id)}&label=${encodeURIComponent(label)}`, {
    method: 'POST', body: serializeCredential(cred),
  });
  state.me.has_passkeys = true;
  alert('パスキーを登録しました。次回からパスキーでログインします。');
  await route();
}

function parseHash() {
  const h = location.hash || '#/';
  let m = h.match(/^#\/doc\/([^/]+)(?:\/(\d+))?/);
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
  if (r.name === 'viewer') {
    await renderViewer(r.bookId, r.page);
  } else {
    state.folder = r.folder || null;
    await renderLibrary();
  }
}

function topbarHtml(extra = '') {
  return `
    <div class="topbar">
      <h1><a href="#/" style="color:inherit;text-decoration:none">nekono-library</a></h1>
      ${extra}
      <div class="spacer"></div>
      <button id="register-passkey">${state.me.has_passkeys ? 'パスキーを追加' : 'パスキーを登録'}</button>
      <button id="logout">ログアウト</button>
    </div>`;
}
function bindTopbar() {
  document.getElementById('logout')?.addEventListener('click', async () => {
    try {
      await api('/api/v1/auth/logout', { method: 'POST' });
    } finally {
      destroyAnnotationEditor();
      state.me = { authenticated: false, has_passkeys: state.me.has_passkeys };
      renderLogin();
    }
  });
  document.getElementById('register-passkey')?.addEventListener('click', async () => {
    try { await registerPasskey(); } catch (e) { alert('パスキー登録に失敗しました: ' + e.message); }
  });
}

function folderTreeHtml(nodes, activeId, depth = 0) {
  return (nodes || []).map((f) => `
    <li>
      <button class="${f.id === activeId ? 'active' : ''}" data-folder="${esc(f.id)}">${esc(f.name)}</button>
      ${f.children?.length ? `<ul class="folder-list folder-children">${folderTreeHtml(f.children, activeId, depth + 1)}</ul>` : ''}
    </li>`).join('');
}

async function renderLibrary() {
  document.title = 'nekono-library';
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
    root.innerHTML = `${topbarHtml()}<div class="loading">読み込みに失敗しました: ${esc(e.message)}</div>`;
    bindTopbar();
    return;
  }
  state.books = books; state.folders = folders; state.tags = tags; state.hits = hits;
  root.innerHTML = `
    ${topbarHtml(`
      <input id="search-input" type="search" placeholder="蔵書・本文を検索" value="${esc(state.q)}">
      <button id="search-button">検索</button>
      <button id="upload-button">アップロード</button>
    `)}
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
        <div class="drophint" id="dropzone">ここに PDF / .goodnotes / スキャン本 ZIP をドロップしてアップロード</div>
        ${state.q ? `
          <h2>検索結果: ${hits.length} 件</h2>
          ${hits.length ? `<div class="search-results">${hits.map((h) => `
            <a class="search-hit" href="${esc(h.viewer_url)}">
              <div class="search-title">${esc(h.book_title)} <span class="muted">p.${h.page + 1}</span></div>
              <div class="search-snippet">${esc(h.snippet || h.text || '')}</div>
              <div class="muted">${esc(h.viewer_url)}</div>
            </a>`).join('')}</div>` : '<div class="empty">一致する本文はありません。</div>'}
        ` : (books.length ? `<div class="book-grid" id="book-grid">${books.map((b) => `
          <a class="book-card" href="#/doc/${encodeURIComponent(b.id)}/0">
            <img loading="lazy" src="/api/v1/books/${encodeURIComponent(b.id)}/pages/0/image?w=400" alt="">
            <div class="meta">
              <div class="title">${esc(b.title)}</div>
              <div class="sub">${esc(b.author || '著者不明')} · ${b.page_count} ページ</div>
              ${b.tags?.length ? `<div class="sub">${b.tags.map((t) => `<span class="badge">${esc(t)}</span>`).join(' ')}</div>` : ''}
            </div>
          </a>`).join('')}</div>` : '<div class="empty">該当する蔵書はありません。アップロードするか条件を変えてください。</div>')}
      </main>
    </div>`;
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
  document.getElementById('upload-button')?.addEventListener('click', () => {
    const input = document.createElement('input');
    input.type = 'file';
    input.accept = '.pdf,.goodnotes,.zip,application/pdf';
    input.addEventListener('change', () => { if (input.files[0]) openUploadModal(input.files[0]); });
    input.click();
  });
  const dz = document.getElementById('dropzone');
  ['dragenter', 'dragover'].forEach((ev) => dz?.addEventListener(ev, (e) => { e.preventDefault(); dz.classList.add('drag'); }));
  ['dragleave', 'drop'].forEach((ev) => dz?.addEventListener(ev, (e) => { e.preventDefault(); dz.classList.remove('drag'); }));
  dz?.addEventListener('drop', (e) => {
    const f = e.dataTransfer?.files?.[0];
    if (f) openUploadModal(f);
  });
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
      <div class="muted" id="up-status">準備中…</div>
      <div class="error" id="up-error"></div>
      <div class="actions">
        <button id="up-cancel" type="button">キャンセル</button>
        <button id="up-pause" type="button" class="hidden">一時停止</button>
        <button id="up-start" class="primary" type="button">アップロード開始</button>
      </div>
    </div>`;
  document.body.appendChild(backdrop);
  const $ = (id) => document.getElementById(id);
  let aborted = false, paused = false, uploadId = null, offset = 0;
  let resumeWaiters = [];
  const waitIfPaused = () => new Promise((resolve) => {
    const check = () => { if (!paused || aborted) resolve(); else resumeWaiters.push(resolve); };
    check();
  });
  const setProgress = (done, total) => {
    const pct = total ? Math.min(100, Math.round(done / total * 100)) : 0;
    $('up-progress').style.width = pct + '%';
  };
  $('up-cancel').addEventListener('click', async () => {
    aborted = true;
    paused = false;
    resumeWaiters.forEach((r) => r());
    if (uploadId) {
      try { await api(`/api/v1/uploads/${encodeURIComponent(uploadId)}`, { method: 'DELETE' }); } catch {}
    }
    backdrop.remove();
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
      $('up-progress').style.width = '100%';
      $('up-status').innerHTML = `取り込み完了: <a href="#/doc/${encodeURIComponent(bookId || '')}/0">開く</a>${job.result?.duplicate ? '（既存の蔵書と重複）' : ''}`;
      $('up-start').classList.add('hidden');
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
  let book, pageData, outline;
  try {
    [book, pageData, outline] = await Promise.all([
      api(`/api/v1/books/${encodeURIComponent(bookId)}`),
      api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}`),
      api(`/api/v1/books/${encodeURIComponent(bookId)}/outline`),
    ]);
  } catch (e) {
    root.innerHTML = `${topbarHtml()}<div class="loading">ページを開けません: ${esc(e.message)} <a href="#/">蔵書一覧へ</a></div>`;
    bindTopbar();
    return;
  }
  document.title = `${book.title} - nekono-library`;
  const total = book.page_count;
  const imgUrl = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${page}/image?w=1600`;
  const textLines = (pageData.text || '').split('\n');
  const annotations = pageData.elements || [];
  root.innerHTML = `
    ${topbarHtml(`
      <a href="#/" style="text-decoration:none">← 蔵書一覧</a>
      <span class="muted">${esc(book.title)}</span>
      <button id="export-btn">書き出し PDF</button>
    `)}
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
          window.location.href = `/api/v1/exports/${encodeURIComponent(job.job_id)}/file`;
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
  if (state.me?.authenticated) route();
});
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => navigator.serviceWorker.register('/sw.js').catch(() => {}));
}
boot();
