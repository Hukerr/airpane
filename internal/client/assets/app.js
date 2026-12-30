// AirPane Client · Unified Frameless Tab Bar + Control Center + Corner Stats Overlay + Ultra-Low-Latency WebRTC

const UI_PREFS_KEY = 'airpane_ui_prefs_v2';
const LEGACY_UI_PREFS_KEY = 'airpane_ui_prefs_v1';

const DEFAULT_UI_PREFS = {
  theme: 'dark',          // "dark" | "light" | "oled" | "bebop"
  accent: 'blue',         // "blue" | "indigo" | "purple" | "teal" | "green" | "orange" | "pink"
  hudMode: 'top-auto',    // "top-auto" | "top-pin" (fullscreen titlebar behavior)
  statsStyle: 'minimal',  // "minimal" | "pill" | "card"
  statsOpacity: 56,       // 0..100 (0 = pure transparent text only!)
  statsBlur: false,
  statsSize: 'md',        // "sm" | "md" | "lg"
  statsClickThrough: false,
  statsAnchor: 'br',      // "tl" | "tr" | "bl" | "br" | "custom"
  statsPos: { x: 14, y: 14 },
  statsMetrics: {
    enc: true, res: true, fps: true, mbps: true,
    rtt: true, jb: true, dec: true, loss: true, mem: true,
  },
};

