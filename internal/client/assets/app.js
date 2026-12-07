// AirPane Client · Apple Glass UI + Effortless Dynamic Island HUD + Draggable Customizable Stats + Ultra-Low-Latency WebRTC

const UI_PREFS_KEY = 'airpane_ui_prefs_v1';

const DEFAULT_UI_PREFS = {
  theme: 'dark',          // "dark" | "light" | "oled"
  accent: 'blue',         // "blue" | "green" | "purple" | "orange" | "pink"
  hudMode: 'top-auto',    // "top-auto" | "top-pin" | "bottom-auto"
  hudOpacity: 82,         // 40..98
  statsStyle: 'card',     // "card" | "pill"
  statsOpacity: 78,       // 0..100 (0 = pure transparent text only!)
  statsBlur: true,
  statsSize: 'md',        // "sm" | "md" | "lg"
  statsClickThrough: false,
  statsPos: { x: 16, y: 58 },
  statsMetrics: {
    enc: true, res: true, fps: true, mbps: true,
    rtt: true, jb: true, dec: true, loss: true, mem: true,
  },
};

function loadUIPrefs() {
  try {
    const raw = localStorage.getItem(UI_PREFS_KEY);
    if (!raw) return structuredClone(DEFAULT_UI_PREFS);
    const parsed = JSON.parse(raw);
    return {
      ...DEFAULT_UI_PREFS,
      ...parsed,
      statsPos: { ...DEFAULT_UI_PREFS.statsPos, ...(parsed.statsPos || {}) },
      statsMetrics: { ...DEFAULT_UI_PREFS.statsMetrics, ...(parsed.statsMetrics || {}) },
    };
  } catch (_) {
    return structuredClone(DEFAULT_UI_PREFS);
  }
}

function saveUIPrefs() {
  try {
    localStorage.setItem(UI_PREFS_KEY, JSON.stringify(uiPrefs));
  } catch (_) {}
  try {
    if (window.clientSaveUIPrefs) {
      window.clientSaveUIPrefs(JSON.stringify({
        theme: ['dark', 'light', 'oled', 'bebop'].includes(uiPrefs.theme) ? uiPrefs.theme : 'dark',
        accent: uiPrefs.accent || 'blue',
        hud_auto_hide: uiPrefs.hudMode !== 'top-pin',
        show_stats: !!state.showStats,
        hardware_cursor: !!state.hardwareCursor,
      }));
    }
  } catch (_) {}
}

let uiPrefs = loadUIPrefs();

const state = {
  hostAddr: '',
  hostAlias: '',
  hostMAC: '',
  pin: '',
  pinEditedInOverlay: false,
  autoConnect: false,
  fromHub: false,
  viewOnly: false,
  privacyScreen: false,
  wantPrivacyOnConnect: false,
  popout: false,
  muted: false,
  displayId: 1,
  displays: [],
  hostCaps: null,
  localHasH265: false,
  fps: 60,
  bitrateKbps: 25000,
  maxHeight: 0,
  codec: 'auto',
  profile: 'office',
  captureMode: 'auto',
  fitMode: 'contain',
  hookHotkeys: true,
  hardwareCursor: true,
  remoteCursorCSS: 'default',
  showStats: false,
  gameMode: false,
  hudPinned: false,
  hudHideTimer: null,
  videoPaused: false,
  pauseTimer: null,
  manualDisconnect: false,
  reconnectTimer: null,
  reconnectAttempt: 0,
  iceWatchdogTimer: null,
  hasConnectedOnce: false,
  connGen: 0,
  sigAbort: null,
  pc: null,
  fastDC: null,
  ctrlDC: null,
  rttMs: 0,
  inflightPingAt: 0,
  hostMemMB: 0,
  encoderText: '--',
  pingTimer: null,
  statsTimer: null,
  prevBytes: 0,
  prevStatsTs: 0,
  prevPktsRecv: 0,
  prevPktsLost: 0,
  prevDecodeTime: 0,
  prevFramesDecoded: 0,
  prevJBDelay: 0,
  prevJBEmitted: 0,
  abrHighStreak: 0,
  abrCooldownUntil: 0,
  curDir: '',
  parentDir: '',
  lastMoveSent: 0,
  pendingAbs: null,
  absFlushScheduled: false,
  pendingRelDX: 0,
  pendingRelDY: 0,
  relFlushScheduled: false,
  wheelAccY: 0,
  wheelAccX: 0,
  pressedButtons: new Set(),
};

const SVG_POPOUT = `<svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/></svg>`;
const SVG_FOLDER = `<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>`;
const SVG_FILE = `<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/></svg>`;

