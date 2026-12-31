'use strict';

/* ==========================================================================
   Vitals dashboard — vanilla JS, no build step, no dependencies.
   ========================================================================== */

const ICONS = {
  pulse: '<path d="M2 12h5l2.2-6 4.2 12 2.4-6H22"/>',
  grid: '<rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/>',
  sliders: '<path d="M4 6h10M18 6h2M4 12h2M10 12h10M4 18h7M15 18h5"/><circle cx="16" cy="6" r="2"/><circle cx="8" cy="12" r="2"/><circle cx="13" cy="18" r="2"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  menu: '<path d="M4 7h16M4 12h16M4 17h16"/>',
  x: '<path d="M6 6l12 12M18 6L6 18"/>',
  arrowLeft: '<path d="M19 12H5M11 6l-6 6 6 6"/>',
  arrowRight: '<path d="M5 12h14M13 6l6 6-6 6"/>',
  refresh: '<path d="M20 11a8 8 0 1 0-2.25 6.3M20 4v7h-7"/>',
  copy: '<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1"/>',
  check: '<path d="M4 12.5l5 5L20 6.5"/>',
  eye: '<path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>',
  eyeOff: '<path d="M3 3l18 18M10.6 5.1A10.8 10.8 0 0 1 12 5c6.4 0 10 7 10 7a17.5 17.5 0 0 1-3.1 4.1M6.2 6.2A17.6 17.6 0 0 0 2 12s3.6 7 10 7a10.4 10.4 0 0 0 4.2-.9M9.9 9.9a3 3 0 0 0 4.2 4.2"/>',
  logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"/>',
  server: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01M11 7.5h4M11 16.5h4"/>',
  activity: '<path d="M2 12h5l2.2-6 4.2 12 2.4-6H22"/>',
  cpu: '<rect x="7" y="7" width="10" height="10" rx="2"/><path d="M9 2v3M15 2v3M9 19v3M15 19v3M2 9h3M2 15h3M19 9h3M19 15h3"/>',
  memory: '<path d="M6 19v-3M10 19v-3M14 19v-3M18 19v-3M8 11V9M16 11V9M12 11V9M2 15h20M2 7a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v8H2z"/>',
  disk: '<ellipse cx="12" cy="5" rx="8" ry="3"/><path d="M4 5v6c0 1.7 3.6 3 8 3s8-1.3 8-3V5M4 11v6c0 1.7 3.6 3 8 3s8-1.3 8-3v-6"/>',
  gauge: '<path d="M12 14l4-4M3.5 18a9 9 0 1 1 17 0"/><circle cx="12" cy="14" r="1.2" fill="currentColor" stroke="none"/>',
  smartphone: '<rect x="6" y="2" width="12" height="20" rx="3"/><path d="M11 18h2"/>',
  terminal: '<path d="M4 17l6-5-6-5M12 19h8"/>',
  trash: '<path d="M3 6h18M8 6V4a1 1 0 0 1 1-1h6a1 1 0 0 1 1 1v2M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6M10 11v6M14 11v6"/>',
  edit: '<path d="M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z"/>',
  download: '<path d="M12 3v12M7 10l5 5 5-5M4 20h16"/>',
  chevronDown: '<path d="M6 9l6 6 6-6"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  alert: '<path d="M12 3l9.5 17h-19L12 3z"/><path d="M12 9v5M12 17h.01"/>',
  info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/>',
};

function icon(name, extra = '') {
  return `<svg class="icon ${extra}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICONS[name] || ''}</svg>`;
}

/* ---------- constants ---------- */
const DEFAULT_RANGES = [
  { key: '15m', label: '15m', seconds: 900 },
  { key: '1h', label: '1h', seconds: 3600 },
  { key: '6h', label: '6h', seconds: 21600 },
  { key: '24h', label: '24h', seconds: 86400 },
  { key: '7d', label: '7d', seconds: 604800 },
  { key: '30d', label: '30d', seconds: 2592000 },
];
const METRIC_ORDER = ['cpu', 'mem', 'disk'];
const METRICS = {
  cpu: { label: 'CPU', color: '#2e7d5b' },
  mem: { label: 'Memory', color: '#4a78a8' },
  disk: { label: 'Disk', color: '#b07a2a' },
};

/* ---------- state ---------- */
const state = {
  me: null,
  version: '',
  overview: null,
  overviewFetchedAt: 0,
  clockOffset: 0,
  route: { name: 'boot' },
  deviceId: null,
  deviceData: null,
  seriesRange: '1h', // preset key from state.ranges, or 'custom' while zoomed
  customWindow: null, // {from, to} unix seconds when zoomed
  lastPresetRange: '1h', // preset to restore when zoom is reset
  ranges: DEFAULT_RANGES,
  viewSpan: 3600,
  metrics: { cpu: true, mem: true, disk: true },
  procTab: 'cpu',
  settings: null,
  routeSeq: 0,
  timers: [],
  agoTimer: null,
  chartRO: null,
  detailTicks: 0,
  syncStale: false,
  lastSyncAt: Date.now(),
  sidebarOpen: false,
  modalOpen: false,
  lastFocus: null,
  addModal: null,
  editModal: null,
};

/* ---------- small utilities ---------- */
class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