function loadUIPrefs() {
  try {
    const raw = localStorage.getItem(UI_PREFS_KEY);
    if (raw) {
      const parsed = JSON.parse(raw);
      const style = ['minimal', 'pill', 'card'].includes(parsed.statsStyle) ? parsed.statsStyle : DEFAULT_UI_PREFS.statsStyle;
      const anchor = ['tl', 'tr', 'bl', 'br', 'custom'].includes(parsed.statsAnchor) ? parsed.statsAnchor : DEFAULT_UI_PREFS.statsAnchor;
      return {
        ...DEFAULT_UI_PREFS,
        ...parsed,
        statsStyle: style,
        statsAnchor: anchor,
        hudMode: parsed.hudMode === 'top-pin' ? 'top-pin' : 'top-auto',
        statsPos: { ...DEFAULT_UI_PREFS.statsPos, ...(parsed.statsPos || {}) },
        statsMetrics: { ...DEFAULT_UI_PREFS.statsMetrics, ...(parsed.statsMetrics || {}) },
      };
    }
    // Migrate theme/accent cleanly from v1 while adopting the new bottom-right minimal overlay default.
    const oldRaw = localStorage.getItem(LEGACY_UI_PREFS_KEY);
    if (oldRaw) {
      const old = JSON.parse(oldRaw);
      const base = structuredClone(DEFAULT_UI_PREFS);
      if (['dark', 'light', 'oled', 'bebop'].includes(old.theme)) base.theme = old.theme;
      if (old.accent) base.accent = old.accent;
      if (old.hudMode === 'top-pin') base.hudMode = 'top-pin';
      return base;
    }
    return structuredClone(DEFAULT_UI_PREFS);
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
        stats_style: ['minimal', 'pill', 'card'].includes(uiPrefs.statsStyle) ? uiPrefs.statsStyle : 'minimal',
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
  managed: false,
  bridge: '',
  standalone: false,
  directPeer: null,
  sessionRevision: 0,
  phase: 'connecting',
  firstFrameMs: null,
  hostLocked: false,
  controlDisabled: false,
  inputIssue: '',
  clipboardAck: null,
  voice: null,
  voiceSequence: 0,
  remoteCtrlKeys: new Set(),
  handledPaste: false,
  streamPatch: null,
  streamTimer: null,
  viewOnly: false,
  privacyScreen: false,
  wantPrivacyOnConnect: false,
  popout: false,
  muted: false,
  displayId: 1,
  displays: [],
  hostCaps: null,
  localHasH265: false,
  viewerHz: 0,
  autoPreset: false,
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
  isMaximized: false,
  isFullscreen: false,
  hudPinned: false,
  hudHideTimer: null,
  connectedAt: 0,
  lastFps: 0,
  lastMbps: 0,
  lastLossPct: 0,
  minimized: false,
  videoStream: null,
  screenshotToken: '',
  capturing: false,
  videoPaused: false,
  pauseTimer: null,
  frameResumeDeadline: 0,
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
  videoReceiver: null,
  audioReceiver: null,
  curVideoJbMs: -1,
  curAudioJbMs: -1,
  rttMs: 0,
  iceRttMs: -1,
  baselineRttMs: 0,
  lastJitterMs: 0,
  fastPingSupported: false,
  missedFastPings: 0,
  inflightPingAt: 0,
  activeRouteLabel: '',
  activeRouteDetail: '',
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
  abrMildStreak: 0,
  abrCleanStreak: 0,
  abrCooldownUntil: 0,
  abrActive: false,
  abrCeilingKbps: 0,
  abrLastStepUpAt: 0,
  userTargetBitrateKbps: 25000,
  userTargetProfile: 'office',
  curDir: '',
  parentDir: '',
  lastMoveSent: -Infinity,
  pendingAbs: null,
  pendingRelDX: 0,
  pendingRelDY: 0,
  moveTimer: null,
  waitingMouseChannel: null,
  wheelAccY: 0,
  wheelAccX: 0,
  pressedButtons: new Set(),
};

const SVG_MONITOR = `<svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="2.5" y="4" width="19" height="13" rx="2.2"/><path d="M8.5 20h7M12 17v3"/></svg>`;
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
const binPingBuf = new ArrayBuffer(9);
const binPingView = new DataView(binPingBuf);

// Browsers can mask outgoing host IPs with mDNS. AirPane answers with local IPs.
function lanSDP(sdp, outgoing = false) {
  if (!sdp?.includes('a=candidate:')) return sdp;
  const sep = sdp.includes('\r\n') ? '\r\n' : '\n';
  return sdp.split(sep).filter(line => {
    if (!line.startsWith('a=candidate:')) return true;
    const fields = line.trim().split(/\s+/);
    if (fields[2]?.toLowerCase() !== 'udp' || fields[6] !== 'typ' || fields[7] !== 'host') return false;
    const addr = fields[4];
    return !!normAddr(addr) || (outgoing && /^[a-z0-9-]+\.local$/i.test(addr));
  }).join(sep);
}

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

function hostBaseURL() {
  return state.bridge || 'http://' + normAddr(state.hostAddr);
}

/* ================= UI Preferences, Frameless Chrome & Stats Overlay ================= */
function formatDuration(ms) {
  const totalSec = Math.max(0, Math.floor(ms / 1000));
  const h = String(Math.floor(totalSec / 3600)).padStart(2, '0');
  const m = String(Math.floor((totalSec % 3600) / 60)).padStart(2, '0');
  const s = String(totalSec % 60).padStart(2, '0');
  return `${h}:${m}:${s}`;
}

function formatResShort(w, h) {
  if (!w || !h) return '--';
  if (w === 3840 && h === 2160) return '4K';
  if (w === 2560 && h === 1440) return '1440P';
  if (w === 1920 && h === 1080) return '1080P';
  if (w === 1280 && h === 720) return '720P';
  return `${w}×${h}`;
}

function updateSignalIndicator(connected = false) {
  const sig = $('tbSignal');
  const dot = $('fsHandleDot');
  let level = 'idle';
  let dotColor = 'var(--muted)';
  if (connected) {
    const rtt = state.rttMs || 0;
    const loss = state.lastLossPct || 0;
    if (rtt <= 35 && loss < 2) { level = '4'; dotColor = 'var(--green)'; }
    else if (rtt <= 80 && loss < 5) { level = '3'; dotColor = 'var(--green)'; }
    else if (rtt <= 160 && loss < 10) { level = '2'; dotColor = 'var(--orange)'; }
    else { level = '1'; dotColor = 'var(--red)'; }
  }
  if (sig) sig.dataset.level = level;
  if (dot) dot.style.background = dotColor;
}

function updateTitlebarSessionState(inStage) {
  $('tbSessionLeft')?.classList.toggle('hidden', !inStage);
  $('tbSessionRight')?.classList.toggle('hidden', !inStage);
  const devEl = $('tbDeviceName');
  if (devEl) {
    if (inStage) {
      const name = state.hostAlias || state.hostAddr || '已连接';
      devEl.textContent = name;
      devEl.title = state.hostAlias && state.hostAddr ? `${state.hostAlias} (${state.hostAddr})` : name;
    } else {
      devEl.textContent = 'AirPane';
      devEl.title = 'AirPane 控制端';
    }
  }
  updateModeBadge();
}

function updateModeBadge() {
  const badge = $('tbModeBadge');
  if (!badge) return;
  const inStage = !$('stageView')?.classList.contains('hidden');
  if (!inStage) {
    badge.classList.add('hidden');
    return;
  }
  const tags = [];
  if (state.viewOnly) tags.push('观看');
  if (state.privacyScreen) tags.push('隐私');
  if (tags.length) {
    badge.textContent = tags.join(' · ');
    badge.classList.toggle('warn', state.privacyScreen && !state.viewOnly);
    badge.classList.remove('hidden');
  } else {
    badge.classList.add('hidden');
  }
}

function applyWindowState(maximized, fullscreen) {
  invalidateMouseArea();
  state.isMaximized = !!maximized;
  state.isFullscreen = !!fullscreen;
  const root = document.documentElement;
  root.classList.toggle('is-maximized', state.isMaximized);
  root.classList.toggle('is-fullscreen', state.isFullscreen);
  if (!state.isFullscreen) {
    root.classList.remove('fs-bar-open');
    clearTimeout(state.hudHideTimer);
  }
  const showRestore = state.isMaximized || state.isFullscreen;
  $('iconWinMax')?.classList.toggle('hidden', showRestore);
  $('iconWinRestore')?.classList.toggle('hidden', !showRestore);
  const btnMax = $('btnWinMax');
  if (btnMax) {
    const tip = state.isFullscreen ? '退出全屏 (F11)' : (state.isMaximized ? '向下还原' : '最大化');
    btnMax.title = tip;
    btnMax.setAttribute('aria-label', tip);
  }
  $('btnFullscreen')?.classList.toggle('active', state.isFullscreen);
  if ($('fullscreenText')) $('fullscreenText').textContent = state.isFullscreen ? '退出全屏' : '全屏';
  if (state.showStats && uiPrefs.statsAnchor === 'custom') {
    requestAnimationFrame(() => positionStatsOverlay(uiPrefs.statsPos.x, uiPrefs.statsPos.y, false));
  }
}

window.__onWindowState = (maximized, fullscreen) => {
  applyWindowState(maximized, fullscreen);
};

function applyUIPrefs() {
  const root = document.documentElement;
  root.dataset.theme = uiPrefs.theme || 'dark';
  root.dataset.accent = uiPrefs.accent || 'blue';
  root.style.setProperty('--stats-alpha', (Math.max(0, Math.min(100, uiPrefs.statsOpacity)) / 100).toFixed(2));
  root.style.setProperty('--stats-blur', uiPrefs.statsBlur ? '16px' : '0px');

  // Fullscreen titlebar auto-hide / pin preference
  state.hudPinned = uiPrefs.hudMode === 'top-pin';
  root.classList.toggle('fs-bar-pinned', state.hudPinned);

  // Stats overlay visual style, opacity, blur, size, click-through, metrics & position
  const ov = $('statsOverlay');
  if (ov) {
    ov.dataset.style = uiPrefs.statsStyle || 'minimal';
    ov.dataset.size = uiPrefs.statsSize || 'md';
    ov.classList.toggle('no-blur', !uiPrefs.statsBlur || uiPrefs.statsOpacity === 0);
    ov.classList.toggle('pure-transparent', uiPrefs.statsOpacity === 0);
    ov.classList.toggle('click-through', !!uiPrefs.statsClickThrough);

    Object.entries(uiPrefs.statsMetrics || {}).forEach(([k, on]) => {
      const row = ov.querySelector(`.stats-row[data-metric="${k}"]`);
      if (row) row.classList.toggle('hidden', !on);
      const line = ov.querySelector(`.stm-line[data-metric="${k}"]`);
      if (line) {
        const showInMin = k !== 'enc' && k !== 'mem';
        line.classList.toggle('hidden', !showInMin || !on);
      }
    });
    applyStatsAnchorPosition();
  }

  if (window.clientSetDarkChrome) window.clientSetDarkChrome((uiPrefs.theme || 'dark') !== 'light');
  syncCustomizationControls();
}

function applyStatsAnchorPosition() {
  const ov = $('statsOverlay');
  if (!ov) return;
  const pad = 14;
  const anchor = uiPrefs.statsAnchor || 'br';
  if (anchor === 'custom') {
    positionStatsOverlay(uiPrefs.statsPos.x, uiPrefs.statsPos.y, false);
    return;
  }
  ov.style.left = (anchor === 'tl' || anchor === 'bl') ? `${pad}px` : 'auto';
  ov.style.right = (anchor === 'tr' || anchor === 'br') ? `${pad}px` : 'auto';
  ov.style.top = (anchor === 'tl' || anchor === 'tr') ? `${pad}px` : 'auto';
  ov.style.bottom = (anchor === 'bl' || anchor === 'br') ? `${pad}px` : 'auto';
}

function positionStatsOverlay(x, y, persist = false) {
  const ov = $('statsOverlay');
  const stage = $('stageView');
  if (!ov) return;
  const pad = 8;
  const stageW = (stage && stage.clientWidth) || window.innerWidth;
  const stageH = (stage && stage.clientHeight) || Math.max(200, window.innerHeight - 36);
  const w = ov.offsetWidth || 132;
  const h = ov.offsetHeight || 130;
  const maxX = Math.max(pad, stageW - w - pad);
  const maxY = Math.max(pad, stageH - h - pad);
  const cx = Math.max(pad, Math.min(maxX, Math.round(x)));
  const cy = Math.max(pad, Math.min(maxY, Math.round(y)));
  ov.style.left = `${cx}px`;
  ov.style.top = `${cy}px`;
  ov.style.right = 'auto';
  ov.style.bottom = 'auto';
  uiPrefs.statsAnchor = 'custom';
  uiPrefs.statsPos = { x: cx, y: cy };
  if (persist) saveUIPrefs();
}

function snapStatsCorner(corner) {
  const ov = $('statsOverlay');
  if (!ov) return;
  if (ov.classList.contains('hidden')) {
    state.showStats = true;
    ov.classList.remove('hidden');
    $('btnStats')?.classList.add('active');
    $('tbStatusBtn')?.classList.add('stats-on');
  }
  uiPrefs.statsAnchor = ['tl', 'tr', 'bl', 'br'].includes(corner) ? corner : 'br';
  applyStatsAnchorPosition();
  saveUIPrefs();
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
  setSeg('ccProfileSeg', state.profile);

  if ($('chkShowStats')) $('chkShowStats').checked = state.showStats;
  if ($('rngStatsOpacity')) $('rngStatsOpacity').value = String(uiPrefs.statsOpacity);
  if ($('lblStatsOpacity')) $('lblStatsOpacity').textContent = uiPrefs.statsOpacity === 0 ? '全透明' : `${uiPrefs.statsOpacity}%`;
  if ($('chkStatsBlur')) $('chkStatsBlur').checked = !!uiPrefs.statsBlur;
  if ($('chkStatsClickThrough')) $('chkStatsClickThrough').checked = !!uiPrefs.statsClickThrough;

  document.querySelectorAll('#accentDots .accent-dot').forEach(d => {
    d.classList.toggle('active', d.dataset.accent === uiPrefs.accent);
  });
  document.querySelectorAll('#metricChips .metric-chip').forEach(c => {
    c.classList.toggle('active', uiPrefs.statsMetrics[c.dataset.m] !== false);
  });
}

function initDraggableStatsWidget() {
  const ov = $('statsOverlay');
  const stage = $('stageView');
  if (!ov) return;
  let dragging = false;
  let startX = 0, startY = 0, origX = 0, origY = 0;

  ov.addEventListener('pointerdown', (e) => {
    if (uiPrefs.statsClickThrough) return;
    if (e.target.closest('button')) return;
    dragging = true;
    const rect = ov.getBoundingClientRect();
    const sRect = stage ? stage.getBoundingClientRect() : { left: 0, top: 0 };
    startX = e.clientX;
    startY = e.clientY;
    origX = rect.left - sRect.left;
    origY = rect.top - sRect.top;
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
    syncNativeSize();
    if (!ov.classList.contains('hidden') && uiPrefs.statsAnchor === 'custom') {
      positionStatsOverlay(uiPrefs.statsPos.x, uiPrefs.statsPos.y, false);
    }
  });
}

/* ================= Unified Title Bar Drag, Resize & Fullscreen Auto-Hide ================= */
function hasOpenOverlay() {
  return !($('controlCenter').classList.contains('hidden') &&
    $('settingsModal').classList.contains('hidden') &&
    $('fileDrawer').classList.contains('hidden') &&
    $('minimapModal').classList.contains('hidden'));
}

function openHud() {
  if (!state.isFullscreen) return;
  clearTimeout(state.hudHideTimer);
  document.documentElement.classList.add('fs-bar-open');
}

function scheduleCloseHud(delayMs = 520) {
  clearTimeout(state.hudHideTimer);
  if (!state.isFullscreen || state.hudPinned || hasOpenOverlay()) return;
  state.hudHideTimer = setTimeout(() => {
    if (state.isFullscreen && !state.hudPinned && !hasOpenOverlay()) {
      document.documentElement.classList.remove('fs-bar-open');
    }
  }, delayMs);
}

function bindUnifiedTitlebar() {
  const bar = $('titleBar');
  const hotspot = $('fsHotspot');
  const handle = $('fsHandle');

  // Native Win32 drag & instant double-click maximize/restore on blank titlebar surfaces
  bar?.addEventListener('mousedown', (e) => {
    if (e.button !== 0) return;
    if (e.target.closest('button, input, select, .mon-tab, .tb-status, .rz')) return;
    if (e.detail >= 2) {
      e.preventDefault();
      if (window.clientWindowToggleMaximize) window.clientWindowToggleMaximize();
      return;
    }
    if (window.clientWindowDrag && !state.isFullscreen) {
      e.preventDefault();
      window.clientWindowDrag();
    }
  });

  // Top-edge invisible resize grips (left/right/bottom handled natively by Windows DWM)
  document.querySelectorAll('#winResizeTop [data-resize]').forEach(el => {
    el.addEventListener('mousedown', (e) => {
      if (e.button !== 0 || state.isMaximized || state.isFullscreen) return;
      e.preventDefault();
      if (window.clientWindowResize) window.clientWindowResize(el.dataset.resize);
    });
  });

  $('btnWinMin')?.addEventListener('click', () => {
    if (window.clientWindowMinimize) window.clientWindowMinimize();
  });
  $('btnWinMax')?.addEventListener('click', () => {
    if (window.clientWindowToggleMaximize) window.clientWindowToggleMaximize();
  });
  $('btnWinClose')?.addEventListener('click', () => {
    disconnect(false);
    if (window.clientCloseWindow) window.clientCloseWindow();
    else window.close();
  });

  // Fullscreen auto-hide hover triggers
  [hotspot, handle, bar].forEach(el => {
    if (!el) return;
    el.addEventListener('mouseenter', openHud);
    el.addEventListener('mouseleave', () => scheduleCloseHud(520));
  });
  handle?.addEventListener('click', (e) => {
    e.stopPropagation();
    openHud();
  });

  // Status chip in titlebar toggles the bottom-right performance monitor
  $('tbStatusBtn')?.addEventListener('click', () => {
    toggleStatsOverlay();
  });

  // "+" button beside monitor tabs opens Multi-Monitor topology / popout sheet
  $('btnAddScreen')?.addEventListener('click', () => {
    const open = $('minimapModal').classList.contains('hidden');
    closePopovers();
    if (open) {
      $('minimapModal').classList.remove('hidden');
      renderMinimap();
      openHud();
    }
  });

  // Control Center toggle button
  $('btnControlCenter')?.addEventListener('click', (e) => {
    e.stopPropagation();
    const cc = $('controlCenter');
    const willOpen = cc.classList.contains('hidden');
    closePopovers();
    if (willOpen) {
      syncStreamSelects();
      updateStatsHUD();
      cc.classList.remove('hidden');
      $('btnControlCenter')?.classList.add('active');
      $('btnControlCenter')?.setAttribute('aria-expanded', 'true');
      openHud();
    }
  });

  // Dismiss Control Center when clicking elsewhere in chrome (titlebar blank area, etc.)
  document.addEventListener('mousedown', (e) => {
    const cc = $('controlCenter');
    if (cc && !cc.classList.contains('hidden')) {
      if (!e.target.closest('#controlCenter, #btnControlCenter')) {
        cc.classList.add('hidden');
        $('btnControlCenter')?.classList.remove('active');
        $('btnControlCenter')?.setAttribute('aria-expanded', 'false');
        scheduleCloseHud(480);
      }
    }
  });
}

/* ================= Binary Mouse & Control Messaging ================= */
function sendBinaryMouseAbs(dc, nx, ny) {
  const ux = Math.max(0, Math.min(65535, Math.round(nx * 65535)));
  const uy = Math.max(0, Math.min(65535, Math.round(ny * 65535)));
  binMouseView.setUint8(0, 0x01);
  binMouseView.setUint16(1, ux, false);
  binMouseView.setUint16(3, uy, false);
  dc.send(binMouseBuf);
}

function sendBinaryMouseRel(dc, dx, dy) {
  const cdx = Math.max(-32768, Math.min(32767, Math.round(dx)));
  const cdy = Math.max(-32768, Math.min(32767, Math.round(dy)));
  binMouseView.setUint8(0, 0x02);
  binMouseView.setInt16(1, cdx, false);
  binMouseView.setInt16(3, cdy, false);
  dc.send(binMouseBuf);
}

// Mouse packets are five bytes. On a busy link keep just the newest
// position (or summed game deltas) instead of enqueueing a trail of moves.
// Wake on data-channel drain, without a polling interval or a per-move timer.
const MOUSE_BACKLOG = 5 * 16;

function mouseChannel() {
  if (state.viewOnly || state.controlDisabled || state.hostLocked || state.phase !== 'connected') return null;
  if (state.fastDC?.readyState === 'open') return state.fastDC;
  return state.ctrlDC?.readyState === 'open' ? state.ctrlDC : null;
}

function stopMouseWait() {
  if (state.waitingMouseChannel) {
    state.waitingMouseChannel.onbufferedamountlow = null;
    state.waitingMouseChannel = null;
  }
  if (state.moveTimer !== null) {
    clearTimeout(state.moveTimer);
    state.moveTimer = null;
  }
}

function clearMouseQueue() {
  stopMouseWait();
  state.pendingAbs = null;
  state.pendingRelDX = state.pendingRelDY = 0;
  state.lastMoveSent = -Infinity;
}

function waitForMouseDrain(dc) {
  if (state.waitingMouseChannel === dc) return;
  stopMouseWait();
  state.waitingMouseChannel = dc;
  dc.bufferedAmountLowThreshold = MOUSE_BACKLOG / 2;
  dc.onbufferedamountlow = () => {
    if (state.waitingMouseChannel === dc) flushMouseQueue();
  };
}

function flushMouseQueue() {
  stopMouseWait();
  const dc = mouseChannel();
  if (!dc) return clearMouseQueue();
  if (dc.bufferedAmount >= MOUSE_BACKLOG) return waitForMouseDrain(dc);
  if (state.pendingAbs) {
    const p = state.pendingAbs;
    state.pendingAbs = null;
    state.lastMoveSent = performance.now();
    sendBinaryMouseAbs(dc, p.x, p.y);
  } else if (state.pendingRelDX || state.pendingRelDY) {
    const dx = state.pendingRelDX, dy = state.pendingRelDY;
    state.pendingRelDX = state.pendingRelDY = 0;
    sendBinaryMouseRel(dc, dx, dy);
  }
}

function queueAbsoluteMouse(nx, ny) {
  const dc = mouseChannel();
  if (!dc) return;
  const now = performance.now();
  if (now - state.lastMoveSent >= 2 && dc.bufferedAmount < MOUSE_BACKLOG) {
    stopMouseWait();
    state.lastMoveSent = now;
    state.pendingAbs = null;
    sendBinaryMouseAbs(dc, nx, ny);
    return;
  }
  const pending = state.pendingAbs ??= {};
  pending.x = nx;
  pending.y = ny;
  if (dc.bufferedAmount >= MOUSE_BACKLOG) return waitForMouseDrain(dc);
  if (state.moveTimer === null) state.moveTimer = setTimeout(flushMouseQueue, 2);
}

function queueRelativeMouse(dx, dy) {
  const dc = mouseChannel();
  if (!dc) return;
  state.pendingRelDX += dx;
  state.pendingRelDY += dy;
  if (dc.bufferedAmount >= MOUSE_BACKLOG) return waitForMouseDrain(dc);
  flushMouseQueue();
}

function clearPendingInput() {
  clearMouseQueue();
  state.wheelAccX = state.wheelAccY = 0;
  state.pressedButtons.clear();
  state.remoteCtrlKeys.clear();
  state.handledPaste = false;
}

function clearStreamPatch() {
  clearTimeout(state.streamTimer);
  state.streamTimer = null;
  state.streamPatch = null;
}

function flushStreamPatch() {
  const update = state.streamPatch;
  clearStreamPatch();
  if (update && state.ctrlDC?.readyState === 'open') state.ctrlDC.send(JSON.stringify(update));
}

function sendCtrl(obj) {
  if (state.ctrlDC?.readyState !== 'open') return;
  if (obj.t === 'release_all_keys') clearPendingInput();
  if (obj.t === 'switch_display' || obj.pause || (obj.t === 'mouse_btn' && obj.hp)) clearMouseQueue();
  if (obj.t === 'set_stream' && obj.pause === undefined && obj.aud === undefined) {
    // A quick sequence of profile/FPS/bitrate changes needs one encoder restart.
    state.streamPatch = { ...state.streamPatch, ...obj };
    clearTimeout(state.streamTimer);
    state.streamTimer = setTimeout(flushStreamPatch, 140);
    return;
  }
  if (obj.t === 'switch_display' || obj.pause !== undefined) flushStreamPatch();
  state.ctrlDC.send(JSON.stringify(obj));
  if (obj.t === 'key' && (obj.vk === 0xA2 || obj.vk === 0xA3)) {
    if (obj.dn) state.remoteCtrlKeys.add(obj.vk);
    else state.remoteCtrlKeys.delete(obj.vk);
  }
}

// Mouse moves often outnumber rendered frames. Keep the rendered image
// bounds until a layout/stream change. Buttons always remeasure, including
// between a native window resize and delivery of ResizeObserver events.
let mouseArea = null;
function invalidateMouseArea() {
  mouseArea = null;
}

function measureMouseArea() {
  const v = $('remoteVideo');
  let { left, top, width, height } = v.getBoundingClientRect();
  if (width <= 0 || height <= 0) return null;
  const contain = state.fitMode === 'contain';
  if (contain && v.videoWidth && v.videoHeight) {
    const ratio = v.videoWidth / v.videoHeight;
    if (width / height > ratio) {
      left += (width - height * ratio) / 2;
      width = height * ratio;
    } else {
      top += (height - width / ratio) / 2;
      height = width / ratio;
    }
  }
  return { left, top, width, height, contain };
}

function getNormCoords(clientX, clientY, clampOutside = true, moving = false) {
  if (!moving || !mouseArea) mouseArea = measureMouseArea();
  if (!mouseArea) return null;
  const { left, top, width, height, contain } = mouseArea;
  const rx = clientX - left;
  const ry = clientY - top;
  if (contain && !clampOutside && (rx < 0 || rx > width || ry < 0 || ry > height)) return null;
  return { x: Math.max(0, Math.min(1, rx / width)), y: Math.max(0, Math.min(1, ry / height)) };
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

function syncNativeSize() {
  invalidateMouseArea();
  const video = $('remoteVideo');
  // CSS pixels can be 1.25x or 1.5x physical pixels on Windows.
  const native = state.fitMode === 'none' && video.videoWidth && video.videoHeight;
  const scale = window.devicePixelRatio || 1;
  video.style.width = native ? (video.videoWidth / scale) + 'px' : '';
  video.style.height = native ? (video.videoHeight / scale) + 'px' : '';
}

function applyViewportStyle() {
  syncNativeSize();
  const vp = $('viewport');
  vp.classList.toggle('fit-fill', state.fitMode === 'fill');
  vp.classList.toggle('fit-native', state.fitMode === 'none');
  applyCursorStyle();
}

function updateProfileBtn() {
  if ($('selProfile')) $('selProfile').value = state.profile;
  if ($('ccStreamHint')) {
    const brTxt = state.bitrateKbps >= 1000 ? `${Math.round(state.bitrateKbps / 1000)}M` : `${state.bitrateKbps}K`;
    $('ccStreamHint').textContent = `${state.fps} FPS · ${brTxt}`;
  }
  syncCustomizationControls();
}

// Use the display chosen for this connection, not the previous session's
// clamped values. An explicit FPS, bitrate or size always takes precedence.
function streamPreset(profile, disp, caps, viewerHz = state.viewerHz) {
  const { maxFPS, maxBR } = computeEffectiveLimits(disp, caps);
  const pixels = (disp?.width || 0) * (disp?.height || 0);
  const large = pixels > 2560 * 1600;
  const medium = pixels > 1920 * 1200;
  const game = profile === 'game';
  const targetFPS = game && !large ? 120 : 60;
  const fps = Math.min(targetFPS, maxFPS, viewerHz >= 24 ? viewerHz : targetFPS);
  if (profile === 'remote') return { profile, fps, bitrateKbps: Math.min(8000, maxBR), maxHeight: 1080 };
  let peak = large ? 60000 : medium ? 40000 : 30000;
  if (game) {
    peak = large || (medium && fps > 60) ? 80000 : medium || fps > 60 ? 60000 : 50000;
  }
  return { profile, fps, bitrateKbps: Math.min(peak, maxBR), maxHeight: 0 };
}

// The authenticated window bridge already pins the host certificate. Run this
// small metadata request alongside ICE, with a bounded fallback for older hosts.
async function readPresetInfo(bridge) {
  const abort = new AbortController();
  const timeout = setTimeout(() => abort.abort(), 200);
  try {
    const response = await fetch(bridge + '/api/info', { signal: abort.signal, cache: 'no-store' });
    if (!response.ok) return null;
    const info = await response.json();
    if (!info.caps || !Array.isArray(info.displays)) return null;
    const display = info.displays.find(d => d.id === state.displayId) || info.displays[0];
    return display ? streamPreset(state.profile, display, info.caps) : null;
  } catch (_) {
    return null;
  } finally {
    clearTimeout(timeout);
  }
}

function applyProfileQuick(nextProfile) {
  if (!['office', 'remote', 'game'].includes(nextProfile)) return;
  state.autoPreset = true;
  Object.assign(state, streamPreset(nextProfile, getCurrentDisplay(), state.hostCaps));
  const patch = { t: 'set_stream', pr: state.profile, br: state.bitrateKbps, fps: state.fps, mh: state.maxHeight };
  setUserStreamTarget(state.profile, state.bitrateKbps);
  resetAbrCooldown(15000);
  updateProfileBtn();
  syncStreamSelects();
  updateDynamicJitterBuffer(state.lastJitterMs || 0, state.lastLossPct || 0, state.rttMs || 0, true);
  sendCtrl(patch);
  persistClientConfig();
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
function renderDirectTarget() {
  const addr = normAddr($('inputHost').value);
  const selected = state.directPeer?.addr === addr ? state.directPeer : null;
  const name = selected?.name || (selected?.id ? '上次连接的电脑' : addr);
  $('directTarget').textContent = name ? `连接到 ${name}` : '请选择要连接的电脑';
  $('discoveredList').querySelectorAll('.host-card').forEach(el => {
    const active = !!selected && el.dataset.addr === selected.addr && el.dataset.id === selected.id;
    el.setAttribute('aria-pressed', String(active));
    el.querySelector('.host-card-meta').textContent = active ? '已选择' : '选择';
  });
}

function selectDirectHost(host) {
  const addr = formatHostPort(host.ip, host.port);
  const id = host.peer_id || '';
  if (addr !== normAddr($('inputHost').value) || id !== state.directPeer?.id) {
    $('inputPin').value = '';
  }
  $('inputHost').value = addr;
  state.directPeer = { addr, id, name: host.hostname };
  $('connectError').classList.add('hidden');
  renderDirectTarget();
  state.hostMAC = host.mac || '';
  updateWakeBtn();
}

function directPeerID() {
  return state.directPeer?.addr === state.hostAddr ? state.directPeer.id : '';
}

window.__onDiscoveredHosts = (hosts) => {
  const list = $('discoveredList');
  hosts = (hosts || []).filter(h => formatHostPort(h.ip, h.port));
  list.innerHTML = hosts.map(h => `
    <button class="host-card" data-id="${escHtml(h.peer_id || '')}" data-addr="${escHtml(formatHostPort(h.ip, h.port))}">
      <span class="host-card-title">${escHtml(h.hostname || '局域网电脑')}</span>
      <span class="host-card-meta">选择</span>
    </button>
  `).join('') || '<div class="empty-hint">还没发现其他电脑，请确认对方已打开 AirPane。</div>';
  list.querySelectorAll('.host-card').forEach((el, i) => {
    el.addEventListener('click', () => {
      if ($('btnConnect').disabled) return;
      selectDirectHost(hosts[i]);
      $('inputPin').focus();
    });
  });
  const saved = state.directPeer?.id && hosts.find(h => h.peer_id === state.directPeer.id);
  if (!$('btnConnect').disabled && (saved || (hosts.length === 1 && !$('inputHost').value))) {
    selectDirectHost(saved || hosts[0]);
  } else {
    renderDirectTarget();
  }
};

function scanLAN() {
  const list = $('discoveredList');
  list.innerHTML = '<div class="empty-hint">正在查找电脑…</div>';
  renderDirectTarget();
  try {
    if (window.clientDiscoverHostsAsync) {
      window.clientDiscoverHostsAsync();
    } else {
      list.innerHTML = '<div class="empty-hint">暂时无法查找电脑，请手动输入地址。</div>';
    }
  } catch (_) {
    list.innerHTML = '<div class="empty-hint">查找失败，请重试或手动输入地址。</div>';
  }
}

function showConnOverlay(mode, title, desc, opts = {}) {
  if (mode === 'error') {
    reportSession('failed');
    updateWindowTitle();
  }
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
  if (raw.includes('一次性配对码')) {
    return { title: '需要一次性配对码', desc: '请打开 AirPane 工作台，点击「其他连接方式」粘贴对方的配对码。' };
  }
  if (raw.includes('次数过多')) return { title: '请稍后重试', desc: raw.trim() };
  if (err && err.needPin) {
    return {
      needPin: true,
      title: '请核对对方 PIN',
      desc: '在对方电脑上点击「本机 PIN」查看，输入后按回车。',
    };
  }
  if (err && err.name === 'AbortError') {
    return {
      title: '连接超时',
      desc: '请确认两台电脑在同一局域网，并在对方的 AirPane 中点「允许连接」。',
    };
  }
  if (low.includes('failed to fetch') || low.includes('networkerror') || low.includes('load failed')) {
    return {
      title: '暂时连不上这台电脑',
      desc: '请确认电脑在线并允许互访，再回到设备列表重新查找。',
    };
  }
  return {
    title: '建立远程连接失败',
    desc: raw || '请检查网络连接与被控端状态后重试。',
  };
}

/* ================= WebRTC Connection Lifecycle ================= */
function reportSession(phase) {
  state.phase = phase;
  renderInputNotice();
  if (phase !== 'connected' || state.viewOnly) closeVoice();
  if (!state.managed) return;
  fetch('/api/session/status', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      phase, addr: state.hostAddr, display_id: state.displayId, view_only: state.viewOnly,
      revision: ++state.sessionRevision,
    }),
  }).catch(() => {});
}