function escHtml(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

const CODE_TO_VK = {
  Backspace: [0x08, false], Tab: [0x09, false], Enter: [0x0D, false],
  ShiftLeft: [0xA0, false], ShiftRight: [0xA1, false],
  ControlLeft: [0xA2, false], ControlRight: [0xA3, true],
  AltLeft: [0xA4, false], AltRight: [0xA5, true],
  Pause: [0x13, false], CapsLock: [0x14, false], Escape: [0x1B, false],
  Space: [0x20, false],
  PageUp: [0x21, true], PageDown: [0x22, true], End: [0x23, true], Home: [0x24, true],
  ArrowLeft: [0x25, true], ArrowUp: [0x26, true], ArrowRight: [0x27, true], ArrowDown: [0x28, true],
  PrintScreen: [0x2C, true], Insert: [0x2D, true], Delete: [0x2E, true],
  Digit0: [0x30, false], Digit1: [0x31, false], Digit2: [0x32, false], Digit3: [0x33, false], Digit4: [0x34, false],
  Digit5: [0x35, false], Digit6: [0x36, false], Digit7: [0x37, false], Digit8: [0x38, false], Digit9: [0x39, false],
  KeyA: [0x41, false], KeyB: [0x42, false], KeyC: [0x43, false], KeyD: [0x44, false], KeyE: [0x45, false],
  KeyF: [0x46, false], KeyG: [0x47, false], KeyH: [0x48, false], KeyI: [0x49, false], KeyJ: [0x4A, false],
  KeyK: [0x4B, false], KeyL: [0x4C, false], KeyM: [0x4D, false], KeyN: [0x4E, false], KeyO: [0x4F, false],
  KeyP: [0x50, false], KeyQ: [0x51, false], KeyR: [0x52, false], KeyS: [0x53, false], KeyT: [0x54, false],
  KeyU: [0x55, false], KeyV: [0x56, false], KeyW: [0x57, false], KeyX: [0x58, false], KeyY: [0x59, false], KeyZ: [0x5A, false],
  MetaLeft: [0x5B, true], MetaRight: [0x5C, true], ContextMenu: [0x5D, true],
  Numpad0: [0x60, false], Numpad1: [0x61, false], Numpad2: [0x62, false], Numpad3: [0x63, false], Numpad4: [0x64, false],
  Numpad5: [0x65, false], Numpad6: [0x66, false], Numpad7: [0x67, false], Numpad8: [0x68, false], Numpad9: [0x69, false],
  NumpadMultiply: [0x6A, false], NumpadAdd: [0x6B, false], NumpadSubtract: [0x6D, false],
  NumpadDecimal: [0x6E, false], NumpadDivide: [0x6F, true], NumpadEnter: [0x0D, true],
  F1: [0x70, false], F2: [0x71, false], F3: [0x72, false], F4: [0x73, false],
  F5: [0x74, false], F6: [0x75, false], F7: [0x76, false], F8: [0x77, false],
  F9: [0x78, false], F10: [0x79, false], F11: [0x7A, false], F12: [0x7B, false],
  NumLock: [0x90, true], ScrollLock: [0x91, false],
  Semicolon: [0xBA, false], Equal: [0xBB, false], Comma: [0xBC, false], Minus: [0xBD, false],
  Period: [0xBE, false], Slash: [0xBF, false], Backquote: [0xC0, false],
  BracketLeft: [0xDB, false], Backslash: [0xDC, false], BracketRight: [0xDD, false], Quote: [0xDE, false],
};

const binMouseBuf = new ArrayBuffer(5);
const binMouseView = new DataView(binMouseBuf);

const $ = (id) => document.getElementById(id);

function showToast(msg) {
  const t = $('toast');
  t.textContent = msg;
  t.classList.add('show');
  clearTimeout(t._timer);
  t._timer = setTimeout(() => t.classList.remove('show'), 2200);
}

const ALLOWED_CURSORS = new Set([
  'default', 'auto', 'none', 'pointer', 'text', 'move', 'wait', 'progress',
  'crosshair', 'help', 'not-allowed', 'ns-resize', 'ew-resize', 'nwse-resize',
  'nesw-resize', 'grab', 'grabbing', 'col-resize', 'row-resize', 'all-scroll',
  'zoom-in', 'zoom-out', 'copy', 'alias', 'context-menu', 'cell', 'vertical-text', 'no-drop',
]);

const MODIFIER_CODES = new Set([
  'ShiftLeft', 'ShiftRight', 'ControlLeft', 'ControlRight',
  'AltLeft', 'AltRight', 'MetaLeft', 'MetaRight',
]);

function normalizeHostAddrJS(raw) {
  let a = String(raw || '').trim()
    .replace(/：/g, ':')
    .replace(/。/g, '.')
    .replace(/^https?:\/\//i, '')
    .split(/[/?#]/)[0]
    .trim();
  if (!a || /[\s@\\]/.test(a)) return '';
  if (a.startsWith('[')) {
    const closeIdx = a.indexOf(']');
    if (closeIdx <= 1) return '';
    if (closeIdx === a.length - 1) return a + ':9477';
    if (a[closeIdx + 1] !== ':') return '';
    const p = Number(a.slice(closeIdx + 2));
    if (!Number.isInteger(p) || p < 1 || p > 65535) return '';
    return a;
  }
  const colonCount = (a.match(/:/g) || []).length;
  if (colonCount > 1) {
    // Raw unbracketed IPv6 address (e.g. "240e:3b4::5")
    return `[${a}]:9477`;
  }
  if (colonCount === 0) return a + ':9477';
  const idx = a.lastIndexOf(':');
  const host = a.slice(0, idx);
  const p = Number(a.slice(idx + 1));
  if (!host || !Number.isInteger(p) || p < 1 || p > 65535) return '';
  return `${host}:${p}`;
}

function classifyRemoteAddrJS(raw) {
  const norm = normalizeHostAddrJS(raw).toLowerCase();
  if (!norm) return { remote: false, label: '局域网' };
  let host = norm.startsWith('[') ? norm.slice(1, norm.indexOf(']')) : norm.slice(0, norm.lastIndexOf(':'));
  if (host === 'localhost' || host === '127.0.0.1' || host === '::1') return { remote: false, label: '本机' };
  if (host.endsWith('.ts.net')) return { remote: true, label: 'Tailscale' };
  if (host.includes(':')) {
    if (host.startsWith('fd7a:115c:a1e0:')) return { remote: true, label: 'Tailscale' };
    if (/^(fe80:|fc|fd)/i.test(host)) return { remote: true, label: 'IPv6 专网' };
    return { remote: true, label: '公网 IPv6' };
  }
  const m = host.match(/^(\d+)\.(\d+)\.(\d+)\.(\d+)$/);
  if (m) {
    const a = Number(m[1]), b = Number(m[2]), c = Number(m[3]);
    if (a === 10 && b === 126 && c === 126) return { remote: true, label: 'EasyTier' };
    if (a === 100 && b >= 64 && b <= 127) return { remote: true, label: '虚拟组网' };
    if (a === 10 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b <= 31) || (a === 169 && b === 254)) {
      return { remote: false, label: '局域网' };
    }
    return { remote: true, label: '公网直连' };
  }
  if (host.endsWith('.local') || !host.includes('.')) return { remote: false, label: '局域网' };
  return { remote: true, label: '域名直连' };
}

function hostBaseURL() {
  return 'http://' + normalizeHostAddrJS(state.hostAddr);
}

/* ================= Apple UI Preferences & Customization Engine ================= */
function applyUIPrefs() {
  const root = document.documentElement;
  root.dataset.theme = uiPrefs.theme || 'dark';
  root.dataset.accent = uiPrefs.accent || 'blue';
  root.style.setProperty('--hud-alpha', (Math.max(40, Math.min(98, uiPrefs.hudOpacity)) / 100).toFixed(2));
  root.style.setProperty('--stats-alpha', (Math.max(0, Math.min(100, uiPrefs.statsOpacity)) / 100).toFixed(2));
  root.style.setProperty('--stats-blur', uiPrefs.statsBlur ? '22px' : '0px');

  // HUD dock position & pin state
  const zone = $('hudZone');
  if (zone) {
    const isBottom = uiPrefs.hudMode === 'bottom-auto';
    state.hudPinned = uiPrefs.hudMode === 'top-pin';
    zone.classList.toggle('dock-top', !isBottom);
    zone.classList.toggle('dock-bottom', isBottom);
    zone.classList.toggle('pinned', state.hudPinned);
    $('btnPinHud')?.classList.toggle('active', state.hudPinned);
  }

  // Stats overlay visual style, opacity, blur, size, click-through, metrics & position
  const ov = $('statsOverlay');
  if (ov) {
    ov.dataset.style = uiPrefs.statsStyle || 'card';
    ov.dataset.size = uiPrefs.statsSize || 'md';
    ov.classList.toggle('no-blur', !uiPrefs.statsBlur || uiPrefs.statsOpacity === 0);
    ov.classList.toggle('pure-transparent', uiPrefs.statsOpacity === 0);
    ov.classList.toggle('click-through', !!uiPrefs.statsClickThrough);

    Object.entries(uiPrefs.statsMetrics || {}).forEach(([k, on]) => {
      const row = ov.querySelector(`.stats-row[data-metric="${k}"]`);
      if (row) row.classList.toggle('hidden', !on);
    });
    positionStatsOverlay(uiPrefs.statsPos.x, uiPrefs.statsPos.y, false);
  }

  if (window.clientSetDarkChrome) window.clientSetDarkChrome((uiPrefs.theme || 'dark') !== 'light');
  syncCustomizationControls();
}

function positionStatsOverlay(x, y, persist = false) {
  const ov = $('statsOverlay');
  if (!ov) return;
  const pad = 8;
  const w = ov.offsetWidth || 240;
  const h = ov.offsetHeight || 160;
  const maxX = Math.max(pad, window.innerWidth - w - pad);
  const maxY = Math.max(pad, window.innerHeight - h - pad);
  const cx = Math.max(pad, Math.min(maxX, Math.round(x)));
  const cy = Math.max(pad, Math.min(maxY, Math.round(y)));
  ov.style.left = `${cx}px`;
  ov.style.top = `${cy}px`;
  ov.style.right = 'auto';
  ov.style.bottom = 'auto';
  uiPrefs.statsPos = { x: cx, y: cy };
  if (persist) saveUIPrefs();
}

function snapStatsCorner(corner) {
  const ov = $('statsOverlay');
  if (!ov) return;
  const wasHidden = ov.classList.contains('hidden');
  if (wasHidden) {
    state.showStats = true;
    ov.classList.remove('hidden');
    $('btnStats')?.classList.add('active');
  }
  const pad = 14;
  const topSafe = 58;
  const w = ov.offsetWidth || 240;
  const h = ov.offsetHeight || 160;
  let x = pad, y = topSafe;
  if (corner === 'tr') { x = window.innerWidth - w - pad; y = topSafe; }
  else if (corner === 'bl') { x = pad; y = window.innerHeight - h - pad; }
  else if (corner === 'br') { x = window.innerWidth - w - pad; y = window.innerHeight - h - pad; }
  positionStatsOverlay(x, y, true);
  if (window.clientSetDarkChrome) window.clientSetDarkChrome((uiPrefs.theme || 'dark') !== 'light');
  syncCustomizationControls();
}

function syncCustomizationControls() {
  const setSeg = (id, val) => {
    const el = $(id);
    if (!el) return;
    el.querySelectorAll('button').forEach(b => b.classList.toggle('active', b.dataset.val === val));
  };
  setSeg('segStatsStyle', uiPrefs.statsStyle);
  setSeg('segStatsSize', uiPrefs.statsSize);
  setSeg('segHudMode', uiPrefs.hudMode);
  setSeg('segTheme', uiPrefs.theme);
  setSeg('segProfile', state.profile);

  if ($('chkShowStats')) $('chkShowStats').checked = state.showStats;
  if ($('rngStatsOpacity')) $('rngStatsOpacity').value = String(uiPrefs.statsOpacity);
  if ($('lblStatsOpacity')) $('lblStatsOpacity').textContent = uiPrefs.statsOpacity === 0 ? '全透明' : `${uiPrefs.statsOpacity}%`;
  if ($('chkStatsBlur')) $('chkStatsBlur').checked = !!uiPrefs.statsBlur;
  if ($('chkStatsClickThrough')) $('chkStatsClickThrough').checked = !!uiPrefs.statsClickThrough;
  if ($('rngHudOpacity')) $('rngHudOpacity').value = String(uiPrefs.hudOpacity);
  if ($('lblHudOpacity')) $('lblHudOpacity').textContent = `${uiPrefs.hudOpacity}%`;

  document.querySelectorAll('#accentDots .accent-dot').forEach(d => {
    d.classList.toggle('active', d.dataset.accent === uiPrefs.accent);
  });
  document.querySelectorAll('#metricChips .metric-chip').forEach(c => {
    c.classList.toggle('active', uiPrefs.statsMetrics[c.dataset.m] !== false);
  });
}

function initDraggableStatsWidget() {
  const ov = $('statsOverlay');
  if (!ov) return;
  let dragging = false;
  let startX = 0, startY = 0, origX = 0, origY = 0;

  ov.addEventListener('pointerdown', (e) => {
    if (uiPrefs.statsClickThrough) return;
    if (e.target.closest('button')) return;
    dragging = true;
    const rect = ov.getBoundingClientRect();
    startX = e.clientX;
    startY = e.clientY;
    origX = rect.left;
    origY = rect.top;
    ov.setPointerCapture(e.pointerId);
    e.preventDefault();
    e.stopPropagation();
  });

  ov.addEventListener('pointermove', (e) => {
    if (!dragging) return;
    positionStatsOverlay(origX + (e.clientX - startX), origY + (e.clientY - startY), false);
    e.stopPropagation();
  });

  const endDrag = (e) => {
    if (!dragging) return;
    dragging = false;
    try { ov.releasePointerCapture(e.pointerId); } catch (_) {}
    saveUIPrefs();
  };
  ov.addEventListener('pointerup', endDrag);
  ov.addEventListener('pointercancel', endDrag);

  window.addEventListener('resize', () => {
    if (!ov.classList.contains('hidden')) {
      positionStatsOverlay(uiPrefs.statsPos.x, uiPrefs.statsPos.y, false);
    }
  });
}

/* ================= Effortless Dynamic Island HUD Reveal & Grace Delay ================= */
function hasOpenOverlay() {
  return !($('settingsModal').classList.contains('hidden') &&
    $('fileDrawer').classList.contains('hidden') &&
    $('comboModal').classList.contains('hidden') &&
    $('minimapModal').classList.contains('hidden'));
}

function openHud() {
  clearTimeout(state.hudHideTimer);
  $('hudZone')?.classList.add('expanded');
}

function scheduleCloseHud(delayMs = 650) {
  clearTimeout(state.hudHideTimer);
  if (state.hudPinned || hasOpenOverlay()) return;
  state.hudHideTimer = setTimeout(() => {
    if (!state.hudPinned && !hasOpenOverlay()) {
      $('hudZone')?.classList.remove('expanded');
    }
  }, delayMs);
}

function bindDynamicIslandHud() {
  const hotspot = $('hudHotspot');
  const handle = $('hudHandle');
  const bar = $('hudBar');

  [hotspot, handle, bar].forEach(el => {
    if (!el) return;
    el.addEventListener('mouseenter', openHud);
    el.addEventListener('mouseleave', () => scheduleCloseHud(650));
  });
  handle?.addEventListener('click', (e) => {
    e.stopPropagation();
    const zone = $('hudZone');
    if (zone.classList.contains('expanded')) {
      zone.classList.remove('expanded');
    } else {
      openHud();
    }
  });
}

/* ================= Binary Mouse & Control Messaging ================= */
function sendBinaryMouseAbs(nx, ny) {
  const dc = state.fastDC && state.fastDC.readyState === 'open' ? state.fastDC : state.ctrlDC;
  if (!dc || dc.readyState !== 'open') return;
  const ux = Math.max(0, Math.min(65535, Math.round(nx * 65535)));
  const uy = Math.max(0, Math.min(65535, Math.round(ny * 65535)));
  binMouseView.setUint8(0, 0x01);
  binMouseView.setUint16(1, ux, false);
  binMouseView.setUint16(3, uy, false);
  dc.send(binMouseBuf);
}

function sendBinaryMouseRel(dx, dy) {
  const dc = state.fastDC && state.fastDC.readyState === 'open' ? state.fastDC : state.ctrlDC;
  if (!dc || dc.readyState !== 'open') return;
  const cdx = Math.max(-32768, Math.min(32767, Math.round(dx)));
  const cdy = Math.max(-32768, Math.min(32767, Math.round(dy)));
  binMouseView.setUint8(0, 0x02);
  binMouseView.setInt16(1, cdx, false);
  binMouseView.setInt16(3, cdy, false);
  dc.send(binMouseBuf);
}

function queueAbsoluteMouse(nx, ny) {
  const now = performance.now();
  if (now - state.lastMoveSent >= 2) {
    state.lastMoveSent = now;
    state.pendingAbs = null;
    sendBinaryMouseAbs(nx, ny);
    return;
  }
  state.pendingAbs = { x: nx, y: ny };
  if (state.absFlushScheduled) return;
  state.absFlushScheduled = true;
  requestAnimationFrame(() => {
    state.absFlushScheduled = false;
    if (state.pendingAbs) {
      const p = state.pendingAbs;
      state.pendingAbs = null;
      state.lastMoveSent = performance.now();
      sendBinaryMouseAbs(p.x, p.y);
    }
  });
}

function queueRelativeMouse(dx, dy) {
  const dc = state.fastDC && state.fastDC.readyState === 'open' ? state.fastDC : state.ctrlDC;
  if (!state.relFlushScheduled && dc && dc.bufferedAmount < 4096) {
    sendBinaryMouseRel(dx, dy);
    return;
  }
  state.pendingRelDX += dx;
  state.pendingRelDY += dy;
  if (state.relFlushScheduled) return;
  state.relFlushScheduled = true;
  requestAnimationFrame(() => {
    state.relFlushScheduled = false;
    const rx = state.pendingRelDX;
    const ry = state.pendingRelDY;
    state.pendingRelDX = 0;
    state.pendingRelDY = 0;
    if (rx !== 0 || ry !== 0) sendBinaryMouseRel(rx, ry);
  });
}

function sendCtrl(obj) {
  if (state.ctrlDC && state.ctrlDC.readyState === 'open') {
    state.ctrlDC.send(JSON.stringify(obj));
  }
}

function getNormCoords(clientX, clientY, clampOutside = true) {
  const v = $('remoteVideo');
  const rect = v.getBoundingClientRect();
  if (rect.width <= 0 || rect.height <= 0) return null;
  if (state.fitMode === 'fill' || state.fitMode === 'none') {
    const nx = Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
    const ny = Math.max(0, Math.min(1, (clientY - rect.top) / rect.height));
    return { x: nx, y: ny };
  }
  const vw = v.videoWidth || rect.width;
  const vh = v.videoHeight || rect.height;
  const elemRatio = rect.width / rect.height;
  const vidRatio = vw / vh;

  let renderW, renderH, offsetX, offsetY;
  if (elemRatio > vidRatio) {
    renderH = rect.height;
    renderW = renderH * vidRatio;
    offsetX = (rect.width - renderW) / 2;
    offsetY = 0;
  } else {
    renderW = rect.width;
    renderH = renderW / vidRatio;
    offsetX = 0;
    offsetY = (rect.height - renderH) / 2;
  }
  const rx = clientX - rect.left - offsetX;
  const ry = clientY - rect.top - offsetY;
  if (!clampOutside && (rx < 0 || rx > renderW || ry < 0 || ry > renderH)) {
    return null;
  }
  const nx = Math.max(0, Math.min(1, rx / Math.max(1, renderW)));
  const ny = Math.max(0, Math.min(1, ry / Math.max(1, renderH)));
  return { x: nx, y: ny };
}

function applyCursorStyle() {
  const vp = $('viewport');
  if (state.hardwareCursor) {
    vp.classList.remove('hide-cursor');
    vp.style.cursor = ALLOWED_CURSORS.has(state.remoteCursorCSS) ? state.remoteCursorCSS : 'default';
  } else {
    vp.style.cursor = '';
    vp.classList.add('hide-cursor');
  }
}

function applyViewportStyle() {
  const vp = $('viewport');
  vp.classList.toggle('fit-fill', state.fitMode === 'fill');
  vp.classList.toggle('fit-native', state.fitMode === 'none');
  applyCursorStyle();
}

function updateProfileBtn() {
  const btn = $('btnProfileToggle');
  const lbl = $('profileToggleText');
  const isGame = state.profile === 'game';
  const isRemote = state.profile === 'remote';
  if (lbl) lbl.textContent = isGame ? '游戏极速' : (isRemote ? '跨网省流' : '办公省电');
  btn.classList.toggle('active', !isGame);
  btn.classList.toggle('game-on', isGame);
  $('selProfile').value = state.profile;
  if (window.clientSetDarkChrome) window.clientSetDarkChrome((uiPrefs.theme || 'dark') !== 'light');
  syncCustomizationControls();
}

function h264ProfileRank(fmtp) {
  const s = (fmtp || '').toLowerCase();
  if (s.includes('profile-level-id=640c')) return 0;
  if (s.includes('profile-level-id=6400')) return 1;
  if (s.includes('profile-level-id=4d00')) return 2;
  if (s.includes('profile-level-id=42e0')) return 3;
  if (s.includes('profile-level-id=4200')) return 4;
  return 5;
}

function configureVideoCodecPreference(transceiver) {
  if (!transceiver || !transceiver.setCodecPreferences || !RTCRtpReceiver.getCapabilities) return;
  try {
    const caps = RTCRtpReceiver.getCapabilities('video');
    if (!caps || !caps.codecs) return;
    const h265 = caps.codecs.filter(c => c.mimeType.toLowerCase() === 'video/h265');
    const h264 = caps.codecs
      .filter(c => c.mimeType.toLowerCase() === 'video/h264')
      .sort((a, b) => h264ProfileRank(a.sdpFmtpLine) - h264ProfileRank(b.sdpFmtpLine));
    const rest = caps.codecs.filter(c => {
      const m = c.mimeType.toLowerCase();
      return m !== 'video/h265' && m !== 'video/h264';
    });
    if (state.codec === 'h264') {
      if (h264.length) transceiver.setCodecPreferences([...h264, ...rest]);
    } else {
      const ordered = [...h265, ...h264, ...rest];
      if (ordered.length) transceiver.setCodecPreferences(ordered);
    }
  } catch (_) {}
}

function getCurrentDisplay() {
  return (state.displays || []).find(d => d.id === state.displayId) || (state.displays || [])[0] || null;
}

function computeEffectiveLimits(disp, caps) {
  const monHz = (disp && disp.refresh_rate > 0) ? disp.refresh_rate : 60;
  const backend = (caps && caps.backend) || 'x264';
  const backendMaxFPS = (caps && caps.max_fps_cap > 0) ? caps.max_fps_cap : 60;
  let maxFPS = Math.min(monHz, backendMaxFPS);
  let maxBR = (caps && caps.max_bitrate_kbps > 0) ? caps.max_bitrate_kbps : 25000;
  const is4K = disp && (disp.width >= 3000 || disp.height >= 1800);

  if ((backend === 'qsv' || backend === 'amf') && is4K) {
    maxFPS = Math.min(maxFPS, 60);
  } else if (backend === 'x264') {
    if (is4K) {
      maxFPS = Math.min(maxFPS, 30);
      maxBR = Math.min(maxBR, 20000);
    } else {
      maxFPS = Math.min(maxFPS, 60);
    }
  }
  maxFPS = Math.max(30, maxFPS);
  return { monHz, maxFPS, maxBR, backend };
}

function detectLocalBrowserDecoder() {
  try {
    if (!RTCRtpReceiver || !RTCRtpReceiver.getCapabilities) return;
    const caps = RTCRtpReceiver.getCapabilities('video');
    state.localHasH265 = !!(caps && caps.codecs && caps.codecs.some(c => c.mimeType.toLowerCase() === 'video/h265'));
    const sel = $('selInitCodec');
    const optAuto = sel && sel.querySelector('option[value="auto"]');
    if (!state.localHasH265 && optAuto) {
      optAuto.textContent = '自动（当前控制端仅支持 H.264）';
    }
  } catch (_) {}
}

/* ================= LAN Discovery ================= */
window.__onDiscoveredHosts = (hosts) => {
  const list = $('discoveredList');
  hosts = hosts || [];
  if (!hosts.length) {
    list.innerHTML = '<div class="empty-hint">未自动发现被控端，请确认被控端已运行 AirPane.exe 或直接输入 IP 地址</div>';
    return;
  }
  list.innerHTML = hosts.map(h => {
    const port = Number(h.port) || 9477;
    const dispCnt = Number(h.display_count) || 1;
    return `
    <div class="host-card" data-addr="${escHtml(h.ip)}:${port}" data-mac="${escHtml(h.mac || '')}">
      <div>
        <div class="host-card-title">${escHtml(h.hostname || 'AirPane 被控端')} <span class="muted">(${dispCnt} 块屏幕${h.backend_label ? ' · ' + escHtml(h.backend_label) : ''})</span></div>
        <div class="host-card-meta">${escHtml(h.ip)}:${port} · ${escHtml(h.gpu || 'GPU')}${h.mac ? ' · MAC ' + escHtml(h.mac) : ''}</div>
      </div>
      <button class="btn btn-primary">选择</button>
    </div>
  `;
  }).join('');
  list.querySelectorAll('.host-card').forEach(el => {
    el.addEventListener('click', () => {
      $('inputHost').value = el.dataset.addr;
      if (el.dataset.mac) {
        state.hostMAC = el.dataset.mac;
        updateWakeBtn();
      }
      $('inputPin').focus();
    });
  });
  if (hosts.length === 1) {
    if (!$('inputHost').value) $('inputHost').value = `${hosts[0].ip}:${hosts[0].port}`;
    if (hosts[0].mac && (!$('inputHost').value || $('inputHost').value.startsWith(hosts[0].ip))) {
      state.hostMAC = hosts[0].mac;
      updateWakeBtn();
    }
  }
};

function scanLAN() {
  const list = $('discoveredList');
  list.innerHTML = '<div class="empty-hint">正在扫描同一局域网内的 AirPane 被控端...</div>';
  try {
    if (window.clientDiscoverHostsAsync) {
      window.clientDiscoverHostsAsync();
    } else {
      list.innerHTML = '<div class="empty-hint">扫描接口不可用，请手动输入被控端 IP 地址</div>';
    }
  } catch (_) {
    list.innerHTML = '<div class="empty-hint">扫描失败，请手动输入被控端 IP 地址</div>';
  }
}

function showConnOverlay(mode, title, desc, opts = {}) {
  const ov = $('connOverlay');
  if (!ov) return;
  ov.classList.remove('hidden');
  $('connOverlayTitle').textContent = title || '';
  $('connOverlayDesc').textContent = desc || '';
  const isErr = mode === 'error';
  $('connSpinner').classList.toggle('hidden', isErr);
  $('connErrIcon').classList.toggle('hidden', !isErr);
  $('connOverlayActions').classList.toggle('hidden', !isErr);
  const pinRow = $('connPinRow');
  pinRow.classList.toggle('hidden', !opts.needPin);
  if (opts.needPin) {
    $('connPinInput').value = '';
    setTimeout(() => $('connPinInput').focus(), 40);
  }
  $('btnConnRetry').textContent = opts.needPin ? '验证 PIN 并连接' : '重试连接';
}

function hideConnOverlay() {
  clearTimeout(state.iceWatchdogTimer);
  state.iceWatchdogTimer = null;
  $('connOverlay')?.classList.add('hidden');
}

function friendlyConnectError(err) {
  const raw = String((err && err.message) || err || '');
  const low = raw.toLowerCase();
  const route = classifyRemoteAddrJS(state.hostAddr);
  if (err && err.needPin) {
    return {
      needPin: true,
      title: '需要验证连接 PIN 码',
      desc: 'PIN 码不正确或已更新，请在下方输入被控端显示的 6 位连接 PIN 码。',
    };
  }
  if (err && err.name === 'AbortError') {
    return {
      title: '连接被控端超时',
      desc: route.remote
        ? `通过 ${route.label} 连接 ${state.hostAddr} 超时。请确认双方组网在线（或公网 IPv6 可达）且被控端已点击「一键配置防火墙」。`
        : `请求 ${state.hostAddr} 超时无响应。请确认被控端已运行 AirPane，并在被控端「本机被控」点击「一键配置防火墙」。`,
    };
  }
  if (low.includes('failed to fetch') || low.includes('networkerror') || low.includes('load failed')) {
    return {
      title: '无法连接到被控端',
      desc: route.remote
        ? `无法访问 ${state.hostAddr}（${route.label}）。请确认组网工具在线、被控端已运行 AirPane 并放行防火墙，且未拦截公网直连。`
        : `无法访问 ${state.hostAddr}。请核对两台电脑网络互通、被控端已运行且端口号一致，并在被控端点击「一键配置防火墙」。`,
    };
  }
  return {
    title: '建立远程连接失败',
    desc: raw || '请检查网络连接与被控端状态后重试。',
  };
}

/* ================= WebRTC Connection Lifecycle ================= */
function updateWindowTitle() {
  if (!window.clientSetTitle) return;
  const prefix = state.popout ? '独立副屏' : (state.viewOnly ? '观看模式' : '控制中');
  const label = state.hostAlias || state.hostAddr;
  window.clientSetTitle(`AirPane · ${label} · ${prefix} #${state.displayId}`);
}

async function connect(isReconnect = false) {
  const errBox = $('connectError');
  errBox.classList.add('hidden');
  clearTimeout(state.reconnectTimer);
  state.reconnectTimer = null;
  clearTimeout(state.iceWatchdogTimer);
  state.iceWatchdogTimer = null;
  if (state.sigAbort) {
    try { state.sigAbort.abort(); } catch (_) {}
    state.sigAbort = null;
  }
  const myGen = ++state.connGen;
  state.videoPaused = false;
  state.pressedButtons.clear();

  if (!isReconnect) {
    state.manualDisconnect = false;
    state.reconnectAttempt = 0;
    state.hasConnectedOnce = false;
    const prevHost = state.hostAddr;
    const rawHost = $('inputHost').value.trim();
    const normHost = normalizeHostAddrJS(rawHost);
    state.hostAddr = normHost;
    if (normHost && normHost !== rawHost) $('inputHost').value = normHost;
    if (prevHost && prevHost !== state.hostAddr) {
      state.hostMAC = '';
      updateWakeBtn();
    }
    state.pin = $('inputPin').value.trim();
    state.hookHotkeys = $('chkHookHotkeys').checked;
    state.hardwareCursor = $('chkHardwareCursor').checked;
    state.autoConnect = $('chkAutoConnect').checked;
    state.codec = $('selInitCodec').value;
  } else {
    state.hostAddr = normalizeHostAddrJS(state.hostAddr);
  }

  if (!state.hostAddr) {
    const msg = '请输入合法的被控端地址（例如 192.168.1.100:9477）';
    if (state.fromHub) {
      $('connectView').classList.add('hidden');
      $('stageView').classList.remove('hidden');
      showConnOverlay('error', '地址格式无效', msg);
    } else {
      errBox.textContent = msg;
      errBox.classList.remove('hidden');
    }
    return;
  }

  const targetLabel = state.hostAlias || state.hostAddr;
  if (state.fromHub && !isReconnect) {
    $('connectView').classList.add('hidden');
    $('stageView').classList.remove('hidden');
    showConnOverlay('connecting', `正在连接 ${targetLabel}`, `正在与 ${state.hostAddr} 握手协商...`);
  }

  $('btnConnect').disabled = true;
  $('btnConnect').textContent = isReconnect ? '重连中...' : '正在建立直连...';

  try {
    if (state.pc) {
      try { state.pc.close(); } catch (_) {}
      state.pc = null;
    }

    const pc = new RTCPeerConnection({ iceServers: [] });
    state.pc = pc;

    const videoTransceiver = pc.addTransceiver('video', { direction: 'recvonly' });
    configureVideoCodecPreference(videoTransceiver);
    pc.addTransceiver('audio', { direction: 'recvonly' });

    const fastDC = pc.createDataChannel('input-fast', { ordered: false, maxRetransmits: 0 });
    fastDC.binaryType = 'arraybuffer';
    const ctrlDC = pc.createDataChannel('control', { ordered: true });
    state.fastDC = fastDC;
    state.ctrlDC = ctrlDC;

    ctrlDC.onopen = () => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      clearTimeout(state.reconnectTimer);
      state.reconnectTimer = null;
      state.reconnectAttempt = 0;
      state.hasConnectedOnce = true;
      $('reconnectBanner').classList.add('hidden');
      if (state.wantPrivacyOnConnect && !state.viewOnly) {
        state.wantPrivacyOnConnect = false;
        sendCtrl({ t: 'privacy_screen', priv: true });
      }
      // Hide connection overlay shortly after control channel opens (or immediately when video paints)
      setTimeout(() => {
        if (myGen === state.connGen && pc === state.pc && pc.connectionState === 'connected') hideConnOverlay();
      }, 650);
      clearInterval(state.pingTimer);
      state.inflightPingAt = 0;
      const sendPing = () => {
        if (document.hidden) return;
        const now = Date.now();
        if (!state.inflightPingAt) state.inflightPingAt = now;
        sendCtrl({ t: 'ping', ts: now });
      };
      sendPing();
      state.pingTimer = setInterval(sendPing, 2000);
    };
    ctrlDC.onmessage = (ev) => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      handleHostControl(ev.data);
    };

    // Separate video & audio streams completely eliminate Chromium A/V lip-sync delay!
    const videoStream = new MediaStream();
    const audioStream = new MediaStream();
    const videoEl = $('remoteVideo');
    const audioEl = $('remoteAudio');
    videoEl.srcObject = videoStream;
    videoEl.muted = true;
    videoEl.onresize = () => {
      if (myGen !== state.connGen) return;
      if (videoEl.videoWidth > 0) hideConnOverlay();
      updateStatsHUD();
    };
    videoEl.onloadeddata = () => {
      if (myGen === state.connGen) hideConnOverlay();
    };
    audioEl.srcObject = audioStream;
    audioEl.muted = state.muted;

    const connRoute = classifyRemoteAddrJS(state.hostAddr);
    const isRemoteLink = state.profile === 'remote' || connRoute.remote;

    pc.ontrack = (ev) => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      if (ev.track.kind === 'video') {
        videoStream.addTrack(ev.track);
        if (ev.receiver) {
          try {
            // Keep 0ms zero-buffer on LAN and Game mode; add a light 30ms anti-jitter cushion on remote office/省流 links.
            const useRemoteBuffer = isRemoteLink && state.profile !== 'game';
            if ('playoutDelayHint' in ev.receiver) ev.receiver.playoutDelayHint = useRemoteBuffer ? 0.03 : 0;
            if ('jitterBufferTarget' in ev.receiver) ev.receiver.jitterBufferTarget = useRemoteBuffer ? 30 : 0;
          } catch (_) {}
        }
        videoEl.play().catch(() => {});
      } else if (ev.track.kind === 'audio') {
        audioStream.addTrack(ev.track);
        if (ev.receiver) {
          try {
            if ('playoutDelayHint' in ev.receiver) ev.receiver.playoutDelayHint = isRemoteLink ? 0.04 : 0.01;
            if ('jitterBufferTarget' in ev.receiver) ev.receiver.jitterBufferTarget = isRemoteLink ? 40 : 10;
          } catch (_) {}
        }
        audioEl.play().catch(() => {});
      }
    };

    pc.onconnectionstatechange = () => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      if (pc.connectionState === 'connected') {
        clearTimeout(state.reconnectTimer);
        state.reconnectTimer = null;
        clearTimeout(state.iceWatchdogTimer);
        state.iceWatchdogTimer = null;
        state.reconnectAttempt = 0;
        state.hasConnectedOnce = true;
        $('reconnectBanner').classList.add('hidden');
        if (state.fromHub && videoEl.videoWidth === 0) {
          showConnOverlay('connecting', `已连上 ${targetLabel}`, '正在接收首帧超清画面...');
          setTimeout(() => {
            if (myGen === state.connGen && pc === state.pc && pc.connectionState === 'connected') hideConnOverlay();
          }, 900);
        } else {
          hideConnOverlay();
        }
        startTelemetryLoop();
      } else if (pc.connectionState === 'failed') {
        if (!state.hasConnectedOnce && !isReconnect) {
          // Initial ICE handshake failed (almost always Windows Firewall blocking UDP on Private/Public profile!)
          clearTimeout(state.iceWatchdogTimer);
          state.iceWatchdogTimer = null;
          disconnect(false);
          showConnOverlay(
            'error',
            '直连视频通道建立失败',
            '已连通被控端信令，但 WebRTC UDP 通道被拦截。请在被控端「本机被控」点击「一键配置防火墙」放行所有网络后重试。'
          );
          return;
        }
        if (!state.manualDisconnect) scheduleReconnect();
      } else if (pc.connectionState === 'disconnected') {
        if (state.hasConnectedOnce && !state.manualDisconnect) scheduleReconnect();
      }
    };

    const offer = await pc.createOffer();
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }
    await pc.setLocalDescription(offer);
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }

    await new Promise((resolve) => {
      if (pc.iceGatheringState === 'complete') return resolve();
      const timer = setTimeout(resolve, 1100);
      pc.onicegatheringstatechange = () => {
        if (pc.iceGatheringState === 'complete') {
          clearTimeout(timer);
          resolve();
        }
      };
    });
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }

    const sigAbort = new AbortController();
    state.sigAbort = sigAbort;
    const sigTimeout = setTimeout(() => sigAbort.abort(), isRemoteLink ? 16000 : 12000);
    let resp;
    try {
      resp = await fetch(hostBaseURL() + '/api/signal/offer', {
        method: 'POST',
        signal: sigAbort.signal,
        headers: {
          'Content-Type': 'application/json',
          'X-AirPane-PIN': state.pin,
        },
        body: JSON.stringify({
          sdp: pc.localDescription.sdp,
          type: pc.localDescription.type,
          config: {
            display_id: state.displayId,
            fps: state.fps,
            bitrate_kbps: state.bitrateKbps,
            codec: state.codec,
            profile: state.profile,
            max_height: state.maxHeight,
            audio: !state.muted,
            draw_mouse: !state.hardwareCursor,
            capture_mode: state.captureMode,
          },
        }),
      });
    } finally {
      clearTimeout(sigTimeout);
      if (state.sigAbort === sigAbort) state.sigAbort = null;
    }
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }

    if (resp.status === 401) {
      const e = new Error('PIN 码错误');
      e.needPin = true;
      throw e;
    }
    if (!resp.ok) {
      const txt = await resp.text();
      throw new Error(txt || ('HTTP ' + resp.status));
    }

    const ans = await resp.json();
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }
    await pc.setRemoteDescription({ type: ans.type, sdp: ans.sdp });
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }

    if (state.pinEditedInOverlay) {
      state.pinEditedInOverlay = false;
      if (state.fromHub && window.clientSyncDevicePIN) {
        window.clientSyncDevicePIN(state.hostAddr, state.pin);
      }
    }

    if (ans.host_mac) {
      state.hostMAC = ans.host_mac;
      updateWakeBtn();
    }
    if (!state.fromHub && !state.popout && !isReconnect && window.clientSaveConfig) {
      await window.clientSaveConfig(
        state.hostAddr, state.hostMAC, state.pin, state.fps, state.bitrateKbps,
        state.maxHeight, state.codec, state.profile, state.hookHotkeys, state.hardwareCursor, state.autoConnect
      );
    }

    state.displays = ans.displays || [];
    if (ans.caps) state.hostCaps = ans.caps;
    if (ans.active) {
      state.displayId = ans.active.display_id;
      state.encoderText = ans.active.encoder;
      state.privacyScreen = !!ans.active.privacy_screen;
      if (ans.active.fps > 0) state.fps = ans.active.fps;
      if (ans.active.bitrate_kbps > 0) state.bitrateKbps = ans.active.bitrate_kbps;
      if (ans.active.profile) state.profile = ans.active.profile;
      if (ans.active.host_mem_mb) state.hostMemMB = ans.active.host_mem_mb;
    }

    if (window.clientSetActiveHost) window.clientSetActiveHost(hostBaseURL(), state.pin);

    $('connectView').classList.add('hidden');
    $('stageView').classList.remove('hidden');
    if (pc.connectionState !== 'connected') {
      if (!isReconnect) {
        showConnOverlay('connecting', `正在建立直连通道`, `信令握手成功，正在打通 ${targetLabel} 音视频直连...`);
      }
      state.iceWatchdogTimer = setTimeout(() => {
        if (myGen !== state.connGen || pc !== state.pc || pc.connectionState === 'connected') return;
        if (!isReconnect && !state.hasConnectedOnce) {
          disconnect(false);
          showConnOverlay(
            'error',
            '视频直连通道超时',
            isRemoteLink
              ? '信令握手已成功，但未能建立跨网 WebRTC UDP 通道。请确认被控端已点击「一键配置防火墙」放行公网/专网 UDP 9479，并检查两端组网状态。'
              : '信令握手已成功，但 10 秒内未能建立 WebRTC UDP 连接。请在被控端「本机被控」点击「一键配置防火墙」，确保专网与公网均已放行后重试。'
          );
        } else if (!state.manualDisconnect) {
          try { pc.close(); } catch (_) {}
          if (state.pc === pc) state.pc = null;
          scheduleReconnect();
        }
      }, isRemoteLink ? 14000 : 10000);
    }

    renderMonitorBar();
    updateProfileBtn();
    updateAudioBtn();
    updateHotkeyBtn();
    updateViewOnlyBtn();
    updatePrivacyBtn();
    syncStreamSelects();
    applyViewportStyle();
    applyUIPrefs();
    updateStatsHUD();

    // Briefly reveal the control bar on connect so user immediately sees controls, then gracefully retract
    if (!state.hudPinned) {
      openHud();
      scheduleCloseHud(2000);
    }

    if (window.clientSetViewOnly) window.clientSetViewOnly(state.viewOnly);
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    updateWindowTitle();
    $('viewport').focus();
  } catch (e) {
    if (myGen !== state.connGen) return;
    if (isReconnect && !state.manualDisconnect && !(e && e.needPin)) {
      scheduleReconnect();
      return;
    }
    disconnect(false);
    const info = friendlyConnectError(e);
    if (state.fromHub || isReconnect || (e && e.needPin && !$('stageView').classList.contains('hidden'))) {
      $('connectView').classList.add('hidden');
      $('stageView').classList.remove('hidden');
      showConnOverlay('error', info.title, info.desc, { needPin: !!info.needPin });
    } else {
      errBox.textContent = `${info.title}：${info.desc}`;
      errBox.classList.remove('hidden');
    }
  } finally {
    if (myGen === state.connGen) {
      $('btnConnect').disabled = false;
      $('btnConnect').textContent = '立即连接';
    }
  }
}