function esc(value) {
  return String(value == null ? '' : value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function clamp(n, lo, hi) {
  return Math.min(hi, Math.max(lo, n));
}

function fmt1(v) {
  const n = Number(v);
  if (v == null || !Number.isFinite(n)) return '—';
  return (Math.round(n * 10) / 10).toFixed(1);
}

function fmtBytes(n) {
  n = Number(n);
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  const i = Math.min(units.length - 1, Math.floor(Math.log(n) / Math.log(1024)));
  const v = n / Math.pow(1024, i);
  let digits = 0;
  if (i > 0) digits = v >= 100 ? 0 : 1;
  return `${v.toFixed(digits)} ${units[i]}`;
}

function fmtUptime(sec) {
  sec = Math.max(0, Math.floor(Number(sec) || 0));
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m`;
  return '<1m';
}

function fmtAgo(ts, now) {
  if (ts == null || !Number.isFinite(Number(ts))) return 'never';
  const diff = Math.max(0, Math.floor(now - Number(ts)));
  if (diff < 3) return 'just now';
  if (diff < 60) return `${diff}s ago`;
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return `${Math.floor(diff / 86400)}d ago`;
}

function secWords(s) {
  s = Math.max(1, Math.round(Number(s) || 0));
  if (s < 60) return `${s} second${s === 1 ? '' : 's'}`;
  if (s % 3600 === 0) return `${s / 3600} hour${s === 3600 ? '' : 's'}`;
  if (s % 60 === 0) return `${s / 60} minute${s === 60 ? '' : 's'}`;
  const m = Math.floor(s / 60);
  const r = s % 60;
  return `${m} minute${m === 1 ? '' : 's'} ${r} second${r === 1 ? '' : 's'}`;
}

function intervalShort(s) {
  s = Math.round(Number(s) || 0);
  if (s < 60) return `${s}s`;
  if (s % 3600 === 0) return `${s / 3600}h`;
  if (s % 60 === 0) return `${s / 60}m`;
  return `${Math.floor(s / 60)}m ${s % 60}s`;
}

// Retention uses 0 for Forever, null/undefined for "inherit the global default".
function retentionLabel(days) {
  const n = Number(days);
  if (!Number.isFinite(n)) return '—';
  if (n === 0) return 'Forever';
  return `${n} day${n === 1 ? '' : 's'}`;
}

function retentionHintText(days) {
  const n = Number(days);
  if (n === 0) {
    return 'Reports are never deleted automatically — history is kept forever until you choose a finite limit or remove the machine.';
  }
  const mb = Math.max(1, Math.round((50 * n) / 30));
  return `Older reports are deleted automatically. Four machines reporting every 30 seconds use about ${mb} MB for ${retentionLabel(n)}.`;
}

function fmtDate(ts) {
  if (!ts) return '—';
  try {
    return new Date(ts * 1000).toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
  } catch (e) {
    return '—';
  }
}

function fmtTipTime(ts, spanSeconds) {
  const d = new Date(ts * 1000);
  const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
  if (spanSeconds > 86400) {
    return `${d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })} · ${time}`;
  }
  return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
}

function fmtAxisTime(ts, spanSeconds) {
  const d = new Date(ts * 1000);
  if (spanSeconds > 4 * 86400) {
    return d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
  }
  const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
  if (spanSeconds > 86400) {
    return `${d.toLocaleDateString(undefined, { weekday: 'short' })} ${time}`;
  }
  return time;
}

function fmtWindowLong(from, to) {
  const a = new Date(from * 1000);
  const b = new Date(to * 1000);
  const dateOpts = { month: 'short', day: 'numeric', year: 'numeric' };
  const timeOpts = { hour: '2-digit', minute: '2-digit', hour12: false };
  const sameDay = a.toDateString() === b.toDateString();
  if (sameDay) {
    return `${a.toLocaleDateString(undefined, dateOpts)}, ${a.toLocaleTimeString(undefined, timeOpts)} – ${b.toLocaleTimeString(undefined, timeOpts)}`;
  }
  return `${a.toLocaleDateString(undefined, dateOpts)} ${a.toLocaleTimeString(undefined, timeOpts)} – ${b.toLocaleDateString(undefined, dateOpts)} ${b.toLocaleTimeString(undefined, timeOpts)}`;
}

function fmtWindowShort(from, to) {
  const a = new Date(from * 1000);
  const b = new Date(to * 1000);
  const dateOpts = { month: 'short', day: 'numeric' };
  const timeOpts = { hour: '2-digit', minute: '2-digit', hour12: false };
  if (a.toDateString() === b.toDateString()) {
    return `${a.toLocaleDateString(undefined, dateOpts)} ${a.toLocaleTimeString(undefined, timeOpts)} – ${b.toLocaleTimeString(undefined, timeOpts)}`;
  }
  return `${a.toLocaleDateString(undefined, dateOpts)} – ${b.toLocaleDateString(undefined, dateOpts)}`;
}

function serverNow() {
  return Math.floor(Date.now() / 1000) + (state.clockOffset || 0);
}

function applyServerTime(serverTime) {
  if (typeof serverTime === 'number') {
    state.clockOffset = serverTime - Math.floor(Date.now() / 1000);
  }
}

function setSyncTime() {
  state.lastSyncAt = Date.now();
  state.syncStale = false;
}

function meterSVG(value) {
  const w = clamp(Number(value) || 0, 0, 100);
  return `<svg class="meter" viewBox="0 0 100 4" preserveAspectRatio="none" aria-hidden="true"><rect class="meter-track" x="0" y="0" width="100" height="4" rx="2"></rect><rect class="meter-fill" x="0" y="0" width="${w.toFixed(1)}" height="4" rx="2"></rect></svg>`;
}

function statusPill(status) {
  const st = status === 'online' ? 'online' : status === 'offline' ? 'offline' : 'pending';
  const label = st === 'online' ? 'Online' : st === 'offline' ? 'Offline' : 'Waiting';
  return `<span class="status status-${st}"><span class="status-dot"></span>${label}</span>`;
}

function glyphFor(device) {
  const os = `${device.os || ''} ${device.arch || ''}`.toLowerCase();
  return /android|termux|ios|iphone|ipad/.test(os) ? 'smartphone' : 'server';
}

/* ---------- API ---------- */
async function api(path, options = {}) {
  const { method = 'GET', body, redirectOn401 = true } = options;
  let res;
  try {
    res = await fetch(path, {
      method,
      credentials: 'same-origin',
      headers: body !== undefined ? { 'Content-Type': 'application/json', Accept: 'application/json' } : { Accept: 'application/json' },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch (err) {
    throw new ApiError(0, 'Could not reach the hub. Check your connection and try again.');
  }
  const text = await res.text();
  let data = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch (e) {
      data = null;
    }
  }
  if (!res.ok) {
    const message = (data && data.error) || `Request failed (${res.status}).`;
    if (res.status === 401 && redirectOn401) {
      handleSessionExpired();
    }
    throw new ApiError(res.status, message);
  }
  return data;
}

function handleSessionExpired() {
  if (!state.me) return;
  state.me = null;
  state.overview = null;
  state.deviceData = null;
  stopRouteTimers();
  closeSidebar();
  closeModal(true);
  history.replaceState(null, '', '/login');
  renderLogin();
  showToast('Your session ended. Sign in again.', true);
}

async function fetchOverview() {
  const data = await api('/api/overview');
  state.overview = data;
  state.overviewFetchedAt = Date.now();
  state.version = data.version || state.version;
  applyServerTime(data.server_time);
  return data;
}

function deviceQuery() {
  if (state.seriesRange === 'custom' && state.customWindow) {
    const params = new URLSearchParams({ from: String(state.customWindow.from), to: String(state.customWindow.to) });
    return `?${params.toString()}`;
  }
  return `?range=${encodeURIComponent(state.seriesRange)}`;
}

async function loadDevice(id, seq) {
  const data = await api(`/api/devices/${encodeURIComponent(id)}${deviceQuery()}`);
  if (seq != null && seq !== state.routeSeq) return false;
  state.version = data.version || state.version;
  applyServerTime(data.server_time);
  state.deviceData = data;
  if (Array.isArray(data.ranges) && data.ranges.length) state.ranges = data.ranges;
  const series = data.series || {};
  state.viewSpan = Math.max(1, (Number(series.until) || 0) - (Number(series.since) || 0)) || 3600;
  if (series.range === 'custom') {
    state.seriesRange = 'custom';
    state.customWindow = { from: Number(series.since), to: Number(series.until) };
  } else {
    state.seriesRange = series.range || '1h';
    state.customWindow = null;
    state.lastPresetRange = state.seriesRange;
  }
  return true;
}

function refreshMsForView() {
  const span = state.viewSpan || 3600;
  if (span <= 6 * 3600) return 10000;
  if (span <= 24 * 3600) return 30000;
  return 60000;
}

/* ---------- timers / tickers ---------- */
function startTimer(fn, ms) {
  const id = setInterval(fn, ms);
  state.timers.push(id);
  return id;
}

function clearTimers() {
  state.timers.forEach((id) => clearInterval(id));
  state.timers = [];
}

function stopRouteTimers() {
  clearTimers();
  if (state.chartRO) {
    state.chartRO.disconnect();
    state.chartRO = null;
  }
}

function startAgoTimer() {
  if (state.agoTimer) clearInterval(state.agoTimer);
  state.agoTimer = setInterval(tickAgoLabels, 1000);
}

function tickAgoLabels() {
  if (!state.me) return;
  const now = serverNow();
  document.querySelectorAll('.js-ago').forEach((el) => {
    const ts = Number(el.dataset.ts);
    if (!Number.isFinite(ts) || !el.dataset.ts) return;
    const prefix = el.dataset.prefix || '';
    el.textContent = `${prefix ? `${prefix} ` : ''}${fmtAgo(ts, now)}`;
  });
  tickSyncLabel();
}

function tickSyncLabel() {
  const pill = document.querySelector('.js-live-pill');
  if (!pill) return;
  const sync = pill.querySelector('.js-sync');
  pill.classList.toggle('is-stale', state.syncStale);
  if (!sync) return;
  if (state.syncStale) {
    sync.textContent = 'Reconnecting…';
  } else {
    const ms = Math.max(0, Date.now() - state.lastSyncAt);
    const sec = Math.floor(ms / 1000);
    sync.textContent = sec < 3 ? 'Live · synced just now' : `Live · synced ${fmtAgo(serverNow() - sec, serverNow())}`;
  }
}

function closeSidebar() {
  state.sidebarOpen = false;
  const sb = document.getElementById('sidebar');
  const scrim = document.getElementById('sidebar-scrim');
  if (sb) sb.classList.remove('open');
  if (scrim) scrim.classList.remove('open');
}

function openSidebar() {
  state.sidebarOpen = true;
  const sb = document.getElementById('sidebar');
  const scrim = document.getElementById('sidebar-scrim');
  if (sb) sb.classList.add('open');
  if (scrim) scrim.classList.add('open');
}

/* ---------- toasts ---------- */
function showToast(message, isError = false) {
  const root = document.getElementById('toast-root');
  if (!root) return;
  while (root.children.length >= 3) root.removeChild(root.firstElementChild);
  const el = document.createElement('div');
  el.className = `toast${isError ? ' error' : ''}`;
  el.setAttribute('role', isError ? 'alert' : 'status');
  el.innerHTML = `${icon(isError ? 'alert' : 'check')}<span>${esc(message)}</span>`;
  root.appendChild(el);
  const remove = () => {
    el.classList.add('leaving');
    setTimeout(() => el.remove(), 240);
  };
  setTimeout(remove, isError ? 4800 : 3600);
}

/* ---------- chart (custom SVG, ~zero dependencies) ---------- */
function initChart() {
  const wrap = document.getElementById('chart-wrap');
  const canvas = document.getElementById('chart-canvas');
  const tip = document.getElementById('chart-tip');
  if (!wrap || !canvas || !tip) return;

  if (state.chartRO) {
    state.chartRO.disconnect();
    state.chartRO = null;
  }

  const draw = () => {
    if (!document.body.contains(wrap)) return;
    const W = Math.round(wrap.clientWidth);
    const H = Math.round(wrap.clientHeight);
    if (W < 180 || H < 120) return;

    const data = state.deviceData;
    const series = data && data.series;
    const points = (series && series.points) || [];
    tip.classList.remove('show');

    if (!points.length) {
      const pending = data && data.device && data.device.status === 'pending';
      const offline = data && data.device && data.device.status === 'offline';
      canvas.innerHTML = `<div class="chart-empty">${icon('activity')}<strong>${pending ? 'Waiting for the first report' : 'No reports in this window'}</strong><span>${pending ? 'As soon as the agent checks in, history starts to fill in here.' : offline ? 'This machine has been quiet. Try a wider range to see its earlier activity.' : 'There is no history for the selected window yet.'}</span></div>`;
      wrap.onpointerdown = null;
      wrap.onpointermove = null;
      wrap.onpointerup = null;
      wrap.onpointercancel = null;
      wrap.onpointerleave = null;
      wrap.ondblclick = null;
      return;
    }

    const since = Number(series.since);
    const until = Number(series.until);
    const span = Math.max(1, until - since);
    const step = Number(series.step) || 30;
    const pad = { l: 42, r: 10, t: 14, b: 28 };
    const plotW = W - pad.l - pad.r;
    const plotH = H - pad.t - pad.b;
    const xOf = (t) => pad.l + clamp((t - since) / span, 0, 1) * plotW;
    const yOf = (v) => pad.t + (1 - clamp(Number(v), 0, 100) / 100) * plotH;

    const activeKeys = METRIC_ORDER.filter((k) => state.metrics[k]);
    const gapLimit = Math.max(step * 1.75, Number(data.device.offline_after_seconds) || 90);
    const runs = [];
    let run = [];
    points.forEach((p, i) => {
      if (run.length && p.t - run[run.length - 1].t > gapLimit) {
        runs.push(run);
        run = [];
      }
      run.push({ ...p, _i: i });
    });
    if (run.length) runs.push(run);

    const parts = [];
    parts.push(`<svg viewBox="0 0 ${W} ${H}" width="${W}" height="${H}" role="img" aria-label="Utilization chart">`);
    parts.push(`<defs><linearGradient id="chartCpuFill" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#2e7d5b" stop-opacity="0.18"></stop><stop offset="100%" stop-color="#2e7d5b" stop-opacity="0"></stop></linearGradient></defs>`);

    [0, 25, 50, 75, 100].forEach((v) => {
      const y = yOf(v).toFixed(1);
      parts.push(`<line class="${v === 0 ? 'chart-grid-base' : 'chart-grid-line'}" x1="${pad.l}" x2="${W - pad.r}" y1="${y}" y2="${y}"></line>`);
      parts.push(`<text class="chart-axis-text" x="${pad.l - 10}" y="${(Number(y) + 3.5).toFixed(1)}" text-anchor="end">${v}</text>`);
    });

    const tickCount = W < 460 ? 4 : W < 760 ? 5 : 6;
    for (let i = 0; i < tickCount; i++) {
      const ts = since + (span * i) / (tickCount - 1);
      const tx = pad.l + (plotW * i) / (tickCount - 1);
      const anchor = i === 0 ? 'start' : i === tickCount - 1 ? 'end' : 'middle';
      parts.push(`<text class="chart-axis-text" x="${tx.toFixed(1)}" y="${H - 6}" text-anchor="${anchor}">${esc(fmtAxisTime(ts, span))}</text>`);
    }

    if (state.metrics.cpu) {
      runs.forEach((r) => {
        if (r.length < 2) return;
        const line = r.map((p, i) => `${i === 0 ? 'M' : 'L'}${xOf(p.t).toFixed(1)} ${yOf(p.cpu).toFixed(1)}`).join(' ');
        const area = `${line} L${xOf(r[r.length - 1].t).toFixed(1)} ${yOf(0).toFixed(1)} L${xOf(r[0].t).toFixed(1)} ${yOf(0).toFixed(1)} Z`;
        parts.push(`<path d="${area}" fill="url(#chartCpuFill)" stroke="none"></path>`);
      });
    }

    METRIC_ORDER.forEach((k) => {
      if (!state.metrics[k]) return;
      const color = METRICS[k].color;
      runs.forEach((r) => {
        if (r.length < 2) return;
        const line = r.map((p, i) => `${i === 0 ? 'M' : 'L'}${xOf(p.t).toFixed(1)} ${yOf(p[k]).toFixed(1)}`).join(' ');
        parts.push(`<path class="chart-line" d="${line}" stroke="${color}"></path>`);
      });
      if (points.length <= 12) {
        points.forEach((p) => {
          parts.push(`<circle class="chart-dot" cx="${xOf(p.t).toFixed(1)}" cy="${yOf(p[k]).toFixed(1)}" r="${points.length === 1 ? 4.4 : 2.7}" fill="#ffffff" stroke="${color}"></circle>`);
        });
      } else {
        // Isolated points separated by an outage gap still deserve a dot.
        runs.forEach((r) => {
          if (r.length !== 1) return;
          const p = r[0];
          parts.push(`<circle cx="${xOf(p.t).toFixed(1)}" cy="${yOf(p[k]).toFixed(1)}" r="2.6" fill="${color}" stroke="none"></circle>`);
        });
      }
    });

    parts.push(`<rect x="${pad.l}" y="${pad.t}" width="${plotW}" height="${plotH}" fill="transparent"></rect>`);
    parts.push(`<rect id="chart-select" class="chart-select" x="${pad.l}" y="${pad.t}" width="0" height="${plotH}" visibility="hidden"></rect>`);
    parts.push(`<line id="chart-cross" class="chart-cross" x1="0" x2="0" y1="${pad.t}" y2="${pad.t + plotH}" visibility="hidden"></line>`);
    activeKeys.forEach((k) => {
      parts.push(`<circle class="chart-marker-${k}" cx="0" cy="0" r="4.3" fill="#ffffff" stroke="${METRICS[k].color}" stroke-width="2.2" visibility="hidden"></circle>`);
    });
    parts.push('</svg>');

    canvas.innerHTML = parts.join('');
    const cross = canvas.querySelector('#chart-cross');
    const selRect = canvas.querySelector('#chart-select');
    const hintEl = document.querySelector('.chart-hint');
    const baseHint = hintEl ? hintEl.textContent : '';
    let drag = null;

    const restoreHint = () => {
      if (hintEl && hintEl.textContent !== baseHint) hintEl.textContent = baseHint;
    };

    const hide = () => {
      tip.classList.remove('show');
      if (cross) cross.setAttribute('visibility', 'hidden');
      activeKeys.forEach((k) => {
        const mk = canvas.querySelector(`.chart-marker-${k}`);
        if (mk) mk.setAttribute('visibility', 'hidden');
      });
    };

    const show = (ev) => {
      const rect = wrap.getBoundingClientRect();
      const px = ev.clientX - rect.left;
      if (px < pad.l - 8 || px > W - pad.r + 8) {
        hide();
        return;
      }
      const targetT = since + clamp((px - pad.l) / plotW, 0, 1) * span;
      let best = 0;
      let bestDist = Infinity;
      for (let i = 0; i < points.length; i++) {
        const d = Math.abs(points[i].t - targetT);
        if (d < bestDist) {
          bestDist = d;
          best = i;
        }
      }
      const p = points[best];
      const cx = xOf(p.t);
      if (cross) {
        cross.setAttribute('visibility', 'visible');
        cross.setAttribute('x1', cx.toFixed(1));
        cross.setAttribute('x2', cx.toFixed(1));
      }
      activeKeys.forEach((k) => {
        const mk = canvas.querySelector(`.chart-marker-${k}`);
        if (mk) {
          mk.setAttribute('visibility', 'visible');
          mk.setAttribute('cx', cx.toFixed(1));
          mk.setAttribute('cy', yOf(p[k]).toFixed(1));
        }
      });
      const rows = activeKeys
        .map((k) => `<div class="tt-row"><span class="tt-name"><span class="tt-dot ${k}"></span>${METRICS[k].label}</span><span class="tt-val">${fmt1(p[k])}%</span></div>`)
        .join('');
      tip.innerHTML = `<div class="tt-time">${esc(fmtTipTime(p.t, span))}</div>${rows}`;
      tip.classList.add('show');
      const tw = tip.offsetWidth || 160;
      let left = cx + 14;
      if (left + tw > W - 4) left = cx - tw - 14;
      if (left < 4) left = 4;
      tip.style.left = `${Math.round(left)}px`;
    };

    const pxAt = (ev) => ev.clientX - wrap.getBoundingClientRect().left;
    const plotX = (px) => clamp(px, pad.l, W - pad.r);
    const timeAt = (px) => since + ((plotX(px) - pad.l) / plotW) * span;

    const endDrag = (ev, cancelled) => {
      if (!drag || drag.pointerId !== ev.pointerId) return;
      const d = drag;
      drag = null;
      try {
        wrap.releasePointerCapture(ev.pointerId);
      } catch (e) {
        /* ignore */
      }
      if (selRect) selRect.setAttribute('visibility', 'hidden');
      restoreHint();
      if (cancelled) return;
      if (!d.active) {
        show(ev);
        return;
      }
      const endX = pxAt(ev);
      const x1 = plotX(Math.min(d.startX, endX));
      const x2 = plotX(Math.max(d.startX, endX));
      if (x2 - x1 < 8) return;
      const fromT = Math.round(since + ((x1 - pad.l) / plotW) * span);
      const toT = Math.round(since + ((x2 - pad.l) / plotW) * span);
      if (toT - fromT < 30) return;
      if (fromT <= since && toT >= until) return;
      applyZoom(fromT, toT);
    };

    wrap.onpointerdown = (ev) => {
      if (ev.pointerType === 'mouse' && ev.button !== 0) return;
      const px = pxAt(ev);
      if (px < pad.l || px > W - pad.r) return;
      drag = { startX: px, pointerId: ev.pointerId, active: false };
      try {
        wrap.setPointerCapture(ev.pointerId);
      } catch (e) {
        /* ignore */
      }
    };
    wrap.onpointermove = (ev) => {
      const px = pxAt(ev);
      if (drag && drag.pointerId === ev.pointerId) {
        if (!drag.active && Math.abs(px - drag.startX) >= 6) {
          drag.active = true;
          hide();
        }
        if (drag.active) {
          const a = plotX(Math.min(drag.startX, px));
          const b = plotX(Math.max(drag.startX, px));
          if (selRect) {
            selRect.setAttribute('x', a.toFixed(1));
            selRect.setAttribute('width', Math.max(0, b - a).toFixed(1));
            selRect.setAttribute('visibility', 'visible');
          }
          if (hintEl) hintEl.textContent = `Release to zoom · ${fmtWindowShort(timeAt(a), timeAt(b))}`;
          if (ev.cancelable) ev.preventDefault();
          return;
        }
        return;
      }
      show(ev);
    };
    wrap.onpointerup = (ev) => endDrag(ev, false);
    wrap.onpointercancel = (ev) => endDrag(ev, true);
    wrap.onpointerleave = () => {
      if (!drag) hide();
    };
    wrap.ondblclick = () => {
      if (state.seriesRange === 'custom') resetZoom();
    };
  };

  draw();
  if (typeof ResizeObserver !== 'undefined') {
    state.chartRO = new ResizeObserver(() => draw());
    state.chartRO.observe(wrap);
  }
}