async function resolveReconnectRoute(signal) {
  const response = await fetch('/api/session/resolve', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      failed_addr: state.hostAddr,
      rediscover: state.reconnectAttempt === 2 || state.reconnectAttempt % 5 === 0,
    }),
    signal,
  });
  if (!response.ok) throw new Error('暂时无法查询设备地址');
  const probe = await response.json();
  if (probe.error_code === 'unsaved') return { active_addr: state.hostAddr };
  if (probe.error_code === 'invite_required') {
    const error = new Error('授权已失效，请使用对方新生成的一次性配对码');
    error.revoked = true;
    throw error;
  }
  if (probe.need_pin && probe.error_code !== 'rate_limited') {
    if (state.bridge) {
      const error = new Error('该电脑已撤销授权，请回到主界面重新配对');
      error.revoked = true;
      throw error;
    }
    const error = new Error(probe.error_hint || '请重新验证 PIN 码');
    error.needPin = true;
    throw error;
  }
  if (!probe.online || !probe.auth_ok || !probe.active_addr) {
    throw new Error(probe.error_hint || '暂时找不到这台电脑');
  }
  return probe;
}

function updateWindowTitle() {
  if (!window.clientSetTitle) return;
  const pending = { connecting: '连接中', reconnecting: '正在重连', failed: '连接失败', locked: '已锁屏' };
  const prefix = pending[state.phase] || (state.popout ? '独立副屏' : (state.viewOnly ? '观看模式' : '控制中'));
  const label = state.hostAlias || state.hostAddr;
  window.clientSetTitle(`AirPane · ${label} · ${prefix} #${state.displayId}`);
}