function scheduleReconnect() {
  if (state.manualDisconnect || state.reconnectTimer) return;
  if (state.reconnectAttempt >= 8) {
    $('reconnectText').textContent = '自动重连失败，请检查被控端或网络状态';
    return;
  }
  state.reconnectAttempt++;
  const delayMs = Math.min(5000, state.reconnectAttempt * 1200);
  $('reconnectBanner').classList.remove('hidden');
  $('reconnectText').textContent = `网络波动，正在自动重连 (${state.reconnectAttempt}/8)...`;
  state.reconnectTimer = setTimeout(() => {
    state.reconnectTimer = null;
    if (!state.manualDisconnect) connect(true);
  }, delayMs);
}

function disconnect(showLauncher = true) {
  state.manualDisconnect = true;
  state.connGen++;
  if (state.sigAbort) {
    try { state.sigAbort.abort(); } catch (_) {}
    state.sigAbort = null;
  }
  clearTimeout(state.reconnectTimer);
  state.reconnectTimer = null;
  clearTimeout(state.iceWatchdogTimer);
  state.iceWatchdogTimer = null;
  clearTimeout(state.pauseTimer);
  clearTimeout(state.hudHideTimer);
  clearInterval(state.pingTimer);
  clearInterval(state.statsTimer);
  state.inflightPingAt = 0;
  state.abrHighStreak = 0;
  state.abrCooldownUntil = 0;
  state.videoPaused = false;
  state.pressedButtons.clear();
  setGameMode(false);
  closeQuickText();
  if (window.clientSetHookEnabled) window.clientSetHookEnabled(false);
  if (window.clientSetActiveHost) window.clientSetActiveHost('', '');
  sendCtrl({ t: 'release_all_keys' });
  if (state.pc) {
    try { state.pc.close(); } catch (_) {}
    state.pc = null;
  }
  state.fastDC = null;
  state.ctrlDC = null;
  $('remoteVideo').srcObject = null;
  $('remoteAudio').srcObject = null;
  $('reconnectBanner').classList.add('hidden');
  closePopovers();
  if (showLauncher) {
    $('stageView').classList.add('hidden');
    $('connectView').classList.remove('hidden');
    if (window.clientSetTitle) window.clientSetTitle('AirPane 控制端 · 超低延迟远程桌面');
  }
}