/* ---------- sidebar & shell ---------- */
function sidebarHTML() {
  const route = state.route;
  const ov = state.overview;
  const devices = (ov && ov.devices) || [];
  const settings = ov && ov.settings;
  const version = state.version || (ov && ov.version) || '';

  const machines = devices.length
    ? devices
        .map((d) => {
          const active = route.name === 'device' && route.id === d.id;
          const val = d.latest ? `${Math.round(d.latest.cpu)}%` : '—';
          return `<a class="side-machine${active ? ' active' : ''}" href="/devices/${encodeURIComponent(d.id)}" data-link><span class="side-dot ${d.status}"></span><span class="side-mname">${esc(d.name)}</span><span class="side-mval">${val}</span></a>`;
        })
        .join('')
    : `<div class="side-empty">${ov ? 'No machines yet.' : 'Loading…'}</div>`;

  return `
  <div class="side-inner">
    <a class="brand" href="/" data-link aria-label="Vitals home">
      <span class="brand-mark">${icon('pulse')}</span>
      <span class="brand-name">Vitals</span>
    </a>
    <nav class="side-nav" aria-label="Main">
      <a class="nav-item${route.name === 'overview' ? ' active' : ''}" href="/" data-link>${icon('grid', 'icon-sm')}<span>Overview</span></a>
    </nav>
    <div class="side-section-head"><span>Machines</span><span class="side-count">${devices.length}</span></div>
    <div class="side-machines">${machines}</div>
    <div class="side-foot">
      <a class="nav-item${route.name === 'settings' ? ' active' : ''}" href="/settings" data-link>${icon('sliders', 'icon-sm')}<span>Settings</span></a>
      <button type="button" class="side-signout" data-action="logout"><span>Sign out</span></button>
      <div class="side-hub">
        <div class="side-hub-row"><span class="live-dot"></span><span>Hub online</span><span class="side-hub-ver">${version ? `v${esc(version)}` : 'v—'}</span></div>
        <div class="side-hub-meta">${settings ? `Reports every ${intervalShort(settings.interval_seconds)} · SQLite` : 'Connecting…'}</div>
      </div>
    </div>
  </div>`;
}

function renderSidebar() {
  const el = document.getElementById('sidebar');
  if (el) el.innerHTML = sidebarHTML();
}

function renderShell() {
  const app = document.getElementById('app');
  document.body.classList.remove('modal-open');
  app.innerHTML = `
  <div class="app-shell">
    <div class="sidebar-scrim" id="sidebar-scrim" data-action="close-sidebar"></div>
    <aside class="sidebar" id="sidebar" aria-label="Primary navigation"></aside>
    <header class="mobile-bar">
      <div class="mobile-bar-left">
        <button type="button" class="icon-btn" data-action="toggle-sidebar" aria-label="Open navigation">${icon('menu')}</button>
        <a class="brand" href="/" data-link aria-label="Vitals home"><span class="brand-mark">${icon('pulse')}</span><span class="brand-name">Vitals</span></a>
      </div>
      <div class="mobile-bar-right">
        <button type="button" class="icon-btn" data-action="refresh-page" aria-label="Refresh">${icon('refresh')}</button>
        <button type="button" class="icon-btn" data-action="add-device" aria-label="Add machine">${icon('plus')}</button>
      </div>
    </header>
    <div class="main">
      <main class="main-inner" id="view"></main>
    </div>
  </div>`;
  renderSidebar();
}

function loadingHTML(label) {
  return `<div class="view-loading"><span class="spinner" aria-hidden="true"></span><p>${esc(label)}…</p></div>`;
}

/* ---------- overview view ---------- */
function sparklineSVG(values, muted) {
  const nums = Array.isArray(values) ? values.map(Number).filter(Number.isFinite) : [];
  if (!nums.length) return `<div class="spark-empty">No history in the last hour</div>`;
  const series = nums.length === 1 ? [nums[0], nums[0]] : nums;
  const W = 600;
  const H = 46;
  const px = 3;
  const py = 5;
  let lo = Math.min(...series);
  let hi = Math.max(...series);
  if (hi - lo < 6) {
    const mid = (hi + lo) / 2;
    lo = mid - 4;
    hi = mid + 4;
  }
  const pad = (hi - lo) * 0.14;
  lo -= pad;
  hi += pad;
  const stepX = (W - px * 2) / (series.length - 1);
  const pts = series.map((v, i) => [px + i * stepX, H - py - ((v - lo) / (hi - lo)) * (H - py * 2)]);
  const line = pts.map((p, i) => `${i === 0 ? 'M' : 'L'}${p[0].toFixed(1)} ${p[1].toFixed(1)}`).join(' ');
  const area = `${line} L${pts[pts.length - 1][0].toFixed(1)} ${H} L${pts[0][0].toFixed(1)} ${H} Z`;
  return `<svg class="spark${muted ? ' spark-muted' : ''}" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" aria-hidden="true"><path class="spark-area" d="${area}"></path><path class="spark-line" d="${line}"></path></svg>`;
}

function metricBlock(label, value, metricClass) {
  const val = Number(value) || 0;
  const hot = val >= 90 ? ' bar-danger' : '';
  return `<div class="metric ${metricClass}${hot}">
    <div class="metric-label"><span class="mdot"></span>${label}</div>
    <div class="metric-value">${Math.round(val)}<span class="unit">%</span></div>
    <div class="metric-bar">${meterSVG(clamp(val, 0, 100))}</div>
  </div>`;
}

function deviceHead(d, status) {
  return `<div class="device-head">
    <div class="device-icon">${icon(glyphFor(d))}</div>
    <div class="device-title"><h3 class="device-name">${esc(d.name)}</h3><div class="device-os">${esc(d.os || d.hostname || 'Linux')}</div></div>
    ${statusPill(status)}
  </div>`;
}

function pendingCard(d) {
  return `<a class="device-card is-pending" href="/devices/${encodeURIComponent(d.id)}" data-link aria-label="Open ${esc(d.name)}">
    ${deviceHead(d, 'pending')}
    <div class="notice-box">
      <div class="notice-title">Waiting for first check-in</div>
      <div class="notice-text"><span class="js-ago" data-ts="${d.created_at}" data-prefix="Enrolled">Enrolled ${fmtAgo(d.created_at, serverNow())}</span>. It should report within ${intervalShort(d.interval_seconds)}.</div>
    </div>
    <div class="device-foot"><span>Check-in interval: ${intervalShort(d.interval_seconds)}</span><span class="device-seen">Details ${icon('arrowRight', 'icon-xs')}</span></div>
  </a>`;
}

function noDataCard(d) {
  const offline = d.status === 'offline';
  const now = serverNow();
  const prefix = offline ? 'Last seen' : 'Last report';
  const seenTs = d.last_seen || d.created_at;
  return `<a class="device-card${offline ? ' is-offline' : ''}" href="/devices/${encodeURIComponent(d.id)}" data-link aria-label="Open ${esc(d.name)}">
    ${deviceHead(d, d.status)}
    <div class="notice-box">
      <div class="notice-title">No metrics in the retention window</div>
      <div class="notice-text">Its last report is older than the history this hub keeps. Charts will fill in again when the machine checks back in.</div>
    </div>
    <div class="device-foot"><span>Check-in interval: ${intervalShort(d.interval_seconds)}</span><span class="device-seen"><span class="js-ago" data-ts="${seenTs}" data-prefix="${prefix}">${prefix} ${fmtAgo(seenTs, now)}</span>${icon('arrowRight', 'icon-xs')}</span></div>
  </a>`;
}

function deviceCard(d) {
  if (d.status === 'pending') return pendingCard(d);
  if (!d.latest) return noDataCard(d);
  const l = d.latest;
  const offline = d.status === 'offline';
  const now = serverNow();
  const seenTs = d.last_seen || l.ts;
  const prefix = offline ? 'Last seen' : 'Seen';
  return `<a class="device-card${offline ? ' is-offline' : ''}" href="/devices/${encodeURIComponent(d.id)}" data-link aria-label="Open ${esc(d.name)}">
    ${deviceHead(d, d.status)}
    <div class="device-metrics">
      ${metricBlock('CPU', l.cpu, 'm-cpu')}
      ${metricBlock('Memory', l.mem, 'm-mem')}
      ${metricBlock('Disk', l.disk, 'm-disk')}
    </div>
    <div class="device-spark">${sparklineSVG(d.spark && d.spark.cpu, offline)}</div>
    <div class="device-foot">
      <span>Load ${Number(l.load1 || 0).toFixed(2)} · ${l.cores || 0} cores</span>
      <span class="device-seen"><span class="js-ago" data-ts="${seenTs}" data-prefix="${prefix}">${prefix} ${fmtAgo(seenTs, now)}</span>${icon('arrowRight', 'icon-xs')}</span>
    </div>
  </a>`;
}

function fleetAverages(ov) {
  const list = ov.devices.filter((d) => d.status === 'online' && d.latest);
  if (!list.length) return { n: 0, cpu: null, mem: null, disk: null };
  const sum = (key) => list.reduce((acc, d) => acc + (Number(d.latest[key]) || 0), 0) / list.length;
  return { n: list.length, cpu: sum('cpu'), mem: sum('mem'), disk: sum('disk') };
}