async function connect(isReconnect = false, resolveRoute = isReconnect) {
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
  const startedAt = Date.now();
  state.firstFrameMs = null;
  state.hostLocked = false;
  state.controlDisabled = false;
  state.inputIssue = '';
  renderInputNotice();
  state.clipboardAck = null;
  clearStreamPatch();
  clearPendingInput();
  $('stageNotice').textContent = '';
  $('stageNotice').classList.add('hidden');

  if (!isReconnect) {
    state.manualDisconnect = false;
    state.reconnectAttempt = 0;
    state.hasConnectedOnce = false;
    const prevHost = state.hostAddr;
    const rawHost = $('inputHost').value.trim();
    const normHost = normAddr(rawHost);
    state.hostAddr = normHost;
    if (normHost && normHost !== rawHost) $('inputHost').value = normHost;
    if (prevHost && prevHost !== state.hostAddr && !directPeerID()) {
      state.hostMAC = '';
      updateWakeBtn();
    }
    state.pin = $('inputPin').value.trim();
    state.hookHotkeys = $('chkHookHotkeys').checked;
    state.hardwareCursor = $('chkHardwareCursor').checked;
    state.autoConnect = $('chkAutoConnect').checked;
    state.codec = $('selInitCodec').value;
  } else {
    state.hostAddr = normAddr(state.hostAddr);
  }

  if (!state.hostAddr) {
    const msg = $('inputHost').value.trim() ? '请检查手动输入的局域网地址。' : '请先选择要连接的电脑。';
    if (state.fromHub) {
      $('connectView').classList.add('hidden');
      $('stageView').classList.remove('hidden');
      updateTitlebarSessionState(true);
      showConnOverlay('error', '地址格式无效', msg);
    } else {
      errBox.textContent = msg;
      errBox.classList.remove('hidden');
    }
    return;
  }

  if (state.standalone) state.hostAlias = state.directPeer?.name || '';
  const targetLabel = state.hostAlias || '对方电脑';
  reportSession(isReconnect ? 'reconnecting' : 'connecting');
  if (state.fromHub && !isReconnect) {
    $('connectView').classList.add('hidden');
    $('stageView').classList.remove('hidden');
    updateTitlebarSessionState(true);
    renderMonitorBar();
    updateSignalIndicator(false);
    showConnOverlay('connecting', `正在连接 ${targetLabel}`, '正在验证设备并建立加密连接…');
  }

  $('btnConnect').disabled = true;
  $('btnConnect').textContent = isReconnect ? '重连中...' : '正在建立直连...';

  try {
    releasePeer();
    if (state.standalone && !isReconnect) {
      const res = await fetch('/api/direct', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ addr: state.hostAddr, pin: state.pin, peer_id: directPeerID() }),
      });
      if (!res.ok) {
        const err = new Error(await res.text());
        err.needPin = err.message.includes('PIN');
        throw err;
      }
      const direct = await res.json();
      if (myGen !== state.connGen) return;
      state.bridge = direct.bridge;
      if (direct.peer_id) {
        state.directPeer = { addr: state.hostAddr, id: direct.peer_id, name: state.hostAlias };
        state.pin = 'cert:' + direct.peer_id;
        $('inputPin').value = '';
      }
    }
    if (resolveRoute && state.managed) {
      const routeAbort = new AbortController();
      state.sigAbort = routeAbort;
      const timer = setTimeout(() => routeAbort.abort(), 4500);
      try {
        const route = await resolveReconnectRoute(routeAbort.signal);
        if (myGen !== state.connGen) return;
        state.hostAddr = normAddr(route.active_addr);
        $('inputHost').value = state.hostAddr;
      } finally {
        clearTimeout(timer);
        if (state.sigAbort === routeAbort) state.sigAbort = null;
      }
    }

    const pc = new RTCPeerConnection({ iceServers: [] });
    state.pc = pc;
    state.videoReceiver = null;
    state.audioReceiver = null;
    state.curVideoJbMs = -1;
    state.curAudioJbMs = -1;
    state.fastPingSupported = false;
    state.missedFastPings = 0;
    state.iceRttMs = -1;
    state.baselineRttMs = 0;
    state.lastJitterMs = 0;
    state.activeRouteLabel = '';
    state.activeRouteDetail = '';

    const videoTransceiver = pc.addTransceiver('video', { direction: 'recvonly' });
    configureVideoCodecPreference(videoTransceiver);
    pc.addTransceiver('audio', { direction: 'recvonly' });

    const fastDC = pc.createDataChannel('input-fast', { ordered: false, maxRetransmits: 0 });
    fastDC.binaryType = 'arraybuffer';
    const ctrlDC = pc.createDataChannel('control', { ordered: true });
    state.fastDC = fastDC;
    state.ctrlDC = ctrlDC;

    const sendFastPingNow = () => {
      if (state.fastDC && state.fastDC.readyState === 'open') {
        try {
          binPingView.setUint8(0, 0x03);
          binPingView.setFloat64(1, performance.now(), false);
          state.fastDC.send(binPingBuf);
          return true;
        } catch (_) {}
      }
      return false;
    };
    fastDC.onopen = () => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      if (state.waitingMouseChannel) flushMouseQueue();
      sendFastPingNow();
    };
    fastDC.onclose = () => {
      if (myGen === state.connGen && pc === state.pc && state.waitingMouseChannel === fastDC) flushMouseQueue();
    };
    fastDC.onmessage = (ev) => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      if (!(ev.data instanceof ArrayBuffer) || ev.data.byteLength !== 9) return;
      const view = new DataView(ev.data);
      if (view.getUint8(0) !== 0x03) return;
      const sentTs = view.getFloat64(1, false);
      const rtt = Math.max(0, Math.round(performance.now() - sentTs));
      if (rtt > 60000) return;
      state.fastPingSupported = true;
      state.missedFastPings = 0;
      state.rttMs = rtt;
      state.inflightPingAt = 0;
      if ($('tbRtt')) $('tbRtt').textContent = `${state.rttMs} ms`;
      if ($('handleRtt')) $('handleRtt').textContent = `${state.rttMs} ms`;
      updateSignalIndicator(pc.connectionState === 'connected');
    };

    let firstFrame = false;
    const markReady = () => {
      if (myGen !== state.connGen || pc !== state.pc || !firstFrame || state.hostLocked ||
          pc.connectionState !== 'connected' || ctrlDC.readyState !== 'open') return;
      if (state.phase === 'connected') return;
      clearTimeout(state.reconnectTimer);
      state.reconnectTimer = null;
      state.reconnectAttempt = 0;
      state.hasConnectedOnce = true;
      if (!state.connectedAt) state.connectedAt = Date.now();
      reportSession('connected');
      updateWindowTitle();
      if (window.clientSetActiveHost) window.clientSetActiveHost(hostBaseURL(), state.pin);
      hideConnOverlay();
      updateSignalIndicator(true);
      updateStatsHUD();
      $('reconnectBanner').classList.add('hidden');
    };
    ctrlDC.onopen = () => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      syncSessionVisibility();
      if (state.wantPrivacyOnConnect && !state.viewOnly) {
        state.wantPrivacyOnConnect = false;
        sendCtrl({ t: 'privacy_screen', priv: true });
      }
      markReady();
      clearInterval(state.pingTimer);
      state.inflightPingAt = 0;
      let pingTick = 0;
      const sendPing = () => {
        if (sessionHidden()) return;
        pingTick++;
        const nowWall = Date.now();
        if (state.inflightPingAt && state.fastPingSupported) {
          state.missedFastPings++;
        }
        if (!state.inflightPingAt) state.inflightPingAt = nowWall;
        // Prefer 9-byte unordered binary ping on fastDC (immune to SCTP head-of-line blocking).
        sendFastPingNow();
        // Keep JSON control ping as fallback for older hosts or if >=3 consecutive fastDC pings drop.
        if ((!state.fastPingSupported && (pingTick === 1 || pingTick % 2 === 0)) || state.missedFastPings >= 3) {
          sendCtrl({ t: 'ping', ts: nowWall });
        }
      };
      sendPing();
      state.pingTimer = setInterval(sendPing, 1000);
    };
    ctrlDC.onmessage = (ev) => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      handleHostControl(ev.data);
      if (state.hostLocked && state.phase !== 'locked') {
        sendCtrl({ t: 'release_all_keys' });
        if (window.clientSetActiveHost) window.clientSetActiveHost('', '');
        reportSession('locked');
        updateWindowTitle();
        showConnOverlay('connecting', '对方电脑已锁屏', '等待 Windows 解锁，随后自动恢复画面。');
      } else if (!state.hostLocked && state.phase === 'locked') {
        markReady();
        if (!firstFrame) showConnOverlay('connecting', '已解锁', '正在等待桌面画面…');
      }
    };
    ctrlDC.onclose = () => {
      if (myGen === state.connGen && pc === state.pc && state.hasConnectedOnce) scheduleReconnect();
    };

    // Separate video & audio streams completely eliminate Chromium A/V lip-sync delay!
    const videoStream = new MediaStream();
    state.videoStream = videoStream;
    const audioStream = new MediaStream();
    const videoEl = $('remoteVideo');
    const audioEl = $('remoteAudio');
    videoEl.srcObject = videoStream;
    videoEl.muted = true;
    videoEl.disablePictureInPicture = true;
    if ('disableRemotePlayback' in videoEl) videoEl.disableRemotePlayback = true;
    const onVideoFrame = () => {
      if (myGen !== state.connGen || pc !== state.pc || videoEl.srcObject !== videoStream) return;
      if (videoEl.videoWidth > 0 && videoEl.readyState >= 2) {
        syncNativeSize();
        if (!firstFrame) state.firstFrameMs = Date.now() - startedAt;
        firstFrame = true;
        markReady();
      }
      updateStatsHUD();
    };
    videoEl.onloadeddata = onVideoFrame;
    videoEl.onplaying = onVideoFrame;
    videoEl.onresize = onVideoFrame;
    audioEl.srcObject = audioStream;
    audioEl.muted = state.muted;

    pc.ontrack = (ev) => {
      if (myGen !== state.connGen || pc !== state.pc) return;
      if (ev.track.kind === 'video') {
        videoStream.addTrack(ev.track);
        if (ev.receiver) {
          state.videoReceiver = ev.receiver;
          // Adapt the initial delay to measured jitter and packet loss.
          const initVideoMs = state.profile === 'remote' ? 10 : 0;
          applyReceiverJitterTarget(ev.receiver, initVideoMs, 'video');
        }
        if (!state.videoPaused) videoEl.play().catch(() => {});
      } else if (ev.track.kind === 'audio') {
        audioStream.addTrack(ev.track);
        if (ev.receiver) {
          state.audioReceiver = ev.receiver;
          const initAudioMs = state.profile === 'remote' ? 16 : 8;
          applyReceiverJitterTarget(ev.receiver, initAudioMs, 'audio');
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
        markReady();
        if (state.phase !== 'connected') {
          if (!isReconnect && !state.hostLocked) showConnOverlay('connecting', `正在连接 ${targetLabel}`, '正在等待对方的桌面画面…');
          state.frameResumeDeadline = 0;
          const checkFrame = () => {
            if (myGen !== state.connGen || pc !== state.pc || state.phase === 'connected') return;
            if (state.hostLocked || sessionHidden()) {
              state.iceWatchdogTimer = setTimeout(checkFrame, 12000);
              return;
            }
            const remaining = state.frameResumeDeadline - Date.now();
            if (remaining > 0) {
              state.iceWatchdogTimer = setTimeout(checkFrame, remaining);
              return;
            }
            const warning = $('stageNotice').classList.contains('hidden') ? '' : $('stageNotice').textContent;
            const reason = firstFrame ? '控制通道没有就绪，请重试。'
              : warning || '请确认对方已进入 Windows 桌面，且已准备好 ffmpeg.exe。';
            disconnect(false);
            showConnOverlay('error', firstFrame ? '控制通道连接超时' : '已连上电脑，但没有收到画面', reason);
          };
          state.iceWatchdogTimer = setTimeout(checkFrame, 12000);
        }
        startTelemetryLoop();
      } else if (pc.connectionState === 'failed') {
        if (!state.hasConnectedOnce && !isReconnect) {
          clearTimeout(state.iceWatchdogTimer);
          state.iceWatchdogTimer = null;
          disconnect(false);
          showConnOverlay(
            'error',
            '视频通道建立失败',
            '已找到对方电脑。请在对方电脑点击「这台电脑」旁的「允许连接」，确认后重试。'
          );
          return;
        }
        if (!state.manualDisconnect) scheduleReconnect();
      } else if (pc.connectionState === 'disconnected') {
        if ((state.hasConnectedOnce || state.hostLocked) && !state.manualDisconnect) scheduleReconnect();
      }
    };

    const presetInfo = !isReconnect && state.autoPreset && state.bridge
      ? readPresetInfo(state.bridge) : null;
    const offer = await pc.createOffer();
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }
    await pc.setLocalDescription(offer);
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }

    const gatherCapMs = 400;
    await new Promise((resolve) => {
      if (pc.iceGatheringState === 'complete') return resolve();
      const timer = setTimeout(resolve, gatherCapMs);
      pc.onicegatheringstatechange = () => {
        if (pc.iceGatheringState === 'complete') {
          clearTimeout(timer);
          resolve();
        }
      };
    });
    const preset = await presetInfo;
    if (myGen !== state.connGen) { try { pc.close(); } catch (_) {} return; }
    if (preset) Object.assign(state, preset);

    const offerSDPOut = lanSDP(pc.localDescription.sdp, true);
    const sigAbort = new AbortController();
    state.sigAbort = sigAbort;
    const sigTimeout = setTimeout(() => sigAbort.abort(), 12000);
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
          sdp: offerSDPOut,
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

    if (resp.status === 401 && state.bridge) {
      const err = new Error('这台电脑的授权已失效，请关闭窗口后重新配对');
      err.revoked = true;
      throw err;
    }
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
    await pc.setRemoteDescription({ type: ans.type, sdp: lanSDP(ans.sdp) });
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
    if (!isReconnect) await persistClientConfig(false);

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
    if (!isReconnect) {
      setUserStreamTarget(state.profile, state.bitrateKbps);
    }

    $('connectView').classList.add('hidden');
    $('stageView').classList.remove('hidden');
    updateTitlebarSessionState(true);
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
            '握手成功，但未能建立视频连接。请在对方的 AirPane 中打开「软件设置 → 常规 → 检查网络」，并确认 Wi-Fi 允许设备互访。'
          );
        } else if (!state.manualDisconnect) {
          releasePeer();
          scheduleReconnect();
        }
      }, 10000);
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

    if (window.clientSetViewOnly) window.clientSetViewOnly(state.viewOnly);
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    updateWindowTitle();
    $('viewport').focus();
  } catch (e) {
    if (myGen !== state.connGen) return;
    if (isReconnect && !state.manualDisconnect && !e?.needPin && !e?.revoked) {
      releasePeer();
      scheduleReconnect();
      return;
    }
    disconnect(false);
    const info = friendlyConnectError(e);
    if (state.fromHub || isReconnect || (e && e.needPin && !$('stageView').classList.contains('hidden'))) {
      $('connectView').classList.add('hidden');
      $('stageView').classList.remove('hidden');
      updateTitlebarSessionState(true);
      renderMonitorBar();
      showConnOverlay('error', info.title, info.desc, { needPin: !!info.needPin });
    } else {
      errBox.textContent = `${info.title}：${info.desc}`;
      if (info.needPin) {
        $('inputPin').focus();
        $('inputPin').select();
      }
      errBox.classList.remove('hidden');
    }
  } finally {
    if (myGen === state.connGen) {
      $('btnConnect').disabled = false;
      $('btnConnect').textContent = '连接桌面';
    }
  }
}

function scheduleReconnect() {
  if (state.manualDisconnect || state.reconnectTimer) return;
  if (window.clientSetActiveHost) window.clientSetActiveHost('', '');
  updateSignalIndicator(false);
  const limit = state.managed ? 30 : 8;
  if (state.reconnectAttempt >= limit) {
    disconnect(false);
    showConnOverlay('error', '暂时无法重新连接', '请确认对方电脑在线，再点击重试。');
    return;
  }
  reportSession('reconnecting');
  updateWindowTitle();
  hideConnOverlay();
  state.reconnectAttempt++;
  const delayMs = Math.min(5000, state.reconnectAttempt * 1200);
  $('reconnectBanner').classList.remove('hidden');
  $('reconnectText').textContent = `正在重新连接 ${state.hostAlias || '对方电脑'} (${state.reconnectAttempt}/${limit})…`;
  state.reconnectTimer = setTimeout(() => {
    state.reconnectTimer = null;
    if (!state.manualDisconnect) connect(true);
  }, delayMs);
}

// Release the old tracks and their JS closures before any reconnect can
// create another decoder. Never stop a track on a temporary minimize.
function releasePeer() {
  invalidateMouseArea();
  state.inputIssue = '';
  renderInputNotice();
  clearTimeout(state.iceWatchdogTimer);
  clearTimeout(state.desktopHint);
  state.iceWatchdogTimer = null;
  clearInterval(state.pingTimer);
  clearInterval(state.statsTimer);
  clearTimeout(state.pauseTimer);
  state.pauseTimer = null;
  clearMouseQueue();
  const pc = state.pc;
  state.pc = null;
  for (const dc of [state.fastDC, state.ctrlDC]) {
    if (dc) dc.onopen = dc.onmessage = dc.onclose = null;
  }
  state.fastDC = state.ctrlDC = null;
  state.videoReceiver = state.audioReceiver = null;
  state.videoPaused = false;
  const video = $('remoteVideo');
  video.onloadeddata = video.onplaying = video.onresize = null;
  for (const el of [video, $('remoteAudio')]) {
    const stream = el === video ? state.videoStream : el.srcObject;
    el.pause?.();
    el.srcObject = null;
    for (const track of stream?.getTracks?.() || []) track.stop();
  }
  state.videoStream = null;
  if (pc) {
    pc.ontrack = pc.onconnectionstatechange = pc.onicegatheringstatechange = null;
    try { pc.close(); } catch (_) {}
  }
}

function disconnect(showLauncher = true) {
  closeVoice();
  clearStreamPatch();
  clearPendingInput();
  state.manualDisconnect = true;
  state.connGen++;
  $('btnConnect').disabled = false;
  $('btnConnect').textContent = '连接桌面';
  if (state.sigAbort) {
    try { state.sigAbort.abort(); } catch (_) {}
    state.sigAbort = null;
  }
  clearTimeout(state.reconnectTimer);
  state.reconnectTimer = null;
  clearTimeout(state.iceWatchdogTimer);
  state.iceWatchdogTimer = null;
  clearTimeout(state.hudHideTimer);
  state.inflightPingAt = 0;
  state.abrHighStreak = 0;
  state.abrMildStreak = 0;
  state.abrCleanStreak = 0;
  state.abrCooldownUntil = 0;
  if (state.abrActive) {
    state.profile = state.userTargetProfile;
    state.bitrateKbps = state.userTargetBitrateKbps;
  }
  state.abrActive = false;
  state.abrCeilingKbps = 0;
  state.abrLastStepUpAt = 0;
  state.curVideoJbMs = -1;
  state.curAudioJbMs = -1;
  state.fastPingSupported = false;
  state.missedFastPings = 0;
  state.iceRttMs = -1;
  state.baselineRttMs = 0;
  state.lastJitterMs = 0;
  state.activeRouteLabel = '';
  state.activeRouteDetail = '';
  state.connectedAt = 0;
  state.lastFps = 0;
  state.lastMbps = 0;
  state.lastLossPct = 0;
  updateSignalIndicator(false);
  if ($('tbDuration')) $('tbDuration').textContent = '00:00:00';
  if ($('tbRtt')) $('tbRtt').textContent = '-- ms';
  if ($('stmDur')) $('stmDur').textContent = '00:00:00';
  state.pressedButtons.clear();
  setGameMode(false);
  closeQuickText();
  if (window.clientSetHookEnabled) window.clientSetHookEnabled(false);
  if (window.clientSetActiveHost) window.clientSetActiveHost('', '');
  sendCtrl({ t: 'release_all_keys' });
  releasePeer();
  $('reconnectBanner').classList.add('hidden');
  closePopovers();
  if (showLauncher) {
    $('stageView').classList.add('hidden');
    $('connectView').classList.remove('hidden');
    updateTitlebarSessionState(false);
    if (window.clientSetTitle) window.clientSetTitle('AirPane 控制端 · 超低延迟远程桌面');
  }
}

function sessionHidden() {
  return state.minimized || document.hidden;
}