// Auto-sleep host encoder when client window is minimized -> 0% GPU/Wi-Fi!
document.addEventListener('visibilitychange', () => {
  if (!state.pc) return;
  clearTimeout(state.pauseTimer);
  if (document.hidden) {
    state.pauseTimer = setTimeout(() => {
      if (document.hidden && state.pc && !state.videoPaused && state.ctrlDC && state.ctrlDC.readyState === 'open') {
        state.videoPaused = true;
        sendCtrl({ t: 'set_stream', pause: true });
      }
    }, 1200);
  } else {
    state.inflightPingAt = 0;
    state.abrHighStreak = 0;
    state.abrCooldownUntil = Date.now() + 8000;
    if (state.videoPaused) {
      state.videoPaused = false;
      sendCtrl({ t: 'set_stream', pause: false });
    }
  }
});

/* ================= Telemetry Loop & Congestion Guard ================= */
const ABR_LADDER_KBPS = [2000, 3000, 4000, 5000, 8000, 12000, 16000, 25000, 40000];

function computeAutoBitrateStep(profile, curBrKbps, cleanMbps, effectiveRttMs, deltaLossRate) {
  const isGame = profile === 'game';
  const targetMbps = curBrKbps / 1000;
  let congested = false;
  if (isGame) {
    congested =
      (effectiveRttMs >= 280 && cleanMbps > 0.2 && cleanMbps < targetMbps * 0.85) ||
      effectiveRttMs >= 800 ||
      (deltaLossRate >= 0.12 && cleanMbps > 1.0);
  } else {
    congested = cleanMbps >= 2.0 && (effectiveRttMs >= 350 || deltaLossRate >= 0.12);
  }
  if (!congested) return null;

  if (isGame && (curBrKbps <= 3000 || (curBrKbps <= 4000 && effectiveRttMs >= 800))) {
    return { profile: 'remote', bitrateKbps: Math.min(curBrKbps, 4000) };
  }
  const desired = cleanMbps > 0.5
    ? Math.min(curBrKbps * 0.6, cleanMbps * 1000 * 0.72)
    : curBrKbps * 0.5;
  let nextBr = ABR_LADDER_KBPS[0];
  for (const step of ABR_LADDER_KBPS) {
    if (step <= desired && step < curBrKbps) nextBr = step;
  }
  if (nextBr >= curBrKbps) {
    const lower = ABR_LADDER_KBPS.filter(v => v < curBrKbps).pop();
    if (!lower) return null;
    nextBr = lower;
  }
  return { profile: null, bitrateKbps: nextBr };
}

function resetAbrCooldown(ms = 15000) {
  state.abrHighStreak = 0;
  state.abrCooldownUntil = Date.now() + ms;
}

