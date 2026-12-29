// Annotation editor for the PWA viewer.
//
// Coordinates are PDF pt with the origin at the top-left and y pointing down,
// matching docs/design.md §5.2. The committed and drawing canvases share the
// same page transform so strokes are painted directly in PDF pt.

const DEVICE_KEY = 'nekono-device-id';
const POLL_INTERVAL_MS = 8000;
const CHANGES_LIMIT = 1000;
const RETRY_BASE_MS = 500;
const RETRY_MAX_MS = 30000;
const SIMPLIFY_TOLERANCE_PT = 0.75;
const ERASER_HIT_PADDING_PT = 5;
const HISTORY_LIMIT = 200;

export function initAnnotationEditor({ api, bookId, pageIdx, pageData, elements }) {
  const $ = (id) => document.getElementById(id);
  const committedCanvas = $('annot-committed');
  const drawingCanvas = $('annot-drawing');
  const wrap = $('page-canvas-wrap');
  const img = $('page-image');
  const toolbar = $('annot-toolbar');
  const countEl = $('annot-count');
  const statusEl = $('annot-status');
  const undoBtn = $('annot-undo');
  const redoBtn = $('annot-redo');
  const colorInput = $('annot-color');
  const widthInput = $('annot-width');
  const widthValue = $('annot-width-value');
  const fontSizeInput = $('annot-font-size');
  const textPanel = $('annot-text-panel');
  const textContent = $('annot-text-content');
  const textFontSize = $('annot-text-font-size');
  const textColor = $('annot-text-color');
  const textX = $('annot-text-x');
  const textY = $('annot-text-y');
  const textW = $('annot-text-w');
  const textH = $('annot-text-h');
  const textAlign = $('annot-text-align');
  const textSave = $('annot-text-save');
  const textCancel = $('annot-text-cancel');
  const textDelete = $('annot-text-delete');

  if (!committedCanvas || !drawingCanvas || !wrap) {
    return { destroy() {} };
  }

  const ac = new AbortController();
  const signal = ac.signal;

  const committedCtx = committedCanvas.getContext('2d');
  const drawingCtx = drawingCanvas.getContext('2d');

  const pageWidth = Number(pageData?.width_pt) > 0 ? Number(pageData.width_pt) : 595;
  const pageHeight = Number(pageData?.height_pt) > 0 ? Number(pageData.height_pt) : 842;

  const editor = {
    elements: new Map((elements || []).filter((el) => el && el.id).map((el) => [el.id, el])),
    tool: 'pen',
    color: colorInput?.value || '#24221f',
    width: 2,
    fontSize: 16,
    deviceId: getOrCreateDeviceId(),
    devicePromise: null,
    deviceRegistered: false,
    pendingOps: [],
    failedOps: [],
    sending: false,
    syncingChanges: false,
    refreshingSnapshot: false,
    stateVersion: 0,
    serverLww: new Map(Object.entries(pageData?.element_lww || {})),
    cursor: Math.max(0, Number(pageData?.annotation_cursor) || 0),
    retryTimer: 0,
    retryDelay: RETRY_BASE_MS,
    undoStack: [],
    redoStack: [],
    active: null,
    erasing: null,
    penDown: false,
    lastPenAt: 0,
    textEditing: null,
    raf: 0,
    pollTimer: 0,
    resizeObserver: null,
    lastSize: { w: 0, h: 0 },
    counter: Date.now() * 1000,
    destroyed: false,
  };

  function getOrCreateDeviceId() {
    let id = '';
    try { id = localStorage.getItem(DEVICE_KEY) || ''; } catch { id = ''; }
    if (!/^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$/.test(id)) {
      id = newUuid();
      try { localStorage.setItem(DEVICE_KEY, id); } catch { /* storage can be unavailable */ }
    }
    return id;
  }

  function deviceName() {
    const ua = navigator.userAgent || '';
    if (/iPad/i.test(ua)) return 'iPad PWA';
    return 'Web PWA';
  }

  function newUuid() {
    if (globalThis.crypto?.randomUUID) return globalThis.crypto.randomUUID();
    const bytes = new Uint8Array(16);
    if (globalThis.crypto?.getRandomValues) {
      globalThis.crypto.getRandomValues(bytes);
    } else {
      for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
    }
    bytes[6] = (bytes[6] & 0x0f) | 0x40;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
  }

  function nextCounter() {
    editor.counter = Math.max(editor.counter + 1, Date.now() * 1000);
    return editor.counter;
  }

  function stableStringify(value) {
    if (value === null || typeof value !== 'object') return JSON.stringify(value);
    if (Array.isArray(value)) return `[${value.map(stableStringify).join(',')}]`;
    const keys = Object.keys(value).sort();
    return `{${keys.map((k) => `${JSON.stringify(k)}:${stableStringify(value[k])}`).join(',')}}`;
  }

  function cyrb53(str, seed = 0) {
    let h1 = 0xdeadbeef ^ seed;
    let h2 = 0x41c6ce57 ^ seed;
    for (let i = 0; i < str.length; i++) {
      const ch = str.charCodeAt(i);
      h1 = Math.imul(h1 ^ ch, 2654435761);
      h2 = Math.imul(h2 ^ ch, 1597334677);
    }
    h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507);
    h1 ^= Math.imul(h2 ^ (h2 >>> 13), 3266489909);
    h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507);
    h2 ^= Math.imul(h1 ^ (h1 >>> 13), 3266489909);
    return (h2 >>> 0).toString(16).padStart(8, '0') + (h1 >>> 0).toString(16).padStart(8, '0');
  }

  function contentHash(text) {
    return cyrb53(text, 1) + cyrb53(text, 2);
  }

  function clone(value) {
    return value == null ? value : JSON.parse(JSON.stringify(value));
  }

  function clamp(v, lo, hi) {
    return Math.max(lo, Math.min(hi, v));
  }

  function clamp01(v) {
    return clamp(v, 0, 1);
  }

  function hexToRgb(hex) {
    const m = /^#?([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(String(hex || '').trim());
    if (!m) return [0.14, 0.13, 0.12];
    let h = m[1];
    if (h.length === 3) h = h.split('').map((c) => c + c).join('');
    return [parseInt(h.slice(0, 2), 16) / 255, parseInt(h.slice(2, 4), 16) / 255, parseInt(h.slice(4, 6), 16) / 255];
  }

  function rgbToHex(color) {
    const toHex = (v) => Math.round(clamp(Number(v) || 0, 0, 1) * 255).toString(16).padStart(2, '0');
    return `#${toHex(color?.[0])}${toHex(color?.[1])}${toHex(color?.[2])}`;
  }

  function rgba(color, alphaOverride) {
    const c = Array.isArray(color) ? color : [0, 0, 0, 1];
    const r = Math.round(clamp(Number(c[0]) || 0, 0, 1) * 255);
    const g = Math.round(clamp(Number(c[1]) || 0, 0, 1) * 255);
    const b = Math.round(clamp(Number(c[2]) || 0, 0, 1) * 255);
    const a = alphaOverride == null ? clamp(Number(c[3] ?? 1), 0, 1) : clamp(alphaOverride, 0, 1);
    return `rgba(${r},${g},${b},${a})`;
  }

  function setStatus(text) {
    if (!statusEl) return;
    statusEl.textContent = text;
    statusEl.dataset.pending = String(editor.pendingOps.length);
    statusEl.dataset.failed = String(editor.failedOps.length);
  }

  function updateUI() {
    if (countEl) {
      countEl.textContent = `${editor.elements.size} 件`;
      countEl.dataset.count = String(editor.elements.size);
    }
    if (statusEl) {
      statusEl.dataset.pending = String(editor.pendingOps.length);
      statusEl.dataset.failed = String(editor.failedOps.length);
    }
    if (undoBtn) undoBtn.disabled = editor.undoStack.length === 0;
    if (redoBtn) redoBtn.disabled = editor.redoStack.length === 0;
    if (widthValue) widthValue.textContent = `${editor.width}`;
    toolbar?.querySelectorAll('[data-tool]').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.tool === editor.tool);
      btn.setAttribute('aria-pressed', btn.dataset.tool === editor.tool ? 'true' : 'false');
    });
    wrap.classList.toggle('tool-text', editor.tool === 'text');
    wrap.classList.toggle('tool-eraser', editor.tool === 'eraser');
    drawingCanvas.style.cursor = editor.tool === 'text' ? 'text' : editor.tool === 'eraser' ? 'cell' : 'crosshair';
  }

  function normalizePoint(p) {
    if (Array.isArray(p)) {
      return {
        x: Number(p[0]) || 0,
        y: Number(p[1]) || 0,
        pressure: p.length > 2 ? clamp01(Number(p[2])) : 1,
        tiltX: p.length > 3 ? clamp(Number(p[3]) || 0, -90, 90) : 0,
        tiltY: p.length > 4 ? clamp(Number(p[4]) || 0, -90, 90) : 0,
      };
    }
    return {
      x: Number(p?.x) || 0,
      y: Number(p?.y) || 0,
      pressure: p?.pressure == null ? 1 : clamp01(Number(p.pressure)),
      tiltX: Number(p?.tiltX) || 0,
      tiltY: Number(p?.tiltY) || 0,
    };
  }

  function strokePointsForDrawing(stroke) {
    const actual = stroke.points.map(normalizePoint);
    if (!stroke.predicted?.length) return actual;
    const predicted = stroke.predicted.map(normalizePoint);
    return actual.concat(predicted);
  }

  function drawStroke(ctx, el, pointsOverride) {
    const rawPoints = pointsOverride || el.points || [];
    const points = rawPoints.map(normalizePoint);
    if (!points.length) return;
    const color = Array.isArray(el.color) ? el.color : [0, 0, 0, 1];
    const isMarker = el.tool === 'marker';
    const baseWidth = Math.max(0.1, Number(el.width) || 1);
    const baseAlpha = Number(color[3] ?? 1);

    const tiltAt = (p) => Math.min(1, Math.hypot((p.tiltX || 0) / 90, (p.tiltY || 0) / 90));
    const widthAt = (p) => {
      const pressure = clamp01(p.pressure);
      const factor = isMarker ? 0.8 + 0.2 * pressure : 0.4 + 0.6 * pressure;
      const tiltFactor = 1 + (isMarker ? 0.08 : 0.25) * tiltAt(p);
      return Math.max(0.1, baseWidth * factor * tiltFactor);
    };
    const alphaAt = (p) => {
      if (!isMarker) return baseAlpha;
      return baseAlpha * (0.5 + 0.5 * clamp01(p.pressure));
    };

    ctx.save();
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    if (points.length === 1) {
      const p = points[0];
      ctx.beginPath();
      ctx.arc(p.x, p.y, Math.max(0.15, widthAt(p) / 2), 0, Math.PI * 2);
      ctx.fillStyle = rgba(color, alphaAt(p));
      ctx.fill();
      ctx.restore();
      return;
    }

    const drawCurve = (a, ctrl, b, p) => {
      ctx.beginPath();
      ctx.moveTo(a.x, a.y);
      ctx.quadraticCurveTo(ctrl.x, ctrl.y, b.x, b.y);
      ctx.strokeStyle = rgba(color, alphaAt(p));
      ctx.lineWidth = widthAt(p);
      ctx.stroke();
    };

    if (points.length === 2) {
      const mid = { x: (points[0].x + points[1].x) / 2, y: (points[0].y + points[1].y) / 2 };
      drawCurve(points[0], mid, points[1], points[0]);
      ctx.restore();
      return;
    }

    let prev = points[0];
    for (let i = 1; i < points.length - 1; i++) {
      const next = points[i + 1];
      const mid = { x: (points[i].x + next.x) / 2, y: (points[i].y + next.y) / 2 };
      drawCurve(prev, points[i], mid, points[i]);
      prev = mid;
    }
    drawCurve(prev, points[points.length - 2], points[points.length - 1], points[points.length - 2]);
    ctx.restore();
  }

  function wrapText(ctx, text, maxWidth) {
    const lines = [];
    for (const paragraph of String(text ?? '').split('\n')) {
      if (paragraph === '') { lines.push(''); continue; }
      let line = '';
      for (const ch of paragraph) {
        const candidate = line + ch;
        if (line && ctx.measureText(candidate).width > maxWidth) {
          lines.push(line);
          line = ch;
        } else {
          line = candidate;
        }
      }
      lines.push(line);
    }
    return lines;
  }

  function drawText(ctx, el) {
    const [x, y, w, h] = Array.isArray(el.frame) ? el.frame.map(Number) : [0, 0, 100, 30];
    const size = Math.max(0.1, Number(el.font_size) || 12);
    const color = Array.isArray(el.color) ? el.color : [0, 0, 0, 1];
    const align = el.align === 'center' || el.align === 'right' ? el.align : 'left';
    ctx.save();
    ctx.beginPath();
    ctx.rect(x, y, w, h);
    ctx.clip();
    ctx.font = `${size}px -apple-system, BlinkMacSystemFont, "Hiragino Sans", "Noto Sans JP", "Yu Gothic", sans-serif`;
    ctx.textBaseline = 'top';
    ctx.fillStyle = rgba(color, color[3] ?? 1);
    const lines = wrapText(ctx, el.text, w);
    const lineHeight = size * 1.25;
    lines.forEach((line, i) => {
      let drawX = x;
      const lineWidth = ctx.measureText(line).width;
      if (align === 'center') drawX = x + (w - lineWidth) / 2;
      else if (align === 'right') drawX = x + w - lineWidth;
      ctx.fillText(line, drawX, y + i * lineHeight);
    });
    ctx.restore();
  }

  function drawElement(ctx, el) {
    if (!el) return;
    if (el.type === 'stroke') {
      drawStroke(ctx, el);
    } else if (el.type === 'text') {
      drawText(ctx, el);
    } else if (el.type === 'image') {
      const [x, y, w, h] = Array.isArray(el.frame) ? el.frame.map(Number) : [0, 0, 0, 0];
      ctx.save();
      ctx.strokeStyle = 'rgba(36,34,31,0.25)';
      ctx.lineWidth = 1;
      ctx.setLineDash([4, 3]);
      ctx.strokeRect(x, y, w, h);
      ctx.restore();
    }
  }

  function applyPageTransform(ctx) {
    if (!committedCanvas.width || !committedCanvas.height) return;
    ctx.setTransform(committedCanvas.width / pageWidth, 0, 0, committedCanvas.height / pageHeight, 0, 0);
  }

  function clearCanvas(ctx) {
    ctx.save();
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.clearRect(0, 0, committedCanvas.width, committedCanvas.height);
    ctx.restore();
  }

  function redrawCommitted() {
    if (!committedCanvas.width || !committedCanvas.height) return;
    clearCanvas(committedCtx);
    applyPageTransform(committedCtx);
    for (const el of editor.elements.values()) {
      drawElement(committedCtx, el);
    }
  }

  function renderDrawing() {
    editor.raf = 0;
    if (!drawingCanvas.width || !drawingCanvas.height) return;
    clearCanvas(drawingCtx);
    if (!editor.active || editor.active.mode !== 'stroke') return;
    applyPageTransform(drawingCtx);
    const points = strokePointsForDrawing(editor.active.stroke);
    drawStroke(drawingCtx, editor.active.stroke, points);
  }

  function scheduleDrawingRender() {
    if (editor.raf) return;
    editor.raf = requestAnimationFrame(renderDrawing);
  }

  function resizeCanvases() {
    const rect = wrap.getBoundingClientRect();
    const w = Math.round(rect.width);
    const h = Math.round(rect.height);
    if (w < 2 || h < 2) return;
    if (editor.lastSize.w === w && editor.lastSize.h === h) return;
    editor.lastSize = { w, h };
    const dpr = Math.min(window.devicePixelRatio || 1, 3);
    const pixelW = Math.max(1, Math.round(w * dpr));
    const pixelH = Math.max(1, Math.round(h * dpr));
    for (const canvas of [committedCanvas, drawingCanvas]) {
      canvas.width = pixelW;
      canvas.height = pixelH;
      canvas.dataset.ready = '1';
    }
    redrawCommitted();
    renderDrawing();
  }

  function setupCanvas() {
    resizeCanvases();
    if (typeof ResizeObserver !== 'undefined' && !editor.resizeObserver) {
      editor.resizeObserver = new ResizeObserver(() => resizeCanvases());
      editor.resizeObserver.observe(wrap);
    }
  }

  function pointFromEvent(ev, rect) {
    const r = rect || drawingCanvas.getBoundingClientRect();
    const x = clamp(((ev.clientX - r.left) / Math.max(1, r.width)) * pageWidth, 0, pageWidth);
    const y = clamp(((ev.clientY - r.top) / Math.max(1, r.height)) * pageHeight, 0, pageHeight);
    let pressure = 1;
    if (ev.pointerType === 'pen' && typeof ev.pressure === 'number' && ev.pressure > 0) {
      pressure = clamp01(ev.pressure);
    }
    return {
      x,
      y,
      pressure,
      tiltX: Number.isFinite(ev.tiltX) ? ev.tiltX : 0,
      tiltY: Number.isFinite(ev.tiltY) ? ev.tiltY : 0,
    };
  }

  function appendStrokePoint(stroke, point) {
    const last = stroke.points[stroke.points.length - 1];
    if (last && Math.abs(last.x - point.x) < 1e-5 && Math.abs(last.y - point.y) < 1e-5 && Math.abs(last.pressure - point.pressure) < 1e-5) {
      return;
    }
    stroke.points.push(point);
  }

  function simplifyStrokePoints(points) {
    const normalized = points.map(normalizePoint);
    if (normalized.length <= 2) return normalized;
    const out = [normalized[0]];
    for (let i = 1; i < normalized.length - 1; i++) {
      const p = normalized[i];
      const last = out[out.length - 1];
      const dx = p.x - last.x;
      const dy = p.y - last.y;
      if (Math.hypot(dx, dy) >= SIMPLIFY_TOLERANCE_PT) {
        out.push(p);
      }
    }
    const end = normalized[normalized.length - 1];
    const last = out[out.length - 1];
    if (out.length === 1 || Math.hypot(end.x - last.x, end.y - last.y) > 1e-4) {
      out.push(end);
    } else {
      out[out.length - 1] = end;
    }
    return out;
  }

  function serializeStrokePoints(points) {
    return points.map((p) => {
      const out = [
        Math.round(p.x * 1000) / 1000,
        Math.round(p.y * 1000) / 1000,
        Math.round(clamp01(p.pressure) * 1000) / 1000,
      ];
      const tiltX = Math.round(clamp(Number(p.tiltX) || 0, -90, 90) * 10) / 10;
      const tiltY = Math.round(clamp(Number(p.tiltY) || 0, -90, 90) * 10) / 10;
      if (tiltX !== 0 || tiltY !== 0) out.push(tiltX, tiltY);
      return out;
    });
  }

  function elementForStorage(el) {
    if (el.type === 'stroke') {
      return {
        id: el.id,
        type: 'stroke',
        tool: el.tool,
        color: el.color.map((v) => clamp01(Number(v) || 0)),
        width: Math.max(0.1, Number(el.width) || 1),
        points: el.points,
      };
    }
    if (el.type === 'text') {
      return {
        id: el.id,
        type: 'text',
        frame: el.frame.map((v) => Number(v) || 0),
        text: String(el.text ?? ''),
        font_size: Math.max(0.1, Number(el.font_size) || 12),
        color: el.color.map((v) => clamp01(Number(v) || 0)),
        align: el.align === 'center' || el.align === 'right' ? el.align : 'left',
      };
    }
    return el;
  }

  function pushHistory(action) {
    editor.undoStack.push(action);
    if (editor.undoStack.length > HISTORY_LIMIT) editor.undoStack.shift();
    editor.redoStack.length = 0;
  }

  function enqueueOp(kind, elemId, element) {
    const op = {
      op_id: newUuid(),
      page_idx: pageIdx,
      elem_id: elemId,
      kind,
      lww: { counter: nextCounter(), hash: '' },
      device_id: editor.deviceId,
    };
    if (kind === 'upsert') op.element = element;
    const hashInput = `${kind}|${elemId}|${kind === 'upsert' ? stableStringify(element) : ''}`;
    op.lww.hash = contentHash(hashInput);
    editor.pendingOps.push({ op, element: kind === 'upsert' ? clone(element) : null });
    updateUI();
    processQueue();
  }

  function compareLWW(ac, ah, ad, bc, bh, bd) {
    if (ac !== bc) return ac > bc ? 1 : -1;
    const ahs = String(ah ?? '');
    const bhs = String(bh ?? '');
    if (ahs !== bhs) return ahs > bhs ? 1 : -1;
    const ads = String(ad ?? '');
    const bds = String(bd ?? '');
    if (ads !== bds) return ads > bds ? 1 : -1;
    return 0;
  }

  function mergeServerLww(elemId, winner) {
    const cur = editor.serverLww.get(elemId);
    const next = {
      counter: Number(winner.counter) || 0,
      hash: String(winner.hash ?? ''),
      device_id: String(winner.device_id ?? ''),
      deleted: !!winner.deleted,
    };
    if (!cur || compareLWW(next.counter, next.hash, next.device_id, cur.counter, cur.hash, cur.device_id) > 0) {
      editor.serverLww.set(elemId, next);
      return true;
    }
    return false;
  }

  function recordOwnResult(op, result) {
    if (result?.status === 'stale') {
      if (result.winner) mergeServerLww(op.elem_id, result.winner);
      return;
    }
    mergeServerLww(op.elem_id, {
      counter: op.lww.counter,
      hash: op.lww.hash,
      device_id: op.device_id,
      deleted: op.kind === 'delete',
    });
  }

  function isPermanentError(e) {
    const status = Number(e?.status) || 0;
    return status >= 400 && status < 500;
  }

  function clearRetryTimer() {
    if (editor.retryTimer) {
      clearTimeout(editor.retryTimer);
      editor.retryTimer = 0;
    }
  }

  function resetRetryDelay() {
    editor.retryDelay = RETRY_BASE_MS;
  }

  function scheduleRetry(message) {
    if (editor.destroyed) return;
    clearRetryTimer();
    const delay = editor.retryDelay;
    editor.retryDelay = Math.min(editor.retryDelay * 2, RETRY_MAX_MS);
    const seconds = Math.round(delay / 100) / 10;
    setStatus(`${message || '同期に失敗しました'} ${seconds} 秒後に再試行します`);
    editor.retryTimer = window.setTimeout(() => {
      editor.retryTimer = 0;
      processQueue();
    }, delay);
  }

  function setFailedStatus() {
    const count = editor.failedOps.length;
    const last = editor.failedOps[count - 1];
    if (statusEl) {
      statusEl.title = editor.failedOps.map((f) => `${f.code || f.status}: ${f.message}`).join('\n');
    }
    setStatus(`保存に失敗しました（失敗 ${count} 件）${last ? `: ${last.message}` : ''}`);
  }

  function showStatusWithFailures(base) {
    const count = editor.failedOps.length;
    if (statusEl) {
      statusEl.title = count ? editor.failedOps.map((f) => `${f.code || f.status}: ${f.message}`).join('\n') : '';
    }
    setStatus(count ? `${base}（失敗 ${count} 件）` : base);
  }

  async function ensureDevice({ force = false } = {}) {
    if (editor.deviceRegistered && !force) return editor.deviceId;
    if (!force && editor.devicePromise) return editor.devicePromise;
    const p = (async () => {
      try {
        await api('/api/v1/devices', {
          method: 'POST',
          body: { id: editor.deviceId, name: deviceName() },
        });
        editor.deviceRegistered = true;
        return editor.deviceId;
      } catch (e) {
        editor.deviceRegistered = false;
        if (e?.status === 400 && e?.code === 'invalid_device_id') {
          editor.deviceId = newUuid();
          try { localStorage.setItem(DEVICE_KEY, editor.deviceId); } catch { /* ignore */ }
        }
        throw e;
      } finally {
        if (editor.devicePromise === p) editor.devicePromise = null;
      }
    })();
    editor.devicePromise = p;
    return p;
  }

  async function processQueue() {
    if (editor.sending || editor.destroyed) return;
    editor.sending = true;
    try {
      try {
        await ensureDevice();
      } catch (e) {
        if (!editor.destroyed) {
          scheduleRetry(`端末登録に失敗しました（${e?.message || e}）`);
        }
        return;
      }
      if (editor.destroyed) return;
      if (!editor.pendingOps.length) {
        resetRetryDelay();
        if (statusEl?.textContent?.includes('再試行')) showStatusWithFailures('準備完了');
        return;
      }
      while (!editor.destroyed && editor.pendingOps.length) {
        const rec = editor.pendingOps[0];
        let result = null;
        try {
          setStatus(editor.failedOps.length ? `保存中…（失敗 ${editor.failedOps.length} 件）` : '保存中…');
          const res = await api(`/api/v1/books/${encodeURIComponent(bookId)}/ops`, {
            method: 'POST',
            body: rec.op,
          });
          if (editor.destroyed) return;
          result = res?.results?.[0];
        } catch (e) {
          if (editor.destroyed) return;
          if (e?.status === 400 && e?.code === 'unknown_device' && !rec.deviceRetried) {
            rec.deviceRetried = true;
            editor.deviceRegistered = false;
            try {
              await ensureDevice({ force: true });
              rec.op.device_id = editor.deviceId;
              continue;
            } catch (re) {
              scheduleRetry(`端末の再登録に失敗しました（${re?.message || re}）`);
              break;
            }
          }
          if (isPermanentError(e)) {
            editor.pendingOps.shift();
            editor.failedOps.push({
              op: rec.op,
              status: Number(e?.status) || 0,
              code: e?.code || '',
              message: e?.message || String(e),
            });
            if (editor.failedOps.length > 100) editor.failedOps.shift();
            await refreshSnapshot({ force: true });
            reapplyPending();
            setFailedStatus();
            updateUI();
            continue;
          }
          scheduleRetry(`同期に失敗しました（${e?.message || e}）`);
          break;
        }

        editor.pendingOps.shift();
        clearRetryTimer();
        resetRetryDelay();
        recordOwnResult(rec.op, result);
        if (result?.status === 'stale') {
          await refreshSnapshot({ force: true });
          reapplyPending();
          showStatusWithFailures('他の端末の変更を反映しました');
        } else {
          showStatusWithFailures('保存済み');
        }
        updateUI();
      }
    } finally {
      editor.sending = false;
      updateUI();
    }
  }

  function reapplyPending() {
    for (const rec of editor.pendingOps) {
      const op = rec.op;
      if (op.kind === 'upsert') {
        editor.elements.set(op.elem_id, clone(op.element));
      } else if (op.kind === 'delete') {
        editor.elements.delete(op.elem_id);
      }
    }
    redrawCommitted();
  }

  async function syncChanges() {
    if (editor.destroyed || editor.sending || editor.refreshingSnapshot || editor.syncingChanges) return;
    editor.syncingChanges = true;
    let changedPage = false;
    try {
      for (;;) {
        if (editor.destroyed) break;
        const since = editor.cursor;
        const data = await api(`/api/v1/books/${encodeURIComponent(bookId)}/changes?since=${since}&limit=${CHANGES_LIMIT}`);
        if (editor.destroyed) break;
        const ops = Array.isArray(data?.ops) ? data.ops : [];
        for (const op of ops) {
          if (!op || !op.elem_id) continue;
          const lww = {
            counter: Number(op.lww?.counter) || 0,
            hash: String(op.lww?.hash ?? ''),
            device_id: String(op.device_id ?? ''),
          };
          const current = editor.serverLww.get(op.elem_id);
          const wins = !current || compareLWW(lww.counter, lww.hash, lww.device_id, current.counter, current.hash, current.device_id) > 0;
          if (!wins) continue;
          editor.serverLww.set(op.elem_id, { ...lww, deleted: op.kind === 'delete' });
          editor.stateVersion += 1;
          if (op.page_idx !== pageIdx) continue;
          if (op.kind === 'upsert' && op.element) {
            editor.elements.set(op.elem_id, clone(op.element));
            changedPage = true;
          } else if (op.kind === 'delete') {
            editor.elements.delete(op.elem_id);
            changedPage = true;
          }
        }
        const next = Number(data?.next_cursor);
        if (Number.isFinite(next) && next >= 0) editor.cursor = Math.max(editor.cursor, next);
        if (!data?.has_more || (Number.isFinite(next) && next <= since)) break;
      }
      if (changedPage) {
        if (editor.pendingOps.length) reapplyPending();
        else redrawCommitted();
        updateUI();
      }
    } catch {
      // Keep the current state; the next poll, focus, or online event retries.
    } finally {
      editor.syncingChanges = false;
    }
  }

  async function syncNow() {
    await processQueue();
    await syncChanges();
  }

  async function refreshSnapshot({ force = false } = {}) {
    if (editor.destroyed || editor.refreshingSnapshot) return;
    if (!force && (editor.active || editor.textEditing || editor.pendingOps.length)) return;
    editor.refreshingSnapshot = true;
    try {
      const data = await api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageIdx}`);
      if (editor.destroyed) return;
      if (!force && (editor.active || editor.textEditing || editor.pendingOps.length)) return;
      const next = new Map((data.elements || []).filter((el) => el && el.id).map((el) => [el.id, el]));
      const nextLww = new Map(Object.entries(data.element_lww || {}));
      const cursor = Number(data.annotation_cursor);
      if (Number.isFinite(cursor) && cursor >= 0) editor.cursor = cursor;
      const before = stableStringify(Array.from(editor.elements.entries()).sort(([a], [b]) => a.localeCompare(b)));
      const after = stableStringify(Array.from(next.entries()).sort(([a], [b]) => a.localeCompare(b)));
      editor.serverLww = nextLww;
      editor.stateVersion += 1;
      if (before !== after) {
        editor.elements = next;
        redrawCommitted();
        updateUI();
      }
    } catch {
      // Keep the optimistic state; the next sync attempt or reload will retry.
    } finally {
      editor.refreshingSnapshot = false;
    }
  }

  function commitUpsert(element, before, { drawOnly = false } = {}) {
    const stored = elementForStorage(clone(element));
    editor.elements.set(stored.id, stored);
    pushHistory({ elemId: stored.id, before: before ? clone(before) : null, after: clone(stored) });
    if (drawOnly && committedCanvas.width && committedCanvas.height) {
      applyPageTransform(committedCtx);
      drawElement(committedCtx, stored);
    } else {
      redrawCommitted();
    }
    updateUI();
    enqueueOp('upsert', stored.id, stored);
  }

  function commitDelete(elemId, before) {
    const prior = before || editor.elements.get(elemId);
    if (!prior) return;
    editor.elements.delete(elemId);
    pushHistory({ elemId, before: clone(prior), after: null });
    redrawCommitted();
    updateUI();
    enqueueOp('delete', elemId);
  }

  function applyHistoryTarget(target, elemId, drawOnly = false) {
    if (target) {
      const stored = elementForStorage(clone(target));
      editor.elements.set(elemId, stored);
      if (drawOnly && committedCanvas.width && committedCanvas.height) {
        applyPageTransform(committedCtx);
        drawElement(committedCtx, stored);
      } else {
        redrawCommitted();
      }
      enqueueOp('upsert', elemId, stored);
    } else {
      editor.elements.delete(elemId);
      redrawCommitted();
      enqueueOp('delete', elemId);
    }
    updateUI();
  }

  function undo() {
    const action = editor.undoStack.pop();
    if (!action) return;
    editor.redoStack.push(action);
    const isStroke = action.after?.type === 'stroke' || action.before?.type === 'stroke';
    applyHistoryTarget(action.before, action.elemId, isStroke && action.before != null);
    setStatus('取り消しました');
  }

  function redo() {
    const action = editor.redoStack.pop();
    if (!action) return;
    editor.undoStack.push(action);
    const isStroke = action.after?.type === 'stroke' || action.before?.type === 'stroke';
    applyHistoryTarget(action.after, action.elemId, isStroke && action.after != null);
    setStatus('やり直しました');
  }

  function pointInFrame(pt, frame) {
    const [x, y, w, h] = frame;
    return pt.x >= x && pt.x <= x + w && pt.y >= y && pt.y <= y + h;
  }

  function distancePointToSegment(p, a, b) {
    const dx = b.x - a.x;
    const dy = b.y - a.y;
    const len2 = dx * dx + dy * dy;
    if (len2 === 0) return Math.hypot(p.x - a.x, p.y - a.y);
    let t = ((p.x - a.x) * dx + (p.y - a.y) * dy) / len2;
    t = clamp(t, 0, 1);
    return Math.hypot(p.x - (a.x + t * dx), p.y - (a.y + t * dy));
  }

  function strokeHit(pt, el) {
    const pts = (el.points || []).map(normalizePoint);
    if (!pts.length) return false;
    const tolerance = Math.max((Number(el.width) || 1) / 2, 2) + ERASER_HIT_PADDING_PT;
    if (pts.length === 1) return Math.hypot(pt.x - pts[0].x, pt.y - pts[0].y) <= tolerance;
    for (let i = 1; i < pts.length; i++) {
      if (distancePointToSegment(pt, pts[i - 1], pts[i]) <= tolerance) return true;
    }
    return false;
  }

  function hitTest(pt, kind) {
    const values = Array.from(editor.elements.values());
    for (let i = values.length - 1; i >= 0; i--) {
      const el = values[i];
      if (kind && el.type !== kind) continue;
      if (el.type === 'stroke' && strokeHit(pt, el)) return el;
      if (el.type === 'text' && Array.isArray(el.frame) && pointInFrame(pt, el.frame)) return el;
      if (el.type === 'image' && Array.isArray(el.frame) && pointInFrame(pt, el.frame)) return el;
    }
    return null;
  }

  function openTextEditor(existing, point) {
    if (!textPanel) return;
    editor.textEditing = { id: existing?.id || newUuid(), existing: existing ? clone(existing) : null };
    if (existing) {
      const [x, y, w, h] = existing.frame.map(Number);
      textContent.value = existing.text ?? '';
      textFontSize.value = String(existing.font_size ?? editor.fontSize);
      textColor.value = rgbToHex(existing.color);
      textX.value = String(Math.round(x * 10) / 10);
      textY.value = String(Math.round(y * 10) / 10);
      textW.value = String(Math.round(w * 10) / 10);
      textH.value = String(Math.round(h * 10) / 10);
      textAlign.value = existing.align || 'left';
      textDelete.classList.remove('hidden');
    } else {
      const x = clamp(point?.x ?? 0, 0, Math.max(0, pageWidth - 20));
      const y = clamp(point?.y ?? 0, 0, Math.max(0, pageHeight - 20));
      const size = editor.fontSize;
      const w = Math.min(Math.max(120, size * 8), Math.max(20, pageWidth - x));
      const h = Math.min(Math.max(40, size * 2), Math.max(20, pageHeight - y));
      textContent.value = '';
      textFontSize.value = String(size);
      textColor.value = editor.color;
      textX.value = String(Math.round(x * 10) / 10);
      textY.value = String(Math.round(y * 10) / 10);
      textW.value = String(Math.round(w * 10) / 10);
      textH.value = String(Math.round(h * 10) / 10);
      textAlign.value = 'left';
      textDelete.classList.add('hidden');
    }
    textPanel.classList.remove('hidden');
    textContent.focus();
  }

  function closeTextEditor() {
    editor.textEditing = null;
    textPanel?.classList.add('hidden');
  }

  function saveTextEditor() {
    const editing = editor.textEditing;
    if (!editing) return;
    const text = textContent.value;
    if (!text.trim()) {
      setStatus('テキストを入力してください');
      textContent.focus();
      return;
    }
    const x = Number(textX.value);
    const y = Number(textY.value);
    const w = Number(textW.value);
    const h = Number(textH.value);
    const size = Number(textFontSize.value);
    if (![x, y, w, h, size].every(Number.isFinite) || w <= 0 || h <= 0 || size <= 0) {
      setStatus('位置・サイズ・文字サイズを確認してください');
      return;
    }
    const element = elementForStorage({
      id: editing.id,
      type: 'text',
      frame: [x, y, w, h],
      text,
      font_size: size,
      color: [...hexToRgb(textColor.value), 1],
      align: textAlign.value,
    });
    const before = editing.existing;
    if (before && stableStringify(before) === stableStringify(element)) {
      closeTextEditor();
      return;
    }
    closeTextEditor();
    commitUpsert(element, before);
  }

  function deleteTextEditor() {
    const editing = editor.textEditing;
    if (!editing?.existing) return;
    const before = editing.existing;
    closeTextEditor();
    commitDelete(editing.id, before);
  }

  function abortActivePointer() {
    const active = editor.active;
    if (!active) return;
    editor.active = null;
    editor.penDown = false;
    if (active.mode === 'erasing') editor.erasing = null;
    if (editor.raf) {
      cancelAnimationFrame(editor.raf);
      editor.raf = 0;
    }
    clearCanvas(drawingCtx);
    try {
      if (drawingCanvas.hasPointerCapture?.(active.pointerId)) {
        drawingCanvas.releasePointerCapture(active.pointerId);
      }
    } catch { /* ignore */ }
    updateUI();
  }

  function eraseAt(pt) {
    const hit = hitTest(pt, null);
    if (!hit) return;
    if (editor.erasing?.deleted.has(hit.id)) return;
    if (editor.erasing) editor.erasing.deleted.add(hit.id);
    commitDelete(hit.id, hit);
  }

  function onPointerDown(ev) {
    if (ev.pointerType === 'mouse' && ev.button !== 0) return;
    const isPen = ev.pointerType === 'pen';
    if (isPen) {
      if (editor.active && editor.active.pointerId !== ev.pointerId && editor.active.pointerType === 'touch') {
        abortActivePointer();
      }
      editor.lastPenAt = performance.now();
    } else if (ev.pointerType === 'touch') {
      if (editor.penDown || editor.active?.pointerType === 'pen') return;
      if (performance.now() - editor.lastPenAt < 300) return;
    }
    if (editor.active && editor.active.pointerId !== ev.pointerId) return;

    const rect = drawingCanvas.getBoundingClientRect();
    const pt = pointFromEvent(ev, rect);

    if (editor.tool === 'text') {
      ev.preventDefault();
      const hit = hitTest(pt, 'text');
      openTextEditor(hit || null, pt);
      return;
    }

    ev.preventDefault();
    if (isPen) editor.penDown = true;
    try { drawingCanvas.setPointerCapture(ev.pointerId); } catch { /* ignore */ }

    if (editor.tool === 'eraser') {
      editor.active = { mode: 'erasing', pointerId: ev.pointerId, pointerType: ev.pointerType };
      editor.erasing = { deleted: new Set() };
      eraseAt(pt);
      updateUI();
      return;
    }

    const color = [...hexToRgb(editor.color), editor.tool === 'marker' ? 0.35 : 1];
    const stroke = {
      id: newUuid(),
      type: 'stroke',
      tool: editor.tool === 'marker' ? 'marker' : 'pen',
      color,
      width: Math.max(0.1, Number(editor.width) || 2),
      points: [pt],
      predicted: [],
    };
    editor.active = {
      mode: 'stroke',
      pointerId: ev.pointerId,
      pointerType: ev.pointerType,
      stroke,
    };
    setStatus('描画中…');
    updateUI();
    scheduleDrawingRender();
  }

  function onPointerMove(ev) {
    if (ev.pointerType === 'pen') editor.lastPenAt = performance.now();
    const active = editor.active;
    if (!active || active.pointerId !== ev.pointerId) return;
    ev.preventDefault();
    const rect = drawingCanvas.getBoundingClientRect();

    if (active.mode === 'erasing') {
      const pt = pointFromEvent(ev, rect);
      const coalesced = typeof ev.getCoalescedEvents === 'function' ? ev.getCoalescedEvents() : [];
      if (coalesced?.length) {
        for (const ce of coalesced) eraseAt(pointFromEvent(ce, rect));
      }
      eraseAt(pt);
      return;
    }

    const stroke = active.stroke;
    const coalesced = typeof ev.getCoalescedEvents === 'function' ? ev.getCoalescedEvents() : [];
    if (coalesced && coalesced.length) {
      for (const ce of coalesced) appendStrokePoint(stroke, pointFromEvent(ce, rect));
    }
    appendStrokePoint(stroke, pointFromEvent(ev, rect));
    const predicted = typeof ev.getPredictedEvents === 'function' ? ev.getPredictedEvents() : [];
    stroke.predicted = predicted?.length ? predicted.map((pe) => pointFromEvent(pe, rect)) : [];
    scheduleDrawingRender();
  }

  function finishStroke(ev) {
    const active = editor.active;
    if (!active || active.mode !== 'stroke') return;
    const stroke = active.stroke;
    if (ev) {
      const rect = drawingCanvas.getBoundingClientRect();
      appendStrokePoint(stroke, pointFromEvent(ev, rect));
    }
    const simplified = simplifyStrokePoints(stroke.points);
    const element = elementForStorage({
      id: stroke.id,
      type: 'stroke',
      tool: stroke.tool,
      color: stroke.color,
      width: stroke.width,
      points: serializeStrokePoints(simplified),
    });
    abortActivePointer();
    commitUpsert(element, null, { drawOnly: true });
  }

  function onPointerUp(ev) {
    const active = editor.active;
    if (!active || active.pointerId !== ev.pointerId) return;
    ev.preventDefault();
    if (active.mode === 'erasing') {
      abortActivePointer();
      return;
    }
    finishStroke(ev);
  }

  function onPointerCancel(ev) {
    const active = editor.active;
    if (!active || active.pointerId !== ev.pointerId) return;
    abortActivePointer();
  }

  function setTool(tool) {
    if (!['pen', 'marker', 'text', 'eraser'].includes(tool)) return;
    if (editor.tool === 'text' && tool !== 'text') closeTextEditor();
    editor.tool = tool;
    updateUI();
  }

  // --- event bindings ---
  toolbar?.addEventListener('click', (ev) => {
    const toolBtn = ev.target.closest?.('[data-tool]');
    if (toolBtn) {
      setTool(toolBtn.dataset.tool);
      return;
    }
    if (ev.target.closest?.('#annot-undo')) undo();
    if (ev.target.closest?.('#annot-redo')) redo();
  }, { signal });

  colorInput?.addEventListener('input', () => {
    editor.color = colorInput.value;
  }, { signal });

  widthInput?.addEventListener('input', () => {
    const w = Number(widthInput.value);
    if (Number.isFinite(w) && w > 0) editor.width = w;
    updateUI();
  }, { signal });

  fontSizeInput?.addEventListener('input', () => {
    const s = Number(fontSizeInput.value);
    if (Number.isFinite(s) && s > 0) editor.fontSize = s;
  }, { signal });

  textSave?.addEventListener('click', saveTextEditor, { signal });
  textCancel?.addEventListener('click', closeTextEditor, { signal });
  textDelete?.addEventListener('click', deleteTextEditor, { signal });

  drawingCanvas.addEventListener('pointerdown', onPointerDown, { signal });
  drawingCanvas.addEventListener('pointermove', onPointerMove, { signal });
  drawingCanvas.addEventListener('pointerup', onPointerUp, { signal });
  drawingCanvas.addEventListener('pointercancel', onPointerCancel, { signal });
  drawingCanvas.addEventListener('lostpointercapture', (ev) => {
    if (editor.active?.pointerId === ev.pointerId) abortActivePointer();
  }, { signal });
  drawingCanvas.addEventListener('contextmenu', (ev) => ev.preventDefault(), { signal });

  img?.addEventListener('load', setupCanvas, { signal });
  window.addEventListener('resize', () => {
    editor.lastSize = { w: 0, h: 0 };
    setupCanvas();
  }, { signal });
  window.addEventListener('focus', () => { syncNow(); }, { signal });
  window.addEventListener('online', () => { syncNow(); }, { signal });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') syncNow();
  }, { signal });
  window.addEventListener('keydown', (ev) => {
    if (!(ev.ctrlKey || ev.metaKey) || ev.altKey) return;
    const tag = document.activeElement?.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
    if (ev.key.toLowerCase() === 'z') {
      ev.preventDefault();
      if (ev.shiftKey) redo(); else undo();
    } else if (ev.key.toLowerCase() === 'y') {
      ev.preventDefault();
      redo();
    }
  }, { signal });

  // --- initialize ---
  editor.color = colorInput?.value || editor.color;
  if (widthValue) widthValue.textContent = String(editor.width);
  ensureDevice().catch((e) => {
    if (!editor.destroyed) {
      scheduleRetry(`端末登録に失敗しました（${e?.message || e}）`);
    }
  });

  updateUI();
  setStatus('準備完了');
  setupCanvas();
  if (img && img.complete && img.naturalWidth > 0) setupCanvas();
  editor.pollTimer = window.setInterval(() => {
    if (document.visibilityState === 'visible') syncChanges();
  }, POLL_INTERVAL_MS);

  return {
    destroy() {
      editor.destroyed = true;
      ac.abort();
      if (editor.raf) cancelAnimationFrame(editor.raf);
      if (editor.pollTimer) clearInterval(editor.pollTimer);
      clearRetryTimer();
      editor.resizeObserver?.disconnect();
      editor.active = null;
      editor.textEditing = null;
    },
    refresh: () => syncChanges(),
  };
}