// A native minimize need not produce a DOM visibilitychange. Also check
// when control opens, including a reconnect completed in the background.
function syncSessionVisibility() {
  const pc = state.pc;
  if (!pc) return;
  if (sessionHidden()) {
    if (state.videoPaused || state.pauseTimer || state.ctrlDC?.readyState !== 'open') return;
    const timer = setTimeout(() => {
      if (timer !== state.pauseTimer || pc !== state.pc) return;
      state.pauseTimer = null;
      if (!sessionHidden() || state.ctrlDC?.readyState !== 'open') return;
      try {
        sendCtrl({ t: 'set_stream', pause: true });
      } catch (_) {
        // A closing channel will be replaced by the reconnect handler.
        return;
      }
      state.videoPaused = true;
      // Detach the video sink so the compositor can discard its last
      // surfaces. Keep WebRTC, audio and the original track alive.
      const video = $('remoteVideo');
      video.pause?.();
      video.srcObject = null;
    }, 1200);
    state.pauseTimer = timer;
    return;
  }

  if (!state.pauseTimer && !state.videoPaused) return;
  clearTimeout(state.pauseTimer);
  state.pauseTimer = null;
  state.inflightPingAt = 0;
  state.missedFastPings = 0;
  state.abrHighStreak = state.abrMildStreak = state.abrCleanStreak = 0;
  state.abrCooldownUntil = Date.now() + 8000;
  state.prevStatsTs = 0;
  if (!state.videoPaused) return;
  // A remote host may need to restart its encoder after resuming. Never
  // count time spent minimized against a pending first-frame timeout.
  state.frameResumeDeadline = Date.now() + 12000;
  state.videoPaused = false;
  const video = $('remoteVideo');
  video.srcObject = state.videoStream;
  video.play?.().catch(() => {});
  sendCtrl({ t: 'set_stream', pause: false });
}

window.__onMinimized = minimized => {
  state.minimized = minimized;
  syncSessionVisibility();
};
document.addEventListener('visibilitychange', syncSessionVisibility);

/* ================= Dynamic Jitter Buffer, Active Route & Bidirectional ABR ================= */
const ABR_LADDER_KBPS = [2000, 3000, 4000, 5000, 8000, 12000, 16000, 20000, 25000, 30000, 40000, 50000, 60000, 80000, 100000];

function setUserStreamTarget(profile, bitrateKbps) {
  state.userTargetProfile = profile || state.profile;
  state.userTargetBitrateKbps = bitrateKbps || state.bitrateKbps;
  state.abrActive = false;
  state.abrCeilingKbps = 0;
  state.abrLastStepUpAt = 0;
  state.abrCleanStreak = 0;
  state.abrMildStreak = 0;
  state.abrHighStreak = 0;
}

function applyReceiverJitterTarget(receiver, targetMs, kind) {
  if (!receiver) return;
  const clamped = Math.max(0, Math.min(80, Math.round(targetMs)));
  if (kind === 'video' && state.curVideoJbMs === clamped) return;
  if (kind === 'audio' && state.curAudioJbMs === clamped) return;
  try {
    if ('jitterBufferTarget' in receiver) receiver.jitterBufferTarget = clamped;
    if ('playoutDelayHint' in receiver) receiver.playoutDelayHint = clamped / 1000;
    if (kind === 'video') state.curVideoJbMs = clamped;
    else state.curAudioJbMs = clamped;
  } catch (_) {}
}

function computeDynamicJitterTargets(profile, jitterMs, lossPct, rttMs) {
  if (profile === 'game') {
    // Let short bursts settle without adding a buffer on a clean LAN.
    const videoMs = jitterMs < 4 && lossPct < 0.5 ? 0 : Math.min(12, Math.round(jitterMs + lossPct * 2));
    return { videoMs, audioMs: lossPct >= 2 ? 14 : 8 };
  }
  if (lossPct < 0.5 && jitterMs < 4) {
    return { videoMs: 0, audioMs: 10 };
  }
  if (lossPct < 0.5 && jitterMs < 5 && rttMs > 0 && rttMs < 30) {
    return { videoMs: 4, audioMs: 14 };
  }
  const rawVideo = Math.round(jitterMs * 2.1 + lossPct * 4.5);
  const videoMs = Math.max(0, Math.min(45, rawVideo));
  const audioMs = Math.max(10, Math.min(60, videoMs + 10));
  return { videoMs, audioMs };
}

function updateDynamicJitterBuffer(jitterMs, lossPct, rttMs, immediate = false) {
  const desired = computeDynamicJitterTargets(state.profile, jitterMs, lossPct, rttMs);

  let nextV = desired.videoMs;
  if (!immediate && state.curVideoJbMs >= 0 && desired.videoMs < state.curVideoJbMs) {
    // Fast attack on jitter spike, gentle step-down (-3 ms/s) when link cleans up.
    nextV = Math.max(desired.videoMs, state.curVideoJbMs - 3);
  }
  let nextA = desired.audioMs;
  if (!immediate && state.curAudioJbMs >= 0 && desired.audioMs < state.curAudioJbMs) {
    nextA = Math.max(desired.audioMs, state.curAudioJbMs - 4);
  }
  applyReceiverJitterTarget(state.videoReceiver, nextV, 'video');
  applyReceiverJitterTarget(state.audioReceiver, nextA, 'audio');
}

function inspectSelectedCandidatePair(stats) {
  let selectedPairId = '';
  let selectedPair = null;
  const locals = new Map();
  const remotes = new Map();
  stats.forEach(rep => {
    if (rep.type === 'transport' && rep.selectedCandidatePairId) {
      selectedPairId = rep.selectedCandidatePairId;
    } else if (rep.type === 'local-candidate') {
      locals.set(rep.id, rep);
    } else if (rep.type === 'remote-candidate') {
      remotes.set(rep.id, rep);
    }
  });
  if (selectedPairId && stats.get) {
    selectedPair = stats.get(selectedPairId) || null;
  }
  if (!selectedPair) {
    stats.forEach(rep => {
      if (rep.type === 'candidate-pair' && (rep.selected || (rep.nominated && rep.state === 'succeeded'))) {
        selectedPair = rep;
      }
    });
  }
  if (!selectedPair) return;

  if (typeof selectedPair.currentRoundTripTime === 'number' && selectedPair.currentRoundTripTime >= 0) {
    state.iceRttMs = Math.round(selectedPair.currentRoundTripTime * 1000);
    if (!state.fastPingSupported && state.rttMs === 0) {
      state.rttMs = state.iceRttMs;
    }
  }
  const lc = locals.get(selectedPair.localCandidateId);
  const rc = remotes.get(selectedPair.remoteCandidateId);
  if (!rc) return;
  const rip = rc.address || rc.ip || '';
  const lip = (lc && (lc.address || lc.ip)) || '';
  const rtype = rc.candidateType || '';
  const proto = (rc.protocol || 'udp').toUpperCase();
  state.activeRouteLabel = `${proto} 局域网${rip.includes(':') ? ' IPv6' : ''}`;
  if (lip && rip) {
    const portSuffix = rc.port ? `:${rc.port}` : '';
    state.activeRouteDetail = `${proto} ${lip} → ${rip}${portSuffix} [${rtype || 'host'}]`;
  }
}

function stepDownOneRung(curBrKbps) {
  const lower = ABR_LADDER_KBPS.filter(v => v < curBrKbps).pop();
  return lower || null;
}

function stepUpOneRung(curBrKbps, capKbps) {
  const higher = ABR_LADDER_KBPS.find(v => v > curBrKbps && v <= capKbps);
  if (higher) return higher;
  if (curBrKbps < capKbps) return capKbps;
  return null;
}

function computeAutoBitrateStep(profile, curBrKbps, cleanMbps, effectiveRttMs, deltaLossRate, baselineRttMs = 0) {
  const isGame = profile === 'game';
  const targetMbps = curBrKbps / 1000;
  const rttDelta = baselineRttMs > 0 ? Math.max(0, effectiveRttMs - baselineRttMs) : effectiveRttMs;

  const severe = isGame
    ? ((effectiveRttMs >= 260 && cleanMbps > 0.2 && cleanMbps < targetMbps * 0.85) ||
        effectiveRttMs >= 600 ||
        (deltaLossRate >= 0.12 && cleanMbps > 1.0))
    : (cleanMbps >= 1.8 && (effectiveRttMs >= 320 || deltaLossRate >= 0.12)) || effectiveRttMs >= 700;

  if (severe) {
    if (isGame && (curBrKbps <= 3000 || (curBrKbps <= 4000 && effectiveRttMs >= 600))) {
      return { severity: 'severe', profile: 'remote', bitrateKbps: Math.min(curBrKbps, 4000) };
    }
    const desired = cleanMbps > 0.5
      ? Math.min(curBrKbps * 0.58, cleanMbps * 1000 * 0.72)
      : curBrKbps * 0.5;
    let nextBr = ABR_LADDER_KBPS[0];
    for (const step of ABR_LADDER_KBPS) {
      if (step <= desired && step < curBrKbps) nextBr = step;
    }
    if (nextBr >= curBrKbps) {
      const lower = stepDownOneRung(curBrKbps);
      if (!lower) return null;
      nextBr = lower;
    }
    return { severity: 'severe', profile: null, bitrateKbps: nextBr };
  }

  // Proactive mild congestion guard: step down 1 rung when real queueing delay or sustained loss appears.
  const mild = cleanMbps >= 2.0 && (rttDelta >= 85 || deltaLossRate >= 0.045);
  if (mild) {
    const lower = stepDownOneRung(curBrKbps);
    if (!lower) return null;
    return { severity: 'mild', profile: null, bitrateKbps: lower };
  }
  return null;
}

// VBR can encode a scrolling desktop using far less than half its peak.
// Require actual video traffic and sustained clean samples before stepping up.
function recoverStreamQuality(nowMs, mbps, rttDelta, lossRate, jitterMs) {
  if (!state.abrActive) return null;
  if (nowMs - state.abrLastStepUpAt >= 120000) state.abrCeilingKbps = 0;
  const cap = Math.min(state.userTargetBitrateKbps, state.abrCeilingKbps || Infinity);
  const restoreProfile = state.profile !== state.userTargetProfile && !state.abrCeilingKbps;
  if ((state.bitrateKbps >= cap && !restoreProfile) ||
      mbps < Math.min(2, state.bitrateKbps / 2000) ||
      rttDelta >= 22 || lossRate >= 0.008 || jitterMs >= 10) {
    state.abrCleanStreak = 0;
    return null;
  }
  if (++state.abrCleanStreak < 12) return null;
  const next = stepUpOneRung(state.bitrateKbps, cap) || state.bitrateKbps;
  const patch = { t: 'set_stream', br: next };
  state.bitrateKbps = next;
  state.abrLastStepUpAt = nowMs;
  if (next >= state.userTargetBitrateKbps) {
    state.abrActive = false;
    if (restoreProfile) {
      state.profile = state.userTargetProfile;
      patch.pr = state.profile;
    }
  }
  resetAbrCooldown(15000);
  return patch;
}

function resetAbrCooldown(ms = 15000) {
  state.abrHighStreak = 0;
  state.abrMildStreak = 0;
  state.abrCleanStreak = 0;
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
  state.abrMildStreak = 0;
  state.abrCleanStreak = 0;
  state.abrCooldownUntil = Date.now() + 5000;

  state.statsTimer = setInterval(async () => {
    if (!state.pc || sessionHidden()) return;
    try {
      const pc = state.pc;
      const stats = await pc.getStats();
      if (pc !== state.pc || sessionHidden()) return;
      inspectSelectedCandidatePair(stats);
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
          let displayLossPct = 0;
          if (state.prevStatsTs > 0) {
            const dRecv = Math.max(0, pktsRecv - state.prevPktsRecv);
            const dLost = Math.max(0, pktsLost - state.prevPktsLost);
            if (dRecv + dLost > 0) displayLossPct = (dLost / (dRecv + dLost)) * 100;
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
          const fps = rep.framesPerSecond ? Math.round(rep.framesPerSecond) : 0;
          const jitterNum = rep.jitter ? rep.jitter * 1000 : 0;
          const cleanMbps = Math.max(0, mbps);
          const inflightAge = state.inflightPingAt ? Math.max(0, Date.now() - state.inflightPingAt) : 0;
          // On unreliable unordered fastDC, a single dropped probe under 2-3% loss is NOT a 1000ms stall;
          // only escalate via inflightAge once >=2 consecutive probes miss (or on reliable ctrlDC).
          const stalledAge = (!state.fastPingSupported || state.missedFastPings >= 2) ? inflightAge : 0;
          const effectiveRttMs = Math.max(state.rttMs, stalledAge);

          // Track baseline RTT using clean samples from the current LAN.
          if (state.rttMs > 0 && displayLossPct < 1.0) {
            if (!state.baselineRttMs || state.rttMs < state.baselineRttMs) {
              state.baselineRttMs = state.rttMs;
            } else if (cleanMbps < (state.bitrateKbps / 1000) * 0.65) {
              state.baselineRttMs = state.baselineRttMs * 0.96 + state.rttMs * 0.04;
            }
          }

          state.lastFps = fps;
          state.lastMbps = cleanMbps;
          state.lastLossPct = displayLossPct;
          state.lastJitterMs = jitterNum;

          // Dynamically tune WebRTC video/audio jitter buffer from live link health & route bypass status!
          updateDynamicJitterBuffer(jitterNum, displayLossPct, state.rttMs, false);

          const durTxt = state.connectedAt ? formatDuration(Date.now() - state.connectedAt) : '00:00:00';
          // Collect link health for ABR regardless of overlay visibility.
          // Render only the selected layout, avoiding hidden DOM writes.
          if (state.showStats && uiPrefs.statsStyle === 'card') {
            const res = v.videoWidth ? `${v.videoWidth}×${v.videoHeight}` : '--';
            $('stEnc').textContent = state.encoderText;
            $('stRes').textContent = res;
            $('stFps').textContent = `${fps} FPS`;
            $('stMbps').textContent = `${cleanMbps.toFixed(2)} Mbps`;
            $('stRtt').textContent = `${state.rttMs} ms`;
            $('stJitterBuf').textContent = `${jbMs.toFixed(1)} ms`;
            $('stDec').textContent = `${decMs.toFixed(1)} ms`;
            $('stLoss').textContent = `${jitterNum.toFixed(1)}ms / ${pktsLost}`;
            $('stHostMem').textContent = state.hostMemMB ? `${state.hostMemMB.toFixed(1)} MB` : '--';
          } else if (state.showStats && uiPrefs.statsStyle === 'pill') {
            $('stPillFps').textContent = `${fps} FPS`;
            $('stPillRtt').textContent = `${state.rttMs} ms`;
            $('stPillMbps').textContent = `${cleanMbps.toFixed(1)}M`;
            $('stPillJb').textContent = `缓冲 ${jbMs.toFixed(1)}ms`;
          } else if (state.showStats) {
            const routeTxt = state.activeRouteLabel || 'UDP 局域网';
            if ($('stmDur')) $('stmDur').textContent = durTxt;
            if ($('stmRoute')) $('stmRoute').textContent = routeTxt;
            if ($('stmFps')) $('stmFps').textContent = `${fps} fps`;
            if ($('stmMbps')) $('stmMbps').textContent = `${cleanMbps.toFixed(1)} Mbps`;
            if ($('stmRtt')) $('stmRtt').textContent = `${state.rttMs} ms`;
            if ($('stmJb')) $('stmJb').textContent = `${jbMs.toFixed(1)} ms 缓冲`;
            if ($('stmDec')) $('stmDec').textContent = `${decMs.toFixed(1)} ms 解码`;
            if ($('stmLoss')) $('stmLoss').textContent = `${displayLossPct.toFixed(1)}% 丢包`;
            if ($('stmRes')) $('stmRes').textContent = formatResShort(v.videoWidth, v.videoHeight);
            if ($('stmEnc')) $('stmEnc').textContent = state.encoderText;
            if ($('stmMem')) $('stmMem').textContent = state.hostMemMB ? `${state.hostMemMB.toFixed(0)} MB` : '--';
          }

          // Unified titlebar status & fullscreen collapsed pull pill
          if ($('tbDuration')) $('tbDuration').textContent = durTxt;
          if ($('tbRtt')) $('tbRtt').textContent = `${state.rttMs} ms`;
          if ($('handleRtt')) $('handleRtt').textContent = `${state.rttMs} ms`;
          updateSignalIndicator(state.pc && state.pc.connectionState === 'connected');
          if (!$('controlCenter').classList.contains('hidden')) updateStatsHUD();

          // Session-only bidirectional ABR with baseline RTT + anti-oscillation ceiling lock.
          const nowMs = Date.now();
          if (
            !state.videoPaused && state.phase === 'connected' &&
            state.pc && state.pc.connectionState === 'connected' &&
            state.ctrlDC && state.ctrlDC.readyState === 'open' &&
            nowMs >= state.abrCooldownUntil
          ) {
            const action = computeAutoBitrateStep(
              state.profile, state.bitrateKbps, cleanMbps, effectiveRttMs, deltaLossRate, state.baselineRttMs
            );
            if (action) {
              state.abrCleanStreak = 0;
              if (action.severity === 'severe') {
                state.abrHighStreak++;
                state.abrMildStreak = 0;
              } else {
                state.abrMildStreak++;
                state.abrHighStreak = 0;
              }
              const hitSevere = action.severity === 'severe' && state.abrHighStreak >= 2;
              const hitMild = action.severity === 'mild' && state.abrMildStreak >= 4;
              if (hitSevere || hitMild) {
                // If congestion recurred shortly after auto-recovery, lock ceiling to avoid FFmpeg restart flap.
                if (state.abrLastStepUpAt && (nowMs - state.abrLastStepUpAt) <= 60000) {
                  state.abrCeilingKbps = action.bitrateKbps;
                }
                state.abrActive = true;
                resetAbrCooldown(hitSevere ? 16000 : 20000);
                const patch = { t: 'set_stream', br: action.bitrateKbps };
                state.bitrateKbps = action.bitrateKbps;
                if (action.profile) {
                  state.profile = action.profile;
                  patch.pr = action.profile;
                  showToast(`链路拥堵（${Math.round(effectiveRttMs)}ms），已临时切为「省流流畅」`);
                } else {
                  showToast(`链路波动（${Math.round(effectiveRttMs)}ms），已临时降至 ${(action.bitrateKbps / 1000).toFixed(0)} Mbps`);
                }
                updateProfileBtn();
                sendCtrl(patch);
              }
            } else {
              state.abrHighStreak = 0;
              state.abrMildStreak = 0;
              const rttDelta = state.baselineRttMs > 0 ? Math.max(0, effectiveRttMs - state.baselineRttMs) : 0;
              const patch = recoverStreamQuality(nowMs, cleanMbps, rttDelta, deltaLossRate, jitterNum);
              if (patch) {
                updateProfileBtn();
                sendCtrl(patch);
              }
            }
          }
        }
      });
    } catch (_) {}
  }, 1000);
}