function startTelemetryLoop() {
  clearInterval(state.statsTimer);
  state.prevBytes = 0;
  state.prevStatsTs = 0;
  state.prevPktsRecv = 0;
  state.prevPktsLost = 0;
  state.prevDecodeTime = 0;
  state.prevFramesDecoded = 0;
  state.prevJBDelay = 0;
  state.prevJBEmitted = 0;
  state.abrHighStreak = 0;
  state.abrCooldownUntil = Date.now() + 5000;

  state.statsTimer = setInterval(async () => {
    if (!state.pc || document.hidden) return;
    try {
      const stats = await state.pc.getStats();
      stats.forEach(rep => {
        if (rep.type === 'inbound-rtp' && rep.kind === 'video') {
          const now = rep.timestamp || performance.now();
          let mbps = 0;
          if (state.prevStatsTs > 0 && now > state.prevStatsTs) {
            const dt = (now - state.prevStatsTs) / 1000;
            mbps = ((rep.bytesReceived - state.prevBytes) * 8) / dt / 1e6;
          }
          const pktsRecv = rep.packetsReceived || 0;
          const pktsLost = rep.packetsLost || 0;
          let deltaLossRate = 0;
          if (state.prevStatsTs > 0) {
            const dRecv = Math.max(0, pktsRecv - state.prevPktsRecv);
            const dLost = Math.max(0, pktsLost - state.prevPktsLost);
            if (dRecv + dLost >= 40) deltaLossRate = dLost / (dRecv + dLost);
          }
          let decMs = 0;
          if (rep.framesDecoded > state.prevFramesDecoded && rep.totalDecodeTime >= state.prevDecodeTime) {
            decMs = ((rep.totalDecodeTime - state.prevDecodeTime) / (rep.framesDecoded - state.prevFramesDecoded)) * 1000;
          }
          let jbMs = 0;
          if (rep.jitterBufferEmittedCount > state.prevJBEmitted && rep.jitterBufferDelay >= state.prevJBDelay) {
            jbMs = ((rep.jitterBufferDelay - state.prevJBDelay) / (rep.jitterBufferEmittedCount - state.prevJBEmitted)) * 1000;
          }
          state.prevBytes = rep.bytesReceived || 0;
          state.prevStatsTs = now;
          state.prevPktsRecv = pktsRecv;
          state.prevPktsLost = pktsLost;
          state.prevDecodeTime = rep.totalDecodeTime || 0;
          state.prevFramesDecoded = rep.framesDecoded || 0;
          state.prevJBDelay = rep.jitterBufferDelay || 0;
          state.prevJBEmitted = rep.jitterBufferEmittedCount || 0;

          const v = $('remoteVideo');
          const res = v.videoWidth ? `${v.videoWidth}×${v.videoHeight}` : '--';
          const fps = rep.framesPerSecond ? Math.round(rep.framesPerSecond) : 0;
          const jitterMs = rep.jitter ? (rep.jitter * 1000).toFixed(1) : '0.0';
          const lost = pktsLost;
          const cleanMbps = Math.max(0, mbps);
          const inflightAge = state.inflightPingAt ? Math.max(0, Date.now() - state.inflightPingAt) : 0;
          const effectiveRttMs = Math.max(state.rttMs, inflightAge);

          $('stEnc').textContent = state.encoderText;
          $('stRes').textContent = res;
          $('stFps').textContent = `${fps} FPS`;
          $('stMbps').textContent = `${cleanMbps.toFixed(2)} Mbps`;
          $('stRtt').textContent = `${state.rttMs} ms`;
          $('stJitterBuf').textContent = `${jbMs.toFixed(1)} ms`;
          $('stDec').textContent = `${decMs.toFixed(1)} ms`;
          $('stLoss').textContent = `${jitterMs}ms / ${lost}`;
          $('stHostMem').textContent = state.hostMemMB ? `${state.hostMemMB.toFixed(1)} MB` : '--';

          // Compact Pill metrics
          $('stPillFps').textContent = `${fps} FPS`;
          $('stPillRtt').textContent = `${state.rttMs} ms`;
          $('stPillMbps').textContent = `${cleanMbps.toFixed(1)}M`;
          $('stPillJb').textContent = `缓冲 ${jbMs.toFixed(1)}ms`;

          // Top bar & collapsed Dynamic Island handle
          $('hudStats').textContent = `${fps}fps · ${cleanMbps.toFixed(1)}M · ${state.rttMs}ms`;
          if ($('handleRtt')) $('handleRtt').textContent = `${state.rttMs} ms`;

          // Temporary session-only congestion protection so CBR/high-bitrate streams cannot build multi-second bufferbloat.
          if (
            !state.videoPaused &&
            state.pc && state.pc.connectionState === 'connected' &&
            state.ctrlDC && state.ctrlDC.readyState === 'open' &&
            Date.now() >= state.abrCooldownUntil
          ) {
            const action = computeAutoBitrateStep(state.profile, state.bitrateKbps, cleanMbps, effectiveRttMs, deltaLossRate);
            if (action) {
              state.abrHighStreak++;
              if (state.abrHighStreak >= 3) {
                resetAbrCooldown(15000);
                const patch = { t: 'set_stream', br: action.bitrateKbps };
                state.bitrateKbps = action.bitrateKbps;
                if (action.profile) {
                  state.profile = action.profile;
                  patch.pr = action.profile;
                  updateProfileBtn();
                  showToast(`当前链路拥堵（延迟 ${Math.round(effectiveRttMs)}ms），已临时切为「跨网省流」按需传输`);
                } else {
                  showToast(`当前链路拥堵（延迟 ${Math.round(effectiveRttMs)}ms），已临时降至 ${(action.bitrateKbps / 1000).toFixed(0)} Mbps 保流畅`);
                }
                sendCtrl(patch);
              }
            } else {
              state.abrHighStreak = 0;
            }
          }
        }
      });
    } catch (_) {}
  }, 1000);
}

/* ================= Host Control Messages ================= */
function handleHostControl(raw) {
  let msg;
  try { msg = JSON.parse(raw); } catch (_) { return; }
  switch (msg.t) {
    case 'pong':
      state.rttMs = Math.max(0, Date.now() - msg.ts);
      if (state.inflightPingAt && msg.ts >= state.inflightPingAt) state.inflightPingAt = 0;
      if ($('handleRtt')) $('handleRtt').textContent = `${state.rttMs} ms`;
      break;
    case 'status':
      if (msg.displays && msg.displays.length) state.displays = msg.displays;
      if (msg.caps) state.hostCaps = msg.caps;
      if (msg.status) {
        state.displayId = msg.status.display_id;
        state.encoderText = msg.status.encoder || '--';
        state.privacyScreen = !!msg.status.privacy_screen;
        if (msg.status.fps > 0) state.fps = msg.status.fps;
        if (msg.status.bitrate_kbps > 0) state.bitrateKbps = msg.status.bitrate_kbps;
        if (msg.status.profile) state.profile = msg.status.profile;
        if (msg.status.host_mem_mb) state.hostMemMB = msg.status.host_mem_mb;
        const notice = $('stageNotice');
        if (msg.status.warning) {
          notice.textContent = msg.status.warning;
          notice.classList.remove('hidden');
        } else {
          notice.classList.add('hidden');
        }
      }
      renderMonitorBar();
      updateProfileBtn();
      updatePrivacyBtn();
      if (!$('settingsModal').classList.contains('hidden')) syncStreamSelects();
      if (!$('minimapModal').classList.contains('hidden')) renderMinimap();
      updateStatsHUD();
      break;
    case 'error':
      if (msg.err) showToast(msg.err);
      break;
    case 'cursor':
      if (msg.txt && ALLOWED_CURSORS.has(msg.txt)) {
        state.remoteCursorCSS = msg.txt;
        if (state.hardwareCursor) applyCursorStyle();
      }
      break;
    case 'clipboard':
      if (msg.txt && !state.popout && window.clientApplyClipboard) {
        window.clientApplyClipboard(msg.txt);
      }
      break;
    case 'clipboard_img':
      if (!state.popout && window.clientPullClipboardImage) {
        window.clientPullClipboardImage(hostBaseURL(), state.pin);
      }
      break;
  }
}

/* ================= Multi-Monitor Bar & 2D Topology ================= */
function updateHandleLabel() {
  if (!$('handleLabel')) return;
  const cur = getCurrentDisplay();
  const base = cur ? `${cur.primary ? '主屏' : '屏幕'} ${Number(cur.id) || state.displayId}` : `屏 ${state.displayId}`;
  $('handleLabel').textContent = state.viewOnly ? `观看 · ${base}` : base;
}

function switchToDisplay(id) {
  const exists = (state.displays || []).some(d => d.id === id);
  if (!exists || id === state.displayId) return;
  state.displayId = id;
  sendCtrl({ t: 'switch_display', disp: id });
  renderMonitorBar();
  if (!$('settingsModal').classList.contains('hidden')) syncStreamSelects();
  if (!$('minimapModal').classList.contains('hidden')) renderMinimap();
  showToast(`已切换到屏幕 #${id}`);
  updateWindowTitle();
}

function renderMonitorBar() {
  const bar = $('monitorBar');
  bar.innerHTML = (state.displays || []).map(d => {
    const id = Number(d.id) || 1;
    return `
    <div class="mon-chip ${id === state.displayId ? 'active' : ''}" title="${escHtml(d.label)} · ${escHtml(d.adapter_name || 'GPU')} (Ctrl+Alt+${id})">
      <button class="mon-switch" data-id="${id}">${d.primary ? '主' : '屏'}${id}</button>
      <button class="mon-pop" data-id="${id}" title="弹出独立窗口同时查看屏幕 #${id}">${SVG_POPOUT}</button>
    </div>
  `;
  }).join('');

  updateHandleLabel();

  bar.querySelectorAll('.mon-switch').forEach(btn => {
    btn.addEventListener('click', () => switchToDisplay(Number(btn.dataset.id)));
  });
  bar.querySelectorAll('.mon-pop').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const id = Number(btn.dataset.id);
      if (window.clientOpenMonitorWindow) {
        window.clientOpenMonitorWindow(state.hostAddr, state.pin, id);
        showToast(`已弹出独立窗口查看屏幕 #${id}`);
      }
    });
  });
}

function renderMinimap() {
  const canvas = $('minimapCanvas');
  const ds = state.displays || [];
  if (!ds.length) {
    canvas.innerHTML = '<div class="empty-hint">暂无屏幕信息</div>';
    return;
  }
  let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
  ds.forEach(d => {
    minX = Math.min(minX, d.x);
    minY = Math.min(minY, d.y);
    maxX = Math.max(maxX, d.x + d.width);
    maxY = Math.max(maxY, d.y + d.height);
  });
  const totalW = Math.max(1, maxX - minX);
  const totalH = Math.max(1, maxY - minY);
  const pad = 16;
  const cw = canvas.clientWidth || 420;
  const ch = canvas.clientHeight || 225;
  const scale = Math.min((cw - pad * 2) / totalW, (ch - pad * 2) / totalH);
  const ox = (cw - totalW * scale) / 2;
  const oy = (ch - totalH * scale) / 2;

  canvas.innerHTML = ds.map(d => {
    const id = Number(d.id) || 1;
    const dw = Number(d.width) || 0;
    const dh = Number(d.height) || 0;
    const dx = Number(d.x) || 0;
    const dy = Number(d.y) || 0;
    const left = Math.round(ox + (dx - minX) * scale);
    const top = Math.round(oy + (dy - minY) * scale);
    const w = Math.max(44, Math.round(dw * scale) - 3);
    const h = Math.max(30, Math.round(dh * scale) - 3);
    const gpuShort = (d.adapter_name || '').includes('NVIDIA') ? 'RTX' : ((d.adapter_name || '').includes('Intel') ? 'Intel' : 'GPU');
    return `
      <div class="mm-screen ${id === state.displayId ? 'active' : ''}" data-id="${id}"
           style="left:${left}px;top:${top}px;width:${w}px;height:${h}px;" title="${escHtml(d.label)} · ${escHtml(d.adapter_name || '')}">
        <button class="mm-pop" data-id="${id}" title="弹出独立窗口">${SVG_POPOUT}</button>
        <div class="mm-title">${d.primary ? '主' : '屏'}${id}</div>
        <div class="mm-sub">${dw}×${dh} · ${gpuShort}</div>
      </div>
    `;
  }).join('');

  canvas.querySelectorAll('.mm-screen').forEach(el => {
    el.addEventListener('click', () => {
      switchToDisplay(Number(el.dataset.id));
      closePopovers();
    });
  });
  canvas.querySelectorAll('.mm-pop').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const id = Number(btn.dataset.id);
      if (window.clientOpenMonitorWindow) {
        window.clientOpenMonitorWindow(state.hostAddr, state.pin, id);
        showToast(`已弹出独立窗口查看屏幕 #${id}`);
      }
      closePopovers();
    });
  });
}

function updateStatsHUD() {
  const v = $('remoteVideo');
  const res = v.videoWidth ? `${v.videoWidth}×${v.videoHeight}` : '--';
  $('hudStats').textContent = `延迟 ${state.rttMs}ms · ${res}`;
}

function updateAudioBtn() {
  const btn = $('btnAudio');
  btn.classList.toggle('active', !state.muted);
  $('iconAudioOn')?.classList.toggle('hidden', state.muted);
  $('iconAudioOff')?.classList.toggle('hidden', !state.muted);
  if ($('chkStageAudio')) $('chkStageAudio').checked = !state.muted;
  $('remoteAudio').muted = state.muted;
}

function updateHotkeyBtn() {
  $('btnHotkeyHook').classList.toggle('active', state.hookHotkeys);
  if ($('chkStageHookHotkeys')) $('chkStageHookHotkeys').checked = state.hookHotkeys;
}

function updateWakeBtn() {
  const btn = $('btnWakeHost');
  if (state.hostMAC) {
    btn.classList.remove('hidden');
    btn.title = `向被控端网卡 (${state.hostMAC}) 发送局域网唤醒包 (WOL)`;
  } else {
    btn.classList.add('hidden');
  }
}

