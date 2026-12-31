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
const ANNOT_SETTINGS_KEY = 'nekono-annotation-settings';
const TEXT_FONT_KEY = 'nekono-default-text-font';
const STYLUS_PRIORITY_KEY = 'nekono-stylus-priority';
const STYLUS_DETECTED_KEY = 'nekono-stylus-detected';
const TEXT_FONT_SANS = '"Noto Sans JP", -apple-system, BlinkMacSystemFont, "Hiragino Sans", "Yu Gothic", sans-serif';
const TEXT_FONT_SERIF = '"Noto Serif JP", "Hiragino Mincho ProN", "Yu Mincho", serif';
const TEXT_FONT_ROUNDED = '"M PLUS Rounded 1c", "Hiragino Maru Gothic ProN", "Yu Gothic", "Meiryo", sans-serif';
const MARKER_ALPHA = 0.5;
const PEN_ALPHA = 1;
const TOOL_DEFAULT_COLORS = {
  pen: ['#24221f', '#1f4e8c', '#b23a2b'],
  marker: ['#ffe45c', '#8ddb8d', '#79d7e3', '#ffb05c', '#e78bc4'],
};
const DEFAULT_TOOL_WIDTHS = {
  pen: [2, 4, 8],
  marker: [3.5, 9, 14],
};
const LEGACY_MARKER_WIDTHS = [12, 24, 36];
const WIDTH_SLOT_META = [
  { id: 'thin', label: '細', title: '細い線' },
  { id: 'medium', label: '中', title: '中くらいの線' },
  { id: 'thick', label: '太', title: '太い線' },
];
const WIDTH_RANGES = {
  pen: { min: 0.5, max: 32, step: 0.5 },
  marker: { min: 2, max: 80, step: 0.5 },
};
const LONG_PRESS_MS = 450;
const LONG_PRESS_MOVE_PX = 8;
const SWIPE_MIN_DISTANCE_PX = 60;
const SWIPE_HORIZONTAL_RATIO = 1.5;
const SWIPE_MAX_DURATION_MS = 900;
const TOOL_NAMES = ['pen', 'marker', 'text', 'image', 'eraser', 'hand'];
const IMAGE_MIME_TYPES = ['image/png', 'image/jpeg', 'image/webp'];
const PASTE_IMAGE_OFFSET_PT = 12;
const PENDING_OPS_PREFIX = 'nekono-pending-annotation-ops-v1:';
const PENDING_OPS_FALLBACK_PREFIX = 'nekono-pending-annotation-ops-fallback-v1:';
const FAILED_OPS_PREFIX = 'nekono-failed-annotation-ops-v1:';
const FAILED_OPS_FALLBACK_PREFIX = 'nekono-failed-annotation-ops-fallback-v1:';
const QUARANTINE_OVERFLOW_PREFIX = 'nekono-quarantine-overflow-v1:';
const QUARANTINE_OVERFLOW_FALLBACK_PREFIX = 'nekono-quarantine-overflow-fallback-v1:';
const PENDING_OPS_MAX_OPS = 500;
const PENDING_OPS_MAX_BYTES = 1024 * 1024;
const FAILED_OPS_MAX_OPS = 500;
const FAILED_OPS_MAX_BYTES = PENDING_OPS_MAX_BYTES + 4096;

const deviceState = { id: '', promise: null, registered: false };
const annotationBookLocks = new Map();
const syncSession = {
  api: null,
  userId: '',
  activeEditor: null,
  listenersInstalled: false,
  flushing: false,
  retryTimer: 0,
  retryDelay: RETRY_BASE_MS,
  storageIssue: null,
  quarantineOverflow: null,
};