function fleetSubtitle(ov) {
  const s = ov.summary;
  if (!s.total) return 'Add your first machine to start monitoring.';
  const parts = [];
  if (s.online === s.total) parts.push(s.total === 1 ? '1 machine online.' : `All ${s.total} machines online.`);
  else parts.push(`${s.online} of ${s.total} online.`);
  if (s.offline) parts.push(`${s.offline} offline.`);
  if (s.pending) parts.push(`${s.pending} waiting for first report.`);
  return parts.join(' ');
}

function summaryTile(extraClass, label, value, n, note) {
  const has = value != null;
  return `<div class="summary-tile ${extraClass}">
    <div class="summary-label">${label}</div>
    <div class="summary-value">${has ? fmt1(value) : '—'}${has ? '<span class="unit">%</span>' : ''}</div>
    <div class="summary-bar">${meterSVG(has ? value : 0)}</div>
    <div class="summary-foot">${esc(note || (n ? `Average of ${n} online ${n === 1 ? 'machine' : 'machines'}` : 'No machines reporting'))}</div>
  </div>`;
}

function emptyStateHTML() {
  return `<div class="empty-state">
    <div class="empty-icon">${icon('server', 'icon-lg')}</div>
    <h3>No machines yet</h3>
    <p>Install the agent on a VM, server or Android phone. It enrolls itself and appears here after its first report.</p>
    <button type="button" class="btn btn-primary" data-action="add-device">${icon('plus', 'icon-sm')} Add machine</button>
  </div>`;
}

function renderOverview() {
  const view = document.getElementById('view');
  const ov = state.overview;
  if (!view || !ov) return;
  const s = ov.summary;
  const avg = fleetAverages(ov);
  const cards = ov.devices.length ? ov.devices.map(deviceCard).join('') : emptyStateHTML();
  const counts = [`${s.online} online`];
  if (s.offline) counts.push(`${s.offline} offline`);
  if (s.pending) counts.push(`${s.pending} waiting`);
  view.innerHTML = `
  <div class="page-head">
    <div>
      <h1 class="page-title">Overview</h1>
      <p class="page-sub">${esc(fleetSubtitle(ov))}</p>
    </div>
    <div class="head-actions">
      <span class="sync-status js-live-pill" title="Refreshes automatically"><span class="live-dot"></span><span class="js-sync">Live · synced just now</span></span>
      <button type="button" class="btn btn-primary" data-action="add-device">${icon('plus', 'icon-sm')} Add machine</button>
    </div>
  </div>
  <section class="summary-grid" aria-label="Fleet summary">
    <div class="summary-tile summary-online">
      <div class="summary-label">Machines online</div>
      <div class="summary-value">${s.online}<span class="summary-slash">/</span><span class="summary-total">${s.total}</span></div>
      <div class="summary-foot">${esc(counts.join(' · '))}</div>
    </div>
    ${summaryTile('m-cpu', 'Average CPU', avg.cpu, avg.n)}
    ${summaryTile('m-mem', 'Average memory', avg.mem, avg.n)}
    ${summaryTile('m-disk', 'Average disk', avg.disk, avg.n)}
  </section>
  <section aria-labelledby="machines-title">
    <div class="section-head">
      <h2 class="section-title" id="machines-title">Machines</h2>
      <span class="section-meta">${ov.devices.length} ${ov.devices.length === 1 ? 'machine' : 'machines'} · reports every ${intervalShort(ov.settings.interval_seconds)}</span>
    </div>
    <div class="device-grid">${cards}</div>
  </section>`;
  tickSyncLabel();
}

function renderOverviewError(err) {
  const view = document.getElementById('view');
  if (!view) return;
  view.innerHTML = `<div class="error-state"><div class="err-icon">${icon('alert', 'icon-lg')}</div><h3>Could not load machines</h3><p>${esc(err && err.message ? err.message : 'Something went wrong while talking to the hub.')}</p><button type="button" class="btn btn-primary" data-action="retry-route">${icon('refresh', 'icon-sm')} Try again</button></div>`;
}

function renderNotFound(title, description) {
  const view = document.getElementById('view');
  if (!view) return;
  view.innerHTML = `<div class="error-state"><div class="err-icon">${icon('alert', 'icon-lg')}</div><h3>${esc(title)}</h3><p>${esc(description)}</p><a class="btn btn-primary" href="/" data-link>${icon('arrowLeft', 'icon-sm')} Back to machines</a></div>`;
}

function renderSimpleError(title, err) {
  const view = document.getElementById('view');
  if (!view) return;
  view.innerHTML = `<div class="error-state"><div class="err-icon">${icon('alert', 'icon-lg')}</div><h3>${esc(title)}</h3><p>${esc(err && err.message ? err.message : 'Something went wrong.')}</p><button type="button" class="btn btn-primary" data-action="retry-route">${icon('refresh', 'icon-sm')} Try again</button></div>`;
}

/* ---------- device detail view ---------- */
function metricCard(metricClass, label, iconName, valueHTML, sub, barPct, danger) {
  return `<div class="metric-card ${metricClass}${danger ? ' bar-danger' : ''}">
    <div class="metric-card-head"><span class="metric-card-label">${label}</span>${icon(iconName, 'metric-card-icon')}</div>
    <div class="metric-card-value">${valueHTML}</div>
    <div class="metric-card-track">${meterSVG(barPct)}</div>
    <div class="metric-card-sub">${sub}</div>
  </div>`;
}

function processTableHTML(latest) {
  const offline = state.deviceData && state.deviceData.device.status === 'offline';
  const rows = latest ? (state.procTab === 'cpu' ? latest.top_cpu : latest.top_mem) || [] : [];
  if (!rows.length) {
    return `<div class="proc-empty">${latest ? 'No process data in the last report.' : offline ? 'No process data — its last report is older than the retention window.' : 'Process data arrives with the first report.'}</div>`;
  }
  return `<div class="proc-table-wrap"><table class="proc-table">
    <thead><tr><th>Process</th><th>PID</th><th>CPU</th><th>Memory</th></tr></thead>
    <tbody>${rows
      .map(
        (p, i) => `<tr>
          <td><div class="proc-name-cell"><span class="proc-rank">${i + 1}</span><span class="proc-name" title="${esc(p.name)}">${esc(p.name)}</span></div></td>
          <td class="proc-pid">${Number(p.pid) || '—'}</td>
          <td class="proc-num">${fmt1(p.cpu)}%</td>
          <td class="proc-num">${fmtBytes(p.mem)}</td>
        </tr>`
      )
      .join('')}</tbody>
  </table></div>`;
}

function renderDevicePage() {
  const view = document.getElementById('view');
  const data = state.deviceData;
  if (!view || !data) return;
  const d = data.device;
  const l = d.latest;
  const now = serverNow();
  const offline = d.status === 'offline';
  document.title = `${d.name} · Vitals`;

  const metaParts = [];
  if (d.hostname) metaParts.push(`<span class="meta-item">${esc(d.hostname)}</span>`);
  if (d.os) metaParts.push(`<span class="meta-item">${esc(d.os)}</span>`);
  if (d.kernel) metaParts.push(`<span class="meta-item mono">${esc(d.kernel)}</span>`);
  if (d.arch) metaParts.push(`<span class="meta-item mono">${esc(d.arch)}</span>`);
  const seenTs = d.last_seen || d.created_at;
  const seenPrefix = offline ? 'Last seen' : d.last_seen ? 'Seen' : 'Enrolled';
  const metaHTML = metaParts.join('') + `<span class="meta-item seen-note${offline ? ' is-offline' : ''}">${icon('clock', 'icon-xs')}<span class="js-ago" data-ts="${seenTs}" data-prefix="${seenPrefix}">${seenPrefix} ${fmtAgo(seenTs, now)}</span></span>`;

  const cards = l
    ? [
        metricCard('m-cpu', 'CPU', 'cpu', `${fmt1(l.cpu)}<span class="unit">%</span>`, `${l.cores || 0} ${l.cores === 1 ? 'core' : 'cores'}`, l.cpu, l.cpu >= 90),
        metricCard('m-mem', 'Memory', 'memory', `${fmt1(l.mem)}<span class="unit">%</span>`, `${fmtBytes(l.mem_used)} of ${fmtBytes(l.mem_total)}`, l.mem, l.mem >= 90),
        metricCard('m-disk', 'Disk', 'disk', `${fmt1(l.disk)}<span class="unit">%</span>`, `${fmtBytes(l.disk_used)} of ${fmtBytes(l.disk_total)} · root`, l.disk, l.disk >= 90),
        metricCard('m-load', 'Load average', 'gauge', `${Number(l.load1 || 0).toFixed(2)}`, `${l.cores || 0} ${l.cores === 1 ? 'core' : 'cores'} · 1 min`, l.cores ? (l.load1 / l.cores) * 100 : 0, false),
      ].join('')
    : [
        metricCard('m-cpu', 'CPU', 'cpu', '—', offline ? 'No data in the retention window' : 'Waiting for the first report', 0, false),
        metricCard('m-mem', 'Memory', 'memory', '—', offline ? 'No data in the retention window' : 'Waiting for the first report', 0, false),
        metricCard('m-disk', 'Disk', 'disk', '—', offline ? 'No data in the retention window' : 'Waiting for the first report', 0, false),
        metricCard('m-load', 'Load average', 'gauge', '—', offline ? 'No data in the retention window' : 'Waiting for the first report', 0, false),
      ].join('');

  const zoomed = state.seriesRange === 'custom' && !!state.customWindow;
  const rangeButtons = state.ranges
    .map((r) => `<button type="button" class="${!zoomed && state.seriesRange === r.key ? 'active' : ''}" data-action="range" data-range="${esc(r.key)}" aria-pressed="${!zoomed && state.seriesRange === r.key}" title="Last ${esc(r.label)}">${esc(r.label)}</button>`)
    .join('');
  const zoomBar = zoomed
    ? `<div class="zoom-bar"><span class="zoom-label">Zoomed to ${esc(fmtWindowLong(state.customWindow.from, state.customWindow.to))}</span><button type="button" class="link-btn" data-action="reset-zoom">${icon('x', 'icon-xs')} Reset zoom</button></div>`
    : '';
  const toggles = METRIC_ORDER.map((k) => `<button type="button" class="mtoggle${state.metrics[k] ? '' : ' off'}" data-action="metric-toggle" data-metric="${k}" aria-pressed="${state.metrics[k]}"><span class="mdot"></span>${METRICS[k].label}</button>`).join('');
  const procTabs = `<div class="seg seg-sm" role="tablist" aria-label="Process ordering"><button type="button" class="${state.procTab === 'cpu' ? 'active' : ''}" data-action="proc-tab" data-tab="cpu" role="tab" aria-selected="${state.procTab === 'cpu'}">By CPU</button><button type="button" class="${state.procTab === 'mem' ? 'active' : ''}" data-action="proc-tab" data-tab="mem" role="tab" aria-selected="${state.procTab === 'mem'}">By memory</button></div>`;

  const intervalTag = d.interval_override != null ? '<span class="info-tag custom">custom</span>' : '<span class="info-tag">fleet default</span>';
  const retentionTag = d.retention_override != null ? '<span class="info-tag custom">custom</span>' : '<span class="info-tag">fleet default</span>';
  const retentionText = retentionLabel(d.retention_days);
  const infoRows = [
    ['Hostname', esc(d.hostname || '—'), true],
    ['Operating system', esc(d.os || '—'), false],
    ['Kernel', esc(d.kernel || '—'), true],
    ['Architecture', esc(d.arch || '—'), true],
    ['Agent version', d.agent_version ? `v${esc(d.agent_version)}` : '—', true],
    ['Uptime', l ? fmtUptime(l.uptime) : '—', false],
    ['CPU cores', l && l.cores ? esc(String(l.cores)) : '—', false],
    ['Last IP', esc(d.last_ip || '—'), true],
    ['Enrolled', esc(fmtDate(d.created_at)), false],
    ['Check-in interval', `Every ${secWords(d.interval_seconds)} ${intervalTag}`, false],
    ['History kept', `${esc(retentionText)} ${retentionTag}`, false],
  ]
    .map(([k, v, mono]) => `<div class="info-row"><dt>${k}</dt><dd${mono ? ' class="mono"' : ''}>${v}</dd></div>`)
    .join('');

  const pendingBanner = d.status === 'pending'
    ? `<div class="pending-banner">
        <div><strong>Waiting for the first report</strong><p>Run the install command for ${esc(d.name)} on the machine and paste its enrollment key when prompted. Generating a new command replaces the old key and revokes any previous agent token.</p></div>
        <button type="button" class="btn btn-secondary btn-sm" data-action="install-command-existing" data-device-id="${esc(d.id)}">${icon('terminal', 'icon-xs')} Generate install command</button>
      </div>`
    : '';

  view.innerHTML = `
  <a class="back-link" href="/" data-link>${icon('arrowLeft', 'icon-xs')} All machines</a>
  <div class="detail-head">
    <div>
      <div class="detail-title-row">
        <h1 class="page-title">${esc(d.name)}</h1>
        ${statusPill(d.status)}
      </div>
      <div class="detail-meta">${metaHTML}</div>
    </div>
    <div class="detail-actions">
      <span class="sync-status js-live-pill" title="Refreshes automatically"><span class="live-dot"></span><span class="js-sync">Live · synced just now</span></span>
      <button type="button" class="btn btn-secondary btn-sm" data-action="edit-device">${icon('edit', 'icon-xs')} Edit</button>
      <button type="button" class="btn btn-secondary btn-sm btn-icon-only btn-danger-ghost" data-action="remove-device" aria-label="Remove ${esc(d.name)}" title="Remove machine">${icon('trash', 'icon-sm')}</button>
    </div>
  </div>
  ${pendingBanner}

  <section class="metric-cards" aria-label="Latest metrics">${cards}</section>

  <section class="panel chart-card" aria-labelledby="activity-title">
    <div class="chart-head">
      <div>
        <h2 class="panel-title" id="activity-title">Activity</h2>
        <p class="chart-sub">CPU, memory and disk utilization${offline ? ' · last known values' : ''}</p>
      </div>
      <div class="seg range-seg" role="group" aria-label="Time range">${rangeButtons}</div>
    </div>
    <div class="chart-toolbar">
      <div class="metric-toggles" role="group" aria-label="Visible metrics">${toggles}</div>
      <span class="chart-hint">${zoomed ? 'Drag to zoom further · double-click to reset' : 'Hover for values · drag to zoom'}</span>
    </div>
    ${zoomBar}
    <div class="chart-wrap" id="chart-wrap">
      <div class="chart-canvas" id="chart-canvas"></div>
      <div class="chart-tooltip" id="chart-tip" role="status" aria-live="off"></div>
    </div>
  </section>

  <div class="detail-grid">
    <section class="panel process-card" aria-label="Top processes">
      <div class="panel-head">
        <h2 class="panel-title">Top processes</h2>
        ${procTabs}
      </div>
      ${processTableHTML(l)}
    </section>
    <section class="panel info-card" aria-label="Machine details">
      <div class="panel-head"><h2 class="panel-title">Machine</h2></div>
      <dl class="info-list">${infoRows}</dl>
    </section>
  </div>`;

  tickSyncLabel();
  initChart();
}