function setStatsOverlayVisible(on, persist = true) {
  state.showStats = !!on;
  $('statsOverlay').classList.toggle('hidden', !state.showStats);
  $('btnStats').classList.toggle('active', state.showStats);
  if (state.showStats) {
    positionStatsOverlay(uiPrefs.statsPos.x, uiPrefs.statsPos.y, false);
  }
  if (persist) saveUIPrefs();
  if (window.clientSetDarkChrome) window.clientSetDarkChrome((uiPrefs.theme || 'dark') !== 'light');
  syncCustomizationControls();
}

function toggleStatsOverlay() {
  setStatsOverlayVisible(!state.showStats, true);
}

function openQuickText() {
  if (state.viewOnly) {
    showToast('当前为仅观看模式，已禁止操控');
    return;
  }
  closePopovers();
  sendCtrl({ t: 'release_all_keys' });
  $('quickTextBar').classList.remove('hidden');
  const inp = $('quickTextInput');
  inp.value = '';
  inp.focus();
}

function closeQuickText() {
  $('quickTextBar').classList.add('hidden');
  $('viewport').focus();
}

function sendQuickText() {
  if (state.viewOnly) {
    closeQuickText();
    showToast('当前为仅观看模式，已禁止操控');
    return;
  }
  const txt = $('quickTextInput').value;
  if (txt) {
    sendCtrl({ t: 'unicode_text', txt });
    $('quickTextInput').value = '';
    showToast('已发送到被控端当前光标处');
  }
  closeQuickText();
}

async function captureScreenshotToClipboard() {
  const v = $('remoteVideo');
  if (!v.videoWidth || !v.videoHeight) {
    showToast('当前尚无画面可截图');
    return;
  }
  const c = document.createElement('canvas');
  c.width = v.videoWidth;
  c.height = v.videoHeight;
  const ctx = c.getContext('2d');
  ctx.drawImage(v, 0, 0, c.width, c.height);
  const dataURL = c.toDataURL('image/png');
  if (window.clientWriteClipboardImageBase64) {
    showToast('正在保存原图到控制端剪贴板...');
    window.clientWriteClipboardImageBase64(dataURL, `已截取 ${c.width}×${c.height} 原图到控制端剪贴板（可直接 Ctrl+V）`);
  }
}

/* ================= Settings Sheet Sync & Hardware Auto-Detection ================= */
function openSettingsTab(tabName) {
  document.querySelectorAll('#settingsTabs .seg-tab').forEach(t => {
    t.classList.toggle('active', t.dataset.tab === tabName);
  });
  document.querySelectorAll('.settings-sheet .tab-pane').forEach(p => {
    p.classList.toggle('active', p.id === `tab-${tabName}`);
  });
}

function syncStreamSelects() {
  const disp = getCurrentDisplay();
  const caps = state.hostCaps;
  const lim = computeEffectiveLimits(disp, caps);

  const summaryEl = $('hwAutoSummary');
  if (summaryEl) {
    const label = (caps && caps.backend_label) || '检测中';
    const isHW = !caps || caps.has_hardware_enc;
    const resTxt = disp ? `${disp.width}×${disp.height} ${lim.monHz}Hz` : '--';
    summaryEl.classList.toggle('warn', !isHW);
    summaryEl.textContent = isHW
      ? `硬件加速已就绪：${label} · 当前屏幕 ${resTxt}（安全上限 ${lim.maxFPS} FPS / ${Math.round(lim.maxBR / 1000)}M）`
      : `当前被控端无独立硬编：${label} · 当前屏幕 ${resTxt}（已自动限制 ≤${lim.maxFPS} FPS 防卡顿）`;
  }

  const diagEl = $('hwDiagBox');
  if (diagEl) {
    const gpuLine = disp ? `${disp.adapter_name || '未知显卡'} · 坐标 (${disp.x}, ${disp.y})` : '--';
    const rt = classifyRemoteAddrJS(state.hostAddr);
    diagEl.textContent = [
      `被控端地址：${state.hostAddr || '--'}（${rt.label}）`,
      `被控端硬件编码：${(caps && caps.backend_label) || '--'}（H.265 ${caps && caps.has_hevc ? '支持' : '不支持'}）`,
      `控制端浏览器 H.265 解码：${state.localHasH265 ? '支持' : '仅 H.264'}`,
      `当前激活屏幕：${disp ? disp.label : '--'}`,
      `当前屏幕所属显卡：${gpuLine}`,
      `被控端常驻内存：${state.hostMemMB ? state.hostMemMB.toFixed(1) + ' MB' : '--'}`,
    ].join('\n');
  }

  const selFps = $('selFps');
  const fpsSet = new Set([30, 60, 90, 120, 144]);
  if (lim.monHz >= 30 && lim.monHz <= 144) fpsSet.add(lim.monHz);
  const fpsList = Array.from(fpsSet).sort((a, b) => a - b);
  const clampedFps = Math.min(state.fps, lim.maxFPS);
  selFps.innerHTML = fpsList.map(v => {
    const over = v > lim.maxFPS;
    let note = '';
    if (over) {
      note = v > lim.monHz ? `（超出屏幕 ${lim.monHz}Hz）` : '（超出当前编码上限）';
    } else if (v === lim.maxFPS) {
      note = '（当前屏满刷）';
    }
    return `<option value="${v}" ${over ? 'disabled' : ''}>${v} FPS${note}</option>`;
  }).join('');
  const bestFps = fpsList.filter(v => v <= clampedFps).pop() || 30;
  selFps.value = String(bestFps);

  const selBr = $('selBitrate');
  const brOpts = [
    [2000, '2 Mbps（弱网保流畅）'],
    [3000, '3 Mbps（弱网省流）'],
    [4000, '4 Mbps（低带宽流畅）'],
    [5000, '5 Mbps（跨网流畅）'],
    [8000, '8 Mbps（跨网清晰推荐）'],
    [12000, '12 Mbps（跨网高清）'],
    [16000, '16 Mbps（流畅清晰）'],
    [25000, '25 Mbps（局域网推荐）'],
    [40000, '40 Mbps（超清文字）'],
    [60000, '60 Mbps（4K 原画）'],
    [100000, '100 Mbps（局域网满速）'],
  ];
  const clampedBr = Math.min(state.bitrateKbps, lim.maxBR);
  selBr.innerHTML = brOpts.map(([v, txt]) => {
    const over = v > lim.maxBR;
    return `<option value="${v}" ${over ? 'disabled' : ''}>${txt}${over ? ' · 超出上限' : ''}</option>`;
  }).join('');
  const bestBr = brOpts.map(x => x[0]).filter(v => v <= clampedBr).pop() || 2000;
  selBr.value = String(bestBr);

  $('selProfile').value = state.profile;
  $('selMaxHeight').value = String(state.maxHeight);
  $('selFitMode').value = state.fitMode;
  $('selCaptureMode').value = state.captureMode;
  $('chkStageHardwareCursor').checked = state.hardwareCursor;
  $('chkStageHookHotkeys').checked = state.hookHotkeys;
  $('chkStageAudio').checked = !state.muted;
  if (window.clientSetDarkChrome) window.clientSetDarkChrome((uiPrefs.theme || 'dark') !== 'light');
  syncCustomizationControls();
}

function setGameMode(on) {
  state.gameMode = on;
  if (window.clientSetGameMode) window.clientSetGameMode(on);

  const btn = $('btnGameMode');
  const pill = $('gamePill');
  const hud = $('hudZone');

  btn.classList.toggle('game-on', on);
  if (on) {
    closePopovers();
    closeQuickText();
    if (state.profile !== 'game') {
      state.profile = 'game';
      resetAbrCooldown(15000);
      updateProfileBtn();
      sendCtrl({ t: 'set_stream', pr: 'game' });
    }
    hud.classList.add('hidden');
    pill.classList.remove('hidden', 'dim');
    clearTimeout(pill._t);
    pill._t = setTimeout(() => pill.classList.add('dim'), 2500);

    const v = $('remoteVideo');
    try {
      const p = v.requestPointerLock({ unadjustedMovement: true });
      if (p && p.catch) p.catch(() => v.requestPointerLock());
    } catch (_) {
      try { v.requestPointerLock(); } catch (__) {}
    }
  } else {
    hud.classList.remove('hidden');
    pill.classList.add('hidden');
    if (document.pointerLockElement) document.exitPointerLock();
    sendCtrl({ t: 'release_all_keys' });
  }
}

document.addEventListener('pointerlockchange', () => {
  if (!document.pointerLockElement && state.gameMode) {
    setGameMode(false);
    showToast('已退出游戏锁鼠模式');
  }
});

function updateViewOnlyBtn() {
  const btn = $('btnViewOnly');
  const txt = $('viewOnlyText');
  if (btn) btn.classList.toggle('active', state.viewOnly);
  if (txt) txt.textContent = state.viewOnly ? '仅观看' : '操控中';
  updateHandleLabel();
}

function updatePrivacyBtn() {
  const btn = $('btnPrivacyScreen');
  const txt = $('privacyText');
  if (btn) btn.classList.toggle('active', state.privacyScreen);
  if (txt) txt.textContent = state.privacyScreen ? '隐私中' : '隐私屏';
}

async function toggleFullscreenUI() {
  if (!window.clientToggleFullscreen) return;
  try {
    const isFS = await window.clientToggleFullscreen();
    $('btnFullscreen')?.classList.toggle('active', !!isFS);
  } catch (_) {}
}

// Native Go callbacks
window.__onNativeKey = (vk, scan, down, ext) => {
  if (!state.pc || state.viewOnly) return;
  if (document.activeElement && ['INPUT', 'SELECT', 'TEXTAREA'].includes(document.activeElement.tagName)) return;
  sendCtrl({ t: 'key', vk, sc: scan, dn: down, ext });
};
window.__onToggleGameMode = () => {
  if (!state.pc || state.viewOnly) {
    if (state.pc && state.viewOnly) showToast('当前为仅观看模式，请先切换为操控中');
    return;
  }
  sendCtrl({ t: 'release_all_keys' });
  setGameMode(!state.gameMode);
};
window.__onToggleStats = () => {
  if (!state.pc) return;
  sendCtrl({ t: 'release_all_keys' });
  toggleStatsOverlay();
};
window.__onQuickText = () => {
  if (!state.pc) return;
  if ($('quickTextBar').classList.contains('hidden')) openQuickText();
  else closeQuickText();
};
window.__onSwitchDisplay = (id) => {
  if (!state.pc) return;
  sendCtrl({ t: 'release_all_keys' });
  switchToDisplay(id);
};
window.__onLocalClipboard = (txt) => {
  if (!state.pc || state.popout || state.viewOnly) return;
  sendCtrl({ t: 'clipboard', txt });
};
window.__onClipToast = (msg) => showToast(msg);

/* ================= Stage Input Binding ================= */
function bindStageInput() {
  const vp = $('viewport');
  vp.addEventListener('contextmenu', (e) => e.preventDefault());

  vp.addEventListener('mousemove', (e) => {
    if (!state.pc || state.viewOnly) return;
    if (state.gameMode && document.pointerLockElement) {
      if (e.movementX || e.movementY) queueRelativeMouse(e.movementX, e.movementY);
      return;
    }
    const p = getNormCoords(e.clientX, e.clientY, true);
    if (!p) return;
    queueAbsoluteMouse(p.x, p.y);
  });

  vp.addEventListener('mousedown', (e) => {
    if (!state.pc || state.viewOnly) return;
    e.preventDefault();
    vp.focus();
    if (state.gameMode && document.pointerLockElement) {
      state.pressedButtons.add(e.button);
      sendCtrl({ t: 'mouse_btn', btn: e.button, dn: true, hp: false });
    } else {
      const p = getNormCoords(e.clientX, e.clientY, false);
      if (!p) return;
      state.pressedButtons.add(e.button);
      sendCtrl({ t: 'mouse_btn', btn: e.button, dn: true, hp: true, x: p.x, y: p.y });
    }
  });

  window.addEventListener('mouseup', (e) => {
    if (!state.pc || state.viewOnly || !state.pressedButtons.has(e.button)) return;
    state.pressedButtons.delete(e.button);
    if (state.gameMode && document.pointerLockElement) {
      sendCtrl({ t: 'mouse_btn', btn: e.button, dn: false, hp: false });
    } else {
      const p = getNormCoords(e.clientX, e.clientY, true);
      if (!p) {
        sendCtrl({ t: 'mouse_btn', btn: e.button, dn: false, hp: false });
        return;
      }
      sendCtrl({ t: 'mouse_btn', btn: e.button, dn: false, hp: true, x: p.x, y: p.y });
    }
  });

  vp.addEventListener('wheel', (e) => {
    if (!state.pc || state.viewOnly) return;
    e.preventDefault();
    let dy = 0, dx = 0;
    if (e.deltaMode === 1) {
      dy = Math.round(-e.deltaY * 40);
      dx = Math.round(e.deltaX * 40);
    } else if (e.deltaMode === 2) {
      dy = e.deltaY > 0 ? -360 : 360;
    } else {
      const addY = -e.deltaY * 1.2;
      const addX = e.deltaX * 1.2;
      if (addY !== 0 && state.wheelAccY !== 0 && Math.sign(addY) !== Math.sign(state.wheelAccY)) state.wheelAccY = 0;
      if (addX !== 0 && state.wheelAccX !== 0 && Math.sign(addX) !== Math.sign(state.wheelAccX)) state.wheelAccX = 0;
      state.wheelAccY += addY;
      state.wheelAccX += addX;
      if (Math.abs(state.wheelAccY) >= 12) {
        dy = Math.trunc(state.wheelAccY);
        state.wheelAccY -= dy;
      }
      if (Math.abs(state.wheelAccX) >= 12) {
        dx = Math.trunc(state.wheelAccX);
        state.wheelAccX -= dx;
      }
    }
    if (dy !== 0 || dx !== 0) {
      sendCtrl({ t: 'mouse_wheel', dx, dy });
    }
  }, { passive: false });

  window.addEventListener('keydown', (e) => {
    if (!state.pc) return;
    if (document.activeElement && ['INPUT', 'SELECT', 'TEXTAREA'].includes(document.activeElement.tagName)) return;

    if (e.code === 'F11' && !state.gameMode) {
      e.preventDefault();
      toggleFullscreenUI();
      return;
    }
    if (state.viewOnly) return;
    const mapped = CODE_TO_VK[e.code];
    if (!mapped) return;
    e.preventDefault();
    sendCtrl({ t: 'key', vk: mapped[0], dn: true, ext: mapped[1] });
  });

  window.addEventListener('keyup', (e) => {
    if (!state.pc || state.viewOnly) return;
    const inInput = document.activeElement && ['INPUT', 'SELECT', 'TEXTAREA'].includes(document.activeElement.tagName);
    if (inInput && !MODIFIER_CODES.has(e.code)) return;
    if (e.code === 'F11' && !state.gameMode) {
      e.preventDefault();
      return;
    }
    const mapped = CODE_TO_VK[e.code];
    if (!mapped) return;
    if (!inInput) e.preventDefault();
    sendCtrl({ t: 'key', vk: mapped[0], dn: false, ext: mapped[1] });
  });

  window.addEventListener('blur', () => {
    state.pressedButtons.clear();
    if (state.pc) sendCtrl({ t: 'release_all_keys' });
  });
}