function newUuid() {
  if (globalThis.crypto?.randomUUID) return globalThis.crypto.randomUUID();
  if (typeof globalThis.crypto?.getRandomValues !== 'function') {
    throw new Error('secure random source unavailable');
  }
  const bytes = new Uint8Array(16);
  globalThis.crypto.getRandomValues(bytes);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function getOrCreateDeviceId() {
  if (deviceState.id) return deviceState.id;
  let id = '';
  try { id = localStorage.getItem(DEVICE_KEY) || ''; } catch { id = ''; }
  if (!/^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$/.test(id)) {
    id = newUuid();
    try { localStorage.setItem(DEVICE_KEY, id); } catch { /* storage can be unavailable */ }
  }
  deviceState.id = id;
  return id;
}

function deviceName() {
  const ua = navigator.userAgent || '';
  if (/iPad/i.test(ua)) return 'iPad PWA';
  return 'Web PWA';
}

function resetDeviceRegistration() {
  deviceState.registered = false;
  deviceState.promise = null;
}

async function ensureDeviceRegistered(api, { force = false } = {}) {
  const id = getOrCreateDeviceId();
  if (deviceState.registered && !force) return id;
  if (!force && deviceState.promise) return deviceState.promise;
  const p = (async () => {
    try {
      await api('/api/v1/devices', {
        method: 'POST',
        body: { id: deviceState.id, name: deviceName() },
      });
      deviceState.registered = true;
      return deviceState.id;
    } catch (e) {
      deviceState.registered = false;
      if (e?.status === 400 && e?.code === 'invalid_device_id') {
        deviceState.id = newUuid();
        try { localStorage.setItem(DEVICE_KEY, deviceState.id); } catch { /* ignore */ }
      }
      throw e;
    } finally {
      if (deviceState.promise === p) deviceState.promise = null;
    }
  })();
  deviceState.promise = p;
  return p;
}

function isPermanentError(e) {
  const status = Number(e?.status) || 0;
  if (status < 400 || status >= 500) return false;
  return status !== 401 && status !== 403 && status !== 408 && status !== 429;
}

function withAnnotationBookLock(userId, bookId, fn) {
  const key = `${userId}\u0000${bookId}`;
  const previous = annotationBookLocks.get(key) || Promise.resolve();
  const run = previous.catch(() => {}).then(fn);
  let tracked;
  tracked = run.catch(() => {}).finally(() => {
    if (annotationBookLocks.get(key) === tracked) annotationBookLocks.delete(key);
  });
  annotationBookLocks.set(key, tracked);
  return run;
}

function pendingOpsKey(userId) {
  return PENDING_OPS_PREFIX + encodeURIComponent(String(userId || 'anonymous'));
}

function pendingFallbackKey(userId) {
  return PENDING_OPS_FALLBACK_PREFIX + encodeURIComponent(String(userId || 'anonymous'));
}

function failedOpsKey(userId) {
  return FAILED_OPS_PREFIX + encodeURIComponent(String(userId || 'anonymous'));
}

function failedFallbackKey(userId) {
  return FAILED_OPS_FALLBACK_PREFIX + encodeURIComponent(String(userId || 'anonymous'));
}

function quarantineOverflowKey(userId) {
  return QUARANTINE_OVERFLOW_PREFIX + encodeURIComponent(String(userId || 'anonymous'));
}

function quarantineOverflowFallbackKey(userId) {
  return QUARANTINE_OVERFLOW_FALLBACK_PREFIX + encodeURIComponent(String(userId || 'anonymous'));
}

function getStorage(kind) {
  try {
    if (kind === 'session') return typeof sessionStorage !== 'undefined' ? sessionStorage : null;
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

function emptyUserQueue() {
  return { v: 1, books: Object.create(null) };
}

function sanitizePendingRecord(raw) {
  if (!raw || typeof raw !== 'object') return null;
  const op = raw.op;
  if (!op || typeof op !== 'object') return null;
  if (typeof op.op_id !== 'string' || !op.op_id) return null;
  if (typeof op.elem_id !== 'string' || !op.elem_id) return null;
  if (op.kind !== 'upsert' && op.kind !== 'delete') return null;
  const pageNumber = Number(op.page_idx);
  if (!Number.isInteger(pageNumber) || pageNumber < 1) return null;
  const counter = Number(op.lww?.counter);
  if (!Number.isInteger(counter) || counter < 0) return null;
  const hash = op.lww?.hash;
  if (typeof hash !== 'string' || !hash || hash.length > 256) return null;
  if (typeof op.device_id !== 'string' || !op.device_id) return null;
  if (op.kind === 'upsert' && (!op.element || typeof op.element !== 'object' || Array.isArray(op.element))) return null;
  const cleanOp = {
    op_id: op.op_id,
    page_idx: pageNumber,
    elem_id: op.elem_id,
    kind: op.kind,
    lww: { counter, hash },
    device_id: op.device_id,
  };
  if (op.kind === 'upsert') cleanOp.element = op.element;
  const rec = { op: cleanOp, element: op.kind === 'upsert' ? op.element : null };
  if (raw.failure && typeof raw.failure === 'object') {
    const status = Number(raw.failure.status);
    rec.failure = {
      status: Number.isFinite(status) ? status : 0,
      code: typeof raw.failure.code === 'string' ? raw.failure.code : '',
      message: typeof raw.failure.message === 'string' ? raw.failure.message : '',
      failed_at: typeof raw.failure.failed_at === 'string' ? raw.failure.failed_at : new Date().toISOString(),
    };
  }
  return rec;
}

function sanitizeFailedRecord(raw) {
  const base = sanitizePendingRecord(raw);
  if (!base) return null;
  const status = Number(raw.status);
  const rec = {
    ...base,
    status: Number.isFinite(status) ? status : 0,
    code: typeof raw.code === 'string' ? raw.code : '',
    message: typeof raw.message === 'string' ? raw.message : '',
    failed_at: typeof raw.failed_at === 'string' ? raw.failed_at : new Date().toISOString(),
  };
  if (raw.oversized === true) rec.oversized = true;
  const originalBytes = Number(raw.original_bytes);
  if (Number.isFinite(originalBytes) && originalBytes > 0) rec.original_bytes = originalBytes;
  return rec;
}

function markUnsaved(rec) {
  try {
    Object.defineProperty(rec, 'unsaved', { value: true, writable: true, enumerable: false, configurable: true });
  } catch {
    rec.unsaved = true;
  }
  return rec;
}

function readQueue(storage, key, sanitize) {
  if (!storage) return emptyUserQueue();
  let raw = null;
  try { raw = storage.getItem(key); } catch { return emptyUserQueue(); }
  if (!raw) return emptyUserQueue();
  let parsed;
  try { parsed = JSON.parse(raw); } catch {
    try { storage.removeItem(key); } catch { /* ignore */ }
    return emptyUserQueue();
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed) ||
      !parsed.books || typeof parsed.books !== 'object' || Array.isArray(parsed.books)) {
    try { storage.removeItem(key); } catch { /* ignore */ }
    return emptyUserQueue();
  }
  const data = emptyUserQueue();
  const seen = new Set();
  let changed = false;
  for (const [bookId, list] of Object.entries(parsed.books)) {
    if (typeof bookId !== 'string' || !bookId || !Array.isArray(list)) {
      changed = true;
      continue;
    }
    const cleanList = [];
    for (const entry of list) {
      const rec = sanitize(entry);
      if (!rec || seen.has(rec.op.op_id)) {
        changed = true;
        continue;
      }
      seen.add(rec.op.op_id);
      cleanList.push(rec);
    }
    if (cleanList.length) data.books[bookId] = cleanList;
    else if (list.length) changed = true;
  }
  if (changed) {
    try {
      if (Object.keys(data.books).length) storage.setItem(key, JSON.stringify(data));
      else storage.removeItem(key);
    } catch { /* ignore */ }
  }
  return data;
}

function copyQueueData(data) {
  const copy = emptyUserQueue();
  for (const [bookId, list] of Object.entries(data.books)) {
    copy.books[bookId] = list.map((rec) => JSON.parse(JSON.stringify(rec)));
  }
  return copy;
}

function totalPendingOps(data) {
  let total = 0;
  for (const list of Object.values(data.books)) total += list.length;
  return total;
}

function allQueueRecords(data) {
  const out = [];
  for (const list of Object.values(data.books)) {
    for (const rec of list) out.push(rec);
  }
  return out;
}

function writeQueue(storage, key, data) {
  if (!storage) return false;
  try {
    if (!totalPendingOps(data)) {
      try { storage.removeItem(key); } catch { /* ignore */ }
      return true;
    }
    storage.setItem(key, JSON.stringify(data));
    return true;
  } catch {
    return false;
  }
}

function readPendingQueues(userId) {
  const main = readQueue(getStorage('local'), pendingOpsKey(userId), sanitizePendingRecord);
  const fallback = readQueue(getStorage('session'), pendingFallbackKey(userId), sanitizePendingRecord);
  return { main, fallback };
}

function combinedPendingForBook(main, fallback, bookId) {
  const mainList = Array.isArray(main.books[bookId]) ? main.books[bookId] : [];
  const fallbackList = Array.isArray(fallback.books[bookId]) ? fallback.books[bookId] : [];
  const seen = new Set(mainList.map((rec) => rec.op.op_id));
  const out = mainList.slice();
  for (const rec of fallbackList) {
    if (seen.has(rec.op.op_id)) continue;
    seen.add(rec.op.op_id);
    out.push(markUnsaved(rec));
  }
  return out;
}

function loadBookPendingOps(userId, bookId) {
  const { main, fallback } = readPendingQueues(userId);
  return combinedPendingForBook(main, fallback, bookId);
}

function listPendingBookIds(userId) {
  const { main, fallback } = readPendingQueues(userId);
  return Array.from(new Set([...Object.keys(main.books), ...Object.keys(fallback.books)]));
}

function listPendingFailureOps(userId) {
  const { main, fallback } = readPendingQueues(userId);
  const seen = new Set();
  const out = [];
  for (const [bookId, list] of [...Object.entries(main.books), ...Object.entries(fallback.books)]) {
    for (const rec of list) {
      if (!rec.failure || seen.has(rec.op.op_id)) continue;
      seen.add(rec.op.op_id);
      out.push({ bookId, rec });
    }
  }
  return out;
}

function updatePendingOpFailure(userId, bookId, opId, info = {}) {
  const statusValue = Number(info.status);
  const failure = {
    status: Number.isFinite(statusValue) ? statusValue : 0,
    code: String(info.code || ''),
    message: String(info.message || ''),
    failed_at: new Date().toISOString(),
  };
  const { main, fallback } = readPendingQueues(userId);
  let changedMain = false;
  let changedFallback = false;
  for (const [data, isMain] of [[main, true], [fallback, false]]) {
    const list = Array.isArray(data.books[bookId]) ? data.books[bookId] : [];
    for (const rec of list) {
      if (rec.op.op_id !== opId) continue;
      rec.failure = { ...failure };
      if (isMain) changedMain = true;
      else changedFallback = true;
    }
  }
  if (changedMain) writeQueue(getStorage('local'), pendingOpsKey(userId), main);
  if (changedFallback) writeQueue(getStorage('session'), pendingFallbackKey(userId), fallback);
  return failure;
}

function appendPendingOp(userId, bookId, record) {
  const sanitized = sanitizePendingRecord(record);
  if (!sanitized) {
    return { ok: false, reason: 'invalid', stored: 'none', records: loadBookPendingOps(userId, bookId) };
  }
  const { main, fallback } = readPendingQueues(userId);
  const ids = new Set();
  for (const rec of allQueueRecords(main)) ids.add(rec.op.op_id);
  for (const rec of allQueueRecords(fallback)) ids.add(rec.op.op_id);
  if (ids.has(sanitized.op.op_id)) {
    return { ok: true, stored: 'existing', records: loadBookPendingOps(userId, bookId) };
  }
  if (ids.size >= PENDING_OPS_MAX_OPS) {
    return { ok: false, reason: 'capacity', stored: 'none', records: loadBookPendingOps(userId, bookId) };
  }
  let estimatedSize = 0;
  try {
    estimatedSize = JSON.stringify(main).length + JSON.stringify(fallback).length + JSON.stringify(sanitized).length;
  } catch {
    estimatedSize = PENDING_OPS_MAX_BYTES + 1;
  }
  if (estimatedSize > PENDING_OPS_MAX_BYTES) {
    return { ok: false, reason: 'capacity', stored: 'none', records: loadBookPendingOps(userId, bookId) };
  }
  const mainCandidate = copyQueueData(main);
  const mainList = Array.isArray(mainCandidate.books[bookId]) ? mainCandidate.books[bookId] : [];
  mainList.push(sanitized);
  mainCandidate.books[bookId] = mainList;
  if (writeQueue(getStorage('local'), pendingOpsKey(userId), mainCandidate)) {
    return { ok: true, stored: 'main', records: loadBookPendingOps(userId, bookId) };
  }
  const fallbackCandidate = copyQueueData(fallback);
  const fallbackList = Array.isArray(fallbackCandidate.books[bookId]) ? fallbackCandidate.books[bookId] : [];
  fallbackList.push(sanitized);
  fallbackCandidate.books[bookId] = fallbackList;
  if (writeQueue(getStorage('session'), pendingFallbackKey(userId), fallbackCandidate)) {
    return { ok: false, reason: 'quota', stored: 'fallback', records: loadBookPendingOps(userId, bookId) };
  }
  return { ok: false, reason: 'quota', stored: 'memory', records: loadBookPendingOps(userId, bookId) };
}

function removeIdsFromQueue(data, bookId, ids) {
  const list = Array.isArray(data.books[bookId]) ? data.books[bookId] : [];
  const next = list.filter((rec) => !ids.has(rec.op.op_id));
  if (next.length === list.length) return false;
  if (next.length) data.books[bookId] = next;
  else delete data.books[bookId];
  return true;
}

function removePendingOps(userId, bookId, opIds) {
  const ids = new Set(Array.from(opIds || []).filter(Boolean));
  if (!ids.size) return loadBookPendingOps(userId, bookId);
  const { main, fallback } = readPendingQueues(userId);
  const mainChanged = removeIdsFromQueue(main, bookId, ids);
  const fallbackChanged = removeIdsFromQueue(fallback, bookId, ids);
  if (mainChanged) writeQueue(getStorage('local'), pendingOpsKey(userId), main);
  if (fallbackChanged) writeQueue(getStorage('session'), pendingFallbackKey(userId), fallback);
  return loadBookPendingOps(userId, bookId);
}

function updatePendingOpDevice(userId, bookId, opId, deviceId) {
  if (!opId || !deviceId) return;
  const { main, fallback } = readPendingQueues(userId);
  for (const data of [main, fallback]) {
    const list = Array.isArray(data.books[bookId]) ? data.books[bookId] : [];
    for (const rec of list) {
      if (rec.op.op_id === opId) rec.op.device_id = deviceId;
    }
  }
  writeQueue(getStorage('local'), pendingOpsKey(userId), main);
  writeQueue(getStorage('session'), pendingFallbackKey(userId), fallback);
}

function readFailedQueues(userId) {
  const main = readQueue(getStorage('local'), failedOpsKey(userId), sanitizeFailedRecord);
  const fallback = readQueue(getStorage('session'), failedFallbackKey(userId), sanitizeFailedRecord);
  return { main, fallback };
}

function combinedFailedForBook(main, fallback, bookId) {
  const seen = new Set();
  const out = [];
  for (const list of [main.books[bookId], fallback.books[bookId]]) {
    if (!Array.isArray(list)) continue;
    for (const rec of list) {
      if (seen.has(rec.op.op_id)) continue;
      seen.add(rec.op.op_id);
      out.push(rec);
    }
  }
  return out;
}

function loadFailedBookOps(userId, bookId) {
  const { main, fallback } = readFailedQueues(userId);
  return combinedFailedForBook(main, fallback, bookId);
}

function listUserFailedOps(userId) {
  const { main, fallback } = readFailedQueues(userId);
  const seen = new Set();
  const out = [];
  for (const [bookId, list] of [...Object.entries(main.books), ...Object.entries(fallback.books)]) {
    for (const rec of list) {
      if (seen.has(rec.op.op_id)) continue;
      seen.add(rec.op.op_id);
      out.push({ bookId, rec });
    }
  }
  return out;
}

function buildFailedQueueData(entries) {
  const data = emptyUserQueue();
  for (const { bookId, rec } of entries) {
    if (!Array.isArray(data.books[bookId])) data.books[bookId] = [];
    data.books[bookId].push(rec);
  }
  return data;
}

function readStoredQuarantineOverflow(userId) {
  for (const [storage, key] of [
    [getStorage('local'), quarantineOverflowKey(userId)],
    [getStorage('session'), quarantineOverflowFallbackKey(userId)],
  ]) {
    if (!storage) continue;
    let raw = null;
    try { raw = storage.getItem(key); } catch { continue; }
    if (!raw) continue;
    try {
      const data = JSON.parse(raw);
      const count = Number(data?.count);
      if (Number.isFinite(count) && count > 0) return { userId, count: Math.floor(count) };
    } catch { /* ignore corrupt state */ }
  }
  return null;
}

function recordQuarantineOverflow(userId, evictedCount) {
  const added = Math.floor(Number(evictedCount) || 0);
  if (added <= 0) return;
  const storedExisting = readStoredQuarantineOverflow(userId);
  const memoryExisting = syncSession.quarantineOverflow && syncSession.quarantineOverflow.userId === userId
    ? Number(syncSession.quarantineOverflow.count) || 0
    : 0;
  const total = Math.max(storedExisting?.count || 0, memoryExisting) + added;
  const serialized = JSON.stringify({ v: 1, count: total });
  let saved = false;
  const local = getStorage('local');
  const session = getStorage('session');
  if (local) {
    try {
      local.setItem(quarantineOverflowKey(userId), serialized);
      saved = true;
    } catch { /* ignore */ }
  }
  if (saved) {
    if (session) {
      try { session.removeItem(quarantineOverflowFallbackKey(userId)); } catch { /* ignore */ }
    }
  } else {
    if (session) {
      try {
        session.setItem(quarantineOverflowFallbackKey(userId), serialized);
        saved = true;
        try { local?.removeItem(quarantineOverflowKey(userId)); } catch { /* ignore */ }
      } catch { /* ignore */ }
    }
  }
  if (saved) syncSession.quarantineOverflow = null;
  else syncSession.quarantineOverflow = { userId, count: total };
}

function clearStoredQuarantineOverflow(userId) {
  for (const [storage, key] of [
    [getStorage('local'), quarantineOverflowKey(userId)],
    [getStorage('session'), quarantineOverflowFallbackKey(userId)],
  ]) {
    if (!storage) continue;
    try { storage.removeItem(key); } catch { /* ignore */ }
  }
  if (syncSession.quarantineOverflow?.userId === userId) syncSession.quarantineOverflow = null;
}

function makeOversizedFailedPlaceholder(entry, originalBytes) {
  const rec = entry.rec;
  const op = { ...rec.op, lww: { ...rec.op.lww } };
  let element = null;
  if (op.kind === 'upsert') {
    element = { id: op.elem_id, type: 'stroke', tool: 'pen', color: [0, 0, 0, 1], width: 1, points: [] };
    op.element = element;
  }
  return {
    bookId: entry.bookId,
    rec: {
      op,
      element,
      status: Number(rec.status) || 0,
      code: String(rec.code || '').slice(0, 200),
      message: `${String(rec.message || '').slice(0, 500)}（サイズ上限のため注釈内容を省略）`,
      failed_at: rec.failed_at || new Date().toISOString(),
      oversized: true,
      original_bytes: Math.max(1, Math.round(originalBytes)),
    },
  };
}

function appendFailedOp(userId, bookId, record, info = {}) {
  const base = sanitizePendingRecord(record);
  if (!base) return { ok: false, reason: 'invalid', stored: 'none', evicted: 0 };
  const statusValue = Number(info.status);
  const failed = {
    ...base,
    status: Number.isFinite(statusValue) ? statusValue : 0,
    code: String(info.code || ''),
    message: String(info.message || ''),
    failed_at: new Date().toISOString(),
  };
  delete failed.failure;
  const { main, fallback } = readFailedQueues(userId);
  const entries = [];
  const seen = new Set();
  for (const [listBookId, list] of [...Object.entries(main.books), ...Object.entries(fallback.books)]) {
    for (const rec of list) {
      if (seen.has(rec.op.op_id)) continue;
      seen.add(rec.op.op_id);
      entries.push({ bookId: listBookId, rec });
    }
  }
  if (seen.has(failed.op.op_id)) {
    return { ok: true, reason: 'duplicate', stored: 'existing', evicted: 0 };
  }
  entries.push({ bookId, rec: failed });
  let evicted = 0;
  while (entries.length > FAILED_OPS_MAX_OPS) {
    entries.shift();
    evicted += 1;
  }
  while (entries.length > 0) {
    const candidate = buildFailedQueueData(entries);
    let serializedLength = 0;
    try { serializedLength = JSON.stringify(candidate).length; } catch { serializedLength = FAILED_OPS_MAX_BYTES + 1; }
    if (serializedLength <= FAILED_OPS_MAX_BYTES) break;
    if (entries.length === 1) {
      entries[0] = makeOversizedFailedPlaceholder(entries[0], serializedLength);
      break;
    }
    entries.shift();
    evicted += 1;
  }
  if (!entries.length) {
    return { ok: false, reason: 'capacity', stored: 'none', evicted };
  }
  const mainCandidate = buildFailedQueueData(entries);
  let stored = 'none';
  let ok = false;
  if (writeQueue(getStorage('local'), failedOpsKey(userId), mainCandidate)) {
    ok = true;
    stored = 'main';
    writeQueue(getStorage('session'), failedFallbackKey(userId), emptyUserQueue());
  } else {
    const fallbackCandidate = buildFailedQueueData(entries);
    if (writeQueue(getStorage('session'), failedFallbackKey(userId), fallbackCandidate)) {
      const local = getStorage('local');
      let cleared = false;
      if (local) {
        try {
          local.removeItem(failedOpsKey(userId));
          cleared = !local.getItem(failedOpsKey(userId));
        } catch { cleared = false; }
      } else {
        cleared = true;
      }
      if (cleared) {
        ok = true;
        stored = 'fallback';
      } else {
        writeQueue(getStorage('session'), failedFallbackKey(userId), emptyUserQueue());
      }
    }
  }
  if (ok && evicted > 0) recordQuarantineOverflow(userId, evicted);
  return { ok, reason: ok ? '' : 'quota', stored, evicted };
}

function clearUserFailedOps(userId) {
  for (const [storage, key] of [
    [getStorage('local'), failedOpsKey(userId)],
    [getStorage('session'), failedFallbackKey(userId)],
  ]) {
    if (!storage) continue;
    try { storage.removeItem(key); } catch { /* ignore */ }
  }
  clearStoredQuarantineOverflow(userId);
}

function clearUserPendingOps(userId) {
  for (const [storage, key] of [
    [getStorage('local'), pendingOpsKey(userId)],
    [getStorage('session'), pendingFallbackKey(userId)],
  ]) {
    if (!storage) continue;
    try { storage.removeItem(key); } catch { /* ignore */ }
  }
}

function purgeOtherUserQueues(userId) {
  const localKeeps = new Set([pendingOpsKey(userId), failedOpsKey(userId), quarantineOverflowKey(userId)]);
  const sessionKeeps = new Set([pendingFallbackKey(userId), failedFallbackKey(userId), quarantineOverflowFallbackKey(userId)]);
  const local = getStorage('local');
  if (local) {
    const keys = [];
    try {
      for (let i = 0; i < local.length; i++) {
        const key = local.key(i);
        if (key && (key.startsWith(PENDING_OPS_PREFIX) || key.startsWith(FAILED_OPS_PREFIX) || key.startsWith(QUARANTINE_OVERFLOW_PREFIX))) keys.push(key);
      }
    } catch { /* ignore */ }
    for (const key of keys) {
      if (localKeeps.has(key)) continue;
      try { local.removeItem(key); } catch { /* ignore */ }
    }
  }
  const session = getStorage('session');
  if (session) {
    const keys = [];
    try {
      for (let i = 0; i < session.length; i++) {
        const key = session.key(i);
        if (key && (key.startsWith(PENDING_OPS_FALLBACK_PREFIX) || key.startsWith(FAILED_OPS_FALLBACK_PREFIX) || key.startsWith(QUARANTINE_OVERFLOW_FALLBACK_PREFIX))) keys.push(key);
      }
    } catch { /* ignore */ }
    for (const key of keys) {
      if (sessionKeeps.has(key)) continue;
      try { session.removeItem(key); } catch { /* ignore */ }
    }
  }
}

function setStorageIssue(userId, bookId, message) {
  syncSession.storageIssue = { userId, bookId, message };
  refreshGlobalAnnotationStatus();
}

function clearStorageIssue(userId, bookId) {
  const issue = syncSession.storageIssue;
  if (!issue) return;
  if (issue.userId === userId && (!bookId || issue.bookId === bookId)) {
    syncSession.storageIssue = null;
    refreshGlobalAnnotationStatus();
  }
}

function refreshGlobalAnnotationStatus() {
  if (typeof document === 'undefined' || !document.body) return;
  const messages = [];
  const uid = syncSession.userId;
  let failedCount = 0;
  let hasOverflowNotice = false;
  if (uid) {
    const failed = listUserFailedOps(uid);
    failedCount = failed.length;
    if (failed.length) {
      const last = failed[failed.length - 1]?.rec;
      const detail = [last?.code, last?.message].filter(Boolean).join(': ');
      messages.push(`注釈の同期に失敗しました（失敗 ${failed.length} 件${detail ? `: ${detail}` : ''}）`);
    }
    const pendingFailed = listPendingFailureOps(uid);
    if (pendingFailed.length) {
      const last = pendingFailed[pendingFailed.length - 1]?.rec?.failure;
      const detail = [last?.code, last?.message].filter(Boolean).join(': ');
      messages.push(`失敗した注釈を再試行待ちです（${pendingFailed.length} 件${detail ? `: ${detail}` : ''}）`);
    }
    if (syncSession.storageIssue && syncSession.storageIssue.userId === uid) {
      messages.push(syncSession.storageIssue.message);
    }
    const storedOverflow = readStoredQuarantineOverflow(uid);
    const memoryOverflow = syncSession.quarantineOverflow && syncSession.quarantineOverflow.userId === uid
      ? syncSession.quarantineOverflow
      : null;
    const overflow = storedOverflow && memoryOverflow
      ? (memoryOverflow.count > storedOverflow.count ? memoryOverflow : storedOverflow)
      : (storedOverflow || memoryOverflow);
    if (overflow) {
      hasOverflowNotice = true;
      messages.push(`失敗キューの上限（${FAILED_OPS_MAX_OPS} 件 / 1MiB）を超えたため古い失敗注釈を ${overflow.count} 件破棄しました`);
    }
  }
  let el = document.getElementById('annot-global-status');
  if (!messages.length) {
    if (el) {
      el.textContent = '';
      el.style.display = 'none';
    }
    return;
  }
  if (!el) {
    el = document.createElement('div');
    el.id = 'annot-global-status';
    el.setAttribute('role', 'status');
    el.setAttribute('aria-live', 'polite');
    el.style.cssText = 'position:fixed;right:12px;bottom:12px;z-index:10000;max-width:min(360px,calc(100vw - 24px));padding:8px 12px;border-radius:8px;background:#8a2b1f;color:#fff;font:13px/1.4 sans-serif;box-shadow:0 2px 8px rgba(0,0,0,.2);';
    document.body.appendChild(el);
  }
  let textEl = el.querySelector('#annot-global-status-text');
  if (!textEl) {
    textEl = document.createElement('span');
    textEl.id = 'annot-global-status-text';
    el.appendChild(textEl);
  }
  let clearBtn = el.querySelector('#annot-global-clear');
  if (!clearBtn) {
    clearBtn = document.createElement('button');
    clearBtn.id = 'annot-global-clear';
    clearBtn.type = 'button';
    clearBtn.setAttribute('data-annot-clear-failed', '');
    clearBtn.textContent = '失敗を消去';
    clearBtn.style.cssText = 'margin-left:8px;padding:2px 8px;border:0;border-radius:4px;background:#fff;color:#8a2b1f;font:inherit;cursor:pointer;';
    clearBtn.addEventListener('click', () => {
      const currentUserId = syncSession.userId;
      if (!currentUserId) return;
      clearUserFailedOps(currentUserId);
      const ref = syncSession.activeEditor;
      if (ref?.reloadFailedFromStorage) ref.reloadFailedFromStorage();
      refreshGlobalAnnotationStatus();
    });
    el.appendChild(clearBtn);
  }
  textEl.textContent = messages.join(' / ');
  clearBtn.style.display = (failedCount > 0 || hasOverflowNotice) ? 'inline-block' : 'none';
  el.style.display = 'block';
}

function clearSyncRetry() {
  if (syncSession.retryTimer) {
    clearTimeout(syncSession.retryTimer);
    syncSession.retryTimer = 0;
  }
}

function scheduleSyncRetry() {
  if (syncSession.retryTimer) return;
  const delay = syncSession.retryDelay;
  syncSession.retryDelay = Math.min(syncSession.retryDelay * 2, RETRY_MAX_MS);
  syncSession.retryTimer = window.setTimeout(() => {
    syncSession.retryTimer = 0;
    void flushPendingAnnotationOps();
  }, delay);
}

function getActiveEditorRef(userId, bookId) {
  const ref = syncSession.activeEditor;
  if (!ref || ref.userId !== userId || ref.bookId !== bookId || ref.editor.destroyed) return null;
  return ref;
}

async function flushPersistedBook(userId, bookId) {
  return withAnnotationBookLock(userId, bookId, async () => {
    if (syncSession.userId !== userId || !syncSession.api) return 'stop';
    const api = syncSession.api;
    let records = loadBookPendingOps(userId, bookId);
    if (!records.length) return 'done';
    try {
      await ensureDeviceRegistered(api);
    } catch {
      return 'retry';
    }
    const deviceRetried = new Set();
    while (records.length) {
      if (syncSession.userId !== userId || syncSession.api !== api) return 'stop';
      let activeRef = getActiveEditorRef(userId, bookId);
      if (activeRef) {
        try { activeRef.syncFromStorage?.(); } catch { /* ignore editor sync errors */ }
        activeRef = getActiveEditorRef(userId, bookId);
      }
      const rec = records[0];
      if (activeRef && activeRef.knowsPendingOp?.(rec.op.op_id)) {
        activeRef.scheduleProcess?.();
        return 'active';
      }
      try {
        await api(`/api/v1/books/${encodeURIComponent(bookId)}/ops`, {
          method: 'POST',
          body: rec.op,
        });
        removePendingOps(userId, bookId, [rec.op.op_id]);
        records = loadBookPendingOps(userId, bookId);
      } catch (e) {
        if (syncSession.userId !== userId || syncSession.api !== api) return 'stop';
        if (e?.status === 400 && e?.code === 'unknown_device' && !deviceRetried.has(rec.op.op_id)) {
          deviceRetried.add(rec.op.op_id);
          resetDeviceRegistration();
          try {
            const nextDeviceId = await ensureDeviceRegistered(api, { force: true });
            updatePendingOpDevice(userId, bookId, rec.op.op_id, nextDeviceId);
            records = loadBookPendingOps(userId, bookId);
            continue;
          } catch {
            return 'retry';
          }
        }
        if (isPermanentError(e)) {
          const failureInfo = {
            status: Number(e?.status) || 0,
            code: e?.code || '',
            message: e?.message || String(e),
          };
          const stored = appendFailedOp(userId, bookId, rec, failureInfo);
          if (!stored.ok) {
            const message = `失敗した注釈を保存できませんでした（${failureInfo.code || failureInfo.status || 'error'}）`;
            updatePendingOpFailure(userId, bookId, rec.op.op_id, failureInfo);
            setStorageIssue(userId, bookId, message);
            refreshGlobalAnnotationStatus();
            return 'retry';
          }
          removePendingOps(userId, bookId, [rec.op.op_id]);
          refreshGlobalAnnotationStatus();
          records = loadBookPendingOps(userId, bookId);
          continue;
        }
        return 'retry';
      }
    }
    return 'done';
  });
}

async function runPendingFlush() {
  if (syncSession.flushing || !syncSession.api || !syncSession.userId) return;
  syncSession.flushing = true;
  const userId = syncSession.userId;
  let retry = false;
  try {
    for (const bookId of listPendingBookIds(userId)) {
      if (syncSession.userId !== userId || !syncSession.api) break;
      let outcome = 'retry';
      try {
        outcome = await flushPersistedBook(userId, bookId);
      } catch {
        outcome = 'retry';
      }
      if (outcome === 'retry') {
        retry = true;
        break;
      }
    }
  } finally {
    syncSession.flushing = false;
  }
  refreshGlobalAnnotationStatus();
  if (retry) {
    scheduleSyncRetry();
  } else {
    clearSyncRetry();
    syncSession.retryDelay = RETRY_BASE_MS;
  }
}

export function flushPendingAnnotationOps() {
  return runPendingFlush();
}

export function configureAnnotationSync({ api, userId }) {
  if (typeof api !== 'function') return;
  const normalizedUserId = String(userId || 'anonymous');
  if (syncSession.api === api && syncSession.userId === normalizedUserId) return;
  syncSession.api = api;
  syncSession.userId = normalizedUserId;
  syncSession.activeEditor = null;
  syncSession.storageIssue = null;
  syncSession.quarantineOverflow = null;
  clearSyncRetry();
  syncSession.retryDelay = RETRY_BASE_MS;
  resetDeviceRegistration();
  purgeOtherUserQueues(normalizedUserId);
  installSyncListeners();
  refreshGlobalAnnotationStatus();
}

export function suspendAnnotationSync() {
  syncSession.api = null;
  syncSession.userId = '';
  syncSession.activeEditor = null;
  syncSession.storageIssue = null;
  syncSession.quarantineOverflow = null;
  clearSyncRetry();
  syncSession.retryDelay = RETRY_BASE_MS;
  refreshGlobalAnnotationStatus();
}

export function clearPendingAnnotationOps(userId) {
  const normalizedUserId = String(userId || syncSession.userId || 'anonymous');
  clearUserPendingOps(normalizedUserId);
  if (syncSession.userId === normalizedUserId) {
    syncSession.activeEditor = null;
    clearSyncRetry();
    syncSession.retryDelay = RETRY_BASE_MS;
    refreshGlobalAnnotationStatus();
  }
}

function installSyncListeners() {
  if (syncSession.listenersInstalled || typeof window === 'undefined') return;
  syncSession.listenersInstalled = true;
  window.addEventListener('online', () => {
    clearSyncRetry();
    syncSession.retryDelay = RETRY_BASE_MS;
    void flushPendingAnnotationOps();
  });
  window.addEventListener('focus', () => { void flushPendingAnnotationOps(); });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') void flushPendingAnnotationOps();
  });
  window.addEventListener('storage', (ev) => {
    const key = ev.key || '';
    if (ev.key !== null &&
        !key.startsWith(PENDING_OPS_PREFIX) &&
        !key.startsWith(PENDING_OPS_FALLBACK_PREFIX) &&
        !key.startsWith(FAILED_OPS_PREFIX) &&
        !key.startsWith(FAILED_OPS_FALLBACK_PREFIX) &&
        !key.startsWith(QUARANTINE_OVERFLOW_PREFIX) &&
        !key.startsWith(QUARANTINE_OVERFLOW_FALLBACK_PREFIX)) return;
    if (syncSession.userId &&
        (ev.key === null ||
         key.startsWith(FAILED_OPS_PREFIX) ||
         key.startsWith(FAILED_OPS_FALLBACK_PREFIX) ||
         key.startsWith(QUARANTINE_OVERFLOW_PREFIX) ||
         key.startsWith(QUARANTINE_OVERFLOW_FALLBACK_PREFIX))) {
      const storedOverflow = readStoredQuarantineOverflow(syncSession.userId);
      const memoryOverflow = syncSession.quarantineOverflow && syncSession.quarantineOverflow.userId === syncSession.userId
        ? syncSession.quarantineOverflow
        : null;
      if (memoryOverflow) {
        const failedLeft = listUserFailedOps(syncSession.userId).length;
        if (ev.key === null ||
            key.startsWith(QUARANTINE_OVERFLOW_PREFIX) ||
            key.startsWith(QUARANTINE_OVERFLOW_FALLBACK_PREFIX) ||
            failedLeft === 0) {
          if (!storedOverflow || failedLeft === 0) syncSession.quarantineOverflow = null;
        }
      }
    }
    refreshGlobalAnnotationStatus();
    if (ev.key === null || key.startsWith(PENDING_OPS_PREFIX) || key.startsWith(PENDING_OPS_FALLBACK_PREFIX)) {
      void flushPendingAnnotationOps();
    }
  });
  window.setInterval(() => {
    if (!syncSession.api || !syncSession.userId || document.visibilityState === 'hidden') return;
    if (!listPendingBookIds(syncSession.userId).length) return;
    void flushPendingAnnotationOps();
  }, POLL_INTERVAL_MS);
}