/* ---------- settings view ---------- */
function uniqueSorted(nums) {
  return Array.from(new Set(nums.map(Number))).sort((a, b) => a - b);
}

function renderSettings() {
  const view = document.getElementById('view');
  const s = state.settings;
  if (!view || !s) return;
  document.title = 'Settings · Vitals';
  const missesOptions = uniqueSorted([2, 3, 4, 5, 6, 8, 10, s.offline_after_misses]);
  // 0 is Forever; finite presets keep the existing options and any saved value.
  const retentionOptions = uniqueSorted([0, 7, 14, 30, 60, 90, 180, 365, s.retention_days]);
  const presets = [
    [10, '10s'],
    [30, '30s'],
    [60, '1m'],
    [300, '5m'],
  ];

  view.innerHTML = `
  <div class="page-head">
    <div>
      <h1 class="page-title">Settings</h1>
      <p class="page-sub">Controls how often machines report, when they count as offline, and how long history is kept.</p>
    </div>
    <div class="head-actions">
      <button type="button" class="btn btn-secondary" data-action="add-device">${icon('plus', 'icon-sm')} Add machine</button>
    </div>
  </div>

  <div class="settings-grid">
    <div class="settings-col">
      <form class="panel settings-card" id="settings-form" novalidate>
        <div class="card-head">
          <h2 class="panel-title">Collection</h2>
          <p class="card-sub">Changes are saved on the hub and sent to each agent in its next report response.</p>
        </div>
        <div class="field-row">
          <div class="field-copy">
            <label class="field-title" for="interval-input">Check-in interval</label>
            <p>How often each machine sends a report. 30 seconds is a good default; lower values make the graphs more detailed.</p>
            <p class="dynamic-note" id="interval-note"></p>
          </div>
          <div class="field-control">
            <div class="input-wrap" id="interval-wrap">
              <input id="interval-input" type="number" inputmode="numeric" min="5" max="3600" step="1" value="${s.interval_seconds}" aria-describedby="interval-error">
              <span class="input-suffix">seconds</span>
            </div>
            <div class="preset-row" id="interval-presets">
              ${presets.map(([v, label]) => `<button type="button" class="preset" data-action="preset-interval" data-value="${v}">${label}</button>`).join('')}
            </div>
            <div class="field-error" id="interval-error">Enter a whole number from 5 to 3600 seconds.</div>
          </div>
        </div>
        <div class="field-row">
          <div class="field-copy">
            <label class="field-title" for="misses-select">Offline after</label>
            <p>How many missed check-ins mark a machine as offline. A few misses avoid false alarms from short network hiccups.</p>
            <p class="dynamic-note" id="offline-note"></p>
          </div>
          <div class="field-control">
            <div class="select-wrap">
              <select id="misses-select">${missesOptions.map((v) => `<option value="${v}"${v === s.offline_after_misses ? ' selected' : ''}>${v} missed check-in${v === 1 ? '' : 's'}</option>`).join('')}</select>
              ${icon('chevronDown', 'icon-xs')}
            </div>
          </div>
        </div>
        <div class="field-row">
          <div class="field-copy">
            <label class="field-title" for="retention-select">Keep history for</label>
            <p id="retention-hint">${esc(retentionHintText(s.retention_days))}</p>
          </div>
          <div class="field-control">
            <div class="select-wrap">
              <select id="retention-select">${retentionOptions.map((v) => `<option value="${v}"${v === s.retention_days ? ' selected' : ''}>${esc(retentionLabel(v))}</option>`).join('')}</select>
              ${icon('chevronDown', 'icon-xs')}
            </div>
          </div>
        </div>
        <div class="settings-actions">
          <div class="settings-note">Agents pick up changes at their next check-in. Offline machines get them when they return.</div>
          <button type="submit" class="btn btn-primary" id="settings-save" disabled>${icon('check', 'icon-sm')} Save changes</button>
        </div>
      </form>
    </div>

    <div class="settings-col right">
      <section class="panel help-card" aria-label="How interval changes reach agents">
        <h2 class="panel-title">How interval changes reach agents</h2>
        <ol class="help-steps">
          <li><span class="step-no">1</span><div><strong>You save a new interval.</strong><p>The hub stores it and increments the config version.</p></div></li>
          <li><span class="step-no">2</span><div><strong>Each agent checks in.</strong><p>Its next report response includes the current interval.</p></div></li>
          <li><span class="step-no">3</span><div><strong>The agent reschedules itself.</strong><p>No restart or extra polling. Offline machines receive the change when they return.</p></div></li>
        </ol>
        <div class="help-foot">Current config version: ${s.config_version}</div>
      </section>

      <section class="panel hub-panel" aria-label="This hub">
        <h2 class="panel-title">This hub</h2>
        <dl class="info-list compact">
          <div class="info-row"><dt>Version</dt><dd class="mono">v${esc(state.version || '0.1.0')}</dd></div>
          <div class="info-row"><dt>Storage</dt><dd>SQLite (WAL mode)</dd></div>
          <div class="info-row"><dt>Authentication</dt><dd>Admin password, signed cookie</dd></div>
        </dl>
        <div class="download-list">
          <div class="download-title">Agent binaries</div>
          <a class="download-link" href="/agent/vitals-agent-linux-amd64" download><span>vitals-agent-linux-amd64</span><span class="dl-arch">x86_64</span></a>
          <a class="download-link" href="/agent/vitals-agent-linux-arm64" download><span>vitals-agent-linux-arm64</span><span class="dl-arch">ARM64</span></a>
          <a class="download-link" href="/agent/vitals-agent-linux-armv7" download><span>vitals-agent-linux-armv7</span><span class="dl-arch">ARMv7</span></a>
        </div>
        <p class="field-hint">The install script picks the right binary automatically. All binaries are served by this hub.</p>
      </section>
    </div>
  </div>`;

  updateSettingsFormState();
}

function updateSettingsFormState() {
  const s = state.settings;
  const form = document.getElementById('settings-form');
  if (!s || !form) return;
  const input = document.getElementById('interval-input');
  const missesSel = document.getElementById('misses-select');
  const retentionSel = document.getElementById('retention-select');
  const raw = input.value.trim();
  const interval = Number(raw);
  const valid = /^\d+$/.test(raw) && Number.isInteger(interval) && interval >= 5 && interval <= 3600;
  const misses = Number(missesSel.value);
  const retention = Number(retentionSel.value);
  const retentionHint = document.getElementById('retention-hint');
  if (retentionHint) retentionHint.textContent = retentionHintText(retention);
  const wrap = document.getElementById('interval-wrap');
  const err = document.getElementById('interval-error');
  wrap.classList.toggle('invalid', !valid);
  err.classList.toggle('show', !valid && raw !== '');
  document.getElementById('interval-note').textContent = valid ? `Agents will check in every ${secWords(interval)}.` : 'Choose a whole number between 5 seconds and 1 hour.';
  document.getElementById('offline-note').textContent = valid ? `A machine is marked offline after ${misses} missed check-ins — about ${secWords(interval * misses)} of silence.` : 'Calculated from the interval and missed check-ins.';
  document.querySelectorAll('#interval-presets .preset').forEach((b) => {
    b.classList.toggle('active', valid && Number(b.dataset.value) === interval);
  });
  const dirty = valid && (interval !== s.interval_seconds || misses !== s.offline_after_misses || retention !== s.retention_days);
  const save = document.getElementById('settings-save');
  if (save) save.disabled = !dirty || !valid;
}

async function submitSettings(form) {
  const s = state.settings;
  if (!s) return;
  const raw = form.querySelector('#interval-input').value.trim();
  const interval = Number(raw);
  if (!/^\d+$/.test(raw) || interval < 5 || interval > 3600) {
    updateSettingsFormState();
    form.querySelector('#interval-input').focus();
    return;
  }
  const body = {
    interval_seconds: interval,
    offline_after_misses: Number(form.querySelector('#misses-select').value),
    retention_days: Number(form.querySelector('#retention-select').value),
  };
  const btn = document.getElementById('settings-save');
  const original = btn.innerHTML;
  btn.disabled = true;
  btn.innerHTML = '<span>Saving…</span>';
  try {
    const updated = await api('/api/settings', { method: 'PATCH', body });
    state.settings = updated;
    if (state.overview) state.overview.settings = updated;
    renderSidebar();
    renderSettings();
    showToast(`Settings saved · config v${updated.config_version}. Agents will pick it up at their next check-in.`);
  } catch (err) {
    if (err.status === 401) return;
    btn.disabled = false;
    btn.innerHTML = original;
    showToast(err.message || 'Could not save settings.', true);
  }
}

/* ---------- login view ---------- */
function renderLogin() {
  stopRouteTimers();
  closeSidebar();
  closeModal(true);
  state.route = { name: 'login' };
  document.body.classList.remove('modal-open');
  document.title = 'Sign in · Vitals';
  document.getElementById('app').innerHTML = `
  <div class="login-page">
    <div class="login-box">
      <div class="login-brand">
        <span class="brand-mark">${icon('pulse')}</span>
        <span class="brand-name">Vitals</span>
      </div>
      <section class="login-card" aria-labelledby="login-title">
        <h1 class="login-title" id="login-title">Sign in</h1>
        <p class="login-lead">Enter your admin password to open the dashboard.</p>
        <form id="login-form" class="login-form" novalidate>
          <div class="field-block">
            <label for="login-password">Password</label>
            <div class="pw-wrap">
              <input id="login-password" name="password" type="password" placeholder="Admin password" autocomplete="current-password" required>
              <button type="button" class="pw-toggle" data-action="toggle-password" data-target="login-password" aria-label="Show password" title="Show password">${icon('eye', 'icon-sm')}</button>
            </div>
          </div>
          <div class="form-error" id="login-error" role="alert">${icon('alert', 'icon-sm')}<span id="login-error-text"></span></div>
          <button class="btn btn-primary btn-block" type="submit" id="login-submit"><span>Sign in</span></button>
        </form>
      </section>
      <p class="login-foot">Your password is the <code>ADMIN_PASSWORD</code> environment variable on your hub. Changing it signs out every browser.</p>
    </div>
  </div>`;
  const pw = document.getElementById('login-password');
  if (pw) pw.focus();
}