/* ================= File Upload & Remote File Browser ================= */
function uploadFiles(fileList) {
  if (state.viewOnly) {
    showToast('当前为仅观看模式，已禁止上传文件');
    return;
  }
  const files = Array.from(fileList || []);
  if (!files.length) return;
  let idx = 0;

  const next = () => {
    if (idx >= files.length) {
      $('uploadBar').classList.add('hidden');
      showToast(`已传送 ${files.length} 个文件到被控端`);
      if (!$('fileDrawer').classList.contains('hidden')) loadRemoteFiles(state.curDir || 'received');
      return;
    }
    const f = files[idx++];
    $('uploadBar').classList.remove('hidden');
    $('uploadName').textContent = `上传：${f.name}`;
    $('uploadPct').textContent = '0%';
    $('uploadFill').style.width = '0%';

    const startTime = Date.now();
    const xhr = new XMLHttpRequest();
    xhr.open('POST', `${hostBaseURL()}/api/files/upload?name=${encodeURIComponent(f.name)}`);
    xhr.setRequestHeader('X-AirPane-PIN', state.pin);
    xhr.upload.onprogress = (ev) => {
      if (!ev.lengthComputable) return;
      const pct = Math.round((ev.loaded / ev.total) * 100);
      const sec = Math.max(0.1, (Date.now() - startTime) / 1000);
      const mbps = (ev.loaded / 1024 / 1024 / sec).toFixed(1);
      $('uploadPct').textContent = `${pct}% (${mbps} MB/s)`;
      $('uploadFill').style.width = `${pct}%`;
    };
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) next();
      else {
        $('uploadBar').classList.add('hidden');
        showToast('文件上传失败：' + xhr.responseText);
      }
    };
    xhr.onerror = () => {
      $('uploadBar').classList.add('hidden');
      showToast('上传网络中断');
    };
    xhr.send(f);
  };
  next();
}

function formatSize(bytes) {
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB';
  if (bytes < 1024 * 1024 * 1024) return (bytes / 1024 / 1024).toFixed(1) + ' MB';
  return (bytes / 1024 / 1024 / 1024).toFixed(2) + ' GB';
}

async function loadRemoteFiles(dir) {
  const list = $('fileList');
  list.innerHTML = '<div class="empty-hint">加载目录中...</div>';
  try {
    const resp = await fetch(`${hostBaseURL()}/api/files/list?dir=${encodeURIComponent(dir)}`, {
      headers: { 'X-AirPane-PIN': state.pin },
    });
    if (!resp.ok) throw new Error(await resp.text());
    const data = await resp.json();
    state.curDir = data.dir;
    state.parentDir = data.parent;
    $('curDirPath').textContent = data.dir;
    $('curDirPath').title = data.dir;

    const entries = data.entries || [];
    if (!entries.length) {
      list.innerHTML = '<div class="empty-hint">当前目录为空</div>';
      return;
    }
    list.innerHTML = entries.map(e => {
      const isDir = Boolean(e.is_dir);
      return `
      <div class="file-item" data-path="${encodeURIComponent(e.path || '')}" data-dir="${isDir ? 'true' : 'false'}">
        <span class="file-name">${isDir ? SVG_FOLDER : SVG_FILE}<span>${escHtml(e.name)}</span></span>
        <span class="file-size">${isDir ? '文件夹' : formatSize(Number(e.size) || 0)}</span>
      </div>
    `;
    }).join('');
    list.querySelectorAll('.file-item').forEach(el => {
      el.addEventListener('click', () => {
        const p = decodeURIComponent(el.dataset.path);
        if (el.dataset.dir === 'true') loadRemoteFiles(p);
        else {
          const url = `${hostBaseURL()}/api/files/download?path=${encodeURIComponent(p)}&pin=${encodeURIComponent(state.pin)}`;
          const a = document.createElement('a');
          a.href = url;
          a.download = '';
          document.body.appendChild(a);
          a.click();
          a.remove();
          showToast('开始高速下载到控制端...');
        }
      });
    });
  } catch (e) {
    list.innerHTML = `<div class="empty-hint">读取失败：${escHtml(e.message)}</div>`;
  }
}

function closePopovers() {
  $('settingsModal').classList.add('hidden');
  $('fileDrawer').classList.add('hidden');
  $('comboModal').classList.add('hidden');
  $('minimapModal').classList.add('hidden');
  scheduleCloseHud(600);
}

/* ================= Customization Control Bindings ================= */
function bindCustomizationUI() {
  // Quick theme button on launcher
  $('btnThemeQuick')?.addEventListener('click', () => {
    uiPrefs.theme = uiPrefs.theme === 'light' ? 'dark' : 'light';
    applyUIPrefs();
    saveUIPrefs();
  });

  // Settings tabs
  document.querySelectorAll('#settingsTabs .seg-tab').forEach(tab => {
    tab.addEventListener('click', () => openSettingsTab(tab.dataset.tab));
  });

  // Video Profile mini-segmented control
  document.querySelectorAll('#segProfile button').forEach(btn => {
    btn.addEventListener('click', () => {
      $('selProfile').value = btn.dataset.val;
      document.querySelectorAll('#segProfile button').forEach(b => b.classList.toggle('active', b === btn));
    });
  });

  // Instant Control switches in Tab 2
  $('chkStageHardwareCursor').addEventListener('change', (e) => {
    state.hardwareCursor = e.target.checked;
    applyViewportStyle();
    sendCtrl({ t: 'set_stream', dm: !state.hardwareCursor });
    saveUIPrefs();
    persistClientConfig();
    showToast(state.hardwareCursor ? '已开启本地零延迟光标' : '已切回视频内嵌远端光标');
  });
  $('chkStageHookHotkeys').addEventListener('change', (e) => {
    state.hookHotkeys = e.target.checked;
    updateHotkeyBtn();
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    persistClientConfig();
  });
  $('chkStageAudio').addEventListener('change', (e) => {
    state.muted = !e.target.checked;
    updateAudioBtn();
    sendCtrl({ t: 'set_stream', aud: !state.muted });
  });

  // Floating Stats Widget customization (Tab 3)
  $('chkShowStats').addEventListener('change', (e) => setStatsOverlayVisible(e.target.checked));
  document.querySelectorAll('#segStatsStyle button').forEach(btn => {
    btn.addEventListener('click', () => {
      uiPrefs.statsStyle = btn.dataset.val;
      applyUIPrefs();
      saveUIPrefs();
    });
  });
  $('rngStatsOpacity').addEventListener('input', (e) => {
    uiPrefs.statsOpacity = Number(e.target.value);
    applyUIPrefs();
    saveUIPrefs();
  });
  $('chkStatsBlur').addEventListener('change', (e) => {
    uiPrefs.statsBlur = e.target.checked;
    applyUIPrefs();
    saveUIPrefs();
  });
  document.querySelectorAll('#segStatsSize button').forEach(btn => {
    btn.addEventListener('click', () => {
      uiPrefs.statsSize = btn.dataset.val;
      applyUIPrefs();
      saveUIPrefs();
    });
  });
  $('chkStatsClickThrough').addEventListener('change', (e) => {
    uiPrefs.statsClickThrough = e.target.checked;
    applyUIPrefs();
    saveUIPrefs();
    showToast(uiPrefs.statsClickThrough ? '悬浮窗已锁定鼠标穿透' : '已解锁悬浮窗，可直接拖拽移动');
  });
  document.querySelectorAll('[data-snap]').forEach(btn => {
    btn.addEventListener('click', () => snapStatsCorner(btn.dataset.snap));
  });
  document.querySelectorAll('#metricChips .metric-chip').forEach(chip => {
    chip.addEventListener('click', () => {
      const m = chip.dataset.m;
      uiPrefs.statsMetrics[m] = !(uiPrefs.statsMetrics[m] !== false);
      applyUIPrefs();
      saveUIPrefs();
    });
  });

  // Stats overlay inline quick action buttons
  $('btnStatsMode')?.addEventListener('click', (e) => {
    e.stopPropagation();
    uiPrefs.statsStyle = uiPrefs.statsStyle === 'card' ? 'pill' : 'card';
    applyUIPrefs();
    saveUIPrefs();
  });
  $('btnStatsCustomize')?.addEventListener('click', (e) => {
    e.stopPropagation();
    closePopovers();
    syncStreamSelects();
    openSettingsTab('custom');
    $('settingsModal').classList.remove('hidden');
    openHud();
  });
  $('btnStatsClose')?.addEventListener('click', (e) => {
    e.stopPropagation();
    setStatsOverlayVisible(false);
  });

  // HUD mode, opacity, global theme & accent color
  document.querySelectorAll('#segHudMode button').forEach(btn => {
    btn.addEventListener('click', () => {
      uiPrefs.hudMode = btn.dataset.val;
      applyUIPrefs();
      saveUIPrefs();
    });
  });
  $('rngHudOpacity').addEventListener('input', (e) => {
    uiPrefs.hudOpacity = Number(e.target.value);
    applyUIPrefs();
    saveUIPrefs();
  });
  document.querySelectorAll('#segTheme button').forEach(btn => {
    btn.addEventListener('click', () => {
      uiPrefs.theme = btn.dataset.val;
      applyUIPrefs();
      saveUIPrefs();
    });
  });
  document.querySelectorAll('#accentDots .accent-dot').forEach(dot => {
    dot.addEventListener('click', () => {
      uiPrefs.accent = dot.dataset.accent;
      applyUIPrefs();
      saveUIPrefs();
    });
  });

  // Capture mode instant apply (Tab 4)
  $('selCaptureMode').addEventListener('change', () => {
    state.captureMode = $('selCaptureMode').value;
    sendCtrl({ t: 'set_stream', cm: state.captureMode });
    showToast('已切换画面采集方式');
  });

  // Reset UI preferences
  $('btnResetUI')?.addEventListener('click', () => {
    uiPrefs = structuredClone(DEFAULT_UI_PREFS);
    applyUIPrefs();
    saveUIPrefs();
    showToast('已恢复默认外观与悬浮窗布局');
  });
}

function persistClientConfig() {
  if (!state.fromHub && !state.popout && window.clientSaveConfig) {
    window.clientSaveConfig(
      state.hostAddr, state.hostMAC, state.pin, state.fps, state.bitrateKbps,
      state.maxHeight, state.codec, state.profile, state.hookHotkeys, state.hardwareCursor, state.autoConnect
    );
  }
}