/* ================= Host Control Messages ================= */
function canRecoverInput() {
  return state.phase === 'connected' && !state.viewOnly && !state.popout &&
    !state.hostLocked && !state.controlDisabled && !!state.inputIssue;
}

function renderInputNotice() {
  const show = canRecoverInput();
  $('inputNotice').classList.toggle('hidden', !show);
  if (!show) return;
  const higher = state.inputIssue === 'higher';
  $('inputNoticeTitle').textContent = higher ? '当前窗口的权限高于 AirPane' : 'Windows 未接收部分键鼠操作';
  $('inputNoticeHelp').textContent = higher
    ? '可先显示桌面。请断开连接，在被控电脑的 AirPane 首页点「允许完整控制」，授权后即可操作任务管理器等管理员窗口。'
    : '请尝试显示桌面，或在被控电脑按 Alt + Tab 切回普通窗口。';
}

function requestRemoteDesktop() {
  if (!canRecoverInput() || state.ctrlDC?.readyState !== 'open') return;
  clearPendingInput();
  sendCtrl({ t: 'show_desktop' });
  $('viewport').focus();
  const notice = $('inputNoticeHelp');
  const generation = state.connGen;
  clearTimeout(state.desktopHint);
  state.desktopHint = setTimeout(() => {
    if (generation === state.connGen && canRecoverInput()) {
      notice.textContent = '仍未恢复时，请在被控电脑按 Alt + Tab 切回普通窗口，或断开后在被控电脑的 AirPane 首页选择「允许完整控制」。';
    }
  }, 2200);
}