function isHexColor(value) {
  return /^#[0-9a-f]{6}$/i.test(String(value || ''));
}

function formatWidth(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '';
  return Number.isInteger(n) ? String(n) : String(Math.round(n * 10) / 10);
}

function loadAnnotationSettings() {
  const defaults = {
    colors: {
      pen: [...TOOL_DEFAULT_COLORS.pen],
      marker: [...TOOL_DEFAULT_COLORS.marker],
    },
    widths: {
      pen: [...DEFAULT_TOOL_WIDTHS.pen],
      marker: [...DEFAULT_TOOL_WIDTHS.marker],
    },
    colorSlots: { pen: 0, marker: 0 },
    widthSlots: { pen: 1, marker: 1 },
  };
  try {
    const raw = localStorage.getItem(ANNOT_SETTINGS_KEY);
    if (!raw) return defaults;
    const data = JSON.parse(raw);
    const colors = { pen: [...defaults.colors.pen], marker: [...defaults.colors.marker] };
    const widths = { pen: [...defaults.widths.pen], marker: [...defaults.widths.marker] };
    const colorSlots = { ...defaults.colorSlots };
    const widthSlots = { ...defaults.widthSlots };
    let migrated = false;
    for (const tool of ['pen', 'marker']) {
      if (Array.isArray(data?.colors?.[tool])) {
        for (let i = 0; i < colors[tool].length; i++) {
          if (isHexColor(data.colors[tool][i])) colors[tool][i] = String(data.colors[tool][i]).toLowerCase();
        }
      }
      if (Array.isArray(data?.widths?.[tool])) {
        const savedWidths = data.widths[tool];
        const isLegacyMarker = tool === 'marker' && savedWidths.length === 3 &&
          LEGACY_MARKER_WIDTHS.every((value, i) => Number(savedWidths[i]) === value);
        if (isLegacyMarker) {
          migrated = true;
        } else {
          for (let i = 0; i < 3; i++) {
            const w = Number(savedWidths[i]);
            if (Number.isFinite(w) && w > 0) widths[tool][i] = w;
          }
        }
      }
      const ci = Number(data?.colorSlots?.[tool]);
      if (Number.isInteger(ci) && ci >= 0 && ci < colors[tool].length) colorSlots[tool] = ci;
      const wi = Number(data?.widthSlots?.[tool]);
      if (Number.isInteger(wi) && wi >= 0 && wi < 3) widthSlots[tool] = wi;
    }
    if (migrated) saveAnnotationSettings({ colors, widths, colorSlots, widthSlots });
    return { colors, widths, colorSlots, widthSlots };
  } catch {
    return defaults;
  }
}

function saveAnnotationSettings(settings) {
  try { localStorage.setItem(ANNOT_SETTINGS_KEY, JSON.stringify(settings)); } catch { /* storage can be unavailable */ }
}

function normalizeTextFont(font) {
  return font === 'serif' || font === 'rounded' ? font : 'sans';
}

function textFontStack(font) {
  const normalized = normalizeTextFont(font);
  if (normalized === 'serif') return TEXT_FONT_SERIF;
  if (normalized === 'rounded') return TEXT_FONT_ROUNDED;
  return TEXT_FONT_SANS;
}

function loadDefaultTextFont() {
  try { return normalizeTextFont(localStorage.getItem(TEXT_FONT_KEY)); } catch { return 'sans'; }
}