/* ================= Bootstrap ================= */
async function init() {
  applyUIPrefs();
  bindStageInput();
  bindDynamicIslandHud();
  initDraggableStatsWidget();
  bindCustomizationUI();
  detectLocalBrowserDecoder();

  let dragDepth = 0;
  document.addEventListener('dragenter', (e) => {
    e.preventDefault();
    if (!state.pc || state.viewOnly) return;
    dragDepth++;
    $('dropOverlay').classList.remove('hidden');
  });
  document.addEventListener('dragover', (e) => { e.preventDefault(); });
  document.addEventListener('dragleave', (e) => {
    if (!state.pc || state.viewOnly) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) $('dropOverlay').classList.add('hidden');
  });
  document.addEventListener('drop', (e) => {
    e.preventDefault();
    dragDepth = 0;
    $('dropOverlay').classList.add('hidden');
    if (!state.pc) return;
    if (state.viewOnly) {
      showToast('当前为仅观看模式，已禁止上传文件');
      return;
    }
    if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
      uploadFiles(e.dataTransfer.files);
    }
  });

  $('btnScan').addEventListener('click', scanLAN);
  $('btnConnect').addEventListener('click', () => connect(false));
  $('btnWakeHost').addEventListener('click', async () => {
    if (!state.hostMAC || !window.clientWakeHost) return;
    try {
      await window.clientWakeHost(state.hostMAC);
      showToast(`已向被控端网卡 (${state.hostMAC}) 发送唤醒魔术包`);
    } catch (e) {
      showToast('唤醒失败：' + e);
    }
  });
  $('inputPin').addEventListener('keydown', (e) => { if (e.key === 'Enter') connect(false); });
  $('inputHost').addEventListener('keydown', (e) => { if (e.key === 'Enter') connect(false); });

  document.querySelectorAll('.preset-btn').forEach(btn => {
    btn.addEventListener('click', () => {
      document.querySelectorAll('.preset-btn').forEach(b => b.classList.remove('active'));
      btn.classList.add('active');
      state.profile = btn.dataset.profile || 'office';
      state.fps = Number(btn.dataset.fps);
      state.bitrateKbps = Number(btn.dataset.br);
      state.maxHeight = Number(btn.dataset.mh);
    });
  });

  $('btnMinimap').addEventListener('click', () => {
    const open = $('minimapModal').classList.contains('hidden');
    closePopovers();
    if (open) {
      $('minimapModal').classList.remove('hidden');
      renderMinimap();
      openHud();
    }
  });
  $('btnProfileToggle').addEventListener('click', () => {
    const order = ['office', 'remote', 'game'];
    const nextIdx = (order.indexOf(state.profile) + 1) % order.length;
    state.profile = order[nextIdx];
    const patch = { t: 'set_stream', pr: state.profile };
    if (state.profile === 'remote' && state.bitrateKbps > 12000) {
      state.bitrateKbps = 8000;
      patch.br = 8000;
    } else if (state.profile === 'office' && state.bitrateKbps < 16000 && !classifyRemoteAddrJS(state.hostAddr).remote) {
      state.bitrateKbps = 25000;
      patch.br = 25000;
    }
    resetAbrCooldown(15000);
    updateProfileBtn();
    sendCtrl(patch);
    const tips = {
      office: '已切换：办公省电模式（静止零占用）',
      remote: '已切换：跨网省流模式（低带宽防卡顿）',
      game: '已切换：游戏极速模式（稳定高帧）',
    };
    showToast(tips[state.profile] || '已切换画面模式');
  });
  $('btnGameMode').addEventListener('click', () => {
    if (state.viewOnly) {
      showToast('当前为仅观看模式，请先切换为操控中');
      return;
    }
    setGameMode(!state.gameMode);
  });
  $('btnViewOnly').addEventListener('click', () => {
    state.viewOnly = !state.viewOnly;
    if (state.viewOnly) {
      setGameMode(false);
      closeQuickText();
      sendCtrl({ t: 'release_all_keys' });
    }
    if (window.clientSetViewOnly) window.clientSetViewOnly(state.viewOnly);
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    updateViewOnlyBtn();
    updateWindowTitle();
    showToast(state.viewOnly ? '已切换：仅观看模式（防误触键鼠）' : '已切换：完全操控模式');
  });
  $('btnPrivacyScreen').addEventListener('click', () => {
    if (state.viewOnly) {
      showToast('当前为仅观看模式，无法切换被控端隐私屏');
      return;
    }
    const next = !state.privacyScreen;
    sendCtrl({ t: 'privacy_screen', priv: next });
    showToast(next ? '正在开启被控端隐私屏（黑屏防窥）...' : '正在恢复被控端屏幕显示...');
  });
  $('btnHotkeyHook').addEventListener('click', () => {
    state.hookHotkeys = !state.hookHotkeys;
    updateHotkeyBtn();
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    showToast(state.hookHotkeys ? '已开启系统热键发往被控端' : '已关闭系统热键拦截');
  });
  $('btnQuickText').addEventListener('click', () => {
    if ($('quickTextBar').classList.contains('hidden')) openQuickText();
    else closeQuickText();
  });
  $('btnSendQuickText').addEventListener('click', sendQuickText);
  $('quickTextInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); sendQuickText(); }
    if (e.key === 'Escape') { e.preventDefault(); closeQuickText(); }
  });
  $('btnScreenshot').addEventListener('click', captureScreenshotToClipboard);
  $('btnStats').addEventListener('click', toggleStatsOverlay);
  $('btnAudio').addEventListener('click', () => {
    state.muted = !state.muted;
    updateAudioBtn();
    sendCtrl({ t: 'set_stream', aud: !state.muted });
  });
  $('btnFullscreen').addEventListener('click', () => {
    toggleFullscreenUI();
  });
  $('btnPinHud').addEventListener('click', () => {
    uiPrefs.hudMode = state.hudPinned ? 'top-auto' : 'top-pin';
    applyUIPrefs();
    saveUIPrefs();
    showToast(state.hudPinned ? '已固定控制栏常驻显示' : '已恢复悬停自动收起');
  });
  $('btnCancelReconnect')?.addEventListener('click', () => {
    if (state.fromHub && window.clientCloseWindow) {
      disconnect(false);
      window.clientCloseWindow();
      return;
    }
    disconnect(true);
  });
  const retryFromOverlay = () => {
    const pinRow = $('connPinRow');
    if (pinRow && !pinRow.classList.contains('hidden')) {
      const nextPin = $('connPinInput').value.trim();
      $('inputPin').value = nextPin;
      state.pin = nextPin;
      state.pinEditedInOverlay = true;
    }
    connect(false);
  };
  $('btnConnRetry')?.addEventListener('click', retryFromOverlay);
  $('connPinInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') retryFromOverlay();
  });
  $('btnConnClose')?.addEventListener('click', () => {
    if (state.fromHub && window.clientCloseWindow) {
      disconnect(false);
      window.clientCloseWindow();
      return;
    }
    hideConnOverlay();
    disconnect(true);
  });
  $('btnDisconnect').addEventListener('click', () => {
    if (state.fromHub && window.clientCloseWindow) {
      disconnect(false);
      window.clientCloseWindow();
      return;
    }
    disconnect(true);
  });

  $('btnCombos').addEventListener('click', () => {
    if (state.viewOnly) {
      showToast('当前为仅观看模式，已禁止发送组合键');
      return;
    }
    const open = $('comboModal').classList.contains('hidden');
    closePopovers();
    if (open) {
      $('comboModal').classList.remove('hidden');
      openHud();
    }
  });
  document.querySelectorAll('.combo-item').forEach(btn => {
    btn.addEventListener('click', () => {
      if (state.viewOnly) {
        closePopovers();
        showToast('当前为仅观看模式，已禁止发送组合键');
        return;
      }
      sendCtrl({ t: 'combo', txt: btn.dataset.combo });
      closePopovers();
      showToast('已发送组合键到被控端');
    });
  });

  $('btnSettings').addEventListener('click', () => {
    const open = $('settingsModal').classList.contains('hidden');
    closePopovers();
    if (open) {
      syncStreamSelects();
      $('settingsModal').classList.remove('hidden');
      openHud();
    }
  });
  $('btnApplyStream').addEventListener('click', () => {
    state.profile = $('selProfile').value;
    state.fps = Number($('selFps').value);
    state.bitrateKbps = Number($('selBitrate').value);
    state.maxHeight = Number($('selMaxHeight').value);
    state.fitMode = $('selFitMode').value;
    state.captureMode = $('selCaptureMode').value;
    applyViewportStyle();
    resetAbrCooldown(20000);
    updateProfileBtn();
    sendCtrl({
      t: 'set_stream',
      pr: state.profile,
      fps: state.fps,
      br: state.bitrateKbps,
      mh: state.maxHeight,
      dm: !state.hardwareCursor,
      cm: state.captureMode,
    });
    persistClientConfig();
    closePopovers();
    showToast('画面与流畅度设置已生效');
  });

  $('btnFiles').addEventListener('click', async () => {
    if (window.clientOpenDualFiles) {
      closePopovers();
      try {
        await window.clientOpenDualFiles(state.hostAddr, state.pin, state.hostAlias || state.hostAddr);
        showToast('已打开双栏高速文件传输窗口');
      } catch (e) {
        showToast('打开文件传输窗口失败：' + e);
      }
      return;
    }
    const open = $('fileDrawer').classList.contains('hidden');
    closePopovers();
    if (open) {
      $('fileDrawer').classList.remove('hidden');
      loadRemoteFiles('received');
      openHud();
    }
  });
  $('filePicker').addEventListener('change', (e) => {
    uploadFiles(e.target.files);
    e.target.value = '';
  });
  $('btnOpenHostDir').addEventListener('click', async () => {
    if (state.viewOnly) {
      showToast('当前为仅观看模式，已禁止在被控端打开目录');
      return;
    }
    try {
      const resp = await fetch(`${hostBaseURL()}/api/files/open`, {
        method: 'POST',
        headers: { 'X-AirPane-PIN': state.pin },
      });
      if (!resp.ok) {
        showToast('打开失败：' + ((await resp.text()) || ('HTTP ' + resp.status)));
        return;
      }
      showToast('已在被控端打开文件接收目录');
    } catch (e) {
      showToast('打开失败：' + e.message);
    }
  });
  $('btnDirUp').addEventListener('click', () => {
    if (state.parentDir) loadRemoteFiles(state.parentDir);
  });
  document.querySelectorAll('.tab-btn').forEach(btn => {
    btn.addEventListener('click', () => {
      document.querySelectorAll('.tab-btn').forEach(b => b.classList.remove('active'));
      btn.classList.add('active');
      loadRemoteFiles(btn.dataset.dir);
    });
  });

  try {
    const boot = await window.clientGetBootstrap();
    if (boot && boot.prefs) {
      const p = boot.prefs;
      if (['dark', 'light', 'oled', 'bebop'].includes(p.theme)) uiPrefs.theme = p.theme;
      if (p.accent) uiPrefs.accent = p.accent;
      if (typeof p.hud_auto_hide === 'boolean') {
        if (!p.hud_auto_hide) uiPrefs.hudMode = 'top-pin';
        else if (uiPrefs.hudMode === 'top-pin') uiPrefs.hudMode = 'top-auto';
      }
      if (typeof p.show_stats === 'boolean') {
        setStatsOverlayVisible(p.show_stats, false);
      }
      applyUIPrefs();
    }
    if (boot && boot.config) {
      $('inputHost').value = boot.config.host_addr || '';
      state.hostMAC = boot.config.host_mac || '';
      $('inputPin').value = boot.config.pin || '';
      state.fps = boot.config.fps || 60;
      state.bitrateKbps = boot.config.bitrate_kbps || 25000;
      state.maxHeight = boot.config.max_height || 0;
      state.codec = boot.config.codec || 'auto';
      state.profile = boot.config.profile || 'office';
      state.hookHotkeys = boot.config.hook_hotkeys !== false;
      state.hardwareCursor = boot.config.hardware_cursor !== false;
      if (boot.prefs && typeof boot.prefs.hardware_cursor === 'boolean') {
        state.hardwareCursor = boot.prefs.hardware_cursor;
      }
      state.autoConnect = !!boot.config.auto_connect;
      $('chkHookHotkeys').checked = state.hookHotkeys;
      $('chkHardwareCursor').checked = state.hardwareCursor;
      $('chkAutoConnect').checked = state.autoConnect;
      $('selInitCodec').value = state.codec;
      let matchedPreset = false;
      document.querySelectorAll('.preset-btn').forEach(btn => {
        const hit = (btn.dataset.profile || 'office') === state.profile &&
          Number(btn.dataset.fps) === state.fps &&
          Number(btn.dataset.br) === state.bitrateKbps &&
          Number(btn.dataset.mh) === state.maxHeight;
        btn.classList.toggle('active', hit);
        if (hit) matchedPreset = true;
      });
      if (!matchedPreset) {
        const first = document.querySelector('.preset-btn');
        if (first) first.classList.add('active');
      }
      updateWakeBtn();
    }
    if (boot && boot.options) {
      const o = boot.options;
      state.popout = !!o.Popout;
      state.muted = !!o.Muted;
      state.fromHub = !!o.AutoConn;
      state.viewOnly = !!o.ViewOnly;
      state.wantPrivacyOnConnect = !!o.PrivacyScreen;
      if (window.clientSetViewOnly) window.clientSetViewOnly(state.viewOnly);
      if (o.Alias) state.hostAlias = o.Alias;
      if (o.Profile) state.profile = o.Profile;
      if (o.DisplayID > 0) state.displayId = o.DisplayID;
      if (o.AutoConn) {
        // CRITICAL: Always override host, PIN, MAC & stream defaults so stale standalone client.json never leaks into Hub sessions!
        const rt = classifyRemoteAddrJS(o.HostAddr || '');
        if (rt.remote && state.profile !== 'game') {
          state.profile = 'remote';
        }
        state.hostMAC = '';
        state.codec = 'auto';
        state.fps = 60;
        if (state.profile === 'remote') {
          state.maxHeight = 1080;
          state.bitrateKbps = 8000;
        } else if (state.profile === 'game') {
          state.maxHeight = 0;
          state.bitrateKbps = 40000;
        } else {
          state.maxHeight = 0;
          state.bitrateKbps = 25000;
        }
        $('selInitCodec').value = state.codec;
        $('inputHost').value = o.HostAddr || '';
        $('inputPin').value = o.PIN || '';
        await connect(false);
        return;
      }
      if (o.HostAddr) $('inputHost').value = o.HostAddr;
      if (o.PIN) $('inputPin').value = o.PIN;
    }
    if (!state.popout && state.autoConnect && $('inputHost').value && $('inputPin').value) {
      await connect(false);
      return;
    }
  } catch (_) {}

  scanLAN();
}

init();