function showLoginError(message) {
  const box = document.getElementById('login-error');
  const text = document.getElementById('login-error-text');
  if (!box || !text) return;
  text.textContent = message;
  box.classList.remove('show');
  // Restart the nudge animation.
  void box.offsetWidth;
  box.classList.add('show');
}

function hideLoginError() {
  const box = document.getElementById('login-error');
  if (box) box.classList.remove('show');
}

async function submitLogin(form) {
  const input = form.querySelector('#login-password');
  const pw = input.value;
  const btn = document.getElementById('login-submit');
  hideLoginError();
  if (!pw) {
    showLoginError('Enter your admin password.');
    input.focus();
    return;
  }
  btn.disabled = true;
  btn.innerHTML = '<span>Signing in…</span>';
  try {
    await api('/api/auth/login', { method: 'POST', body: { password: pw }, redirectOn401: false });
    state.me = { authenticated: true };
    state.overview = null;
    state.deviceData = null;
    state.settings = null;
    state.deviceId = null;
    state.syncStale = false;
    history.replaceState(null, '', '/');
    await enterApp();
  } catch (err) {
    btn.disabled = false;
    btn.innerHTML = '<span>Sign in</span>';
    if (err.status === 401) {
      showLoginError(err.message || 'Incorrect password.');
      input.focus();
      input.select();
    } else {
      showLoginError(err.message || 'Could not sign in.');
    }
  }
}

async function logout() {
  try {
    await api('/api/auth/logout', { method: 'POST', body: {}, redirectOn401: false });
  } catch (e) {
    // Even if the hub is unreachable, clear the local view.
  }
  state.me = null;
  state.overview = null;
  state.deviceData = null;
  state.settings = null;
  stopRouteTimers();
  closeSidebar();
  closeModal(true);
  history.replaceState(null, '', '/login');
  renderLogin();
  showToast('Signed out.');
}

/* ---------- data refresh loops ---------- */
async function refreshOverviewTick() {
  if (!state.me || state.route.name !== 'overview') return;
  if (document.hidden) return;
  try {
    await fetchOverview();
    setSyncTime();
    if (state.route.name === 'overview') {
      renderSidebar();
      renderOverview();
    }
  } catch (err) {
    if (err.status === 401) return;
    state.syncStale = true;
  }
}

async function refreshSidebarQuiet() {
  if (!state.me || document.hidden) return;
  try {
    await fetchOverview();
    renderSidebar();
  } catch (err) {
    if (err.status === 401) return;
  }
}

async function deviceRefreshTick() {
  if (!state.me || state.route.name !== 'device' || !state.route.id) return;
  if (document.hidden) return;
  const seq = state.routeSeq;
  const id = state.route.id;
  try {
    const ok = await loadDevice(id, seq);
    if (!ok || seq !== state.routeSeq || state.route.name !== 'device' || state.route.id !== id) return;
    setSyncTime();
    renderDevicePage();
    state.detailTicks += 1;
    if (state.detailTicks % 3 === 0) refreshSidebarQuiet();
  } catch (err) {
    if (err.status === 401 || seq !== state.routeSeq) return;
    state.syncStale = true;
  }
}

function startDeviceTimers() {
  // Only resets intervals; the chart's ResizeObserver belongs to the current view.
  clearTimers();
  startTimer(deviceRefreshTick, refreshMsForView());
}

function syncRangeButtons() {
  document.querySelectorAll('.seg [data-action="range"]').forEach((b) => {
    const active = state.seriesRange === b.dataset.range;
    b.classList.toggle('active', active);
    b.setAttribute('aria-pressed', active ? 'true' : 'false');
  });
}

async function changeRange(range) {
  if (!state.deviceData) return;
  if (!state.ranges.some((r) => r.key === range)) return;
  if (state.seriesRange === range && !state.customWindow) return;
  const seq = state.routeSeq;
  const prev = { range: state.seriesRange, custom: state.customWindow, lastPreset: state.lastPresetRange };
  state.seriesRange = range;
  state.customWindow = null;
  state.lastPresetRange = range;
  syncRangeButtons();
  try {
    const ok = await loadDevice(state.deviceData.device.id, seq);
    if (!ok || seq !== state.routeSeq) return;
    setSyncTime();
    renderDevicePage();
    startDeviceTimers();
  } catch (err) {
    if (seq !== state.routeSeq || err.status === 401) return;
    state.seriesRange = prev.range;
    state.customWindow = prev.custom;
    state.lastPresetRange = prev.lastPreset;
    try {
      await loadDevice(state.deviceData.device.id, seq);
    } catch (e) {
      /* keep previous view */
    }
    if (seq === state.routeSeq) {
      renderDevicePage();
      startDeviceTimers();
    }
    showToast(err.message || 'Could not load that range.', true);
  }
}

async function applyZoom(fromSec, toSec) {
  if (!state.deviceData) return;
  const seq = state.routeSeq;
  const prev = { range: state.seriesRange, custom: state.customWindow, lastPreset: state.lastPresetRange };
  state.seriesRange = 'custom';
  state.customWindow = { from: Math.round(fromSec), to: Math.round(toSec) };
  try {
    const ok = await loadDevice(state.deviceData.device.id, seq);
    if (!ok || seq !== state.routeSeq) return;
    setSyncTime();
    renderDevicePage();
    startDeviceTimers();
  } catch (err) {
    if (seq !== state.routeSeq || err.status === 401) return;
    state.seriesRange = prev.range;
    state.customWindow = prev.custom;
    state.lastPresetRange = prev.lastPreset;
    if (state.route.name === 'device') {
      renderDevicePage();
      startDeviceTimers();
    }
    showToast(err.message || 'Could not zoom to that window.', true);
  }
}

async function resetZoom() {
  if (!state.deviceData || state.seriesRange !== 'custom') return;
  const target = state.ranges.some((r) => r.key === state.lastPresetRange) ? state.lastPresetRange : '1h';
  await changeRange(target);
}

/* ---------- modals ---------- */
function openModal(html) {
  const root = document.getElementById('modal-root');
  if (!state.modalOpen) {
    state.lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  }
  root.innerHTML = `<div class="modal-backdrop" data-action="backdrop-close">${html}</div>`;
  document.body.classList.add('modal-open');
  state.modalOpen = true;
  const focusTarget = root.querySelector('[data-autofocus]') || root.querySelector('.modal input:not([type="hidden"]), .modal button, .modal select, .modal a[href]');
  if (focusTarget) {
    try {
      focusTarget.focus({ preventScroll: true });
    } catch (e) {
      /* ignore */
    }
  }
}

function closeModal(silent = false) {
  const root = document.getElementById('modal-root');
  if (!root) return;
  const wasOpen = state.modalOpen;
  root.innerHTML = '';
  document.body.classList.remove('modal-open');
  state.modalOpen = false;
  state.addModal = null;
  state.editModal = null;
  if (wasOpen && !silent && state.lastFocus && document.body.contains(state.lastFocus)) {
    try {
      state.lastFocus.focus({ preventScroll: true });
    } catch (e) {
      /* ignore */
    }
  }
  if (!wasOpen) state.lastFocus = null;
}

async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch (e) {
    /* fall through to the legacy path */
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.className = 'sr-only';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    ta.remove();
    return ok;
  } catch (e) {
    return false;
  }
}

function isLoopbackHost(hostname) {
  const h = (hostname || '').toLowerCase();
  return h === 'localhost' || h === '127.0.0.1' || h === '::1' || h === '[::1]' || h.endsWith('.localhost');
}

function insecureOriginNote() {
  if (window.location.protocol === 'http:' && !isLoopbackHost(window.location.hostname)) {
    return `<div class="modal-note warn">${icon('alert', 'icon-sm')}<span>This dashboard is not on HTTPS. The installer only downloads agents from HTTPS hub URLs for remote machines. Enable HTTPS on your domain before adding machines.</span></div>`;
  }
  return '';
}

// The install command never embeds the key: the installer prompts for it on
// the terminal, keeping it out of shell history and process arguments.
function installCommand(tab) {
  const origin = window.location.origin;
  if (tab === 'server') return `curl -fsSL ${origin}/install.sh | sudo sh -s -- ${origin}`;
  return `curl -fsSL ${origin}/install.sh | sh -s -- ${origin}`;
}

function osTabsHTML(tab) {
  const isServer = tab === 'server';
  return `<div class="os-tabs" role="tablist" aria-label="Operating system">
    <button type="button" class="os-tab${isServer ? ' active' : ''}" data-action="install-tab" data-tab="server" role="tab" aria-selected="${isServer}">${icon('terminal', 'icon-xs')} Linux server</button>
    <button type="button" class="os-tab${!isServer ? ' active' : ''}" data-action="install-tab" data-tab="termux" role="tab" aria-selected="${!isServer}">${icon('smartphone', 'icon-xs')} Android · Termux</button>
  </div>`;
}

function openAddDeviceModal() {
  state.addModal = { mode: 'form', tab: 'server', name: '', key: '', deviceId: '', error: '', busy: false };
  renderAddDeviceModal();
}

function renderAddDeviceModal() {
  const m = state.addModal;
  if (!m) return;
  const isServer = m.tab === 'server';

  if (m.mode === 'form') {
    openModal(`
    <div class="modal" role="dialog" aria-modal="true" aria-labelledby="add-title">
      <div class="modal-head">
        <div>
          <h2 class="modal-title" id="add-title">Add machine</h2>
          <p class="modal-desc">Each machine gets its own random enrollment key. Name it here, then run the generated command on the machine.</p>
        </div>
        <button type="button" class="modal-close" data-action="close-modal" aria-label="Close">${icon('x', 'icon-sm')}</button>
      </div>
      <form id="add-device-form" novalidate>
        <div class="modal-field">
          <label for="add-name">Machine name</label>
          <div class="input-wrap"><input id="add-name" data-autofocus type="text" maxlength="48" value="${esc(m.name)}" placeholder="${isServer ? 'my-server' : 'my-phone'}" autocomplete="off" spellcheck="false"></div>
        </div>
        <p class="field-hint">Name shown on the dashboard. Letters, numbers, spaces, dots, dashes and underscores are allowed.</p>
        ${osTabsHTML(m.tab)}
        <p class="field-error${m.error ? ' show' : ''}" id="add-error">${esc(m.error || '')}</p>
        <div class="modal-foot">
          <button type="button" class="btn btn-secondary btn-sm" data-action="close-modal">Cancel</button>
          <button type="submit" class="btn btn-primary btn-sm" id="add-submit">${icon('plus', 'icon-xs')} Create install command</button>
        </div>
      </form>
    </div>`);
    return;
  }

  const binary = isServer ? 'vitals-agent-linux-amd64' : 'vitals-agent-linux-arm64';
  openModal(`
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="add-title">
    <div class="modal-head">
      <div>
        <h2 class="modal-title" id="add-title">Install ${esc(m.name)}</h2>
        <p class="modal-desc">Run this on the machine, then paste its enrollment key when the installer asks.</p>
      </div>
      <button type="button" class="modal-close" data-action="close-modal" aria-label="Close">${icon('x', 'icon-sm')}</button>
    </div>
    <div class="key-panel">
      <div class="key-head"><span class="key-label">Enrollment key for ${esc(m.name)}</span><span class="key-once">Shown once</span></div>
      <div class="key-row">
        <code class="key-value" id="install-key-value">${esc(m.key)}</code>
        <button type="button" class="btn btn-secondary btn-sm" id="copy-key" data-action="copy-key">${icon('copy', 'icon-xs')}<span>Copy key</span></button>
      </div>
      <p class="field-hint">Unique to this machine. Only its hash is stored on the hub, and it works once for enrollment before expiring. If you close this dialog without using it, generate a new install command from the machine page.</p>
    </div>
    ${osTabsHTML(m.tab)}
    <div class="code-wrap">
      <div class="code-head">
        <span>${isServer ? 'Linux server · systemd service' : 'Android · Termux user install'}</span>
        <button type="button" class="copy-btn" id="copy-install" data-action="copy-install">${icon('copy', 'icon-xs')}<span>Copy command</span></button>
      </div>
      <pre class="code-block" id="install-command"></pre>
    </div>
    <div class="install-steps">
      <span><span class="num">1</span>Run it on the machine</span>
      <span><span class="num">2</span>Paste the key when prompted</span>
      <span><span class="num">3</span>Appears here after the first report</span>
    </div>
    <div class="modal-note">${icon('info', 'icon-sm')}<span id="install-hint"></span></div>
    ${insecureOriginNote()}
    <div class="modal-foot">
      <span class="spacer"><a class="btn btn-ghost btn-sm" href="/agent/${binary}" download>${icon('download', 'icon-xs')} Download binary instead</a></span>
      <button type="button" class="btn btn-secondary btn-sm" data-action="close-modal">Done</button>
    </div>
  </div>`);
  updateInstallModal();
}