function isStylusPriorityEnabled() {
  try { return localStorage.getItem(STYLUS_PRIORITY_KEY) !== '0'; } catch { return true; }
}

function wasStylusDetectedInSession() {
  try { return sessionStorage.getItem(STYLUS_DETECTED_KEY) === '1'; } catch { return false; }
}

function persistStylusDetected() {
  try { sessionStorage.setItem(STYLUS_DETECTED_KEY, '1'); } catch { /* storage can be unavailable */ }
}

export function isEditableTarget(target) {
  const el = target?.nodeType === 1 ? target : target?.parentElement;
  if (!el || typeof el.closest !== 'function') return false;
  if (el.isContentEditable) return true;
  if (el.closest('input, textarea, select')) return true;
  const host = el.closest('[contenteditable]');
  if (!host) return false;
  const value = host.getAttribute('contenteditable');
  return value === null || String(value).trim().toLowerCase() !== 'false';
}

export function initAnnotationEditor({
  api, bookId, pageIdx, pageData, elements, onDataChanged, initialTool, onToolChange, onSwipePage,
  pageNumberFromIndex, pageIndexFromNumber, userId,
}) {
  const $ = (id) => document.getElementById(id);
  const notifyDataChanged = () => {
    try { onDataChanged?.(); } catch { /* ignore callback errors */ }
  };
  const committedCanvas = $('annot-committed');
  const drawingCanvas = $('annot-drawing');
  const wrap = $('page-canvas-wrap');
  const img = $('page-image');
  const toolbar = $('annot-toolbar');
  const countEl = $('annot-count');
  const statusEl = $('annot-status');
  const syncDot = $('annot-sync-dot');
  const undoBtn = $('annot-undo');
  const redoBtn = $('annot-redo');
  const paletteEl = $('annot-palette');
  const paletteGroupEl = $('annot-palette-group');
  const widthPresetsEl = $('annot-width-presets');
  const slotPopover = $('annot-slot-popover');
  const fontFamilyInput = $('annot-font-family');
  const fontSizeInput = $('annot-font-size');
  const textToolbarColor = $('annot-text-toolbar-color');
  const fontAlignInput = $('annot-font-align');
  const textSizeControl = $('annot-text-size-control');
  const brushCursor = $('brush-cursor');
  const textSelectionBox = $('text-selection-box');
  const textEditBtn = $('text-edit-btn');
  const textDeleteBtn = $('text-delete-btn');
  const textInlineEditor = $('text-inline-editor');
  const imageInput = $('annot-image-input');

  if (!committedCanvas || !drawingCanvas || !wrap) {
    return { destroy() {} };
  }

  const ac = new AbortController();
  const signal = ac.signal;

  const committedCtx = committedCanvas.getContext('2d');
  const drawingCtx = drawingCanvas.getContext('2d');

  const pageWidth = Number(pageData?.width_pt) > 0 ? Number(pageData.width_pt) : 595;
  const pageHeight = Number(pageData?.height_pt) > 0 ? Number(pageData.height_pt) : 842;

  const savedAnnotationSettings = loadAnnotationSettings();
  const startTool = TOOL_NAMES.includes(initialTool) ? initialTool : 'hand';
  const queueUserId = String(userId || syncSession.userId || 'anonymous');
  const restoredPendingOps = loadBookPendingOps(queueUserId, bookId);
  const initialElements = new Map((elements || []).filter((el) => el && el.id).map((el) => [el.id, el]));
  for (const rec of restoredPendingOps) {
    const op = rec.op;
    if (pageIndexFromNumber(Number(op.page_idx)) !== pageIdx) continue;
    if (op.kind === 'upsert' && op.element) {
      initialElements.set(op.elem_id, JSON.parse(JSON.stringify(op.element)));
    } else if (op.kind === 'delete') {
      initialElements.delete(op.elem_id);
    }
  }
  const editor = {
    elements: initialElements,
    tool: startTool,
    color: savedAnnotationSettings.colors.pen[savedAnnotationSettings.colorSlots.pen],
    toolColors: {
      pen: [...savedAnnotationSettings.colors.pen],
      marker: [...savedAnnotationSettings.colors.marker],
    },
    toolColorSlots: { ...savedAnnotationSettings.colorSlots },
    toolWidths: {
      pen: [...savedAnnotationSettings.widths.pen],
      marker: [...savedAnnotationSettings.widths.marker],
    },
    toolWidthSlots: { ...savedAnnotationSettings.widthSlots },
    lastDrawTool: startTool === 'marker' ? 'marker' : 'pen',
    width: savedAnnotationSettings.widths.pen[savedAnnotationSettings.widthSlots.pen],
    fontSize: 16,
    textFont: loadDefaultTextFont(),
    textColor: '#24221f',
    textAlign: 'left',
    selectedTextId: null,
    selectedImageId: null,
    assetImages: new Map(),
    consumeNextTextPointer: false,
    pendingOps: restoredPendingOps,
    failedOps: loadFailedBookOps(queueUserId, bookId),
    storageWarning: '',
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
    penPointerId: null,
    lastPenAt: 0,
    textEditing: null,
    raf: 0,
    pollTimer: 0,
    resizeObserver: null,
    lastSize: { w: 0, h: 0 },
    pointer: { clientX: 0, clientY: 0, pointerType: 'mouse', inside: false },
    stylusDetected: wasStylusDetectedInSession(),
    counter: Date.now() * 1000,
    destroyed: false,
  };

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

  function syncStatusCounts() {
    if (!statusEl) return;
    let pending = 0;
    let unsaved = 0;
    for (const rec of editor.pendingOps) {
      if (rec.unsaved) unsaved += 1;
      else pending += 1;
    }
    statusEl.dataset.pending = String(pending);
    statusEl.dataset.unsaved = String(unsaved);
    statusEl.dataset.failed = String(editor.failedOps.length);
  }

  function setStatus(text) {
    if (!statusEl) return;
    statusEl.textContent = editor.storageWarning ? `${text}（${editor.storageWarning}）` : text;
    syncStatusCounts();
  }

  function activeColorTool() {
    if (editor.tool === 'marker') return 'marker';
    if (editor.tool === 'pen') return 'pen';
    return editor.lastDrawTool === 'marker' ? 'marker' : 'pen';
  }

  function drawOptionsVisible() {
    return editor.tool === 'pen' || editor.tool === 'marker';
  }

  function normalizeHex(value) {
    const hex = String(value || '').trim().toLowerCase();
    return /^#[0-9a-f]{6}$/.test(hex) ? hex : '';
  }

  function toolColor(tool, index = editor.toolColorSlots[tool]) {
    const colors = editor.toolColors[tool] || TOOL_DEFAULT_COLORS[tool] || TOOL_DEFAULT_COLORS.pen;
    return colors[clamp(Number(index) || 0, 0, colors.length - 1)] || colors[0];
  }

  function toolWidth(tool, index = editor.toolWidthSlots[tool]) {
    const widths = editor.toolWidths[tool] || DEFAULT_TOOL_WIDTHS[tool] || DEFAULT_TOOL_WIDTHS.pen;
    return Number(widths[clamp(Number(index) || 0, 0, widths.length - 1)]) || 4;
  }

  function persistSettings() {
    saveAnnotationSettings({
      colors: {
        pen: [...editor.toolColors.pen],
        marker: [...editor.toolColors.marker],
      },
      widths: {
        pen: [...editor.toolWidths.pen],
        marker: [...editor.toolWidths.marker],
      },
      colorSlots: { ...editor.toolColorSlots },
      widthSlots: { ...editor.toolWidthSlots },
    });
  }

  function clearDrawOptionsDOM() {
    if (paletteEl) {
      paletteEl.innerHTML = '';
      delete paletteEl.dataset.key;
    }
    if (widthPresetsEl) {
      widthPresetsEl.innerHTML = '';
      delete widthPresetsEl.dataset.key;
    }
  }

  function syncColorUI() {
    const tool = activeColorTool();
    const colors = editor.toolColors[tool] || TOOL_DEFAULT_COLORS[tool] || TOOL_DEFAULT_COLORS.pen;
    const selected = clamp(Number(editor.toolColorSlots[tool]) || 0, 0, colors.length - 1);
    const color = colors[selected] || TOOL_DEFAULT_COLORS[tool]?.[0] || TOOL_DEFAULT_COLORS.pen[0];
    editor.color = color;
    if (paletteEl) {
      const key = `${tool}:${colors.join(',')}:${selected}`;
      if (paletteEl.dataset.key !== key) {
        paletteEl.dataset.key = key;
        paletteEl.replaceChildren();
        colors.forEach((c, i) => {
          const btn = document.createElement('button');
          btn.type = 'button';
          btn.className = `annot-palette-btn${i === selected ? ' active' : ''}`;
          btn.dataset.colorSlot = String(i);
          btn.dataset.color = String(c);
          btn.style.background = String(c);
          btn.setAttribute('aria-label', `色スロット ${i + 1} ${String(c)}`);
          btn.title = `色 ${i + 1}（長押し/右クリックで変更）`;
          btn.setAttribute('aria-pressed', i === selected ? 'true' : 'false');
          paletteEl.append(btn);
        });
      }
    }
  }

  function syncWidthUI() {
    const tool = activeColorTool();
    const widths = editor.toolWidths[tool] || DEFAULT_TOOL_WIDTHS[tool] || DEFAULT_TOOL_WIDTHS.pen;
    const selected = clamp(Number(editor.toolWidthSlots[tool]) || 0, 0, widths.length - 1);
    editor.width = Number(widths[selected]) || editor.width;
    if (widthPresetsEl) {
      const key = `${tool}:${widths.join(',')}:${selected}`;
      if (widthPresetsEl.dataset.key !== key) {
        widthPresetsEl.dataset.key = key;
        const maxWidth = Math.max(...widths.map((w) => Number(w) || 1), 1);
        widthPresetsEl.replaceChildren();
        widths.forEach((w, i) => {
          const meta = WIDTH_SLOT_META[i] || WIDTH_SLOT_META[1];
          const value = Number(w) || 1;
          const strokeWidth = clamp(1.2 + (value / maxWidth) * 4.8, 1, 6);
          const btn = document.createElement('button');
          btn.type = 'button';
          btn.className = `annot-width-btn${i === selected ? ' active' : ''}`;
          btn.dataset.widthSlot = String(i);
          btn.dataset.widthValue = String(value);
          btn.setAttribute('aria-label', `${meta.title} ${formatWidth(value)} pt`);
          btn.title = `${meta.title} ${formatWidth(value)} pt（長押し/右クリックで調整）`;
          btn.setAttribute('aria-pressed', i === selected ? 'true' : 'false');
          const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
          svg.setAttribute('viewBox', '0 0 24 24');
          svg.setAttribute('aria-hidden', 'true');
          svg.setAttribute('focusable', 'false');
          const line = document.createElementNS('http://www.w3.org/2000/svg', 'line');
          line.setAttribute('class', `width-line width-${meta.id}`);
          line.setAttribute('x1', '4');
          line.setAttribute('y1', '12');
          line.setAttribute('x2', '20');
          line.setAttribute('y2', '12');
          line.style.strokeWidth = strokeWidth.toFixed(2);
          svg.append(line);
          btn.append(svg);
          widthPresetsEl.append(btn);
        });
      }
    }
  }

  function selectColorSlot(index) {
    const tool = activeColorTool();
    const colors = editor.toolColors[tool] || TOOL_DEFAULT_COLORS.pen;
    if (!Number.isInteger(index) || index < 0 || index >= colors.length) return;
    editor.toolColorSlots[tool] = index;
    editor.color = toolColor(tool, index);
    persistSettings();
    syncColorUI();
    renderBrushCursor();
  }

  function selectWidthSlot(index) {
    const tool = activeColorTool();
    const widths = editor.toolWidths[tool] || DEFAULT_TOOL_WIDTHS.pen;
    if (!Number.isInteger(index) || index < 0 || index >= widths.length) return;
    editor.toolWidthSlots[tool] = index;
    editor.width = toolWidth(tool, index);
    persistSettings();
    syncWidthUI();
    updateUI();
  }

  let slotEdit = null;

  function positionSlotPopover(popover, anchor) {
    const r = anchor.getBoundingClientRect();
    const pr = popover.getBoundingClientRect();
    const margin = 8;
    const left = clamp(r.left + r.width / 2 - pr.width / 2, margin, Math.max(margin, window.innerWidth - pr.width - margin));
    let top = r.bottom + 8;
    if (top + pr.height > window.innerHeight - margin) top = Math.max(margin, r.top - pr.height - 8);
    popover.style.left = `${Math.round(left)}px`;
    popover.style.top = `${Math.round(top)}px`;
  }

  function closeSlotPopover() {
    if (!slotPopover || slotPopover.classList.contains('hidden')) {
      slotEdit = null;
      return;
    }
    slotPopover.classList.add('hidden');
    slotPopover.innerHTML = '';
    delete slotPopover.dataset.slotKind;
    delete slotPopover.dataset.slotIndex;
    slotEdit = null;
    persistSettings();
  }

  function openWidthSlotEditor(anchor, index) {
    if (!slotPopover) return;
    closeSlotPopover();
    const tool = activeColorTool();
    const widths = editor.toolWidths[tool] || DEFAULT_TOOL_WIDTHS.pen;
    const value = Number(widths[index]) || toolWidth(tool, index);
    const range = WIDTH_RANGES[tool] || WIDTH_RANGES.pen;
    slotPopover.innerHTML = `
      <div class="slot-popover-head">太さ <span id="slot-width-value"></span> pt</div>
      <div class="slot-width-preview" aria-hidden="true"><span id="slot-width-preview-line"></span></div>
      <input type="range" id="slot-width-range" aria-label="スロットの太さ">
    `;
    slotPopover.dataset.slotKind = 'width';
    slotPopover.dataset.slotIndex = String(index);
    slotPopover.classList.remove('hidden');
    slotEdit = { kind: 'width', tool, index };
    const rangeInput = slotPopover.querySelector('#slot-width-range');
    const valueEl = slotPopover.querySelector('#slot-width-value');
    const previewLine = slotPopover.querySelector('#slot-width-preview-line');
    if (rangeInput) {
      rangeInput.min = String(range.min);
      rangeInput.max = String(range.max);
      rangeInput.step = String(range.step);
      rangeInput.value = String(value);
    }
    if (valueEl) valueEl.textContent = formatWidth(value);
    const updatePreview = (next) => {
      const px = 1 + (clamp(next, range.min, range.max) / range.max) * 7;
      if (previewLine) previewLine.style.height = `${px.toFixed(2)}px`;
      if (valueEl) valueEl.textContent = formatWidth(next);
    };
    updatePreview(value);
    rangeInput?.addEventListener('input', () => {
      const next = Number(rangeInput.value);
      if (!Number.isFinite(next) || next <= 0) return;
      editor.toolWidths[tool][index] = next;
      if (editor.toolWidthSlots[tool] === index) editor.width = next;
      updatePreview(next);
      syncWidthUI();
      renderBrushCursor();
    });
    positionSlotPopover(slotPopover, anchor);
    rangeInput?.focus({ preventScroll: true });
  }

  function openColorSlotEditor(anchor, index) {
    if (!slotPopover) return;
    closeSlotPopover();
    const tool = activeColorTool();
    const colors = editor.toolColors[tool] || TOOL_DEFAULT_COLORS.pen;
    const value = colors[index] || TOOL_DEFAULT_COLORS[tool]?.[0] || '#24221f';
    slotPopover.innerHTML = `
      <div class="slot-popover-head">色スロット <span id="slot-color-number"></span></div>
      <input type="color" id="slot-color-input" aria-label="スロットの色">
    `;
    slotPopover.dataset.slotKind = 'color';
    slotPopover.dataset.slotIndex = String(index);
    slotPopover.classList.remove('hidden');
    slotEdit = { kind: 'color', tool, index };
    const numberEl = slotPopover.querySelector('#slot-color-number');
    if (numberEl) numberEl.textContent = String(index + 1);
    const input = slotPopover.querySelector('#slot-color-input');
    if (input) input.value = value;
    input?.addEventListener('input', () => {
      const hex = normalizeHex(input.value);
      if (!hex) return;
      editor.toolColors[tool][index] = hex;
      if (editor.toolColorSlots[tool] === index) editor.color = hex;
      syncColorUI();
      renderBrushCursor();
    });
    positionSlotPopover(slotPopover, anchor);
    input?.focus({ preventScroll: true });
  }

  function openSlotEditorFromButton(btn) {
    if (btn.hasAttribute('data-width-slot')) {
      openWidthSlotEditor(btn, Number(btn.dataset.widthSlot));
    } else if (btn.hasAttribute('data-color-slot')) {
      openColorSlotEditor(btn, Number(btn.dataset.colorSlot));
    }
  }

  function brushToolActive() {
    return editor.tool === 'pen' || editor.tool === 'marker' || editor.tool === 'eraser';
  }

  function renderBrushCursor() {
    if (drawingCanvas) {
      if (editor.tool === 'text') drawingCanvas.style.cursor = 'text';
      else if (editor.tool === 'image') drawingCanvas.style.cursor = 'default';
      else if (editor.tool === 'hand') drawingCanvas.style.cursor = editor.active?.mode === 'pan' ? 'grabbing' : 'grab';
      else if (brushToolActive()) drawingCanvas.style.cursor = 'none';
      else drawingCanvas.style.cursor = 'cell';
    }
    if (!brushCursor || !wrap) return;
    if (!brushToolActive() || !editor.pointer.inside || editor.pointer.pointerType === 'touch') {
      brushCursor.classList.add('hidden');
      return;
    }
    const rect = wrap.getBoundingClientRect();
    if (rect.width < 1 || rect.height < 1) {
      brushCursor.classList.add('hidden');
      return;
    }
    const inside = editor.pointer.clientX >= rect.left && editor.pointer.clientX <= rect.right &&
      editor.pointer.clientY >= rect.top && editor.pointer.clientY <= rect.bottom;
    if (!inside) {
      brushCursor.classList.add('hidden');
      return;
    }
    const scale = rect.width / pageWidth;
    const diameter = Math.max(2, Math.max(0.1, Number(editor.width) || 2) * scale);
    const cursorColor = editor.tool === 'eraser' ? '#a33a2c'
      : editor.tool === 'marker' ? toolColor('marker') : toolColor('pen');
    brushCursor.classList.remove('hidden');
    brushCursor.classList.toggle('eraser', editor.tool === 'eraser');
    brushCursor.style.color = cursorColor;
    brushCursor.style.borderColor = cursorColor;
    brushCursor.style.left = `${editor.pointer.clientX - rect.left}px`;
    brushCursor.style.top = `${editor.pointer.clientY - rect.top}px`;
    brushCursor.style.width = `${diameter}px`;
    brushCursor.style.height = `${diameter}px`;
  }

  function detectStylus(ev) {
    if (ev?.pointerType !== 'pen' || editor.stylusDetected) return;
    editor.stylusDetected = true;
    persistStylusDetected();
    document.documentElement.dataset.stylusDetected = 'true';
  }

  function suppressTouchDrawing(ev) {
    return ev?.pointerType === 'touch' && editor.stylusDetected && isStylusPriorityEnabled();
  }

  function trackCursor(ev) {
    detectStylus(ev);
    editor.pointer.clientX = ev.clientX;
    editor.pointer.clientY = ev.clientY;
    editor.pointer.pointerType = ev.pointerType || 'mouse';
    editor.pointer.inside = editor.pointer.pointerType !== 'touch';
    renderBrushCursor();
  }

  function updateUI() {
    if (countEl) {
      countEl.textContent = `${editor.elements.size} 件`;
      countEl.dataset.count = String(editor.elements.size);
    }
    if (statusEl) {
      syncStatusCounts();
    }
    if (syncDot) {
      const pending = editor.pendingOps.some((rec) => !rec.unsaved);
      const failed = editor.failedOps.length > 0;
      syncDot.classList.toggle('hidden', !pending && !failed);
      syncDot.classList.toggle('pending', pending && !failed);
      syncDot.classList.toggle('failed', failed);
      syncDot.title = failed ? '同期に失敗した変更があります' : pending ? '未同期の変更があります' : '';
    }
    if (undoBtn) undoBtn.disabled = editor.undoStack.length === 0;
    if (redoBtn) redoBtn.disabled = editor.redoStack.length === 0;
    const showDrawOptions = drawOptionsVisible();
    if (paletteGroupEl) paletteGroupEl.classList.toggle('hidden', !showDrawOptions);
    if (widthPresetsEl) widthPresetsEl.classList.toggle('hidden', !showDrawOptions);
    if (textSizeControl) textSizeControl.classList.toggle('hidden', editor.tool !== 'text');
    if (toolbar) toolbar.dataset.activeTool = editor.tool;
    toolbar?.querySelectorAll('[data-tool]').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.tool === editor.tool);
      btn.setAttribute('aria-pressed', btn.dataset.tool === editor.tool ? 'true' : 'false');
    });
    wrap.classList.toggle('tool-text', editor.tool === 'text');
    wrap.classList.toggle('tool-image', editor.tool === 'image');
    wrap.classList.toggle('tool-eraser', editor.tool === 'eraser');
    wrap.classList.toggle('tool-hand', editor.tool === 'hand');
    updateTextSelectionOverlay();
    renderBrushCursor();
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

    ctx.save();
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';

    if (isMarker) {
      const alpha = clamp(Number(color[3] ?? MARKER_ALPHA), 0, 1);
      if (points.length === 1) {
        const p = points[0];
        ctx.beginPath();
        ctx.arc(p.x, p.y, Math.max(0.15, baseWidth / 2), 0, Math.PI * 2);
        ctx.fillStyle = rgba(color, alpha);
        ctx.fill();
        ctx.restore();
        return;
      }
      const path = new Path2D();
      path.moveTo(points[0].x, points[0].y);
      if (points.length === 2) {
        path.lineTo(points[1].x, points[1].y);
      } else {
        for (let i = 1; i < points.length - 1; i++) {
          const next = points[i + 1];
          path.quadraticCurveTo(points[i].x, points[i].y, (points[i].x + next.x) / 2, (points[i].y + next.y) / 2);
        }
        const last = points[points.length - 1];
        const ctrl = points[points.length - 2];
        path.quadraticCurveTo(ctrl.x, ctrl.y, last.x, last.y);
      }
      ctx.strokeStyle = rgba(color, alpha);
      ctx.lineWidth = baseWidth;
      ctx.stroke(path);
      ctx.restore();
      return;
    }

    const baseAlpha = clamp(Number(color[3] ?? PEN_ALPHA), 0, 1);
    const tiltAt = (p) => Math.min(1, Math.hypot((p.tiltX || 0) / 90, (p.tiltY || 0) / 90));
    const widthAt = (p) => {
      const pressure = clamp01(p.pressure);
      const factor = 0.4 + 0.6 * pressure;
      const tiltFactor = 1 + 0.25 * tiltAt(p);
      return Math.max(0.1, baseWidth * factor * tiltFactor);
    };

    if (points.length === 1) {
      const p = points[0];
      ctx.beginPath();
      ctx.arc(p.x, p.y, Math.max(0.15, widthAt(p) / 2), 0, Math.PI * 2);
      ctx.fillStyle = rgba(color, baseAlpha);
      ctx.fill();
      ctx.restore();
      return;
    }

    const drawCurve = (a, ctrl, b, p) => {
      ctx.beginPath();
      ctx.moveTo(a.x, a.y);
      ctx.quadraticCurveTo(ctrl.x, ctrl.y, b.x, b.y);
      ctx.strokeStyle = rgba(color, baseAlpha);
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
    ctx.font = `${size}px ${textFontStack(el.font)}`;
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

  function ensureAssetImage(attachment) {
    const key = String(attachment || '').toLowerCase();
    if (!/^[0-9a-f]{64}$/.test(key)) return null;
    let entry = editor.assetImages.get(key);
    if (entry) return entry;
    entry = { status: 'loading', element: null, image: null };
    editor.assetImages.set(key, entry);
    const image = new Image();
    image.decoding = 'async';
    image.onload = () => {
      if (editor.destroyed) return;
      entry.status = 'loaded';
      entry.image = image;
      redrawCommitted();
      updateTextSelectionOverlay();
    };
    image.onerror = () => {
      if (editor.destroyed) return;
      entry.status = 'error';
      entry.image = null;
      redrawCommitted();
    };
    entry.element = image;
    image.src = `/api/v1/books/${encodeURIComponent(bookId)}/assets/${encodeURIComponent(key)}`;
    return entry;
  }

  function drawImagePlaceholder(ctx, x, y, w, h) {
    ctx.save();
    ctx.strokeStyle = 'rgba(36,34,31,0.25)';
    ctx.lineWidth = 1;
    ctx.setLineDash([4, 3]);
    ctx.strokeRect(x, y, w, h);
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
      const entry = ensureAssetImage(el.attachment);
      if (entry?.status === 'loaded' && entry.image && entry.image.complete && entry.image.naturalWidth > 0) {
        ctx.save();
        ctx.drawImage(entry.image, x, y, w, h);
        ctx.restore();
      } else {
        drawImagePlaceholder(ctx, x, y, w, h);
      }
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
    updateTextSelectionOverlay();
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
      if (canvas.width !== pixelW || canvas.height !== pixelH) {
        canvas.width = pixelW;
        canvas.height = pixelH;
      }
      canvas.dataset.ready = '1';
    }
    redrawCommitted();
    renderDrawing();
    renderBrushCursor();
    updateTextSelectionOverlay();
    positionInlineEditor();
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
        font: normalizeTextFont(el.font),
        font_size: Math.max(0.1, Number(el.font_size) || 12),
        color: el.color.map((v) => clamp01(Number(v) || 0)),
        align: el.align === 'center' || el.align === 'right' ? el.align : 'left',
      };
    }
    if (el.type === 'image') {
      return {
        id: el.id,
        type: 'image',
        attachment: String(el.attachment || '').toLowerCase(),
        frame: el.frame.map((v) => Number(v) || 0),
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
      page_idx: pageNumberFromIndex(pageIdx),
      elem_id: elemId,
      kind,
      lww: { counter: nextCounter(), hash: '' },
      device_id: getOrCreateDeviceId(),
    };
    if (kind === 'upsert') op.element = element;
    const hashInput = `${kind}|${elemId}|${kind === 'upsert' ? stableStringify(element) : ''}`;
    op.lww.hash = contentHash(hashInput);
    const record = { op, element: kind === 'upsert' ? clone(element) : null };
    editor.pendingOps.push(record);
    const saved = appendPendingOp(queueUserId, bookId, record);
    if (!saved.ok) {
      markUnsaved(record);
      let message = '注釈を保存できませんでした';
      if (saved.reason === 'capacity') {
        message = `保存上限（${PENDING_OPS_MAX_OPS} 件）に達したため新しい注釈を保存できませんでした`;
      } else if (saved.reason === 'quota') {
        message = 'ストレージ容量不足のため注釈を保存できませんでした';
      }
      editor.storageWarning = message;
      setStorageIssue(queueUserId, bookId, message);
    }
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

  async function processQueue() {
    if (editor.sending || editor.destroyed) return;
    editor.sending = true;
    try {
      await withAnnotationBookLock(queueUserId, bookId, async () => {
        if (editor.destroyed) return;
        mergePendingFromStorage();
        if (editor.destroyed) return;
        try {
          await ensureDeviceRegistered(api);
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
              resetDeviceRegistration();
              try {
                const nextDeviceId = await ensureDeviceRegistered(api, { force: true });
                rec.op.device_id = nextDeviceId;
                updatePendingOpDevice(queueUserId, bookId, rec.op.op_id, nextDeviceId);
                continue;
              } catch (re) {
                scheduleRetry(`端末の再登録に失敗しました（${re?.message || re}）`);
                break;
              }
            }
            if (isPermanentError(e)) {
              const failureInfo = {
                status: Number(e?.status) || 0,
                code: e?.code || '',
                message: e?.message || String(e),
              };
              const stored = appendFailedOp(queueUserId, bookId, rec, failureInfo);
              if (!stored.ok) {
                const message = `失敗した注釈を保存できませんでした（${failureInfo.code || failureInfo.status || 'error'}）`;
                rec.failure = updatePendingOpFailure(queueUserId, bookId, rec.op.op_id, failureInfo);
                editor.storageWarning = message;
                setStorageIssue(queueUserId, bookId, message);
                refreshGlobalAnnotationStatus();
                scheduleRetry(message);
                updateUI();
                break;
              }
              removePendingOps(queueUserId, bookId, [rec.op.op_id]);
              editor.pendingOps.shift();
              if (editor.storageWarning && editor.storageWarning.includes('保存できませんでした')) {
                editor.storageWarning = '';
                clearStorageIssue(queueUserId, bookId);
              }
              const failedEntry = {
                ...rec,
                ...failureInfo,
                failed_at: new Date().toISOString(),
              };
              delete failedEntry.unsaved;
              delete failedEntry.failure;
              editor.failedOps.push(failedEntry);
              refreshGlobalAnnotationStatus();
              await refreshSnapshot({ force: true });
              reapplyPending();
              setFailedStatus();
              updateUI();
              continue;
            }
            scheduleRetry(`同期に失敗しました（${e?.message || e}）`);
            break;
          }

          removePendingOps(queueUserId, bookId, [rec.op.op_id]);
          editor.pendingOps.shift();
          if (!editor.pendingOps.some((r) => r.unsaved)) {
            if (editor.storageWarning && !editor.failedOps.length) {
              editor.storageWarning = '';
              clearStorageIssue(queueUserId, bookId);
            }
          }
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
      });
    } finally {
      editor.sending = false;
      updateUI();
    }
  }

  function reapplyPending() {
    for (const rec of editor.pendingOps) {
      const op = rec.op;
      if (pageIndexFromNumber(Number(op.page_idx)) !== pageIdx) continue;
      if (op.kind === 'upsert') {
        editor.elements.set(op.elem_id, clone(op.element));
      } else if (op.kind === 'delete') {
        editor.elements.delete(op.elem_id);
      }
    }
    redrawCommitted();
  }

  function mergePendingFromStorage() {
    if (editor.destroyed) return false;
    const persisted = loadBookPendingOps(queueUserId, bookId);
    const localById = new Map(editor.pendingOps.map((rec) => [rec.op.op_id, rec]));
    const merged = [];
    const seen = new Set();
    for (const prec of persisted) {
      const id = prec.op.op_id;
      if (seen.has(id)) continue;
      seen.add(id);
      const local = localById.get(id);
      if (local) {
        if (local.op.device_id !== prec.op.device_id) local.op.device_id = prec.op.device_id;
        if (prec.unsaved) {
          markUnsaved(local);
        } else if (local.unsaved) {
          try { delete local.unsaved; } catch { /* ignore */ }
        }
        merged.push(local);
      } else {
        merged.push(prec);
      }
    }
    for (const local of editor.pendingOps) {
      if (seen.has(local.op.op_id)) continue;
      if (local.unsaved) {
        seen.add(local.op.op_id);
        merged.push(local);
      }
    }
    const beforeKey = editor.pendingOps.map((rec) => `${rec.op.op_id}${rec.unsaved ? '*' : ''}`).join('|');
    const afterKey = merged.map((rec) => `${rec.op.op_id}${rec.unsaved ? '*' : ''}`).join('|');
    editor.pendingOps = merged;
    const hasUnsaved = merged.some((rec) => rec.unsaved);
    const hasFailure = merged.some((rec) => rec.failure);
    if (hasUnsaved && !editor.storageWarning) {
      editor.storageWarning = 'ストレージ容量不足のため注釈を保存できませんでした';
      setStorageIssue(queueUserId, bookId, editor.storageWarning);
    } else if (hasFailure && !editor.storageWarning) {
      editor.storageWarning = '失敗した注釈を再試行します';
    } else if (!hasUnsaved && !hasFailure && editor.storageWarning &&
               (editor.storageWarning.includes('容量不足') || editor.storageWarning.includes('再試行します'))) {
      editor.storageWarning = '';
      clearStorageIssue(queueUserId, bookId);
    }
    if (beforeKey !== afterKey) {
      notifyDataChanged();
      reapplyPending();
      updateUI();
      return true;
    }
    if (hasUnsaved) updateUI();
    return false;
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
          if (pageIndexFromNumber(op.page_idx) !== pageIdx) continue;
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
        notifyDataChanged();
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
      const data = await api(`/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumberFromIndex(pageIdx)}`);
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
        notifyDataChanged();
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
    notifyDataChanged();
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
    if (editor.selectedTextId === elemId) editor.selectedTextId = null;
    if (editor.selectedImageId === elemId) editor.selectedImageId = null;
    editor.elements.delete(elemId);
    notifyDataChanged();
    pushHistory({ elemId, before: clone(prior), after: null });
    redrawCommitted();
    updateUI();
    enqueueOp('delete', elemId);
  }

  async function uploadAnnotationImage(blob) {
    const blobType = String(blob?.type || '').toLowerCase();
    const contentType = IMAGE_MIME_TYPES.includes(blobType) ? blobType : 'application/octet-stream';
    return api(`/api/v1/books/${encodeURIComponent(bookId)}/assets`, {
      method: 'POST',
      headers: { 'Content-Type': contentType },
      body: blob,
    });
  }

  async function insertImageBlob(blob, offsetIndex) {
    let meta;
    try {
      meta = await uploadAnnotationImage(blob);
    } catch (e) {
      setStatus(`画像の追加に失敗しました: ${e?.message || e}`);
      return null;
    }
    const attachment = String(meta?.attachment || '').toLowerCase();
    const widthPx = Number(meta?.width_px);
    const heightPx = Number(meta?.height_px);
    if (!/^[0-9a-f]{64}$/.test(attachment) || !(widthPx > 0) || !(heightPx > 0)) {
      setStatus('画像の追加に失敗しました: 応答が不正です');
      return null;
    }
    const maxWidth = Math.max(1, pageWidth * 0.8);
    const maxHeight = Math.max(1, pageHeight * 0.8);
    const scale = Math.min(1, maxWidth / widthPx, maxHeight / heightPx);
    const width = Math.max(1, widthPx * scale);
    const height = Math.max(1, heightPx * scale);
    const offset = (offsetIndex % 12) * PASTE_IMAGE_OFFSET_PT;
    const x = clamp((pageWidth - width) / 2 + offset, 0, Math.max(0, pageWidth - width));
    const y = clamp((pageHeight - height) / 2 + offset, 0, Math.max(0, pageHeight - height));
    const id = newUuid();
    const element = elementForStorage({
      id,
      type: 'image',
      attachment,
      frame: [x, y, width, height],
    });
    commitUpsert(element, null);
    return element;
  }

  async function addImageBlobs(blobs) {
    const list = Array.from(blobs || []).filter(Boolean);
    if (!list.length) return;
    const existingImages = Array.from(editor.elements.values()).filter((el) => el?.type === 'image').length;
    let added = null;
    let count = 0;
    for (let i = 0; i < list.length; i++) {
      setStatus(`画像を追加中… (${i + 1}/${list.length})`);
      const element = await insertImageBlob(list[i], existingImages + i);
      if (element) {
        added = element;
        count += 1;
      }
    }
    if (added) {
      setTool('image');
      selectImage(added.id);
      showStatusWithFailures(count > 1 ? `画像を${count}件追加しました` : '画像を追加しました');
    }
  }

  function currentPasteTextStyle() {
    const source = editor.textEditing || selectedTextEl();
    const fontSize = Number(source?.font_size ?? editor.fontSize);
    return {
      font: normalizeTextFont(source?.font ?? editor.textFont),
      fontSize: Number.isFinite(fontSize) && fontSize > 0 ? fontSize : 16,
      color: Array.isArray(source?.color) ? [...source.color] : [...hexToRgb(editor.textColor), 1],
    };
  }

  function measurePastedTextLayout(text, font, fontSize, maxWidth) {
    const canvas = document.createElement('canvas');
    const ctx = canvas.getContext('2d');
    if (!ctx) {
      const lineCount = String(text).split('\n').length;
      return {
        width: Math.min(maxWidth, Math.max(1, fontSize * 8)),
        height: Math.max(fontSize * 1.25, lineCount * fontSize * 1.25),
      };
    }
    ctx.font = `${fontSize}px ${textFontStack(font)}`;
    const lines = wrapText(ctx, text, maxWidth);
    let maxLineWidth = 1;
    for (const line of lines) {
      maxLineWidth = Math.max(maxLineWidth, ctx.measureText(line).width);
    }
    return {
      width: Math.min(maxWidth, maxLineWidth + 2),
      height: Math.max(fontSize * 1.25, lines.length * fontSize * 1.25),
    };
  }

  function addPastedText(rawText) {
    const text = String(rawText ?? '');
    if (!text.trim()) return false;
    const style = currentPasteTextStyle();
    const maxWidth = Math.max(1, pageWidth * 0.8);
    const maxHeight = Math.max(1, pageHeight * 0.8);
    let fontSize = style.fontSize;
    let metrics = measurePastedTextLayout(text, style.font, fontSize, maxWidth);
    while (metrics.height > maxHeight && fontSize > 4) {
      fontSize = Math.max(4, fontSize * 0.9);
      metrics = measurePastedTextLayout(text, style.font, fontSize, maxWidth);
    }
    const width = Math.min(maxWidth, Math.max(1, metrics.width));
    const height = Math.min(maxHeight, Math.max(1, metrics.height));
    const x = clamp((pageWidth - width) / 2, 0, Math.max(0, pageWidth - width));
    const y = clamp((pageHeight - height) / 2, 0, Math.max(0, pageHeight - height));
    const id = newUuid();
    const element = elementForStorage({
      id,
      type: 'text',
      frame: [x, y, width, height],
      text,
      font: style.font,
      font_size: fontSize,
      color: style.color,
      align: 'left',
    });
    commitUpsert(element, null);
    showStatusWithFailures('テキストを貼り付けました');
    return true;
  }

  async function pasteFromClipboardButton() {
    const readTypes = ['image/png', 'image/jpeg', 'image/webp'];
    const images = [];
    let text = '';
    try {
      if (navigator.clipboard?.read) {
        const items = await navigator.clipboard.read();
        for (const item of items || []) {
          const types = Array.from(item?.types || []);
          const imageType = readTypes.find((t) => types.includes(t));
          if (!imageType) continue;
          const blob = await item.getType(imageType);
          if (blob) images.push(blob);
        }
        if (!images.length) {
          for (const item of items || []) {
            const types = Array.from(item?.types || []);
            if (!types.includes('text/plain')) continue;
            const blob = await item.getType('text/plain');
            if (blob) text = await blob.text();
            if (text) break;
          }
        }
      }
    } catch {
      // Fall back to readText below.
    }
    if (images.length) {
      await addImageBlobs(images);
      return;
    }
    if (!text && navigator.clipboard?.readText) {
      try { text = await navigator.clipboard.readText(); } catch { text = ''; }
    }
    if (text && text.trim()) {
      addPastedText(text);
      return;
    }
    setStatus('クリップボードから画像またはテキストを読み取れませんでした');
  }

  function handlePasteEvent(ev) {
    if (isEditableTarget(ev.target)) return;
    const clipboard = ev.clipboardData;
    if (!clipboard) return;
    const files = [];
    for (const file of Array.from(clipboard.files || [])) {
      if (IMAGE_MIME_TYPES.includes(String(file?.type || '').toLowerCase())) files.push(file);
    }
    if (!files.length) {
      for (const item of Array.from(clipboard.items || [])) {
        if (item?.kind !== 'file') continue;
        if (!IMAGE_MIME_TYPES.includes(String(item.type || '').toLowerCase())) continue;
        const file = item.getAsFile();
        if (file) files.push(file);
      }
    }
    if (files.length) {
      ev.preventDefault();
      void addImageBlobs(files);
      return;
    }
    const text = clipboard.getData?.('text/plain') || '';
    if (text && text.trim()) {
      ev.preventDefault();
      addPastedText(text);
    }
  }

  function applyHistoryTarget(target, elemId, drawOnly = false) {
    if (target) {
      const stored = elementForStorage(clone(target));
      editor.elements.set(elemId, stored);
      notifyDataChanged();
      if (drawOnly && committedCanvas.width && committedCanvas.height) {
        applyPageTransform(committedCtx);
        drawElement(committedCtx, stored);
      } else {
        redrawCommitted();
      }
      enqueueOp('upsert', elemId, stored);
    } else {
      editor.elements.delete(elemId);
      notifyDataChanged();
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

  function selectedTextEl() {
    if (!editor.selectedTextId) return null;
    const el = editor.elements.get(editor.selectedTextId);
    return el && el.type === 'text' ? el : null;
  }

  function selectedImageEl() {
    if (!editor.selectedImageId) return null;
    const el = editor.elements.get(editor.selectedImageId);
    return el && el.type === 'image' ? el : null;
  }

  function updateTextSelectionOverlay() {
    if (!textSelectionBox) return;
    const textEl = selectedTextEl();
    const imageEl = selectedImageEl();
    const el = textEl || imageEl;
    const visible = !!el && (
      (textEl && editor.tool === 'text' && !editor.textEditing) ||
      (imageEl && editor.tool === 'image')
    );
    if (!visible) {
      textSelectionBox.classList.add('hidden');
      textEditBtn?.classList.add('hidden');
      return;
    }
    const rect = wrap.getBoundingClientRect();
    if (rect.width < 1 || rect.height < 1) {
      textSelectionBox.classList.add('hidden');
      return;
    }
    const sx = rect.width / pageWidth;
    const sy = rect.height / pageHeight;
    const [x, y, w, h] = el.frame.map(Number);
    textSelectionBox.style.left = `${x * sx}px`;
    textSelectionBox.style.top = `${y * sy}px`;
    textSelectionBox.style.width = `${Math.max(1, w * sx)}px`;
    textSelectionBox.style.height = `${Math.max(1, h * sy)}px`;
    if (textEditBtn) textEditBtn.classList.toggle('hidden', !textEl);
    if (textDeleteBtn) {
      const label = textEl ? 'テキストを削除' : '画像を削除';
      textDeleteBtn.setAttribute('aria-label', label);
      textDeleteBtn.setAttribute('title', label);
    }
    textSelectionBox.classList.remove('hidden');
  }

  function syncTextToolbarControls() {
    const source = editor.textEditing || selectedTextEl();
    const font = normalizeTextFont(source?.font ?? editor.textFont);
    const size = Number(source?.font_size ?? editor.fontSize) || 16;
    const align = ['left', 'center', 'right'].includes(source?.align) ? source.align : (editor.textAlign || 'left');
    const color = Array.isArray(source?.color) ? source.color : [...hexToRgb(editor.textColor), 1];
    if (fontFamilyInput) fontFamilyInput.value = font;
    if (fontSizeInput) fontSizeInput.value = String(Math.round(size * 10) / 10);
    if (fontAlignInput) fontAlignInput.value = align;
    if (textToolbarColor) textToolbarColor.value = rgbToHex(color);
  }

  function positionInlineEditor() {
    if (!textInlineEditor || !editor.textEditing) return;
    const rect = wrap.getBoundingClientRect();
    if (rect.width < 1 || rect.height < 1) return;
    const sx = rect.width / pageWidth;
    const sy = rect.height / pageHeight;
    const editing = editor.textEditing;
    const [x, y, w, h] = editing.frame;
    const color = Array.isArray(editing.color) ? editing.color : [0, 0, 0, 1];
    textInlineEditor.style.left = `${x * sx}px`;
    textInlineEditor.style.top = `${y * sy}px`;
    textInlineEditor.style.width = `${Math.max(8, w * sx)}px`;
    textInlineEditor.style.height = `${Math.max(16, h * sy)}px`;
    textInlineEditor.style.fontFamily = textFontStack(editing.font);
    textInlineEditor.style.fontSize = `${Math.max(1, (Number(editing.font_size) || 12) * sy)}px`;
    textInlineEditor.style.lineHeight = '1.25';
    textInlineEditor.style.color = rgba(color, color[3] ?? 1);
    textInlineEditor.style.caretColor = rgba(color, color[3] ?? 1);
    textInlineEditor.style.textAlign = ['left', 'center', 'right'].includes(editing.align) ? editing.align : 'left';
  }

  function selectText(id) {
    const next = id && editor.elements.get(id)?.type === 'text' ? id : null;
    editor.selectedTextId = next;
    if (next) editor.selectedImageId = null;
    if (next) syncTextToolbarControls();
    updateTextSelectionOverlay();
  }

  function selectImage(id) {
    const next = id && editor.elements.get(id)?.type === 'image' ? id : null;
    editor.selectedImageId = next;
    if (next) editor.selectedTextId = null;
    updateTextSelectionOverlay();
  }

  function openInlineEditor(existing, point) {
    if (!textInlineEditor) return;
    if (editor.textEditing) finishInlineEditing();
    let id;
    let frame;
    let text;
    let font;
    let fontSize;
    let color;
    let align;
    if (existing) {
      id = existing.id;
      frame = existing.frame.map(Number);
      text = existing.text ?? '';
      font = normalizeTextFont(existing.font);
      fontSize = Number(existing.font_size) || editor.fontSize;
      color = Array.isArray(existing.color) ? [...existing.color] : [...hexToRgb(editor.textColor), 1];
      align = existing.align === 'center' || existing.align === 'right' ? existing.align : 'left';
    } else {
      id = newUuid();
      const size = Number(editor.fontSize) || 16;
      const x = clamp(point?.x ?? 0, 0, Math.max(0, pageWidth - 10));
      const y = clamp(point?.y ?? 0, 0, Math.max(0, pageHeight - 10));
      const w = Math.min(Math.max(140, size * 8), Math.max(20, pageWidth - x));
      const h = Math.min(Math.max(60, size * 2.5), Math.max(20, pageHeight - y));
      frame = [x, y, w, h];
      text = '';
      font = normalizeTextFont(editor.textFont);
      fontSize = size;
      color = [...hexToRgb(editor.textColor), 1];
      align = ['left', 'center', 'right'].includes(editor.textAlign) ? editor.textAlign : 'left';
    }
    editor.textEditing = {
      id,
      existing: existing ? clone(existing) : null,
      frame,
      font,
      font_size: fontSize,
      color,
      align,
    };
    editor.selectedTextId = existing ? existing.id : null;
    textInlineEditor.value = text;
    textInlineEditor.classList.remove('hidden');
    positionInlineEditor();
    updateTextSelectionOverlay();
    syncTextToolbarControls();
    textInlineEditor.focus({ preventScroll: true });
    try { textInlineEditor.setSelectionRange(text.length, text.length); } catch { /* ignore */ }
  }

  function finishInlineEditing({ cancel = false } = {}) {
    const editing = editor.textEditing;
    if (!editing) return;
    const rawText = textInlineEditor ? textInlineEditor.value : '';
    editor.textEditing = null;
    if (textInlineEditor) {
      textInlineEditor.classList.add('hidden');
      textInlineEditor.value = '';
    }
    if (cancel) {
      syncTextToolbarControls();
      updateTextSelectionOverlay();
      return;
    }
    if (!rawText.trim()) {
      editor.selectedTextId = null;
      if (editing.existing) commitDelete(editing.id, editing.existing);
      syncTextToolbarControls();
      updateTextSelectionOverlay();
      return;
    }
    const element = elementForStorage({
      id: editing.id,
      type: 'text',
      frame: editing.frame,
      text: rawText,
      font: normalizeTextFont(editing.font),
      font_size: editing.font_size,
      color: editing.color,
      align: editing.align,
    });
    const before = editing.existing;
    if (before && stableStringify(before) === stableStringify(element)) {
      editor.selectedTextId = editing.id;
      syncTextToolbarControls();
      updateTextSelectionOverlay();
      return;
    }
    editor.selectedTextId = editing.id;
    commitUpsert(element, before);
    syncTextToolbarControls();
    updateTextSelectionOverlay();
  }

  function applyTextStyleChange(field, value) {
    const editing = editor.textEditing;
    if (editing) {
      if (field === 'font') editing.font = normalizeTextFont(value);
      else if (field === 'font_size') {
        const n = Number(value);
        if (!Number.isFinite(n) || n <= 0) return;
        editing.font_size = n;
        editor.fontSize = n;
      } else if (field === 'align') {
        editing.align = ['left', 'center', 'right'].includes(value) ? value : 'left';
        editor.textAlign = editing.align;
      } else if (field === 'color') {
        const hex = normalizeHex(value);
        if (!hex) return;
        editing.color = [...hexToRgb(hex), 1];
        editor.textColor = hex;
      }
      positionInlineEditor();
      syncTextToolbarControls();
      return;
    }
    const selected = selectedTextEl();
    if (selected) {
      const before = clone(selected);
      const updated = clone(selected);
      if (field === 'font') updated.font = normalizeTextFont(value);
      else if (field === 'font_size') {
        const n = Number(value);
        if (!Number.isFinite(n) || n <= 0) return;
        updated.font_size = n;
        editor.fontSize = n;
      } else if (field === 'align') {
        updated.align = ['left', 'center', 'right'].includes(value) ? value : 'left';
        editor.textAlign = updated.align;
      } else if (field === 'color') {
        const hex = normalizeHex(value);
        if (!hex) return;
        updated.color = [...hexToRgb(hex), 1];
        editor.textColor = hex;
      }
      if (stableStringify(elementForStorage(updated)) !== stableStringify(elementForStorage(before))) {
        commitUpsert(elementForStorage(updated), before);
      }
      syncTextToolbarControls();
      updateTextSelectionOverlay();
      return;
    }
    if (field === 'font') editor.textFont = normalizeTextFont(value);
    else if (field === 'font_size') {
      const n = Number(value);
      if (!Number.isFinite(n) || n <= 0) return;
      editor.fontSize = n;
    } else if (field === 'align') {
      editor.textAlign = ['left', 'center', 'right'].includes(value) ? value : 'left';
    } else if (field === 'color') {
      const hex = normalizeHex(value);
      if (!hex) return;
      editor.textColor = hex;
    }
    syncTextToolbarControls();
  }

  function handSwipeDirection(active, ev) {
    if (active.pointerType !== 'touch') return 0;
    const dx = ev.clientX - active.startX;
    const dy = ev.clientY - active.startY;
    const elapsed = performance.now() - (active.startTime || 0);
    const absX = Math.abs(dx);
    const absY = Math.abs(dy);
    if (elapsed > SWIPE_MAX_DURATION_MS) return 0;
    if (absX < SWIPE_MIN_DISTANCE_PX) return 0;
    if (absX <= absY * SWIPE_HORIZONTAL_RATIO) return 0;
    const scroller = active.scroller;
    const maxScrollLeft = scroller ? Math.max(0, scroller.scrollWidth - scroller.clientWidth) : 0;
    const noPanRoom = !scroller || maxScrollLeft <= 1;
    const atBoundary = dx < 0
      ? active.scrollLeft >= maxScrollLeft - 1
      : active.scrollLeft <= 1;
    if (!noPanRoom && !atBoundary) return 0;
    return dx < 0 ? 1 : -1;
  }

  function abortActivePointer() {
    const active = editor.active;
    editor.penDown = false;
    editor.penPointerId = null;
    if (!active) return;
    editor.active = null;
    if (active.mode === 'erasing') editor.erasing = null;
    if ((active.mode === 'text-move' || active.mode === 'image-move') && active.original) {
      editor.elements.set(active.id, clone(active.original));
      redrawCommitted();
    }
    wrap.classList.remove('panning');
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
    trackCursor(ev);
    const isPen = ev.pointerType === 'pen';
    if (isPen) {
      if (editor.active && editor.active.pointerId !== ev.pointerId && editor.active.pointerType === 'touch') {
        abortActivePointer();
      }
      editor.lastPenAt = performance.now();
    } else if (ev.pointerType === 'touch') {
      if (editor.tool === 'hand') {
        if (editor.penDown || editor.active?.pointerType === 'pen') abortActivePointer();
      } else {
        if (editor.penDown || editor.active?.pointerType === 'pen') return;
        if (performance.now() - editor.lastPenAt < 300) return;
      }
    }
    if (editor.active && editor.active.pointerId !== ev.pointerId) return;

    const rect = drawingCanvas.getBoundingClientRect();
    const pt = pointFromEvent(ev, rect);
    const suppressTouch = suppressTouchDrawing(ev);

    if (editor.tool === 'hand') {
      ev.preventDefault();
      try { drawingCanvas.setPointerCapture(ev.pointerId); } catch { /* ignore */ }
      wrap.classList.add('panning');
      const scroller = wrap.closest('.page-stage');
      editor.active = {
        mode: 'pan',
        pointerId: ev.pointerId,
        pointerType: ev.pointerType,
        startX: ev.clientX,
        startY: ev.clientY,
        startTime: performance.now(),
        scroller,
        scrollLeft: scroller ? scroller.scrollLeft : 0,
        scrollTop: scroller ? scroller.scrollTop : 0,
        scrollX: window.scrollX,
        scrollY: window.scrollY,
      };
      renderBrushCursor();
      return;
    }

    if (editor.tool === 'image') {
      ev.preventDefault();
      if (editor.textEditing) finishInlineEditing();
      const hit = hitTest(pt, 'image');
      if (!hit) {
        selectImage(null);
        return;
      }
      editor.selectedTextId = null;
      editor.selectedImageId = hit.id;
      updateTextSelectionOverlay();
      try { drawingCanvas.setPointerCapture(ev.pointerId); } catch { /* ignore */ }
      editor.active = {
        mode: 'image-move',
        pointerId: ev.pointerId,
        pointerType: ev.pointerType,
        id: hit.id,
        startClientX: ev.clientX,
        startClientY: ev.clientY,
        frame: hit.frame.map(Number),
        original: clone(hit),
        moved: false,
      };
      return;
    }

    if (editor.tool === 'text') {
      ev.preventDefault();
      if (editor.consumeNextTextPointer) {
        editor.consumeNextTextPointer = false;
        return;
      }
      if (editor.textEditing) {
        finishInlineEditing();
        return;
      }
      const hit = hitTest(pt, 'text');
      if (hit) {
        if (editor.selectedTextId === hit.id) {
          try { drawingCanvas.setPointerCapture(ev.pointerId); } catch { /* ignore */ }
          editor.active = {
            mode: 'text-move',
            pointerId: ev.pointerId,
            pointerType: ev.pointerType,
            id: hit.id,
            startClientX: ev.clientX,
            startClientY: ev.clientY,
            frame: hit.frame.map(Number),
            original: clone(hit),
            moved: false,
          };
        } else {
          selectText(hit.id);
        }
        return;
      }
      selectText(null);
      if (suppressTouch) return;
      openInlineEditor(null, pt);
      return;
    }

    if (suppressTouch) return;
    ev.preventDefault();
    if (isPen) {
      editor.penDown = true;
      editor.penPointerId = ev.pointerId;
    }
    try { drawingCanvas.setPointerCapture(ev.pointerId); } catch { /* ignore */ }

    if (editor.tool === 'eraser') {
      editor.active = { mode: 'erasing', pointerId: ev.pointerId, pointerType: ev.pointerType };
      editor.erasing = { deleted: new Set() };
      eraseAt(pt);
      updateUI();
      return;
    }

    const color = [...hexToRgb(editor.color), editor.tool === 'marker' ? MARKER_ALPHA : PEN_ALPHA];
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
    trackCursor(ev);
    const active = editor.active;
    if (!active || active.pointerId !== ev.pointerId) return;
    ev.preventDefault();
    const rect = drawingCanvas.getBoundingClientRect();

    if (active.mode === 'pan') {
      ev.preventDefault();
      const dx = ev.clientX - active.startX;
      const dy = ev.clientY - active.startY;
      if (active.scroller) {
        active.scroller.scrollLeft = active.scrollLeft - dx;
        active.scroller.scrollTop = active.scrollTop - dy;
      } else {
        window.scrollTo(active.scrollX - dx, active.scrollY - dy);
      }
      return;
    }

    if (active.mode === 'text-move' || active.mode === 'image-move') {
      ev.preventDefault();
      const dx = ev.clientX - active.startClientX;
      const dy = ev.clientY - active.startClientY;
      if (!active.moved && Math.hypot(dx, dy) < 4) return;
      active.moved = true;
      const dxPt = (dx / Math.max(1, rect.width)) * pageWidth;
      const dyPt = (dy / Math.max(1, rect.height)) * pageHeight;
      const el = editor.elements.get(active.id);
      if (el) {
        el.frame = [
          clamp(active.frame[0] + dxPt, 0, Math.max(0, pageWidth - active.frame[2])),
          clamp(active.frame[1] + dyPt, 0, Math.max(0, pageHeight - active.frame[3])),
          active.frame[2],
          active.frame[3],
        ];
        redrawCommitted();
        updateTextSelectionOverlay();
      }
      return;
    }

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
    if (active.mode === 'pan') {
      const swipeDirection = handSwipeDirection(active, ev);
      abortActivePointer();
      if (swipeDirection !== 0) {
        try { onSwipePage?.(swipeDirection); } catch { /* ignore callback errors */ }
      }
      return;
    }
    if (active.mode === 'text-move') {
      const state = active;
      editor.active = null;
      try {
        if (drawingCanvas.hasPointerCapture?.(state.pointerId)) drawingCanvas.releasePointerCapture(state.pointerId);
      } catch { /* ignore */ }
      updateUI();
      if (state.moved) {
        const el = editor.elements.get(state.id);
        if (el) {
          editor.selectedTextId = state.id;
          commitUpsert(elementForStorage(clone(el)), state.original);
        }
        updateTextSelectionOverlay();
      } else {
        openInlineEditor(state.original, null);
      }
      return;
    }
    if (active.mode === 'image-move') {
      const state = active;
      editor.active = null;
      try {
        if (drawingCanvas.hasPointerCapture?.(state.pointerId)) drawingCanvas.releasePointerCapture(state.pointerId);
      } catch { /* ignore */ }
      updateUI();
      if (state.moved) {
        const el = editor.elements.get(state.id);
        if (el) {
          editor.selectedImageId = state.id;
          commitUpsert(elementForStorage(clone(el)), state.original);
        }
        updateTextSelectionOverlay();
      }
      return;
    }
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
    if (!TOOL_NAMES.includes(tool)) return;
    abortActivePointer();
    editor.penDown = false;
    editor.penPointerId = null;
    if (tool !== 'text') {
      if (editor.textEditing) finishInlineEditing();
      editor.selectedTextId = null;
    }
    if (tool !== 'image') editor.selectedImageId = null;
    editor.tool = tool;
    if (tool === 'pen' || tool === 'marker') {
      editor.lastDrawTool = tool;
      editor.color = toolColor(tool);
      editor.width = toolWidth(tool);
    }
    closeSlotPopover();
    if (drawOptionsVisible()) {
      syncColorUI();
      syncWidthUI();
    } else {
      clearDrawOptionsDOM();
    }
    syncTextToolbarControls();
    updateUI();
    try { onToolChange?.(tool); } catch { /* ignore callback errors */ }
  }

  // --- event bindings ---
  let suppressSlotClick = false;
  let suppressSlotClickTimer = 0;
  let longPressState = null;

  function consumeSuppressedSlotClick() {
    if (!suppressSlotClick) return false;
    suppressSlotClick = false;
    if (suppressSlotClickTimer) {
      clearTimeout(suppressSlotClickTimer);
      suppressSlotClickTimer = 0;
    }
    return true;
  }

  function clearLongPress() {
    if (longPressState?.timer) clearTimeout(longPressState.timer);
    longPressState = null;
  }

  function slotButtonFromEvent(ev) {
    return ev.target?.closest?.('[data-width-slot], [data-color-slot]');
  }

  toolbar?.addEventListener('click', (ev) => {
    if (ev.target.closest?.('#annot-paste-btn')) {
      void pasteFromClipboardButton();
      return;
    }
    const toolBtn = ev.target.closest?.('[data-tool]');
    if (toolBtn) {
      if (toolBtn.dataset.tool === 'image') {
        setTool('image');
        imageInput?.click();
        return;
      }
      setTool(toolBtn.dataset.tool);
      return;
    }
    const colorSlotBtn = ev.target.closest?.('[data-color-slot]');
    if (colorSlotBtn) {
      if (consumeSuppressedSlotClick()) return;
      selectColorSlot(Number(colorSlotBtn.dataset.colorSlot));
      return;
    }
    const widthSlotBtn = ev.target.closest?.('[data-width-slot]');
    if (widthSlotBtn) {
      if (consumeSuppressedSlotClick()) return;
      selectWidthSlot(Number(widthSlotBtn.dataset.widthSlot));
      return;
    }
    if (ev.target.closest?.('#annot-undo')) undo();
    if (ev.target.closest?.('#annot-redo')) redo();
  }, { signal });

  toolbar?.addEventListener('pointerdown', (ev) => {
    const slotBtn = slotButtonFromEvent(ev);
    if (!slotBtn) return;
    if (ev.pointerType === 'mouse' && ev.button !== 0) return;
    if (suppressSlotClickTimer) {
      clearTimeout(suppressSlotClickTimer);
      suppressSlotClickTimer = 0;
    }
    suppressSlotClick = false;
    clearLongPress();
    const state = {
      btn: slotBtn,
      pointerId: ev.pointerId,
      x: ev.clientX,
      y: ev.clientY,
      fired: false,
      timer: 0,
    };
    state.timer = window.setTimeout(() => {
      if (state.fired) return;
      state.fired = true;
      suppressSlotClick = true;
      if (longPressState === state) longPressState = null;
      openSlotEditorFromButton(slotBtn);
    }, LONG_PRESS_MS);
    longPressState = state;
  }, { signal });

  toolbar?.addEventListener('pointermove', (ev) => {
    if (!longPressState || longPressState.pointerId !== ev.pointerId || longPressState.fired) return;
    if (Math.hypot(ev.clientX - longPressState.x, ev.clientY - longPressState.y) > LONG_PRESS_MOVE_PX) {
      clearLongPress();
    }
  }, { signal });

  const endSlotPress = (ev) => {
    if (!longPressState) return;
    if (ev.pointerId != null && longPressState.pointerId !== ev.pointerId) return;
    const state = longPressState;
    clearLongPress();
    if (state.fired) {
      suppressSlotClick = true;
      suppressSlotClickTimer = window.setTimeout(() => {
        suppressSlotClick = false;
        suppressSlotClickTimer = 0;
      }, 0);
    }
  };
  toolbar?.addEventListener('pointerup', endSlotPress, { signal });
  toolbar?.addEventListener('pointercancel', endSlotPress, { signal });
  toolbar?.addEventListener('contextmenu', (ev) => {
    const slotBtn = slotButtonFromEvent(ev);
    if (!slotBtn) return;
    ev.preventDefault();
    clearLongPress();
    suppressSlotClick = false;
    openSlotEditorFromButton(slotBtn);
  }, { signal });

  document.addEventListener('pointerdown', (ev) => {
    if (!slotPopover || slotPopover.classList.contains('hidden')) return;
    if (slotPopover.contains(ev.target)) return;
    closeSlotPopover();
  }, { signal });

  fontFamilyInput?.addEventListener('change', () => applyTextStyleChange('font', fontFamilyInput.value), { signal });
  fontSizeInput?.addEventListener('input', () => applyTextStyleChange('font_size', fontSizeInput.value), { signal });
  textToolbarColor?.addEventListener('input', () => applyTextStyleChange('color', textToolbarColor.value), { signal });
  fontAlignInput?.addEventListener('change', () => applyTextStyleChange('align', fontAlignInput.value), { signal });

  textEditBtn?.addEventListener('click', (ev) => {
    ev.preventDefault();
    ev.stopPropagation();
    const el = selectedTextEl();
    if (el) openInlineEditor(el, null);
  }, { signal });
  textDeleteBtn?.addEventListener('click', (ev) => {
    ev.preventDefault();
    ev.stopPropagation();
    const el = selectedTextEl() || selectedImageEl();
    if (!el) return;
    const before = clone(el);
    editor.selectedTextId = null;
    editor.selectedImageId = null;
    updateTextSelectionOverlay();
    commitDelete(el.id, before);
  }, { signal });

  imageInput?.addEventListener('change', () => {
    const files = Array.from(imageInput.files || []);
    imageInput.value = '';
    if (files.length) void addImageBlobs(files);
  }, { signal });
  document.addEventListener('paste', handlePasteEvent, { signal });

  document.addEventListener('pointerdown', (ev) => {
    if (!editor.textEditing) return;
    const target = ev.target;
    if (target === textInlineEditor || textInlineEditor?.contains?.(target)) return;
    if (target?.closest?.('#annot-text-size-control') || target?.closest?.('.text-selection-box')) return;
    finishInlineEditing();
    if (target === drawingCanvas) editor.consumeNextTextPointer = true;
  }, { capture: true, signal });

  textInlineEditor?.addEventListener('keydown', (ev) => {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      finishInlineEditing();
    } else if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') {
      ev.preventDefault();
      finishInlineEditing();
    }
  }, { signal });
  textInlineEditor?.addEventListener('blur', (ev) => {
    if (!editor.textEditing) return;
    const next = ev.relatedTarget;
    if (next?.closest?.('#annot-text-size-control') || next?.closest?.('.text-selection-box') || next === textInlineEditor) return;
    finishInlineEditing();
  }, { signal });

  document.addEventListener('pointerdown', detectStylus, { capture: true, passive: true, signal });
  document.addEventListener('pointermove', detectStylus, { capture: true, passive: true, signal });
  const onWindowPointerEnd = (ev) => {
    if (editor.active && editor.active.pointerId === ev.pointerId) {
      abortActivePointer();
      return;
    }
    if (editor.penPointerId === ev.pointerId || (editor.penDown && ev.pointerType === 'pen')) {
      editor.penDown = false;
      editor.penPointerId = null;
    }
  };
  drawingCanvas.addEventListener('pointerdown', onPointerDown, { signal });
  drawingCanvas.addEventListener('pointermove', onPointerMove, { signal });
  drawingCanvas.addEventListener('pointerup', onPointerUp, { signal });
  drawingCanvas.addEventListener('pointercancel', onPointerCancel, { signal });
  drawingCanvas.addEventListener('lostpointercapture', (ev) => {
    if (editor.active?.pointerId === ev.pointerId) abortActivePointer();
    else if (editor.penPointerId === ev.pointerId) {
      editor.penDown = false;
      editor.penPointerId = null;
    }
  }, { signal });
  window.addEventListener('pointerup', onWindowPointerEnd, { signal });
  window.addEventListener('pointercancel', onWindowPointerEnd, { signal });
  window.addEventListener('lostpointercapture', onWindowPointerEnd, { capture: true, signal });
  window.addEventListener('blur', () => { abortActivePointer(); }, { signal });
  drawingCanvas.addEventListener('contextmenu', (ev) => ev.preventDefault(), { signal });
  drawingCanvas.addEventListener('pointerleave', () => {
    editor.pointer.inside = false;
    renderBrushCursor();
  }, { signal });

  img?.addEventListener('load', setupCanvas, { signal });
  window.addEventListener('resize', () => {
    editor.lastSize = { w: 0, h: 0 };
    setupCanvas();
  }, { signal });
  window.addEventListener('focus', () => { syncNow(); }, { signal });
  window.addEventListener('online', () => { syncNow(); }, { signal });
  window.addEventListener('storage', (ev) => {
    const key = ev.key || '';
    if (ev.key !== null &&
        !key.startsWith(PENDING_OPS_PREFIX) &&
        !key.startsWith(PENDING_OPS_FALLBACK_PREFIX) &&
        !key.startsWith(FAILED_OPS_PREFIX) &&
        !key.startsWith(FAILED_OPS_FALLBACK_PREFIX) &&
        !key.startsWith(QUARANTINE_OVERFLOW_PREFIX) &&
        !key.startsWith(QUARANTINE_OVERFLOW_FALLBACK_PREFIX)) return;
    if (ev.key === null || key.startsWith(PENDING_OPS_PREFIX) || key.startsWith(PENDING_OPS_FALLBACK_PREFIX)) {
      mergePendingFromStorage();
      processQueue();
    }
    if (ev.key === null || key.startsWith(FAILED_OPS_PREFIX) || key.startsWith(FAILED_OPS_FALLBACK_PREFIX)) {
      editor.failedOps = loadFailedBookOps(queueUserId, bookId);
      if (editor.failedOps.length) setFailedStatus();
      else if (statusEl) statusEl.title = '';
      updateUI();
    }
    refreshGlobalAnnotationStatus();
  }, { signal });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') syncNow();
    else abortActivePointer();
  }, { signal });
  window.addEventListener('keydown', (ev) => {
    if (ev.key === 'Escape' && editor.textEditing) {
      ev.preventDefault();
      finishInlineEditing();
      return;
    }
    if (ev.key === 'Escape' && slotPopover && !slotPopover.classList.contains('hidden')) {
      ev.preventDefault();
      closeSlotPopover();
      return;
    }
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
  if (startTool === 'pen' || startTool === 'marker') {
    editor.lastDrawTool = startTool;
    editor.color = toolColor(startTool);
    editor.width = toolWidth(startTool);
    syncColorUI();
    syncWidthUI();
  } else {
    editor.color = toolColor('pen');
    editor.width = toolWidth('pen');
    clearDrawOptionsDOM();
  }
  syncTextToolbarControls();
  if (document.fonts?.load) {
    Promise.allSettled([
      document.fonts.load('16px "Noto Sans JP"'),
      document.fonts.load('16px "Noto Serif JP"'),
      document.fonts.load('16px "M PLUS Rounded 1c"'),
    ]).then(() => {
      if (editor.destroyed) return;
      redrawCommitted();
      positionInlineEditor();
    });
    document.fonts.addEventListener?.('loadingdone', () => {
      if (!editor.destroyed) redrawCommitted();
    }, { signal });
  }
  ensureDeviceRegistered(api).catch((e) => {
    if (!editor.destroyed && !editor.pendingOps.length) {
      scheduleRetry(`端末登録に失敗しました（${e?.message || e}）`);
    }
  });

  if (restoredPendingOps.some((rec) => rec.unsaved)) {
    editor.storageWarning = 'ストレージ容量不足のため注釈を保存できませんでした';
    setStorageIssue(queueUserId, bookId, editor.storageWarning);
  } else if (restoredPendingOps.some((rec) => rec.failure)) {
    editor.storageWarning = '失敗した注釈を再試行します';
  }
  const reloadFailedFromStorage = () => {
    editor.failedOps = loadFailedBookOps(queueUserId, bookId);
    if (editor.failedOps.length) setFailedStatus();
    else {
      if (statusEl) statusEl.title = '';
      if (editor.storageWarning) setStatus('準備完了');
      else showStatusWithFailures('準備完了');
    }
    updateUI();
  };
  const activeEditorRef = {
    userId: queueUserId,
    bookId,
    editor,
    syncFromStorage: () => {
      const changed = mergePendingFromStorage();
      const failed = loadFailedBookOps(queueUserId, bookId);
      if (failed.length !== editor.failedOps.length) {
        editor.failedOps = failed;
        updateUI();
      }
      return changed;
    },
    reloadFailedFromStorage,
    knowsPendingOp: (opId) => editor.pendingOps.some((rec) => rec.op.op_id === opId),
    scheduleProcess: () => { void processQueue(); },
  };
  syncSession.activeEditor = activeEditorRef;
  if (editor.stylusDetected) document.documentElement.dataset.stylusDetected = 'true';
  updateUI();
  if (editor.failedOps.length) setFailedStatus();
  else setStatus('準備完了');
  setupCanvas();
  if (img && img.complete && img.naturalWidth > 0) setupCanvas();
  editor.pollTimer = window.setInterval(() => {
    if (document.visibilityState === 'visible') syncChanges();
  }, POLL_INTERVAL_MS);
  if (editor.pendingOps.length) processQueue();

  return {
    destroy() {
      editor.destroyed = true;
      if (syncSession.activeEditor === activeEditorRef) syncSession.activeEditor = null;
      ac.abort();
      clearLongPress();
      if (suppressSlotClickTimer) clearTimeout(suppressSlotClickTimer);
      closeSlotPopover();
      if (editor.textEditing) finishInlineEditing({ cancel: true });
      if (editor.raf) cancelAnimationFrame(editor.raf);
      if (editor.pollTimer) clearInterval(editor.pollTimer);
      clearRetryTimer();
      editor.resizeObserver?.disconnect();
      editor.active = null;
      editor.textEditing = null;
      for (const entry of editor.assetImages.values()) {
        if (!entry?.element) continue;
        entry.element.onload = null;
        entry.element.onerror = null;
        entry.element.src = '';
      }
      editor.assetImages.clear();
      if (loadBookPendingOps(queueUserId, bookId).length) {
        window.setTimeout(() => { void flushPendingAnnotationOps(); }, 0);
      }
    },
    refresh: () => syncChanges(),
    cancelActive() {
      if (editor.active) abortActivePointer();
    },
    isPenActivityActive() {
      return Boolean(editor.penDown || editor.active?.pointerType === 'pen' || performance.now() - editor.lastPenAt < 300);
    },
  };
}