function handleHostControl(raw) {
  let msg;
  try { msg = JSON.parse(raw); } catch (_) { return; }
  switch (msg.t) {
    case 'pong':
      state.rttMs = Math.max(0, Date.now() - msg.ts);
      state.missedFastPings = 0;
      if (state.inflightPingAt && msg.ts >= state.inflightPingAt) state.inflightPingAt = 0;
      if ($('tbRtt')) $('tbRtt').textContent = `${state.rttMs} ms`;
      if ($('handleRtt')) $('handleRtt').textContent = `${state.rttMs} ms`;
      updateSignalIndicator(state.pc && state.pc.connectionState === 'connected');
      break;
    case 'input_status': {
      const prev = state.inputIssue;
      state.inputIssue = ['higher', 'blocked'].includes(msg.txt) ? msg.txt : '';
      if (!state.inputIssue) clearTimeout(state.desktopHint);
      if (state.inputIssue && !prev && canRecoverInput()) {
        if (state.gameMode) setGameMode(false);
        else sendCtrl({ t: 'release_all_keys' });
      }
      renderInputNotice();
      break;
    }
    case 'status':
      if (msg.displays && msg.displays.length) state.displays = msg.displays;
      if (msg.caps) state.hostCaps = msg.caps;
      if (msg.status) {
        state.hostLocked = !!msg.status.locked;
        state.controlDisabled = !!msg.status.control_disabled;
        state.clipboardAck = !!msg.status.clipboard_ack;
        renderInputNotice();
        if (state.hostLocked || state.controlDisabled) {
          clearMouseQueue();
          closeVoice();
        }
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
    case 'clipboard_ack':
      receiveVoiceReceipt(msg);
      break;
    case 'clipboard':
      if (!state.voice && msg.txt && !state.popout && window.clientApplyClipboard) {
        window.clientApplyClipboard(msg.txt);
      }
      break;
    case 'clipboard_img':
      if (!state.voice && !state.popout && window.clientPullClipboardImage) {
        window.clientPullClipboardImage(hostBaseURL(), state.pin);
      }
      break;
  }
}

/* ================= Multi-Monitor Bar & 2D Topology ================= */
function updateHandleLabel() {
  if (!$('handleLabel')) return;
  const cur = getCurrentDisplay();
  const base = cur ? `显示器 ${Number(cur.id) || state.displayId}` : `显示器 ${state.displayId}`;
  $('handleLabel').textContent = state.viewOnly ? `观看 · ${base}` : base;
}

function switchToDisplay(id) {
  const exists = (state.displays || []).some(d => d.id === id);
  if (!exists || id === state.displayId) return;
  sendCtrl({ t: 'release_all_keys' });
  state.displayId = id;
  if (state.phase === 'connected') reportSession('connected');
  const patch = { t: 'switch_display', disp: id };
  if (state.autoPreset && !state.abrActive) {
    const preset = streamPreset(state.profile, getCurrentDisplay(), state.hostCaps);
    patch.fps = state.fps = preset.fps;
    patch.br = state.bitrateKbps = preset.bitrateKbps;
    setUserStreamTarget(state.profile, patch.br);
    updateProfileBtn();
  }
  sendCtrl(patch);
  renderMonitorBar();
  if (!$('settingsModal').classList.contains('hidden')) syncStreamSelects();
  if (!$('controlCenter').classList.contains('hidden')) syncStreamSelects();
  if (!$('minimapModal').classList.contains('hidden')) renderMinimap();
  showToast(`已切换到显示器 ${id}`);
  updateWindowTitle();
}

function renderMonitorBar() {
  const bar = $('monitorBar');
  if (!bar) return;
  const list = state.displays || [];
  if (!list.length) {
    bar.innerHTML = `
      <button class="mon-tab active" role="tab" aria-selected="true" type="button">
        <span class="mon-tab-ic">${SVG_MONITOR}</span>
        <span class="mon-tab-text">显示器 ${Number(state.displayId) || 1}</span>
      </button>`;
    updateHandleLabel();
    return;
  }
  const single = list.length === 1;
  bar.innerHTML = list.map(d => {
    const id = Number(d.id) || 1;
    const isAct = id === state.displayId;
    const resShort = formatResShort(Number(d.width) || 0, Number(d.height) || 0);
    const label = single && resShort !== '--'
      ? `显示器 ${id} (${resShort})`
      : `${d.primary ? '显示器' : '副屏'} ${id}`;
    const tip = `${d.label || label}${d.adapter_name ? ' · ' + d.adapter_name : ''} (Ctrl+Alt+${id})`;
    return `
      <button class="mon-tab ${isAct ? 'active' : ''}" role="tab" aria-selected="${isAct}" data-id="${id}" title="${escHtml(tip)}" type="button">
        <span class="mon-tab-ic">${SVG_MONITOR}</span>
        <span class="mon-tab-text">${escHtml(label)}</span>
      </button>`;
  }).join('');

  updateHandleLabel();

  bar.querySelectorAll('.mon-tab[data-id]').forEach(btn => {
    btn.addEventListener('click', () => switchToDisplay(Number(btn.dataset.id)));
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
  const res = formatResShort(v.videoWidth, v.videoHeight);
  if ($('ccHostName')) $('ccHostName').textContent = state.hostAlias || state.hostAddr || '远程设备';
  if ($('ccMeta')) {
    const parts = [state.activeRouteLabel ? state.activeRouteLabel.replace(/^UDP\s+/, '') : '局域网'];
    if (res !== '--') parts.push(res);
    if (state.lastFps > 0) parts.push(`${state.lastFps} fps`);
    if (state.rttMs > 0 || state.connectedAt) parts.push(`${state.rttMs} ms`);
    $('ccMeta').textContent = parts.join(' · ');
  }
  if ($('stmRoute')) $('stmRoute').textContent = state.activeRouteLabel || 'UDP 局域网';
  if ($('stmRes') && v.videoWidth) $('stmRes').textContent = res;
}

function updateAudioBtn() {
  const btn = $('btnAudio');
  if (btn) {
    btn.classList.toggle('muted-off', state.muted);
    btn.title = state.muted ? '已静音（点击开启被控端声音）' : '声音开启（点击静音）';
  }
  $('iconAudioOn')?.classList.toggle('hidden', state.muted);
  $('iconAudioOff')?.classList.toggle('hidden', !state.muted);
  if ($('chkStageAudio')) $('chkStageAudio').checked = !state.muted;
  if ($('chkCcAudio')) $('chkCcAudio').checked = !state.muted;
  $('remoteAudio').muted = state.muted;
}

function updateHotkeyBtn() {
  if ($('chkStageHookHotkeys')) $('chkStageHookHotkeys').checked = state.hookHotkeys;
  if ($('chkCcHotkey')) $('chkCcHotkey').checked = state.hookHotkeys;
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
  $('btnStats')?.classList.toggle('active', state.showStats);
  $('tbStatusBtn')?.classList.toggle('stats-on', state.showStats);
  if (state.showStats) {
    applyStatsAnchorPosition();
    updateStatsHUD();
  }
  if (persist) saveUIPrefs();
  syncCustomizationControls();
}

function toggleStatsOverlay() {
  setStatsOverlayVisible(!state.showStats, true);
}

/* Local IME draft. Only an explicit copy sends text to the selected PC. */
function voiceBlocked() {
  if (state.viewOnly) return '当前为仅观看模式，请先恢复操控';
  if (state.hostLocked) return '对方电脑已锁屏';
  if (state.controlDisabled) return '对方未允许远程操控';
  if (state.phase !== 'connected' || !state.pc || state.ctrlDC?.readyState !== 'open') return '请等待远程连接恢复';
  return '';
}

function voiceStatus(text = '', error = false) {
  $('voiceStatus').textContent = text;
  $('voiceStatus').dataset.error = String(error);
  const busy = !!(state.voice?.request || state.voice?.copying);
  $('voiceDraft').readOnly = busy;
  $('btnVoiceCopy').disabled = busy || !!state.voice?.composing || !$('voiceDraft').value.trim();
}

function closeVoice() {
  if (!state.voice) return;
  clearTimeout(state.voice.timer);
  state.voice = null;
  $('voiceDialog').close();
  $('voiceDraft').value = '';
  window.clientSetLocalInput(false).catch(() => showToast('恢复远控快捷键失败，请重新连接'));
  $('viewport').focus();
}

async function openVoice() {
  const blocked = voiceBlocked();
  if (blocked) return showToast(blocked);
  if (state.voice) return;
  if (state.gameMode) setGameMode(false);
  closePopovers();
  closeQuickText();
  sendCtrl({ t: 'release_all_keys' });
  $('toast').classList.remove('show');
  const editor = { request: 0, timer: null, composing: false };
  state.voice = editor;
  // Let the local IME receive even system shortcuts before focusing the field.
  try {
    await window.clientSetLocalInput(true);
  } catch (_) {
    if (state.voice === editor) {
      state.voice = null;
      showToast('无法切换为本机输入，请重试');
    }
    return;
  }
  if (state.voice !== editor) return;
  if (voiceBlocked()) return closeVoice();
  $('voiceTarget').textContent = state.hostAlias || state.hostAddr || '对方电脑';
  voiceStatus();
  $('voiceDialog').showModal();
  $('voiceDraft').focus();
}

function voiceCopyFailed(message) {
  clearTimeout(state.voice.timer);
  state.voice.request = 0;
  voiceStatus(message, true);
}

function receiveVoiceReceipt(msg) {
  if (!state.voice?.request || state.voice.request !== msg.ts || voiceBlocked()) return;
  if (msg.err) return voiceCopyFailed('已复制到本机。' + msg.err);
  closeVoice();
  showToast('已同步到对方剪贴板，点击输入框后按 Ctrl + V 粘贴');
}

async function copyVoiceText(operation = 'sync') {
  const editor = state.voice;
  if (!editor || editor.composing || editor.request || editor.copying) return;
  const blocked = voiceBlocked();
  if (blocked) return voiceStatus(blocked, true);
  // Keep partial copies and cuts local, including with other AirPane windows open.
  const draft = $('voiceDraft');
  const { value, selectionStart: start, selectionEnd: end } = draft;
  const partial = start !== end && end - start !== value.length;
  const localOnly = operation === 'cut' || (operation === 'copy' && partial);
  const txt = (localOnly ? value.slice(start, end) : value).replace(/\r?\n/g, '\r\n');
  if (!txt || (!localOnly && !txt.trim())) return;
  if (txt.includes('\0') || new TextEncoder().encode(txt).length > 12 * 1024) {
    return voiceStatus('请移除无效字符或分段复制，每次最多 12 KB。', true);
  }
  const dc = state.ctrlDC;
  editor.copying = true;
  voiceStatus('正在复制到本机…');
  try {
    await window.clientCopySessionText(txt);
  } catch (_) {
    editor.copying = false;
    if (state.voice === editor) voiceCopyFailed('本机剪贴板正忙，请重试。');
    return;
  }
  editor.copying = false;
  if (state.voice !== editor) return;
  if (localOnly) {
    if (operation === 'cut' && draft.value === value) draft.setRangeText('', start, end, 'end');
    return voiceStatus('选中部分已复制到本机。用「复制并同步」发送整段文字。');
  }
  if (state.ctrlDC !== dc || voiceBlocked()) return voiceCopyFailed('已复制到本机。连接发生变化，请重试。');
  const request = ++state.voiceSequence;
  editor.request = request;
  try {
    dc.send(JSON.stringify({ t: 'clipboard', txt, ts: request }));
  } catch (_) {
    return voiceCopyFailed('已复制到本机。发送失败，请重试。');
  }
  if (state.clipboardAck === false) {
    closeVoice();
    return showToast('已复制到本机，对方版本不支持确认，请核对粘贴内容');
  }
  voiceStatus('已复制到本机，正在等待对方电脑确认…');
  editor.timer = setTimeout(() => {
    if (state.voice === editor && editor.request === request) {
      voiceCopyFailed('已复制到本机。未收到对方确认，请重试或检查对方版本。');
    }
  }, 3500);
}

function bindVoiceInput() {
  $('btnVoice').addEventListener('click', openVoice);
  $('btnVoiceClose').addEventListener('click', closeVoice);
  $('btnVoiceCopy').addEventListener('click', () => copyVoiceText());
  const draft = $('voiceDraft');
  draft.addEventListener('input', () => voiceStatus());
  for (const type of ['compositionstart', 'compositionend']) {
    draft.addEventListener(type, () => {
      if (!state.voice) return;
      state.voice.composing = type === 'compositionstart';
      voiceStatus();
    });
  }
  for (const type of ['copy', 'cut']) {
    draft.addEventListener(type, e => {
      e.preventDefault();
      return copyVoiceText(type);
    });
  }
  draft.addEventListener('keydown', e => {
    if (state.voice?.composing || e.isComposing || e.keyCode === 229) return;
    if (!e.ctrlKey || e.altKey || e.shiftKey || e.metaKey || e.code !== 'KeyC') return;
    e.preventDefault();
    if (!e.repeat) return copyVoiceText('copy');
  });
  $('voiceDialog').addEventListener('cancel', e => {
    e.preventDefault();
    if (state.voice?.composing) return;
    state.swallowEscUp = true;
    closeVoice();
  });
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
  if (state.capturing) return;
  const v = $('remoteVideo');
  const width = v.videoWidth, height = v.videoHeight;
  if (!width || !height || !state.screenshotToken) {
    showToast('当前尚无画面可截图');
    return;
  }
  const gen = state.connGen;
  const canvas = document.createElement('canvas');
  state.capturing = true;
  try {
    showToast('正在保存原图到控制端剪贴板…');
    canvas.width = width;
    canvas.height = height;
    canvas.getContext('2d', { alpha: false }).drawImage(v, 0, 0, width, height);
    // toBlob snapshots the canvas before returning. Release the rendering
    // surface while Chromium compresses the PNG off the input path.
    const pending = new Promise(resolve => canvas.toBlob(resolve, 'image/png'));
    canvas.width = canvas.height = 0;
    const blob = await pending;
    if (gen !== state.connGen) return;
    if (!blob) throw new Error('截图失败，请重试');
    const res = await fetch('/api/screenshot', {
      method: 'POST', headers: { 'X-AirPane-Screenshot': state.screenshotToken, 'Content-Type': 'image/png' },
      body: blob, mode: 'same-origin', redirect: 'error',
    });
    if (!res.ok) throw new Error((await res.text()).trim() || '保存截图失败');
    if (gen === state.connGen) showToast(`已截取 ${width}×${height} 原图到控制端剪贴板（可直接 Ctrl+V）`);
  } catch (e) {
    if (gen === state.connGen) showToast(e.message || '截图失败，请重试');
  } finally {
    state.capturing = false;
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
    diagEl.textContent = [
      `连接线路：局域网 · ${state.bridge ? '已加密配对' : '本机连接'}`,
      `本次等待首帧：${state.firstFrameMs == null ? '等待中' : state.firstFrameMs + ' ms'}`,
      `实际媒体通道：${state.activeRouteDetail || (state.activeRouteLabel || '协商中')}`,
      `动态防抖目标：视频 ${state.curVideoJbMs >= 0 ? state.curVideoJbMs : '--'} ms · 音频 ${state.curAudioJbMs >= 0 ? state.curAudioJbMs : '--'} ms`,
      `RTT 基准 / 探针：${state.baselineRttMs ? Math.round(state.baselineRttMs) + ' ms' : '--'} · ${state.fastPingSupported ? '无序 UDP 直测' : '控制通道'}${state.iceRttMs >= 0 ? `（ICE ${state.iceRttMs} ms）` : ''}`,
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
  if (state.viewerHz >= 24 && state.viewerHz <= 144) fpsSet.add(state.viewerHz);
  if (state.fps > 0 && state.fps <= lim.maxFPS) fpsSet.add(state.fps);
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
  const bestFps = fpsList.filter(v => v <= clampedFps).pop() || lim.maxFPS;
  selFps.value = String(bestFps);

  const ccFps = $('ccFps');
  if (ccFps) {
    ccFps.innerHTML = fpsList.map(v => {
      const over = v > lim.maxFPS;
      return `<option value="${v}" ${over ? 'disabled' : ''}>${v} FPS</option>`;
    }).join('');
    ccFps.value = String(bestFps);
  }

  const selBr = $('selBitrate');
  const brOpts = [
    [2000, '2 Mbps（弱网保流畅）'],
    [3000, '3 Mbps（弱网省流）'],
    [4000, '4 Mbps（低带宽流畅）'],
    [5000, '5 Mbps（Wi-Fi 流畅）'],
    [8000, '8 Mbps（Wi-Fi 清晰推荐）'],
    [12000, '12 Mbps（Wi-Fi 高清）'],
    [16000, '16 Mbps（流畅清晰）'],
    [20000, '20 Mbps'],
    [25000, '25 Mbps'],
    [30000, '30 Mbps（办公）'],
    [40000, '40 Mbps'],
    [50000, '50 Mbps（游戏）'],
    [60000, '60 Mbps'],
    [80000, '80 Mbps（4K 游戏）'],
    [100000, '100 Mbps'],
  ];
  const clampedBr = Math.min(state.bitrateKbps, lim.maxBR);
  selBr.innerHTML = brOpts.map(([v, txt]) => {
    const over = v > lim.maxBR;
    return `<option value="${v}" ${over ? 'disabled' : ''}>${txt}${over ? ' · 超出上限' : ''}</option>`;
  }).join('');
  const bestBr = brOpts.map(x => x[0]).filter(v => v <= clampedBr).pop() || 2000;
  selBr.value = String(bestBr);

  const ccBr = $('ccBitrate');
  if (ccBr) {
    ccBr.innerHTML = brOpts.map(([v]) => {
      const over = v > lim.maxBR;
      return `<option value="${v}" ${over ? 'disabled' : ''}>${Math.round(v / 1000)} Mbps</option>`;
    }).join('');
    ccBr.value = String(bestBr);
  }

  $('selProfile').value = state.profile;
  $('selProfile').dataset.auto = String(state.autoPreset);
  $('selMaxHeight').value = String(state.maxHeight);
  $('selFitMode').value = state.fitMode;
  $('selCaptureMode').value = state.captureMode;
  $('chkStageHardwareCursor').checked = state.hardwareCursor;
  $('chkStageHookHotkeys').checked = state.hookHotkeys;
  $('chkStageAudio').checked = !state.muted;
  if ($('chkCcCursor')) $('chkCcCursor').checked = state.hardwareCursor;
  if ($('chkCcHotkey')) $('chkCcHotkey').checked = state.hookHotkeys;
  if ($('chkCcAudio')) $('chkCcAudio').checked = !state.muted;
  if ($('ccStreamHint')) $('ccStreamHint').textContent = `${bestFps} FPS · ${Math.round(bestBr / 1000)}M`;
  syncCustomizationControls();
}

function setGameMode(on) {
  state.gameMode = on;
  if (window.clientSetGameMode) window.clientSetGameMode(on);

  const btn = $('btnGameMode');
  const pill = $('gamePill');

  document.documentElement.classList.toggle('is-gamemode', !!on);
  btn?.classList.toggle('game-on', on);
  if (on) {
    closePopovers();
    closeQuickText();
    if (state.profile !== 'game') {
      applyProfileQuick('game');
    }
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
    pill.classList.add('hidden');
    if (document.pointerLockElement) document.exitPointerLock();
    sendCtrl({ t: 'release_all_keys' });
  }
}

document.addEventListener('pointerlockchange', () => {
  clearMouseQueue();
  if (!document.pointerLockElement && state.gameMode) {
    setGameMode(false);
    showToast('已退出游戏锁鼠模式');
  }
});

function updateViewOnlyBtn() {
  const btn = $('btnViewOnly');
  const txt = $('viewOnlyText');
  if (btn) btn.classList.toggle('active', state.viewOnly);
  if (txt) txt.textContent = state.viewOnly ? '观看中' : '仅观看';
  renderInputNotice();
  updateHandleLabel();
  updateModeBadge();
}

function updatePrivacyBtn() {
  const btn = $('btnPrivacyScreen');
  const txt = $('privacyText');
  if (btn) btn.classList.toggle('active', state.privacyScreen);
  if (txt) txt.textContent = state.privacyScreen ? '隐私中' : '隐私屏';
  updateModeBadge();
}

async function toggleFullscreenUI() {
  if (!window.clientToggleFullscreen) return;
  try {
    const isFS = await window.clientToggleFullscreen();
    applyWindowState(state.isMaximized, !!isFS);
  } catch (_) {}
}

// Native Go callbacks
window.__onNativeKey = (vk, scan, down, ext) => {
  if (state.voice || !state.pc || state.viewOnly) return;
  if (document.activeElement && ['INPUT', 'SELECT', 'TEXTAREA'].includes(document.activeElement.tagName)) return;
  sendCtrl({ t: 'key', vk, sc: scan, dn: down, ext });
};
window.__onToggleGameMode = () => {
  if (state.voice || !state.pc || state.viewOnly) {
    if (state.pc && state.viewOnly) showToast('当前为仅观看模式，请先切换为操控中');
    return;
  }
  sendCtrl({ t: 'release_all_keys' });
  setGameMode(!state.gameMode);
};
window.__onToggleStats = () => {
  if (state.voice || !state.pc) return;
  sendCtrl({ t: 'release_all_keys' });
  toggleStatsOverlay();
};
window.__onQuickText = () => {
  if (state.voice || !state.pc) return;
  if ($('quickTextBar').classList.contains('hidden')) openQuickText();
  else closeQuickText();
};
window.__onSwitchDisplay = (id) => {
  if (state.voice || !state.pc) return;
  sendCtrl({ t: 'release_all_keys' });
  switchToDisplay(id);
};
window.__onLocalClipboard = (txt) => {
  if (state.voice || !state.pc || state.popout || state.viewOnly) return;
  sendCtrl({ t: 'clipboard', txt });
};
window.__onClipToast = (msg) => showToast(msg);

/* ================= Stage Input Binding ================= */
function bindStageInput() {
  $('btnShowDesktop').addEventListener('click', requestRemoteDesktop);
  const vp = $('viewport');
  vp.addEventListener('scroll', invalidateMouseArea, { passive: true });
  vp.addEventListener('mouseenter', invalidateMouseArea);
  if (window.ResizeObserver) {
    const resize = new ResizeObserver(invalidateMouseArea);
    resize.observe(vp);
    resize.observe($('remoteVideo'));
  }
  vp.addEventListener('contextmenu', (e) => e.preventDefault());

  vp.addEventListener('mousemove', (e) => {
    if (!state.pc || state.viewOnly) return;
    if (state.gameMode && document.pointerLockElement) {
      if (e.movementX || e.movementY) queueRelativeMouse(e.movementX, e.movementY);
      return;
    }
    const p = getNormCoords(e.clientX, e.clientY, true, true);
    if (!p) return;
    queueAbsoluteMouse(p.x, p.y);
  });

  vp.addEventListener('mousedown', (e) => {
    if (hasOpenOverlay()) {
      e.preventDefault();
      closePopovers();
      vp.focus();
      return;
    }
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
    if (e.target === $('btnShowDesktop') && (e.code === 'Enter' || e.code === 'Space')) return;
    if (state.voice || !state.pc || state.phase !== 'connected' || e.isComposing || e.keyCode === 229) return;
    if (document.activeElement && ['INPUT', 'SELECT', 'TEXTAREA'].includes(document.activeElement.tagName)) return;

    if (e.code === 'Escape' && !state.gameMode && hasOpenOverlay()) {
      e.preventDefault();
      state.swallowEscUp = true;
      closePopovers();
      $('viewport')?.focus();
      return;
    }
    if (e.code === 'F11' && !state.gameMode) {
      e.preventDefault();
      toggleFullscreenUI();
      return;
    }
    if (state.viewOnly) return;
    const mapped = CODE_TO_VK[e.code];
    if (!mapped) return;
    e.preventDefault();
    // Ctrl may still be held locally after Ctrl+C in the draft. In that
    // case the remote never saw it go down. Only act on an actual paste.
    if (e.code === 'KeyV' && e.ctrlKey && !e.altKey && !e.metaKey && !state.remoteCtrlKeys.size) {
      state.handledPaste = true;
      if (!e.repeat) {
        for (const [vk, dn] of [[0xA2, true], [0x56, true], [0x56, false], [0xA2, false]]) {
          sendCtrl({ t: 'key', vk, dn, ext: false });
        }
      }
      return;
    }
    if (e.code === 'KeyV') state.handledPaste = false;
    sendCtrl({ t: 'key', vk: mapped[0], dn: true, ext: mapped[1] });
  });

  window.addEventListener('keyup', (e) => {
    if (e.target === $('btnShowDesktop') && (e.code === 'Enter' || e.code === 'Space')) return;
    if (e.code === 'KeyV' && state.handledPaste) {
      state.handledPaste = false;
      e.preventDefault();
      return;
    }
    if (e.code === 'Escape' && state.swallowEscUp) {
      state.swallowEscUp = false;
      e.preventDefault();
      return;
    }
    if (state.voice || !state.pc || state.viewOnly) return;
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
    clearPendingInput();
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
  $('controlCenter')?.classList.add('hidden');
  $('btnControlCenter')?.classList.remove('active');
  $('btnControlCenter')?.setAttribute('aria-expanded', 'false');
  $('settingsModal').classList.add('hidden');
  $('fileDrawer').classList.add('hidden');
  $('minimapModal').classList.add('hidden');
  scheduleCloseHud(480);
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
      $('selProfile').dataset.auto = 'true';
      const preset = streamPreset(btn.dataset.val, getCurrentDisplay(), state.hostCaps);
      $('selFps').value = String(preset.fps);
      $('selBitrate').value = String(preset.bitrateKbps);
      $('selMaxHeight').value = String(preset.maxHeight);
      document.querySelectorAll('#segProfile button').forEach(b => b.classList.toggle('active', b === btn));
    });
  });

  for (const id of ['selFps', 'selBitrate', 'selMaxHeight']) {
    $(id).addEventListener('change', () => { $('selProfile').dataset.auto = 'false'; });
  }

  // Instant Control switches in Tab 2 & Control Center
  const applyHardwareCursor = (on, notify = false) => {
    state.hardwareCursor = !!on;
    if ($('chkStageHardwareCursor')) $('chkStageHardwareCursor').checked = state.hardwareCursor;
    if ($('chkCcCursor')) $('chkCcCursor').checked = state.hardwareCursor;
    applyViewportStyle();
    sendCtrl({ t: 'set_stream', dm: !state.hardwareCursor });
    saveUIPrefs();
    persistClientConfig();
    if (notify) showToast(state.hardwareCursor ? '已开启本地零延迟光标' : '已切回视频内嵌远端光标');
  };
  const applyHotkeyHook = (on) => {
    state.hookHotkeys = !!on;
    updateHotkeyBtn();
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    persistClientConfig();
  };
  const applyAudioEnabled = (on) => {
    state.muted = !on;
    updateAudioBtn();
    sendCtrl({ t: 'set_stream', aud: !state.muted });
  };

  $('chkStageHardwareCursor').addEventListener('change', (e) => applyHardwareCursor(e.target.checked, true));
  $('chkCcCursor')?.addEventListener('change', (e) => applyHardwareCursor(e.target.checked, false));
  $('chkStageHookHotkeys').addEventListener('change', (e) => applyHotkeyHook(e.target.checked));
  $('chkCcHotkey')?.addEventListener('change', (e) => applyHotkeyHook(e.target.checked));
  $('chkStageAudio').addEventListener('change', (e) => applyAudioEnabled(e.target.checked));
  $('chkCcAudio')?.addEventListener('change', (e) => applyAudioEnabled(e.target.checked));

  // Control Center instant profile / fps / bitrate selectors
  document.querySelectorAll('#ccProfileSeg button').forEach(btn => {
    btn.addEventListener('click', () => applyProfileQuick(btn.dataset.val));
  });
  $('ccFps')?.addEventListener('change', () => {
    state.autoPreset = false;
    state.fps = Number($('ccFps').value);
    if ($('selFps')) $('selFps').value = String(state.fps);
    updateProfileBtn();
    sendCtrl({ t: 'set_stream', fps: state.fps });
    persistClientConfig();
  });
  $('ccBitrate')?.addEventListener('change', () => {
    state.autoPreset = false;
    state.bitrateKbps = Number($('ccBitrate').value);
    if ($('selBitrate')) $('selBitrate').value = String(state.bitrateKbps);
    setUserStreamTarget(state.profile, state.bitrateKbps);
    resetAbrCooldown(20000);
    updateProfileBtn();
    sendCtrl({ t: 'set_stream', br: state.bitrateKbps });
    persistClientConfig();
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

  // Stats overlay inline quick action buttons (cycle minimal -> pill -> card)
  $('btnStatsMode')?.addEventListener('click', (e) => {
    e.stopPropagation();
    const order = ['minimal', 'pill', 'card'];
    const idx = order.indexOf(uiPrefs.statsStyle);
    uiPrefs.statsStyle = order[(idx + 1) % order.length];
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

  // Fullscreen titlebar mode, global theme & accent color
  document.querySelectorAll('#segHudMode button').forEach(btn => {
    btn.addEventListener('click', () => {
      uiPrefs.hudMode = btn.dataset.val === 'top-pin' ? 'top-pin' : 'top-auto';
      applyUIPrefs();
      saveUIPrefs();
    });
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

function persistClientConfig(keepTarget = true) {
  if (!state.fromHub && !state.popout && window.clientSaveConfig) {
    // Never make a temporary network downgrade the next session's default.
    const reduced = keepTarget && state.abrActive;
    return window.clientSaveConfig(
      state.hostAddr, state.hostMAC, directPeerID(), state.fps,
      reduced ? state.userTargetBitrateKbps : state.bitrateKbps, state.maxHeight, state.codec,
      reduced ? state.userTargetProfile : state.profile, state.hookHotkeys, state.hardwareCursor,
      state.autoConnect, state.autoPreset
    );
  }
}

/* ================= Bootstrap ================= */
async function init() {
  applyUIPrefs();
  bindStageInput();
  bindVoiceInput();
  bindUnifiedTitlebar();
  initDraggableStatsWidget();
  bindCustomizationUI();
  detectLocalBrowserDecoder();

  let dragDepth = 0;
  document.addEventListener('dragenter', (e) => {
    e.preventDefault();
    if (state.voice || !state.pc || state.viewOnly) return;
    dragDepth++;
    $('dropOverlay').classList.remove('hidden');
  });
  document.addEventListener('dragover', (e) => { e.preventDefault(); });
  document.addEventListener('dragleave', (e) => {
    if (state.voice || !state.pc || state.viewOnly) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) $('dropOverlay').classList.add('hidden');
  });
  document.addEventListener('drop', (e) => {
    e.preventDefault();
    dragDepth = 0;
    $('dropOverlay').classList.add('hidden');
    if (state.voice || !state.pc) return;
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
  $('inputHost').addEventListener('input', () => {
    if (!state.directPeer || normAddr($('inputHost').value) !== state.directPeer.addr) {
      state.directPeer = null;
      $('inputPin').value = '';
      state.hostMAC = '';
      updateWakeBtn();
    }
    renderDirectTarget();
  });
  $('inputPin').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing && !$('btnConnect').disabled) connect(false);
  });
  $('inputHost').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing && !$('btnConnect').disabled) connect(false);
  });

  document.querySelectorAll('.preset-btn').forEach(btn => {
    btn.addEventListener('click', () => {
      document.querySelectorAll('.preset-btn').forEach(b => b.classList.remove('active'));
      btn.classList.add('active');
      state.profile = btn.dataset.profile || 'office';
      state.autoPreset = btn.dataset.auto === 'true';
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
  $('btnGameMode').addEventListener('click', () => {
    if (state.viewOnly) {
      showToast('当前为仅观看模式，请先关闭仅观看');
      return;
    }
    setGameMode(!state.gameMode);
  });
  $('btnViewOnly').addEventListener('click', () => {
    state.viewOnly = !state.viewOnly;
    if (state.phase === 'connected') reportSession('connected');
    if (state.viewOnly) {
      setGameMode(false);
      closeQuickText();
      sendCtrl({ t: 'release_all_keys' });
    }
    if (window.clientSetViewOnly) window.clientSetViewOnly(state.viewOnly);
    if (window.clientSetHookEnabled) window.clientSetHookEnabled(state.hookHotkeys && !state.viewOnly);
    updateViewOnlyBtn();
    updateWindowTitle();
    showToast(state.viewOnly ? '已开启仅观看模式（防误触键鼠）' : '已恢复完全操控');
  });
  $('btnPrivacyScreen').addEventListener('click', () => {
    if (state.viewOnly) {
      showToast('当前为仅观看模式，无法切换被控端隐私屏');
      return;
    }
    const next = !state.privacyScreen;
    sendCtrl({ t: 'privacy_screen', priv: next });
    showToast(next ? '正在开启被控端隐私屏...' : '正在恢复被控端屏幕显示...');
  });
  $('btnQuickText').addEventListener('click', () => {
    if ($('quickTextBar').classList.contains('hidden')) openQuickText();
    else closeQuickText();
  });
  $('btnSendQuickText').addEventListener('click', sendQuickText);
  $('quickTextInput').addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter') { e.preventDefault(); sendQuickText(); }
    if (e.key === 'Escape') { e.preventDefault(); closeQuickText(); }
  });
  $('btnScreenshot').addEventListener('click', () => {
    closePopovers();
    captureScreenshotToClipboard();
  });
  $('btnStats').addEventListener('click', toggleStatsOverlay);
  $('btnAudio').addEventListener('click', () => {
    state.muted = !state.muted;
    updateAudioBtn();
    sendCtrl({ t: 'set_stream', aud: !state.muted });
  });
  $('btnFullscreen').addEventListener('click', () => {
    closePopovers();
    toggleFullscreenUI();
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
    const editingPin = pinRow && !pinRow.classList.contains('hidden');
    if (editingPin) {
      const nextPin = $('connPinInput').value.trim();
      $('inputPin').value = nextPin;
      state.pin = nextPin;
      state.pinEditedInOverlay = true;
    }
    connect(false, !editingPin);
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

  document.querySelectorAll('.combo-item').forEach(btn => {
    btn.addEventListener('click', () => {
      closePopovers();
      if (state.viewOnly || state.controlDisabled || state.hostLocked) {
        showToast('当前无法发送组合键，请检查远端操控权限和锁屏状态');
        return;
      }
      if (btn.dataset.combo === 'desktop' && canRecoverInput()) {
        requestRemoteDesktop();
        return;
      }
      sendCtrl({ t: 'combo', txt: btn.dataset.combo });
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
    const profile = $('selProfile').value;
    const bitrateKbps = Number($('selBitrate').value);
    // Applying only a fit or cursor change must not pin a temporary ABR limit.
    if (profile !== state.profile || bitrateKbps !== state.bitrateKbps) {
      setUserStreamTarget(profile, bitrateKbps);
      resetAbrCooldown(20000);
    }
    state.autoPreset = $('selProfile').dataset.auto === 'true';
    state.profile = profile;
    state.fps = Number($('selFps').value);
    state.bitrateKbps = bitrateKbps;
    state.maxHeight = Number($('selMaxHeight').value);
    state.fitMode = $('selFitMode').value;
    state.captureMode = $('selCaptureMode').value;
    applyViewportStyle();
    updateProfileBtn();
    updateDynamicJitterBuffer(state.lastJitterMs || 0, state.lastLossPct || 0, state.rttMs || 0, true);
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
    if (boot) {
      state.managed = !!boot.managed;
      state.screenshotToken = boot.screenshot_token || '';
      state.viewerHz = boot.refresh_rate || 0;
      if (boot.version && $('verPill')) $('verPill').textContent = `v${boot.version}`;
      if (typeof boot.minimized === 'boolean') window.__onMinimized(boot.minimized);
      applyWindowState(!!boot.maximized, !!boot.fullscreen);
    }
    if (boot && boot.prefs) {
      const p = boot.prefs;
      if (['dark', 'light', 'oled', 'bebop'].includes(p.theme)) uiPrefs.theme = p.theme;
      if (p.accent) uiPrefs.accent = p.accent;
      if (['minimal', 'pill', 'card'].includes(p.stats_style)) uiPrefs.statsStyle = p.stats_style;
      if (typeof p.hud_auto_hide === 'boolean') {
        uiPrefs.hudMode = p.hud_auto_hide ? 'top-auto' : 'top-pin';
      }
      if (typeof p.show_stats === 'boolean') {
        setStatsOverlayVisible(p.show_stats, false);
      }
      applyUIPrefs();
    }
    if (boot && boot.config) {
      $('inputHost').value = boot.config.host_addr || '';
      state.hostMAC = boot.config.host_mac || '';
      if (boot.config.peer_id) {
        state.directPeer = { addr: normAddr(boot.config.host_addr), id: boot.config.peer_id };
      }
      state.fps = boot.config.fps || 60;
      state.bitrateKbps = boot.config.bitrate_kbps || 25000;
      state.maxHeight = boot.config.max_height || 0;
      state.codec = boot.config.codec || 'auto';
      state.profile = boot.config.profile || 'office';
      state.autoPreset = !!boot.config.auto_preset;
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
      for (const btn of document.querySelectorAll('.preset-btn')) {
        const hit = btn.dataset.profile === state.profile && (state.autoPreset
          ? btn.dataset.auto === 'true'
          : Number(btn.dataset.fps) === state.fps && Number(btn.dataset.br) === state.bitrateKbps &&
            Number(btn.dataset.mh) === state.maxHeight);
        btn.classList.toggle('active', hit);
      }
      updateWakeBtn();
    }
    if (boot && boot.options) {
      const o = boot.options;
      state.bridge = o.Bridge || '';
      state.standalone = !state.managed && !state.bridge;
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
        state.hostMAC = '';
        state.directPeer = null;
        state.codec = 'auto';
        state.autoPreset = true;
        // Fallback when the peer cannot provide display metadata in time.
        state.fps = 60;
        state.maxHeight = state.profile === 'remote' ? 1080 : 0;
        state.bitrateKbps = state.profile === 'remote' ? 8000 : state.profile === 'game' ? 40000 : 25000;
        $('selInitCodec').value = state.codec;
        $('inputHost').value = o.HostAddr || '';
        $('inputPin').value = o.PIN || '';
        await connect(false);
        return;
      }
      if (o.HostAddr) $('inputHost').value = o.HostAddr;
      if (o.PIN) $('inputPin').value = o.PIN;
    }
    if (!state.popout && state.autoConnect && $('inputHost').value) {
      await connect(false);
      return;
    }
  } catch (_) {}

  scanLAN();
}

init();