function updateInstallModal() {
  const m = state.addModal;
  if (!m || m.mode !== 'command') return;
  const el = document.getElementById('install-command');
  if (!el) return;
  el.textContent = installCommand(m.tab);
  const hint = document.getElementById('install-hint');
  if (hint) {
    hint.textContent = m.tab === 'server'
      ? 'On a Linux server with systemd, the installer creates a dedicated vitals user, enables the service and starts the agent. Run it from an account with sudo, and paste the enrollment key when prompted.'
      : 'In Termux, the installer puts the binary in ~/.local/bin and prints the command to start it. Paste the enrollment key when prompted. For 24/7 reporting, use termux-services and disable battery optimisation for Termux.';
  }
  const copyBtn = document.getElementById('copy-install');
  if (copyBtn) {
    copyBtn.classList.remove('copied');
    copyBtn.innerHTML = `${icon('copy', 'icon-xs')}<span>Copy command</span>`;
  }
  const keyBtn = document.getElementById('copy-key');
  if (keyBtn) {
    keyBtn.classList.remove('copied');
    keyBtn.innerHTML = `${icon('copy', 'icon-xs')}<span>Copy key</span>`;
  }
}

async function submitAddDevice(form) {
  const m = state.addModal;
  if (!m || m.busy) return;
  const input = form.querySelector('#add-name');
  const errEl = document.getElementById('add-error');
  const btn = document.getElementById('add-submit');
  const showErr = (msg) => {
    m.error = msg;
    if (errEl) {
      errEl.textContent = msg;
      errEl.classList.add('show');
    }
  };
  const name = input.value.trim();
  if (!name) {
    showErr('Enter a machine name.');
    input.focus();
    return;
  }
  m.name = name;
  m.error = '';
  if (errEl) errEl.classList.remove('show');
  m.busy = true;
  btn.disabled = true;
  btn.innerHTML = '<span>Creating…</span>';
  try {
    const resp = await api('/api/devices', { method: 'POST', body: { name } });
    m.busy = false;
    m.mode = 'command';
    m.key = resp.install_key;
    m.deviceId = resp.device ? resp.device.id : '';
    m.name = resp.device ? resp.device.name : name;
    renderAddDeviceModal();
    refreshSidebarQuiet();
    if (state.route.name === 'overview') refreshOverviewTick();
  } catch (err) {
    m.busy = false;
    if (err.status === 401) return;
    btn.disabled = false;
    btn.innerHTML = `${icon('plus', 'icon-xs')} Create install command`;
    showErr(err.message || 'Could not create machine.');
    input.focus();
  }
}

// Generates a new single-use enrollment key for an existing machine. This
// revokes its current device token and returns it to the pending state.
async function generateInstallCommand(deviceId) {
  const id = deviceId || (state.deviceData && state.deviceData.device.id);
  if (!id) return;
  const tab = (state.addModal && state.addModal.tab) || 'server';
  try {
    const resp = await api(`/api/devices/${encodeURIComponent(id)}/install-key`, { method: 'POST', body: {} });
    state.addModal = { mode: 'command', tab, name: resp.device.name, key: resp.install_key, deviceId: resp.device.id, error: '', busy: false };
    if (state.deviceData && state.deviceData.device.id === resp.device.id) {
      state.deviceData.device = resp.device;
      if (resp.settings) state.deviceData.settings = resp.settings;
      if (state.route.name === 'device') renderDevicePage();
    }
    renderAddDeviceModal();
    refreshSidebarQuiet();
    if (state.route.name === 'overview') refreshOverviewTick();
  } catch (err) {
    if (err.status === 401) return;
    showToast(err.message || 'Could not create an install command.', true);
  }
}

function openEditDeviceModal() {
  const data = state.deviceData;
  if (!data) return;
  const d = data.device;
  const fleetInterval = (data.settings && data.settings.interval_seconds) || (state.settings && state.settings.interval_seconds) || 30;
  const isCustom = d.interval_override != null;
  const globalRetention = data.settings && typeof data.settings.retention_days === 'number'
    ? data.settings.retention_days
    : (state.settings && typeof state.settings.retention_days === 'number' ? state.settings.retention_days : 30);
  const hasRetentionOverride = d.retention_override != null;
  const currentRetention = hasRetentionOverride ? d.retention_override : globalRetention;
  const retentionOptions = uniqueSorted([0, 7, 14, 30, 60, 90, 180, 365, globalRetention, currentRetention]);
  state.editModal = { device: d, fleetInterval, globalRetention };
  const presets = [10, 30, 60, 300];
  openModal(`
  <div class="modal modal-sm" role="dialog" aria-modal="true" aria-labelledby="edit-title">
    <div class="modal-head">
      <div><h2 class="modal-title" id="edit-title">Edit machine</h2><p class="modal-desc">Rename this machine or give it its own check-in interval and history retention.</p></div>
      <button type="button" class="modal-close" data-action="close-modal" aria-label="Close">${icon('x', 'icon-sm')}</button>
    </div>
    <form id="edit-device-form" class="edit-form" novalidate>
      <div class="field-block">
        <label class="edit-label" for="edit-name">Machine name</label>
        <div class="input-wrap"><input id="edit-name" data-autofocus type="text" maxlength="48" value="${esc(d.name)}" autocomplete="off" spellcheck="false"></div>
      </div>
      <p class="edit-section-label">Check-in interval</p>
      <div class="choice-group">
        <label class="choice-card">
          <input type="radio" name="interval-mode" value="default"${!isCustom ? ' checked' : ''}>
          <span class="choice-radio"></span>
          <span class="choice-text"><strong>Fleet default</strong><span>Every ${secWords(fleetInterval)}. Follows future changes you make in Settings.</span></span>
        </label>
        <label class="choice-card">
          <input type="radio" name="interval-mode" value="custom"${isCustom ? ' checked' : ''}>
          <span class="choice-radio"></span>
          <span class="choice-text"><strong>Custom interval</strong><span>Just for this machine. Anywhere from 5 to 3600 seconds.</span></span>
        </label>
      </div>
      <div class="custom-interval${isCustom ? '' : ' is-disabled'}" id="custom-interval">
        <div class="input-wrap"><input id="edit-interval" type="number" inputmode="numeric" min="5" max="3600" step="1" value="${isCustom ? d.interval_override : fleetInterval}" aria-label="Custom interval in seconds"><span class="input-suffix">seconds</span></div>
        <div class="preset-row">${presets.map((v) => `<button type="button" class="preset" data-action="preset-edit-interval" data-value="${v}">${intervalShort(v)}</button>`).join('')}</div>
      </div>
      <p class="edit-section-label">History retention</p>
      <div class="choice-group">
        <label class="choice-card">
          <input type="radio" name="retention-mode" value="default"${!hasRetentionOverride ? ' checked' : ''}>
          <span class="choice-radio"></span>
          <span class="choice-text"><strong>Use global default</strong><span>Currently ${esc(retentionLabel(globalRetention))}. Follows future changes you make in Settings.</span></span>
        </label>
        <label class="choice-card">
          <input type="radio" name="retention-mode" value="custom"${hasRetentionOverride ? ' checked' : ''}>
          <span class="choice-radio"></span>
          <span class="choice-text"><strong>Custom retention</strong><span>Just for this machine. Choose Forever to never delete its reports.</span></span>
        </label>
      </div>
      <div class="custom-interval custom-retention${hasRetentionOverride ? '' : ' is-disabled'}" id="custom-retention">
        <div class="select-wrap">
          <select id="edit-retention" aria-label="History retention for this machine"${hasRetentionOverride ? '' : ' disabled'}>
            ${retentionOptions.map((v) => `<option value="${v}"${v === currentRetention ? ' selected' : ''}>${esc(retentionLabel(v))}</option>`).join('')}
          </select>
          ${icon('chevronDown', 'icon-xs')}
        </div>
      </div>
      <p class="edit-section-label">Install command</p>
      <p class="field-hint">Generate a new single-use key and command for this machine. This revokes its current agent token and returns it to “Waiting” until the agent is reinstalled with the new command.</p>
      <button type="button" class="btn btn-secondary btn-sm edit-install-btn" data-action="install-command-existing" data-device-id="${esc(d.id)}">${icon('terminal', 'icon-xs')} Generate new install command</button>
      <p class="field-error" id="edit-error"></p>
      <p class="field-hint">Interval changes take effect at the machine's next check-in. Retention changes apply at the next cleanup.</p>
      <div class="modal-foot">
        <button type="button" class="btn btn-secondary btn-sm" data-action="close-modal">Cancel</button>
        <button type="submit" class="btn btn-primary btn-sm" id="edit-save">${icon('check', 'icon-sm')} Save changes</button>
      </div>
    </form>
  </div>`);
  updateEditIntervalUI();
  updateEditRetentionUI();
}

function updateEditIntervalUI() {
  const form = document.getElementById('edit-device-form');
  if (!form) return;
  const selected = form.querySelector('input[name="interval-mode"]:checked');
  const custom = selected && selected.value === 'custom';
  const box = document.getElementById('custom-interval');
  const input = document.getElementById('edit-interval');
  if (!box || !input) return;
  box.classList.toggle('is-disabled', !custom);
  input.disabled = !custom;
  const val = Number(input.value);
  box.querySelectorAll('.preset').forEach((b) => {
    b.classList.toggle('active', custom && Number(b.dataset.value) === val);
  });
}

function updateEditRetentionUI() {
  const form = document.getElementById('edit-device-form');
  if (!form) return;
  const selected = form.querySelector('input[name="retention-mode"]:checked');
  const custom = selected && selected.value === 'custom';
  const box = document.getElementById('custom-retention');
  const select = document.getElementById('edit-retention');
  if (!box || !select) return;
  box.classList.toggle('is-disabled', !custom);
  select.disabled = !custom;
}

async function submitEditDevice(form) {
  const data = state.deviceData;
  if (!data) return;
  const d = data.device;
  const errEl = document.getElementById('edit-error');
  const btn = document.getElementById('edit-save');
  const showErr = (msg) => {
    if (!errEl) return;
    errEl.textContent = msg;
    errEl.classList.add('show');
  };
  if (errEl) errEl.classList.remove('show');
  const name = form.querySelector('#edit-name').value.trim();
  if (!name) {
    showErr('Give this machine a name.');
    form.querySelector('#edit-name').focus();
    return;
  }
  const selected = form.querySelector('input[name="interval-mode"]:checked');
  const mode = selected ? selected.value : 'default';
  let override = null;
  if (mode === 'custom') {
    const raw = form.querySelector('#edit-interval').value.trim();
    const v = Number(raw);
    if (!/^\d+$/.test(raw) || v < 5 || v > 3600) {
      showErr('Custom interval must be a whole number from 5 to 3600 seconds.');
      form.querySelector('#edit-interval').focus();
      return;
    }
    override = v;
  }
  const retentionSelected = form.querySelector('input[name="retention-mode"]:checked');
  const retentionMode = retentionSelected ? retentionSelected.value : 'default';
  let retentionOverride = null;
  if (retentionMode === 'custom') {
    const retentionSel = form.querySelector('#edit-retention');
    const v = Number(retentionSel ? retentionSel.value : NaN);
    if (!Number.isInteger(v) || v < 0 || v > 365) {
      showErr('History retention must be Forever or a whole number of days from 1 to 365.');
      if (retentionSel) retentionSel.focus();
      return;
    }
    retentionOverride = v;
  }
  const body = { name, interval_override: override, retention_override: retentionOverride };
  const original = btn.innerHTML;
  btn.disabled = true;
  btn.innerHTML = '<span>Saving…</span>';
  try {
    const resp = await api(`/api/devices/${encodeURIComponent(d.id)}`, { method: 'PATCH', body });
    data.device = resp.device;
    if (resp.settings) data.settings = resp.settings;
    closeModal();
    if (state.route.name === 'device') renderDevicePage();
    refreshSidebarQuiet();
    showToast('Machine updated. Interval changes apply at its next check-in; retention applies at the next cleanup.');
  } catch (err) {
    if (err.status === 401) return;
    btn.disabled = false;
    btn.innerHTML = original;
    showErr(err.message || 'Could not update this machine.');
  }
}

function openRemoveModal() {
  const data = state.deviceData;
  if (!data) return;
  const d = data.device;
  openModal(`
  <div class="modal modal-sm" role="dialog" aria-modal="true" aria-labelledby="remove-title">
    <div class="confirm-icon">${icon('trash', 'icon-lg')}</div>
    <div class="modal-head">
      <div>
        <h2 class="modal-title" id="remove-title">Remove ${esc(d.name)}?</h2>
        <p class="modal-desc">Its report history will be deleted and its agent token revoked. The machine itself is not touched.</p>
      </div>
      <button type="button" class="modal-close" data-action="close-modal" aria-label="Close">${icon('x', 'icon-sm')}</button>
    </div>
    <p class="field-error" id="remove-error"></p>
    <div class="modal-note warn">${icon('alert', 'icon-sm')}<span>Stop the agent on the machine first. A running agent will have its reports refused after removal and will need its state file cleared before it can enroll again.</span></div>
    <div class="modal-foot">
      <button type="button" class="btn btn-secondary btn-sm" data-action="close-modal">Cancel</button>
      <button type="button" class="btn btn-danger btn-sm" id="remove-confirm" data-action="confirm-remove">${icon('trash', 'icon-sm')} Remove machine</button>
    </div>
  </div>`);
}

async function confirmRemove() {
  const data = state.deviceData;
  const btn = document.getElementById('remove-confirm');
  if (!data || !btn) return;
  const d = data.device;
  const original = btn.innerHTML;
  btn.disabled = true;
  btn.innerHTML = '<span>Removing…</span>';
  try {
    await api(`/api/devices/${encodeURIComponent(d.id)}`, { method: 'DELETE' });
    closeModal(true);
    state.deviceData = null;
    state.deviceId = null;
    showToast(`${d.name} removed.`);
    navigate('/');
  } catch (err) {
    if (err.status === 401) return;
    btn.disabled = false;
    btn.innerHTML = original;
    const errEl = document.getElementById('remove-error');
    if (errEl) {
      errEl.textContent = err.message || 'Could not remove this machine.';
      errEl.classList.add('show');
    }
  }
}

/* ---------- routing ---------- */
async function enterApp() {
  try {
    await fetchOverview();
  } catch (err) {
    if (err.status === 401) return;
    state.overview = null;
  }
  renderShell();
  startAgoTimer();
  await handleRoute({ keepOverview: !!state.overview });
}

function navigate(path) {
  const current = location.pathname + location.search;
  if (current !== path) history.pushState(null, '', path);
  handleRoute();
}

async function handleRoute(options = {}) {
  if (!state.me) return;
  const seq = ++state.routeSeq;
  stopRouteTimers();
  closeSidebar();
  closeModal(true);

  const rawPath = location.pathname.replace(/\/+$/, '') || '/';
  let route;
  const segs = rawPath.split('/').filter(Boolean);
  if (rawPath === '/') route = { name: 'overview' };
  else if (rawPath === '/settings') route = { name: 'settings' };
  else if (rawPath === '/login') {
    history.replaceState(null, '', '/');
    route = { name: 'overview' };
  } else if (segs[0] === 'devices' && segs.length === 2) {
    let id = segs[1];
    try { id = decodeURIComponent(id); } catch (e) { /* keep raw */ }
    route = { name: 'device', id };
  } else route = { name: 'notfound', path: rawPath };

  state.route = route;
  const view = document.getElementById('view');
  if (!view) return;
  renderSidebar();

  if (route.name === 'overview') {
    document.title = 'Overview · Vitals';
    if (!options.keepOverview || !state.overview) {
      view.innerHTML = loadingHTML('Loading');
      try {
        await fetchOverview();
      } catch (err) {
        if (seq !== state.routeSeq || err.status === 401) return;
        renderOverviewError(err);
        return;
      }
    }
    if (seq !== state.routeSeq || !state.overview) return;
    setSyncTime();
    renderOverview();
    renderSidebar();
    startTimer(refreshOverviewTick, 10000);
    return;
  }

  if (route.name === 'device') {
    if (state.deviceId !== route.id) {
      state.deviceId = route.id;
      state.seriesRange = '1h';
      state.customWindow = null;
      state.lastPresetRange = '1h';
      state.ranges = DEFAULT_RANGES;
      state.viewSpan = 3600;
      state.metrics = { cpu: true, mem: true, disk: true };
      state.procTab = 'cpu';
      state.deviceData = null;
    }
    view.innerHTML = loadingHTML('Loading machine');
    try {
      await loadDevice(route.id, seq);
    } catch (err) {
      if (seq !== state.routeSeq || err.status === 401) return;
      if (err.status === 404) {
        state.deviceData = null;
        renderNotFound('Machine not found', 'It may have been removed from this hub, or the link is out of date.');
      } else {
        renderSimpleError('Could not load this machine', err);
      }
      return;
    }
    if (seq !== state.routeSeq) return;
    state.detailTicks = 0;
    setSyncTime();
    renderDevicePage();
    startDeviceTimers();
    return;
  }

  if (route.name === 'settings') {
    document.title = 'Settings · Vitals';
    view.innerHTML = loadingHTML('Loading settings');
    try {
      state.settings = await api('/api/settings');
    } catch (err) {
      if (seq !== state.routeSeq || err.status === 401) return;
      renderSimpleError('Could not load settings', err);
      return;
    }
    if (seq !== state.routeSeq) return;
    renderSettings();
    startTimer(refreshSidebarQuiet, 30000);
    return;
  }

  document.title = 'Not found · Vitals';
  renderNotFound('This page wandered off.', 'The address does not match anything on this hub.');
  startTimer(refreshSidebarQuiet, 30000);
}

/* ---------- events ---------- */
document.addEventListener('click', async (ev) => {
  const link = ev.target.closest('a[data-link]');
  if (link && ev.button === 0 && !ev.metaKey && !ev.ctrlKey && !ev.shiftKey && !ev.altKey) {
    ev.preventDefault();
    if (state.modalOpen) closeModal();
    const href = link.getAttribute('href');
    const current = location.pathname + location.search;
    if (href && href !== current) {
      history.pushState(null, '', href);
      handleRoute();
    } else {
      closeSidebar();
    }
    return;
  }

  const el = ev.target.closest('[data-action]');
  if (!el) return;

  // Clicks inside a dialog must not close it; only the backdrop itself does.
  if (el.classList.contains('modal-backdrop')) {
    if (ev.target === el) closeModal();
    return;
  }

  const action = el.dataset.action;
  switch (action) {
    case 'toggle-sidebar':
      if (state.sidebarOpen) closeSidebar(); else openSidebar();
      break;
    case 'close-sidebar':
      closeSidebar();
      break;
    case 'add-device':
      openAddDeviceModal();
      break;
    case 'close-modal':
      closeModal();
      break;
    case 'logout':
      logout();
      break;
    case 'refresh-page':
      if (state.route.name === 'overview') await refreshOverviewTick();
      else if (state.route.name === 'device') await deviceRefreshTick();
      else await handleRoute();
      break;
    case 'retry-route':
      await handleRoute();
      break;
    case 'toggle-password': {
      const input = document.getElementById(el.dataset.target);
      if (!input) break;
      const show = input.type === 'password';
      input.type = show ? 'text' : 'password';
      el.innerHTML = icon(show ? 'eyeOff' : 'eye');
      el.setAttribute('aria-label', show ? 'Hide password' : 'Show password');
      el.setAttribute('title', show ? 'Hide password' : 'Show password');
      input.focus();
      break;
    }
    case 'install-tab': {
      const m = state.addModal;
      if (!m) break;
      const tab = el.dataset.tab === 'termux' ? 'termux' : 'server';
      if (tab === m.tab) break;
      if (m.mode === 'form') {
        const input = document.getElementById('add-name');
        if (input) m.name = input.value;
        m.error = '';
      }
      m.tab = tab;
      renderAddDeviceModal();
      break;
    }
    case 'copy-install': {
      const cmdEl = document.getElementById('install-command');
      if (!cmdEl) break;
      const ok = await copyText(cmdEl.textContent);
      if (ok) {
        el.classList.add('copied');
        el.innerHTML = `${icon('check', 'icon-xs')}<span>Copied</span>`;
        showToast('Install command copied.');
      } else {
        showToast('Could not copy automatically — select the command and copy it.', true);
      }
      break;
    }
    case 'copy-key': {
      const m = state.addModal;
      if (!m || !m.key) break;
      const ok = await copyText(m.key);
      if (ok) {
        el.classList.add('copied');
        el.innerHTML = `${icon('check', 'icon-xs')}<span>Copied</span>`;
        showToast('Enrollment key copied. It will not be shown again.');
      } else {
        showToast('Could not copy automatically — select the key and copy it.', true);
      }
      break;
    }
    case 'install-command-existing':
      await generateInstallCommand(el.dataset.deviceId);
      break;
    case 'reset-zoom':
      await resetZoom();
      break;
    case 'preset-interval': {
      const input = document.getElementById('interval-input');
      if (!input) break;
      input.value = el.dataset.value;
      updateSettingsFormState();
      break;
    }
    case 'preset-edit-interval': {
      const input = document.getElementById('edit-interval');
      const radio = document.querySelector('#edit-device-form input[name="interval-mode"][value="custom"]');
      if (!input || !radio) break;
      input.value = el.dataset.value;
      radio.checked = true;
      updateEditIntervalUI();
      break;
    }
    case 'metric-toggle': {
      if (!state.deviceData) break;
      const k = el.dataset.metric;
      if (!METRICS[k]) break;
      if (state.metrics[k]) {
        const activeCount = METRIC_ORDER.filter((m) => state.metrics[m]).length;
        if (activeCount <= 1) {
          showToast('Keep at least one metric visible.');
          break;
        }
        state.metrics[k] = false;
      } else {
        state.metrics[k] = true;
      }
      const on = state.metrics[k];
      el.classList.toggle('off', !on);
      el.setAttribute('aria-pressed', on ? 'true' : 'false');
      initChart();
      break;
    }
    case 'range':
      await changeRange(el.dataset.range);
      break;
    case 'proc-tab': {
      const tab = el.dataset.tab === 'mem' ? 'mem' : 'cpu';
      if (tab === state.procTab) break;
      state.procTab = tab;
      renderDevicePage();
      break;
    }
    case 'edit-device':
      openEditDeviceModal();
      break;
    case 'remove-device':
      openRemoveModal();
      break;
    case 'confirm-remove':
      await confirmRemove();
      break;
    default:
      break;
  }
});

document.addEventListener('submit', (ev) => {
  const form = ev.target;
  if (form.id === 'login-form') {
    ev.preventDefault();
    submitLogin(form);
  } else if (form.id === 'settings-form') {
    ev.preventDefault();
    submitSettings(form);
  } else if (form.id === 'edit-device-form') {
    ev.preventDefault();
    submitEditDevice(form);
  } else if (form.id === 'add-device-form') {
    ev.preventDefault();
    submitAddDevice(form);
  }
});

document.addEventListener('input', (ev) => {
  const t = ev.target;
  if (!t || !t.id) return;
  if (t.id === 'add-name' && state.addModal) {
    state.addModal.name = t.value;
    state.addModal.error = '';
    const errEl = document.getElementById('add-error');
    if (errEl) errEl.classList.remove('show');
  } else if (t.id === 'interval-input') {
    updateSettingsFormState();
  } else if (t.id === 'edit-interval') {
    updateEditIntervalUI();
  }
});

document.addEventListener('change', (ev) => {
  const t = ev.target;
  if (!t) return;
  if (t.id === 'misses-select' || t.id === 'retention-select') {
    updateSettingsFormState();
  } else if (t.name === 'interval-mode') {
    updateEditIntervalUI();
  } else if (t.name === 'retention-mode') {
    updateEditRetentionUI();
  } else if (t.id === 'edit-interval') {
    updateEditIntervalUI();
  } else if (t.id === 'edit-retention') {
    updateEditRetentionUI();
  }
});

document.addEventListener('keydown', (ev) => {
  if (ev.key === 'Escape') {
    if (state.modalOpen) closeModal();
    else if (state.sidebarOpen) closeSidebar();
  }
});

window.addEventListener('popstate', () => {
  if (!state.me) {
    if (location.pathname !== '/login') history.replaceState(null, '', '/login');
    renderLogin();
    return;
  }
  handleRoute();
});

/* ---------- boot ---------- */
async function boot() {
  try {
    const me = await api('/api/auth/me', { redirectOn401: false });
    state.me = me && me.authenticated ? me : null;
    state.version = (me && me.version) || '';
  } catch (e) {
    state.me = null;
  }
  if (!state.me) {
    if (location.pathname !== '/login') history.replaceState(null, '', '/login');
    renderLogin();
    return;
  }
  if (location.pathname === '/login') history.replaceState(null, '', '/');
  await enterApp();
}

boot();
