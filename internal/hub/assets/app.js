// AirPane v0.3 Unified Hub · Minimalist Apple macOS Sequoia Controller
const UI_PREFS_KEY = 'airpane_ui_prefs_v1';
const $ = (id) => document.getElementById(id);

const app = {
  view: 'device', // 'device' | 'settings'
  settingsTab: 'general', // 'general' | 'security' | 'about'
  discoverGen: 0,
  discoverPromise: null,
  probeInFlight: new Map(),
  pinDeviceId: '',
  pinHideTimer: null,
  encoderBusy: false,
  pendingAction: null,
  dismissedLiveIds: new Set(),
  hostSnap: null,
  meshState: null,
  meshBusy: false,
  meshPollTimer: null,
  meshPrevRunning: false,
  meshPrevPeerCount: 0,
  meshLastAdvSig: '',
  cmOpen: false,
  cmTab: 'code', // 'code' | 'phrase'
  cmBusy: false,
  cmMsg: null, // { type, text, showRefreshPeers, showImport }
  cmShowElevNudge: false,
  rmOpen: false,
  rmTab: 'linux', // 'linux' | 'docker' | 'bt'
  rmBusy: false,
  rmSecret: '',
  rmGuide: null,
  rmGuideTimer: null,
  pendingPairHint: null, // { pin, hostname, lanAddr, virtualIp, fromPassphrase, startedAt, prevHosts, busy }
  pendingPairTimer: null,
  autoResumeState: null, // { devId, label, gen }
  autoResumeGen: 0,
  savedDevices: [],
  liveByKey: new Map(),
  mergedDevices: [],
  outgoing: [],
  selectedId: '',
  probeCache: new Map(), // deviceId -> ProbeResult & { _ts: number }
  launchingKeys: new Set(), // client-side rapid-click lock (prevents duplicate launches)
  defaultProfile: 'office',
  editBusy: false,
  currentVersion: '',
  updateActive: false,
  updatePollFails: 0,
  lastSidebarSig: '',
  lastMonitorsSig: '',
  updateInfo: null,
  updatePollTimer: null,
  toastTimer: null,
};

const PROBE_TTL_MS = 15000;

function escHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

function formatHostPort(ip, port) {
  const cleanIP = String(ip || '').trim().replace(/^\[|\]$/g, '');
  const p = Number(port) || 9477;
  if (!cleanIP) return '';
  return cleanIP.includes(':') ? `[${cleanIP}]:${p}` : `${cleanIP}:${p}`;
}

function normAddr(raw) {
  let a = String(raw || '').trim()
    .replace(/：/g, ':')
    .replace(/。/g, '.')
    .replace(/^https?:\/\//i, '')
    .replace(/[/?#].*$/, '')
    .trim();
  if (!a || /[\s@\\]/.test(a)) return '';
  if (a.startsWith('[')) {
    const closeIdx = a.indexOf(']');
    if (closeIdx <= 1) return '';
    if (closeIdx === a.length - 1) return (a + ':9477').toLowerCase();
    if (a[closeIdx + 1] !== ':') return '';
    const p = Number(a.slice(closeIdx + 2));
    if (!Number.isInteger(p) || p < 1 || p > 65535) return '';
    return a.toLowerCase();
  }
  const colonCount = (a.match(/:/g) || []).length;
  if (colonCount > 1) {
    // Raw unbracketed IPv6 address (e.g. "240e:3b4::5")
    return `[${a}]:9477`.toLowerCase();
  }
  if (colonCount === 0) {
    return (a + ':9477').toLowerCase();
  }
  const idx = a.lastIndexOf(':');
  const host = a.slice(0, idx);
  const p = Number(a.slice(idx + 1));
  if (!host || !Number.isInteger(p) || p < 1 || p > 65535) return '';
  return `${host}:${p}`.toLowerCase();
}

function classifyAddrJS(raw) {
  const norm = normAddr(raw);
  if (!norm) return { kind: 'lan', label: '局域网', remote: false };
  let host = norm;
  if (host.startsWith('[')) {
    host = host.slice(1, host.indexOf(']'));
  } else {
    host = host.slice(0, host.lastIndexOf(':'));
  }
  if (host === 'localhost' || host === '127.0.0.1' || host === '::1') {
    return { kind: 'lan', label: '本机', remote: false };
  }
  if (host.endsWith('.ts.net')) {
    return { kind: 'tailscale', label: 'Tailscale', remote: true };
  }
  if (host.includes(':')) {
    if (host.startsWith('fd7a:115c:a1e0:')) return { kind: 'tailscale', label: 'Tailscale', remote: true };
    if (/^(fe80:|fc|fd)/i.test(host)) return { kind: 'vpn', label: 'IPv6 专网', remote: true };
    return { kind: 'ipv6', label: '公网 IPv6', remote: true };
  }
  const m = host.match(/^(\d+)\.(\d+)\.(\d+)\.(\d+)$/);
  if (m) {
    const a = Number(m[1]), b = Number(m[2]);
    if (a === 100 && b >= 64 && b <= 127) return { kind: 'tailscale', label: '虚拟组网', remote: true };
    if (a === 10 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b <= 31) || (a === 169 && b === 254)) {
      return { kind: 'lan', label: '局域网', remote: false };
    }
    return { kind: 'wan', label: '公网直连', remote: true };
  }
  if (host.endsWith('.local') || !host.includes('.')) {
    return { kind: 'lan', label: '局域网', remote: false };
  }
  return { kind: 'wan', label: '域名直连', remote: true };
}

function getRouteInfo(dev, probe) {
  if (probe && probe.network_kind) {
    const k = probe.network_kind;
    return { kind: k, label: probe.network_label || classifyAddrJS(probe.active_addr || (dev && dev.addr)).label, remote: k !== 'lan' };
  }
  if (dev && dev.networkKind) {
    return { kind: dev.networkKind, label: dev.networkLabel || classifyAddrJS(dev.addr).label, remote: dev.networkKind !== 'lan' };
  }
  const eps = (dev && dev.endpoints) || [];
  const active = normAddr((probe && probe.active_addr) || (dev && dev.addr) || '');
  const matched = eps.find((ep) => normAddr(ep.addr) === active);
  if (matched && matched.kind) {
    return { kind: matched.kind, label: matched.label || classifyAddrJS(active).label, remote: matched.kind !== 'lan' };
  }
  return classifyAddrJS(active);
}

function verifiedAuth(probe, fallback) {
  return probe?.info?.peer_id ? 'cert:' + probe.info.peer_id : fallback;
}

function verifiedRelay(info) {
  if (info?.peer_id && info.relay_address && info.relay_id) {
    return { address: info.relay_address, id: info.relay_id };
  }
}

function showToast(msg) {
  const el = $('toast');
  el.textContent = msg;
  el.classList.remove('hidden');
  clearTimeout(app.toastTimer);
  app.toastTimer = setTimeout(() => el.classList.add('hidden'), 2600);
}

async function apiGet(path) {
  const r = await fetch(path);
  return r.json();
}

async function apiPost(path, body) {
  const r = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
  });
  return r.json();
}

// Appearance & Preferences (persisted in %APPDATA%\AirPane\ui_prefs.json across restarts & all windows!)
function applyPrefsObject(raw) {
  const p = raw || {};
  applyTheme(p.theme || 'dark', false);
  applyAccent(p.accent || 'blue', false);
  applyDefaultProfile(p.default_profile || p.defaultProfile || 'office', false);
}

async function loadPrefs() {
  try {
    const res = await apiGet('/api/hub/prefs');
    if (res && res.prefs) {
      applyPrefsObject(res.prefs);
      return;
    }
  } catch (_) {}
  applyPrefsObject({});
}

function savePrefs(patch) {
  const payload = {};
  if (patch.theme !== undefined) payload.theme = patch.theme;
  if (patch.accent !== undefined) payload.accent = patch.accent;
  if (patch.defaultProfile !== undefined) payload.default_profile = patch.defaultProfile;
  if (patch.default_profile !== undefined) payload.default_profile = patch.default_profile;
  apiPost('/api/hub/prefs', payload).catch(() => {});
}

function applyTheme(theme, persist = true) {
  const valid = ['dark', 'light', 'oled', 'bebop'].includes(theme) ? theme : 'dark';
  document.documentElement.dataset.theme = valid;
  if (window.hubSetDarkChrome) window.hubSetDarkChrome(valid !== 'light');
  document.querySelectorAll('#themeSeg .seg-btn').forEach((b) => b.classList.toggle('active', b.dataset.theme === valid));
  $('btnThemeDark')?.classList.toggle('active', valid === 'dark' || valid === 'oled');
  $('btnThemeLight')?.classList.toggle('active', valid === 'light');
  $('btnThemeBebop')?.classList.toggle('active', valid === 'bebop');
  $('accentBebopNote')?.classList.toggle('hidden', valid !== 'bebop');
  if (persist) savePrefs({ theme: valid });
}

function applyAccent(accent, persist = true) {
  document.documentElement.dataset.accent = accent;
  document.querySelectorAll('.accent-dot').forEach((b) => b.classList.toggle('active', b.dataset.accent === accent));
  if (persist) savePrefs({ accent });
}

function applyDefaultProfile(prof, persist = true) {
  app.defaultProfile = (prof === 'game' || prof === 'remote') ? prof : 'office';
  document.querySelectorAll('#profileSeg .seg-btn').forEach((b) => b.classList.toggle('active', b.dataset.profile === app.defaultProfile));
  if (persist) savePrefs({ defaultProfile: app.defaultProfile });
}

// Merge saved devices + live LAN/Mesh discoveries + HTTP probe cache
function rebuildMergedDevices(liveList) {
  if (liveList) {
    app.liveByKey.clear();
    liveList.forEach((h) => {
      const addr = formatHostPort(h.ip, h.port);
      if (!addr) return;
      if (h.peer_id) app.liveByKey.set('peer:' + h.peer_id, h);
      if (h.mac) app.liveByKey.set('mac:' + h.mac.toLowerCase(), h);
      if (h.hostname) app.liveByKey.set('host:' + h.hostname.toLowerCase(), h);
      app.liveByKey.set('addr:' + normAddr(addr), h);
    });
  }

  const isSameIdentity = (a, b) => {
    if (!a || !b) return false;
    if (a.peer_id && b.peer_id) return a.peer_id === b.peer_id;
    const mA = (a.mac || '').trim().toLowerCase();
    const mB = (b.mac || '').trim().toLowerCase();
    if (mA && mB) return mA === mB;
    const hA = (a.hostname || '').trim().toLowerCase();
    const hB = (b.hostname || '').trim().toLowerCase();
    if (hA && hB) return hA === hB;
    return true;
  };
  const usedLive = new Map();
  const usedKeys = new Set();
  const markAddrOwner = (rawAddr, mac, hostname) => {
    const key = normAddr(rawAddr);
    if (!key) return;
    const list = usedLive.get(key);
    const owner = { mac: mac || '', hostname: hostname || '' };
    if (list) list.push(owner);
    else usedLive.set(key, [owner]);
  };
  const markDeviceKeys = (id, mac, hostname, addr, endpoints) => {
    if (id) usedKeys.add(id.toLowerCase());
    if (mac) usedKeys.add('mac:' + mac.toLowerCase());
    if (hostname) usedKeys.add('host:' + hostname.toLowerCase());
    if (addr) markAddrOwner(addr, mac, hostname);
    if (Array.isArray(endpoints)) {
      for (const ep of endpoints) {
        if (ep && ep.addr) markAddrOwner(ep.addr, mac, hostname);
      }
    }
  };
  const out = [];

  for (const s of app.savedDevices) {
    let live = (s.peer_id && app.liveByKey.get('peer:' + s.peer_id)) || null;
    if (!live && s.mac) {
      const hit = app.liveByKey.get('mac:' + s.mac.toLowerCase());
      if (hit && isSameIdentity(s, hit)) live = hit;
    }
    if (!live && s.hostname) {
      const hit = app.liveByKey.get('host:' + s.hostname.toLowerCase());
      if (hit && isSameIdentity(s, hit)) live = hit;
    }
    if (!live && s.addr) {
      const hit = app.liveByKey.get('addr:' + normAddr(s.addr));
      if (hit && isSameIdentity(s, hit)) live = hit;
    }
    if (!live && Array.isArray(s.endpoints)) {
      for (const ep of s.endpoints) {
        const hit = app.liveByKey.get('addr:' + normAddr(ep.addr));
        if (hit && isSameIdentity(s, hit)) {
          live = hit;
          break;
        }
      }
    }
    const probe = app.probeCache.get(s.id);
    // Trust verified HTTP probe result whenever present so NAT-isolated / firewalled hosts never fake "online"
    const isOnline = probe ? !!probe.online : !!live;
    const liveAddr = live ? formatHostPort(live.ip, live.port) : '';
    const useProbeAddr = probe && probe.online && probe.active_addr;
    const useLiveAddr = liveAddr && (!probe || probe.online || probe.error_code === 'nat_isolated');
    const resolvedAddr = useProbeAddr ? probe.active_addr : (useLiveAddr ? liveAddr : s.addr);
    const eps = (probe && probe.info && Array.isArray(probe.info.endpoints) && probe.info.endpoints.length)
      ? probe.info.endpoints
      : (s.endpoints || []);
    const mergedMAC = (live && live.mac) || s.mac || '';
    const mergedHostname = (live && live.hostname) || (probe && probe.hostname) || s.hostname || '';
    markDeviceKeys(s.id, mergedMAC, mergedHostname, s.addr, s.endpoints);
    if (s.peer_id) usedKeys.add('peer:' + s.peer_id);
    markDeviceKeys('', s.mac, s.hostname, resolvedAddr, eps);
    if (live) {
      markDeviceKeys('', live.mac, live.hostname, liveAddr, null);
    }
    out.push({
      id: s.id,
      saved: true,
      online: isOnline,
      alias: s.alias || (live && live.hostname) || (probe && probe.hostname) || s.hostname || s.addr,
      hostname: mergedHostname,
      addr: resolvedAddr,
      endpoints: eps,
      networkKind: (probe && probe.network_kind) || (live && live.network_kind) || '',
      networkLabel: (probe && probe.network_label) || (live && live.network_label) || '',
      peerId: s.peer_id || '',
      pin: s.peer_id ? 'cert:' + s.peer_id : (s.pin || ''),
      mac: mergedMAC,
      favorite: !!s.favorite,
      gpu: (live && live.gpu) || s.gpu || '',
      backendLabel: (live && live.backend_label) || s.backend_label || '',
      displayCount: (live && live.display_count) || s.display_count || 1,
      version: (live && live.version) || s.version || '',
    });
  }

  const seenAddr = new Set();
  for (const h of app.liveByKey.values()) {
    const addr = formatHostPort(h.ip, h.port);
    const nAddr = normAddr(addr);
    const owners = usedLive.get(nAddr);
    if (!nAddr || seenAddr.has(nAddr) || (owners && owners.some((o) => isSameIdentity(o, h)))) continue;
    const id = h.peer_id ? ('peer:' + h.peer_id) : (h.mac ? ('mac:' + h.mac.toLowerCase()) : (h.hostname ? ('host:' + h.hostname.toLowerCase()) : ('addr:' + nAddr)));
    if (
      usedKeys.has(id.toLowerCase()) ||
      (!h.peer_id && h.mac && usedKeys.has('mac:' + h.mac.toLowerCase())) ||
      (!h.peer_id && h.hostname && usedKeys.has('host:' + h.hostname.toLowerCase()))
    ) {
      continue;
    }
    const probe = app.probeCache.get(id);
    const liveOnline = probe ? !!probe.online : true;
    if (app.dismissedLiveIds && app.dismissedLiveIds.has(id.toLowerCase())) {
      if (!liveOnline) continue;
      app.dismissedLiveIds.delete(id.toLowerCase());
    }
    seenAddr.add(nAddr);
    const probeEps = (probe && probe.info && probe.info.endpoints) || [];
    const resolvedAddr = (probe && probe.online && probe.active_addr) || addr;
    markDeviceKeys(id, h.mac, h.hostname, resolvedAddr, probeEps);
    out.push({
      id,
      saved: false,
      peerId: h.peer_id || '',
      online: liveOnline,
      alias: h.hostname || addr,
      hostname: h.hostname || '',
      addr: resolvedAddr,
      endpoints: probeEps,
      networkKind: (probe && probe.network_kind) || h.network_kind || '',
      networkLabel: (probe && probe.network_label) || h.network_label || '',
      pin: '',
      mac: h.mac || '',
      favorite: false,
      gpu: h.gpu || '',
      backendLabel: h.backend_label || '',
      displayCount: h.display_count || 1,
      version: h.version || '',
    });
  }

  out.sort((a, b) => {
    if (a.favorite !== b.favorite) return a.favorite ? -1 : 1;
    if (a.online !== b.online) return a.online ? -1 : 1;
    return a.alias.localeCompare(b.alias);
  });

  app.mergedDevices = out;
  if (!app.selectedId || !out.some((d) => d.id === app.selectedId)) {
    app.selectedId = out.length ? out[0].id : '';
  }
}

function getSelectedDevice() {
  return app.mergedDevices.find((d) => d.id === app.selectedId) || null;
}

function getOutgoingForDevice(dev) {
  if (!dev) return [];
  const targets = new Set([normAddr(dev.addr)]);
  (dev.endpoints || []).forEach((ep) => {
    const n = normAddr(ep.addr);
    if (n) targets.add(n);
  });
  return (app.outgoing || []).filter((s) =>
    dev.saved && s.device_id ? s.device_id === dev.id : targets.has(normAddr(s.addr))
  );
}

const deviceLabels = {
  locked: '已锁屏',
  controlling: '远控中', watching: '观看中', connecting: '连接中',
  reconnecting: '正在重连', failed: '连接失败', online: '在线', offline: '离线', warn: '连接受限',
};

function getDeviceState(dev) {
  if (!dev) return { key: 'offline', online: false, probe: null, outgoing: [] };
  const outgoing = getOutgoingForDevice(dev);
  const probe = app.probeCache.get(dev.id) || null;
  if (outgoing.length > 0) {
    const ready = outgoing.filter((s) => s.phase === 'connected');
    if (ready.length) {
      const key = ready.every((s) => s.view_only) ? 'watching' : 'controlling';
      return { key, online: true, probe, outgoing };
    }
    if (outgoing.some(s => s.phase === 'locked')) return { key: 'locked', online: true, probe, outgoing };
    const key = outgoing.find((s) => s.phase === 'reconnecting' || s.phase === 'connecting')?.phase || 'failed';
    return { key, online: probe ? !!probe.online : !!dev.online, probe, outgoing };
  }
  if (probe) {
    if (probe.online && probe.info?.locked) return { key: 'locked', online: true, probe, outgoing };
    if (probe.online) return { key: 'online', online: true, probe, outgoing };
    if (probe.error_code === 'nat_isolated' || probe.error_code === 'firewall_blocked' || probe.error_code === 'policy_blocked') {
      return { key: 'warn', online: false, probe, outgoing };
    }
    return { key: 'offline', online: false, probe, outgoing };
  }
  return { key: dev.online ? 'online' : 'offline', online: !!dev.online, probe: null, outgoing };
}

function closeMoreMenu() {
  $('devMoreMenu')?.classList.add('hidden');
}

function copyTextSafe(text) {
  if (!text) return;
  if (window.hubCopyText) {
    window.hubCopyText(text);
    return;
  }
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).catch(() => {});
  }
}

function switchSettingsTab(tab) {
  if (tab === 'network') {
    tab = 'general';
    const det = $('meshAdvDetails');
    if (det) det.open = true;
  }
  const valid = ['general', 'security', 'about'];
  app.settingsTab = valid.includes(tab) ? tab : 'general';
  document.querySelectorAll('.set-tab').forEach((b) => {
    b.classList.toggle('active', b.dataset.tab === app.settingsTab);
  });
  $('setTabGeneral')?.classList.toggle('hidden', app.settingsTab !== 'general');
  $('setTabSecurity')?.classList.toggle('hidden', app.settingsTab !== 'security');
  $('setTabAbout')?.classList.toggle('hidden', app.settingsTab !== 'about');
  renderHostViews();
  renderMeshView();
}

function switchView(v, tab) {
  closeMoreMenu();
  if (v === 'quick' || v === 'mesh') {
    openConnectModal(v === 'mesh' ? 'code' : 'code');
    return;
  }
  if (v === 'thispc') {
    v = 'settings';
    tab = tab || 'security';
  }
  app.view = v;
  $('viewDevice')?.classList.toggle('hidden', v !== 'device');
  $('viewSettings')?.classList.toggle('hidden', v !== 'settings');

  $('navSettings')?.classList.toggle('active', v === 'settings');
  renderSidebarDevices();
  if (v === 'device') renderDeviceStage();
  if (v === 'settings') switchSettingsTab(tab || app.settingsTab);
}

function renderSidebarDevices(force = false) {
  const list = $('deviceList');
  const term = $('deviceSearch').value.trim().toLowerCase();
  const devices = app.mergedDevices.filter((d) => !term ||
    [d.alias, d.hostname, d.addr, ...(d.endpoints || []).map(ep => ep.addr)]
      .some(value => String(value || '').toLowerCase().includes(term)));
  $('sbDevCount').textContent = String(app.mergedDevices.length);
  const sig = JSON.stringify(devices.map((d) => {
    const st = getDeviceState(d);
    return [
      d.id, d.alias, st.key, d.favorite, d.displayCount,
      st.outgoing.length,
    ];
  }));
  if (!force && sig === app.lastSidebarSig) {
    // Keep the first click's target alive until the browser sends dblclick.
    list.querySelectorAll('.dev-item').forEach((button) => {
      button.classList.toggle('active', app.view === 'device' && button.dataset.id === app.selectedId);
    });
    return;
  }
  app.lastSidebarSig = sig;

  if (!devices.length) {
    list.innerHTML = `<div class="sb-empty">${term ? '没有匹配的电脑' : '暂无设备'}</div>`;
    return;
  }

  list.innerHTML = devices.map((d) => {
    const active = app.view === 'device' && d.id === app.selectedId;
    const st = getDeviceState(d);
    const probe = st.probe;
    const dotCls = st.key === 'offline' ? '' : st.key;
    const isOff = st.key === 'offline' || st.key === 'warn';
    const rttTip = probe && probe.online && typeof probe.rtt_ms === 'number' ? ` · ${probe.rtt_ms}ms` : '';
    const tip = `${d.alias}（${deviceLabels[st.key]}${rttTip}） · 双击进入桌面`;
    const star = d.favorite ? '★ ' : '';
    const badge = st.online
      ? `<span class="dev-disp-badge" title="${d.displayCount || 1} 个屏幕">${d.displayCount || 1}</span>`
      : '';
    return `<button class="dev-item dev-item-clean ${active ? 'active' : ''} ${isOff ? 'is-offline' : ''}" data-id="${escHtml(d.id)}" title="${escHtml(tip)}">
      <span class="dev-lead-dot ${dotCls}"></span>
      <span class="dev-avatar">
        <svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <rect x="2.5" y="4" width="19" height="13" rx="2.5"/><path d="M8.5 20.5h7M12 17v3.5"/>
        </svg>
      </span>
      <span class="dev-item-txt">
        <div class="dev-item-name">${star}${escHtml(d.alias)}</div>
      </span>
      ${badge}
    </button>`;
  }).join('');

  list.querySelectorAll('.dev-item').forEach((btn) => {
    btn.addEventListener('click', () => {
      if (app.selectedId !== btn.dataset.id) {
        if (app.autoResumeState && app.autoResumeState.devId !== btn.dataset.id) {
          app.autoResumeGen++;
          app.autoResumeState = null;
        }
        const img = $('heroThumbImg');
        if (img) {
          img.classList.add('hidden');
          img.removeAttribute('src');
        }
        $('heroCard')?.classList.remove('has-thumb');
      }
      app.selectedId = btn.dataset.id;
      app.lastMonitorsSig = '';
      switchView('device');
      probeSelectedDevice(false);
    });
    btn.addEventListener('dblclick', (e) => {
      e.preventDefault();
      app.selectedId = btn.dataset.id;
      app.lastMonitorsSig = '';
      switchView('device');
      triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, fromHero: true });
    });
  });
}

function canAutoResumeMesh(dev, probe) {
  const st = app.meshState;
  if (!dev || !st || st.running) return false;
  const cfg = st.config || {};
  if (!cfg.network_name || !cfg.network_secret) return false;
  if (dev.networkKind === 'easytier' || normAddr(dev.addr).startsWith('10.126.126.')) return true;
  if (dev.endpoints?.some(ep => ep.kind === 'easytier' || normAddr(ep.addr).startsWith('10.126.126.'))) return true;
  return !!(probe && probe.error_code === 'nat_isolated' && cfg.enabled);
}

function renderMeshReconnectBanner() {
  const bar = $('meshReconnectBar');
  if (!bar) return;
  const st = app.meshState;
  const dev = getSelectedDevice();
  // When an offline paired device is selected, the big Hero CTA already offers 1-click "连回并进入桌面".
  // Show the slim top strip when no device is shown (empty state) or when user is on an online LAN device.
  const devSt = dev ? getDeviceState(dev) : null;
  const heroAlreadyResumes = !!(dev && devSt && !devSt.online && devSt.outgoing.length === 0 && canAutoResumeMesh(dev, devSt.probe));
  const show = !!(st && !st.running && st.stage === 'needs_auth' && !heroAlreadyResumes);
  bar.classList.toggle('hidden', !show);
  const btn = $('btnMeshQuickResume');
  if (btn) btn.disabled = !!app.meshBusy;
}

function openDetailModal(dev) {
  if (!dev) return;
  const st = getDeviceState(dev);
  const probe = st.probe;
  const info = probe && probe.info;
  const route = getRouteInfo(dev, probe);
  const backend = (info && info.caps && info.caps.backend_label) || dev.backendLabel || '--';
  let resTxt = '--';
  if (info && info.displays && info.displays.length > 0) {
    const primary = info.displays.find((x) => x.primary) || info.displays[0];
    if (primary && primary.width > 0) {
      resTxt = `${primary.width}×${primary.height}${info.displays.length > 1 ? `（共 ${info.displays.length} 屏）` : ''}`;
    }
  }
  const epAddrs = (dev.endpoints || []).map((e) => e.addr).filter(Boolean);
  const rows = [
    ['状态', deviceLabels[st.key], false],
    ['连接方式', st.online ? route.label : '--', false],
    ['当前地址', dev.addr || '--', true],
    ['延迟', (probe && st.online && typeof probe.rtt_ms === 'number') ? `${probe.rtt_ms} ms` : '--', true],
    ['硬件编码', backend, false],
    ['屏幕分辨率', resTxt, true],
    ['网卡 MAC', dev.mac || '--', true],
    ['版本', (info && info.version) || dev.version || '--', true],
  ];
  if (epAddrs.length > 1) {
    rows.push(['可用路径', epAddrs.join('  /  '), true]);
  }
  $('detailModalTitle').textContent = `${dev.alias} · 设备详情`;
  $('detailModalBody').innerHTML = rows.map(([k, v, isMono]) =>
    `<div class="detail-kv-row"><span class="detail-k">${escHtml(k)}</span><span class="detail-v ${isMono ? 'mono' : ''}">${escHtml(v)}</span></div>`
  ).join('');
  $('detailModal').classList.remove('hidden');
}

function renderDeviceStage() {
  renderMeshReconnectBanner();
  const dev = getSelectedDevice();
  if (app.pinDeviceId !== (dev?.id || '')) {
    app.pinDeviceId = dev?.id || '';
    app.pendingAction = null;
    $('inlinePinInput').value = '';
  }
  if (!dev) {
    $('deviceEmptyState').classList.remove('hidden');
    $('deviceDetailWrap').classList.add('hidden');
    return;
  }
  $('deviceEmptyState').classList.add('hidden');
  $('deviceDetailWrap').classList.remove('hidden');

  const st = getDeviceState(dev);
  const { key: stateKey, online: isOnline, probe, outgoing } = st;
  const info = probe && probe.info;
  const meshRunning = !!(app.meshState && app.meshState.running);
  const isNAT = !!(probe && probe.error_code === 'nat_isolated');
  const isFirewall = !!(probe && probe.error_code === 'firewall_blocked');
  const isPolicyBlocked = !!(probe && probe.error_code === 'policy_blocked');

  // Minimal Header: ● 在线  DESKTOP  ⋮
  $('devTitle').textContent = dev.alias;
  $('deviceRoute').textContent = isOnline
    ? [getRouteInfo(dev, probe).label, probe?.auth_ok && probe.info?.peer_id ? '已加密' : ''].filter(Boolean).join(' · ')
    : '';
  const pill = $('devStatusPill');
  if (pill) {
    const pillCls = (stateKey === 'warn' && meshRunning && isNAT) ? 'offline' : stateKey;
    pill.className = 'status-pill ' + pillCls;
  }
  if ($('devStatusText')) {
    $('devStatusText').textContent = deviceLabels[stateKey];
  }

  // Overflow menu states
  $('menuFav').textContent = dev.favorite ? '取消置顶收藏' : '置顶收藏';
  $('menuWOL').disabled = !dev.mac;
  $('menuWindowsLogin').disabled = !dev.saved || dev.addr.endsWith('.airpane.invalid:9477');
  $('menuDel').classList.toggle('hidden', !dev.saved && isOnline);

  // Active Controlling Strip (UU-style calm strip above preview card)
  const ctrlStrip = $('controllingStrip');
  if (ctrlStrip) {
    ctrlStrip.classList.toggle('hidden', outgoing.length === 0);
    if (outgoing.length > 0 && $('controllingStripText')) {
      $('sessionPhase').textContent = deviceLabels[stateKey];
      $('controllingStripText').textContent = outgoing.length > 1
        ? `已打开 ${outgoing.length} 个窗口`
        : (stateKey === 'failed' ? '打开窗口查看原因或重试' : `显示器 ${outgoing[0].display_id || 1}`);
    }
  }

  // Clean Display Frame (zero floating IP/tech chips!)
  const heroCard = $('heroCard');
  if (heroCard) {
    heroCard.classList.toggle('is-controlling', stateKey === 'controlling' || stateKey === 'watching');
    heroCard.classList.toggle('is-online', stateKey === 'online');
    heroCard.classList.toggle('is-warn', stateKey === 'warn' && !(meshRunning && isNAT));
    heroCard.classList.toggle('is-offline', stateKey === 'offline' || (stateKey === 'warn' && meshRunning && isNAT));
  }

  const img = $('heroThumbImg');
  const stateHint = $('heroStateHint');
  const ctaArrow = $('heroCtaArrow');
  const resumingThis = !!(app.autoResumeState && app.autoResumeState.devId === dev.id);
  const canResume = !isOnline && outgoing.length === 0 && canAutoResumeMesh(dev, probe);
  $('btnHeroEnter').disabled = resumingThis;

  if (resumingThis) {
    img.classList.add('hidden');
    heroCard?.classList.remove('has-thumb');
    if (stateHint) {
      stateHint.textContent = '正在自动恢复跨网连接，上线后将直接进入桌面';
      stateHint.classList.remove('hidden');
    }
    if (ctaArrow) ctaArrow.classList.add('hidden');
    $('heroCtaLabel').textContent = app.autoResumeState.label || '正在连回...';
  } else if (outgoing.length > 0) {
    $('heroCtaLabel').textContent = '显示远控窗口';
    if (stateHint) {
      stateHint.textContent = deviceLabels[stateKey];
      stateHint.classList.remove('hidden');
    }
    if (ctaArrow) ctaArrow.classList.add('hidden');
  } else if (canResume) {
    img.classList.add('hidden');
    heroCard?.classList.remove('has-thumb');
    if (stateHint) {
      stateHint.textContent = '跨网通道尚未启动，点一下自动连回并进入';
      stateHint.classList.remove('hidden');
    }
    if (ctaArrow) ctaArrow.classList.remove('hidden');
    $('heroCtaLabel').textContent = '连回并进入桌面';
  } else if (stateKey === 'warn') {
    img.classList.add('hidden');
    heroCard?.classList.remove('has-thumb');
    if (stateHint) stateHint.classList.add('hidden');
    if (ctaArrow) ctaArrow.classList.remove('hidden');
    $('heroCtaLabel').textContent = '重新检测';
  } else if (!isOnline) {
    img.classList.add('hidden');
    heroCard?.classList.remove('has-thumb');
    if (stateHint) stateHint.classList.add('hidden');
    if (ctaArrow) ctaArrow.classList.remove('hidden');
    $('heroCtaLabel').textContent = '重新连接';
  } else {
    if (stateHint) stateHint.classList.add('hidden');
    if (ctaArrow) ctaArrow.classList.remove('hidden');
    $('heroCtaLabel').textContent = '进入桌面';
    if (probe && probe.auth_ok && info && !info.allow_preview) {
      img.classList.add('hidden');
      heroCard?.classList.remove('has-thumb');
    }
  }

  // Contextual Strip A: Inline PIN Bar (only when online & PIN needed)
  const needPin = isOnline && !!probe?.need_pin && (!dev.pin || !!probe.error_code || !!app.pendingAction);
  if (needPin || !isOnline || !(probe && probe.auth_ok)) {
    img.classList.add('hidden');
    img.removeAttribute('src');
    heroCard?.classList.remove('has-thumb');
  }
  const pinBar = $('inlinePinBar');
  pinBar.classList.toggle('hidden', !needPin);
  if (needPin) {
    const action = app.pendingAction;
    let label = '验证并连接';
    if (action?.type === 'files') label = '验证并传输文件';
    else if (action?.viewOnly) label = '验证并观看';
    else if (action?.privacyScreen) label = '验证并开启隐私屏';
    else if (action?.displayId > 1) label = `验证并进入屏幕 ${action.displayId}`;
    $('btnInlinePinVerify').textContent = label;
    $('inlinePinTitle').textContent = dev.peerId && dev.saved ? '请重新配对' : '输入连接 PIN 码';
    $('inlinePinDesc').textContent = (probe && probe.need_pin && dev.pin)
      ? '请核对对方「设置 → 安全」中的 6 位 PIN 码'
      : '首次验证后自动记住，下次一键进入';
  }

  // Contextual Strip B: Plain-language offline / pairing bar
  const diagBar = $('inlineDiagBar');
  const missingEncoder = isOnline && probe?.auth_ok && info?.ffmpeg_found === false;
  const needsUpgrade = probe?.error_code === 'upgrade';
  const showDiag = needsUpgrade || stateKey === 'locked' || missingEncoder || (!isOnline && probe && !probe.online && probe.error_hint);
  diagBar.classList.toggle('hidden', !showDiag);
  if (showDiag) {
    let title = '设备当前未在线';
    let desc = '请确认对方电脑已开机并运行 AirPane';
    let showBindBtn = false;
    if (needsUpgrade) {
      title = '对方需要更新 AirPane';
      desc = probe.error_hint;
    } else if (stateKey === 'locked') {
      title = '对方电脑已锁屏';
      desc = '解锁后会自动恢复画面。已开启 Windows 远程桌面时，可通过右上角菜单登录。';
    } else if (missingEncoder) {
      title = '这台电脑暂时只能传输文件';
      desc = '请在对方电脑把 ffmpeg.exe 放在 AirPane.exe 旁边，点击「设置 → 关于 → 重新检测」后重试。';
    } else if (canResume) {
      title = '跨网通道待恢复';
      desc = '直接点上方「连回并进入桌面」，会自动拉起连接并打开远控窗口';
      showBindBtn = false;
    } else if (isNAT && !meshRunning) {
      title = '不在同一局域网';
      desc = '点「跨网连接」，粘贴连接码或输入同一暗号即可自动互通';
      showBindBtn = true;
    } else if (isNAT && meshRunning) {
      title = '设备当前未在线';
      desc = '请确认对方电脑已开机并绑定了相同的连接码或暗号';
      showBindBtn = false;
    } else if (isPolicyBlocked) {
      title = '对方限制了当前接入方式';
      desc = '请在对方「设置 → 安全」检查接入权限，或点「跨网连接」绑定';
      showBindBtn = !meshRunning;
    } else if (isFirewall) {
      title = '连接被对方防火墙拦截';
      desc = '请在对方「设置 → 常规 → 高级网络选项」点防火墙「一键配置」后重试';
    } else if (probe.error_code === 'host_mismatch') {
      title = '对方地址已变化';
      desc = '正在等待自动刷新，也可稍后点击重试或编辑地址';
    } else if (!meshRunning && (probe.error_code === 'timeout' || probe.error_code === 'unreachable')) {
      title = '暂未连接到该设备';
      desc = '若不在同一局域网，点「跨网连接」绑定后即可自动互通';
      showBindBtn = true;
    }
    if ($('inlineDiagTitle')) $('inlineDiagTitle').textContent = title;
    $('inlineDiagText').textContent = desc;
    if ($('btnDiagMesh')) {
      $('btnDiagMesh').classList.toggle('hidden', !showBindBtn);
      $('btnDiagMesh').textContent = '跨网连接';
    }
  }

  // Contextual Strip C: Compact Multi-Monitor Pills (ONLY when > 1 display, non-destructive diff!)
  const displays = (info && info.displays) || [];
  const strip = $('monitorsStrip');
  if (displays.length > 1) {
    strip.classList.remove('hidden');
    const monSig = dev.id + ':' + displays.map((d) => `${d.id}_${d.width}x${d.height}_${d.refresh_rate}`).join('|');
    if (monSig !== app.lastMonitorsSig) {
      app.lastMonitorsSig = monSig;
      const row = $('monitorsRow');
      row.innerHTML = displays.map((d) => `
        <div class="mon-pill">
          <button class="mon-main-btn" data-disp="${d.id}">
            <span>${d.primary ? '主屏' : '副屏'} #${d.id}</span>
            <span class="mon-sub">${d.width}×${d.height}</span>
          </button>
          <button class="mon-pop-btn" data-pop="${d.id}" title="独立窗口打开屏 #${d.id}">
            <svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>
            </svg>
          </button>
        </div>
      `).join('');
      row.querySelectorAll('.mon-main-btn').forEach((b) => {
        b.addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: parseInt(b.dataset.disp, 10), profile: app.defaultProfile }));
      });
      row.querySelectorAll('.mon-pop-btn').forEach((b) => {
        b.addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: parseInt(b.dataset.pop, 10), profile: app.defaultProfile, popout: true, muted: true }));
      });
    }
  } else {
    strip.classList.add('hidden');
  }
}

function loadHeroThumbnail(dev, force = false) {
  if (!dev) return;
  const img = $('heroThumbImg');
  const auth = verifiedAuth(app.probeCache.get(dev.id), dev.pin || '');
  const url = `/api/hub/thumbnail?addr=${encodeURIComponent(dev.addr)}&pin=${encodeURIComponent(auth)}&display=1&force=${force ? '1' : '0'}&t=${Date.now()}`;
  const loader = new Image();
  loader.onload = () => {
    const cur = getSelectedDevice();
    if (!cur || cur.id !== dev.id) return;
    img.src = url;
    img.classList.remove('hidden');
    $('heroCard')?.classList.add('has-thumb');
  };
  loader.onerror = () => {
    if (app.selectedId !== dev.id) return;
    img.classList.add('hidden');
    img.removeAttribute('src');
    $('heroCard')?.classList.remove('has-thumb');
  };
  loader.src = url;
}

async function probeSelectedDevice(forceThumb = false) {
  const dev = getSelectedDevice();
  if (!dev) return null;
  if (app.probeInFlight.has(dev.id)) return app.probeInFlight.get(dev.id);
  const task = probeDevice(dev, forceThumb);
  app.probeInFlight.set(dev.id, task);
  try {
    return await task;
  } finally {
    app.probeInFlight.delete(dev.id);
  }
}

async function probeDevice(dev, forceThumb) {
  const gen = app.discoverGen;
  try {
    const res = await apiPost('/api/hub/probe', {
      device_id: dev.saved ? dev.id : '',
      addr: dev.addr,
      pin: dev.pin,
    });
    if (gen !== app.discoverGen) return null;
    res._ts = Date.now();
    app.probeCache.set(dev.id, res);
    if (res.online && res.active_addr && normAddr(res.active_addr) !== normAddr(dev.addr)) {
      dev.addr = res.active_addr;
      rebuildMergedDevices(null);
    }
    if (app.selectedId !== dev.id) return res;
    const targetDev = getSelectedDevice() || dev;
    if (res.auth_ok && res.info && res.info.allow_preview) {
      loadHeroThumbnail(targetDev, forceThumb);
    } else {
      const img = $('heroThumbImg');
      if (img && getSelectedDevice() && getSelectedDevice().id === dev.id) {
        img.classList.add('hidden');
        img.removeAttribute('src');
        $('heroCard')?.classList.remove('has-thumb');
      }
    }
    if (app.view === 'device' && getSelectedDevice() && getSelectedDevice().id === dev.id) {
      renderSidebarDevices();
      renderDeviceStage();
    }
    return res;
  } catch (_) {
    return null;
  }
}

// Unified Action Launcher with client-side click lock + pre-flight validation + daemon window deduplication
async function triggerDeviceAction(action) {
  const dev = getSelectedDevice();
  if (!dev) return;
  const lockKey = `${action.type}:${dev.id}:${action.popout ? action.displayId : 'main'}`;
  if (app.launchingKeys.has(lockKey)) return;
  app.launchingKeys.add(lockKey);
  try {
    await runDeviceAction(dev, action);
  } catch (_) {
    showToast('连接请求失败，请刷新设备后重试');
  } finally {
    app.launchingKeys.delete(lockKey);
  }
}

async function runDeviceAction(dev, action) {
  // If already controlling this device -> focus existing window (falling through if process just exited!)
  if (action.type === 'session' && !action.popout) {
    const outs = getOutgoingForDevice(dev);
    const existing = outs.find((s) => !s.popout) || (action.fromHero ? outs[0] : null);
    if (existing) {
      const fr = await apiPost('/api/hub/session/focus', { id: existing.id });
      if (fr && fr.ok) {
        showToast('已切回当前控制窗口');
        return;
      }
      // Stale outgoing entry (window already closed) -> refresh & continue launching!
      await refreshState(false);
    }
  }

  if (app.selectedId !== dev.id) return;
  let probe = app.probeCache.get(dev.id);
  const probeStale = !probe || !probe._ts || (Date.now() - probe._ts) > PROBE_TTL_MS;
  if (!probe?.online || probeStale || (dev.pin && !probe.auth_ok && !probe.error_code)) {
    if (!probe?.online) showToast(`正在查找 ${dev.alias}...`);
    probe = await probeSelectedDevice(false);
    if (app.selectedId !== dev.id) return;
    if (!probe?.online && !action.resumed && canAutoResumeMesh(dev, probe)) {
      await resumeMeshAndLaunch(dev, action);
      return;
    }
    if (!probe?.online) {
      showToast(probe?.error_hint || '暂时连不上这台电脑，请确认对方已打开 AirPane');
      return;
    }
  }

  if (probe.need_pin) {
    app.pendingAction = action;
    renderDeviceStage();
    const inp = $('inlinePinInput');
    if (inp) {
      inp.focus();
      showToast(probe.error_hint || '请在下方输入 6 位连接 PIN 码');
    }
    return;
  }
  if (!probe.auth_ok) {
    showToast(probe.error_hint || '暂时无法验证对方电脑，请重试');
    return;
  }
  app.pendingAction = null;

  if (action.type === 'files') {
    const targetAddr = (probe && probe.online && probe.active_addr) || dev.addr;
    const r = await apiPost('/api/hub/launch-files', {
      addr: targetAddr, pin: verifiedAuth(probe, dev.pin), alias: dev.alias, dir: action.dir || 'desktop',
    });
    if (!r.ok) showToast('打开文件传输失败：' + (r.error || ''));
    else showToast(r.reused ? '已切回文件传输窗口' : `已打开 ${dev.alias} 文件传输`);
    return;
  }

  if (action.type === 'session') {
    if (probe.info?.ffmpeg_found === false) {
      renderDeviceStage();
      showToast('对方电脑缺少 ffmpeg.exe，暂时无法显示桌面');
      return;
    }
    const targetAddr = (probe && probe.online && probe.active_addr) || dev.addr;
    const rt = getRouteInfo(dev, probe);
    let launchProf = action.profile || app.defaultProfile;
    if (rt.remote && launchProf === 'office' && !action.explicitProfile) {
      launchProf = 'remote';
    }
    const r = await apiPost('/api/hub/launch-session', {
      device_id: dev.saved ? dev.id : '',
      addr: targetAddr,
      pin: verifiedAuth(probe, dev.pin),
      alias: dev.alias,
      hostname: dev.hostname,
      mac: dev.mac,
      display_id: action.displayId || 1,
      profile: launchProf,
      view_only: !!action.viewOnly,
      privacy_screen: !!action.privacyScreen,
      popout: !!action.popout,
      muted: !!action.muted,
      save_device: true,
    });
    if (!r.ok) {
      showToast('启动远控窗口失败：' + (r.error || ''));
    } else {
      app.outgoing = r.outgoing || app.outgoing;
      renderSidebarDevices();
      renderDeviceStage();
      if (r.reused) showToast('已切回当前控制窗口');
    }
  }
}

async function verifyInlinePinAndConnect() {
  const dev = getSelectedDevice();
  if (!dev) return;
  const pin = $('inlinePinInput').value.trim();
  if (!pin) {
    showToast('请输入连接 PIN 码');
    $('inlinePinInput').focus();
    return;
  }
  const btn = $('btnInlinePinVerify');
  if (btn.disabled) return;
  const action = app.pendingAction || { type: 'session', displayId: 1, profile: app.defaultProfile };
  btn.disabled = true;
  btn.textContent = '验证中...';
  try {
    const probe = await apiPost('/api/hub/probe', {
      device_id: dev.saved ? dev.id : '',
      addr: dev.addr,
      pin,
    });
    if (app.selectedId !== dev.id) return;
    if (!probe.online) {
      showToast(probe.error_hint || '设备无法连接');
      return;
    }
    if (probe.need_pin || !probe.auth_ok) {
      showToast(probe.error_hint || 'PIN 码不正确，请重新核对');
      $('inlinePinInput').select();
      return;
    }
    const verifiedAddr = probe.active_addr || dev.addr;
    const preserveAlias = dev.saved && dev.alias && normAddr(dev.alias) !== normAddr(dev.addr) && normAddr(dev.alias) !== normAddr(verifiedAddr);
    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias: preserveAlias ? dev.alias : ((probe.info && probe.info.hostname) || dev.alias),
      hostname: (probe.info && probe.info.hostname) || dev.hostname,
      addr: verifiedAddr,
      endpoints: probe.info?.endpoints,
      relay: verifiedRelay(probe.info),
      pin: verifiedAuth(probe, pin),
      mac: (probe.info && probe.info.mac) || dev.mac,
      favorite: dev.favorite,
      gpu: (probe.info && probe.info.displays && probe.info.displays[0] && probe.info.displays[0].adapter_name) || dev.gpu,
      backend_label: (probe.info && probe.info.caps && probe.info.caps.backend_label) || dev.backendLabel,
      display_count: (probe.info && probe.info.displays && probe.info.displays.length) || dev.displayCount,
    });
    if (res.devices) app.savedDevices = res.devices;
    if (app.selectedId !== dev.id) return;
    app.discoverGen++;
    app.pendingAction = null;
    const newId = (res.device && res.device.id) || dev.id;
    app.selectedId = newId;
    probe._ts = Date.now();
    app.probeCache.set(newId, probe);
    $('inlinePinInput').value = '';
    rebuildMergedDevices(null);
    renderSidebarDevices(true);
    renderDeviceStage();
    const updated = getSelectedDevice();
    if (updated && probe.info && probe.info.allow_preview) loadHeroThumbnail(updated, true);
    await triggerDeviceAction(action);
  } catch (_) {
    showToast('验证请求失败，请重新连接');
  } finally {
    btn.disabled = false;
    renderDeviceStage();
  }
}

// Edit Modal
function openEditModal(dev) {
  $('editAlias').value = dev.alias || dev.hostname || '';
  $('editPin').value = dev.peerId ? '' : (dev.pin || '');
  $('editPin').placeholder = dev.peerId ? '已配对，无需 PIN' : '输入连接 PIN';
  $('editAddr').value = dev.addr || '';
  $('editErr').classList.add('hidden');

  const altWrap = $('editAltAddrsWrap');
  const altBox = $('editAltAddrs');
  const eps = Array.isArray(dev.endpoints) ? dev.endpoints : [];
  if (altWrap && altBox) {
    if (eps.length > 1) {
      altWrap.classList.remove('hidden');
      const curNorm = normAddr(dev.addr);
      altBox.innerHTML = eps.map((ep) => {
        const active = normAddr(ep.addr) === curNorm;
        return `<button type="button" class="route-pill ${active ? 'active' : ''}" data-ep-addr="${escHtml(ep.addr)}" title="${escHtml(ep.addr)}">
          <span>${escHtml(ep.label || ep.kind || '地址')}</span>
          <span class="rp-addr">${escHtml(ep.addr)}</span>
        </button>`;
      }).join('');
      altBox.querySelectorAll('.route-pill').forEach((btn) => {
        btn.addEventListener('click', () => {
          $('editAddr').value = btn.dataset.epAddr;
          altBox.querySelectorAll('.route-pill').forEach((x) => x.classList.toggle('active', x === btn));
        });
      });
    } else {
      altWrap.classList.add('hidden');
      altBox.innerHTML = '';
    }
  }

  $('editModal').classList.remove('hidden');
  setTimeout(() => $('editAlias').focus(), 40);
}

async function saveEditModal() {
  if (app.editBusy) return;
  const dev = getSelectedDevice();
  if (!dev) return;
  const alias = $('editAlias').value.trim() || dev.hostname || dev.addr;
  const pin = $('editPin').value.trim();
  const addr = normAddr($('editAddr').value.trim() || dev.addr);
  const errEl = $('editErr');
  errEl.classList.add('hidden');

  if (!addr) {
    errEl.textContent = '请输入有效的连接地址（IPv4、虚拟组网 IP、IPv6 或域名）';
    errEl.classList.remove('hidden');
    return;
  }

  app.editBusy = true;
  const saveBtn = $('btnEditSave');
  saveBtn.disabled = true;
  try {
    let probe = null;
    if (pin) {
      probe = await apiPost('/api/hub/probe', { addr, pin, exact: true });
      if (probe.online && probe.need_pin) {
        errEl.textContent = probe.error_hint || 'PIN 码验证失败，请核对被控端 6 位连接 PIN';
        errEl.classList.remove('hidden');
        return;
      }
    }

    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias,
      hostname: (probe && probe.hostname) || dev.hostname,
      addr,
      pin,
      mac: (probe && probe.info && probe.info.mac) || dev.mac,
      favorite: dev.favorite,
      gpu: (probe && probe.info && probe.info.displays && probe.info.displays[0] && probe.info.displays[0].adapter_name) || dev.gpu,
      backend_label: (probe && probe.info && probe.info.caps && probe.info.caps.backend_label) || dev.backendLabel,
      display_count: (probe && probe.info && probe.info.displays && probe.info.displays.length) || dev.displayCount,
    });
    if (res.devices) app.savedDevices = res.devices;
    const newId = (res.device && res.device.id) || dev.id;
    app.selectedId = newId;
    // Always invalidate old cached probe when address or PIN changes
    app.probeCache.delete(dev.id);
    if (probe) {
      probe._ts = Date.now();
      app.probeCache.set(newId, probe);
    }

    $('editModal').classList.add('hidden');
    rebuildMergedDevices(null);
    renderSidebarDevices(true);
    renderDeviceStage();
    probeSelectedDevice(true);
    showToast('设备信息已更新');
  } finally {
    app.editBusy = false;
    saveBtn.disabled = false;
  }
}

function sleepMs(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

function findMatchingMergedDevice(ref) {
  if (!ref) return null;
  const hostLow = String(ref.hostname || '').trim().toLowerCase();
  const macLow = String(ref.mac || '').trim().toLowerCase();
  const idLow = String(ref.id || '').trim().toLowerCase();
  const refAddrs = new Set();
  [ref.addr, ref.lanAddr, ref.virtualIp].forEach((a) => {
    const n = normAddr(a);
    if (n) refAddrs.add(n);
  });
  return app.mergedDevices.find((d) => {
    if (idLow.startsWith('peer:') && d.peerId) return idLow === 'peer:' + d.peerId;
    if (idLow && String(d.id || '').toLowerCase() === idLow) return true;
    if (macLow && d.mac) return d.mac.toLowerCase() === macLow;
    if (hostLow && d.hostname) return d.hostname.toLowerCase() === hostLow;
    if (refAddrs.size > 0) {
      const dAddrs = [d.addr, ...((d.endpoints || []).map((ep) => ep && ep.addr))].map(normAddr).filter(Boolean);
      if (dAddrs.some((a) => refAddrs.has(a))) return true;
    }
    return false;
  }) || null;
}

// 1-click resume: clicking an offline cross-network device automatically brings up EasyTier,
// waits for the peer to come online, and opens the remote session without entering Settings.
async function resumeMeshAndLaunch(dev, action) {
  if (app.autoResumeState && app.autoResumeState.devId === dev.id) return;
  const gen = ++app.autoResumeGen;
  const setLabel = (label) => {
    if (app.autoResumeGen !== gen) return;
    app.autoResumeState = { devId: dev.id, label, gen };
    if (app.view === 'device') renderDeviceStage();
  };
  const clearResume = () => {
    if (app.autoResumeGen === gen) {
      app.autoResumeState = null;
      if (app.view === 'device') renderDeviceStage();
    }
  };

  setLabel('正在连回...');
  try {
    const st0 = app.meshState;
    if (st0 && st0.installed && !st0.elevated_daemon) {
      showToast('请在弹出的系统权限窗口点「是」...');
    }
    const res = await apiPost('/api/hub/mesh/start', {});
    if (res.status) updateMeshState(res.status);
    if (!res.ok) {
      showToast(res.error || '未能启动跨网连接');
      return;
    }
    if (res.downloading) {
      beginMeshStatusPoll();
      setLabel('准备组件中...');
      showToast('正在准备跨网组件，完成后将自动连入...');
    } else {
      setLabel('等待对方上线...');
    }

    const deadline = Date.now() + (res.downloading ? 90000 : 28000);
    while (Date.now() < deadline && app.autoResumeGen === gen) {
      await sleepMs(1600);
      if (app.autoResumeGen !== gen) return;
      await refreshMeshStatus(true);
      const st = app.meshState;
      if (st && ['checking', 'downloading', 'verifying', 'extracting'].includes(st.stage)) {
        setLabel(`准备组件 ${st.percent || 0}%`);
        continue;
      }
      if (st && st.stage === 'error') {
        showToast((st.message || '跨网启动失败') + (st.error ? '：' + st.error : ''));
        return;
      }
      if (!st || !st.running) {
        if (st && st.stage === 'needs_auth') {
          showToast('需要允许系统权限确认后才能连回');
          return;
        }
        continue;
      }
      setLabel('等待对方上线...');
      await runDiscover(false);
      const latest = findMatchingMergedDevice(dev);
      if (latest) {
        let probe = app.probeCache.get(latest.id);
        if (!probe || !probe.online) {
          probe = await apiPost('/api/hub/probe', {
            device_id: latest.saved ? latest.id : '',
            addr: latest.addr,
            pin: latest.pin || '',
          });
          if (probe) {
            probe._ts = Date.now();
            app.probeCache.set(latest.id, probe);
          }
        }
        if (probe && probe.online) {
          app.selectedId = latest.id;
          setLabel('正在进入桌面...');
          clearResume();
          renderSidebarDevices(true);
          renderDeviceStage();
          await runDeviceAction(latest, { ...action, resumed: true });
          return;
        }
      }
    }
    if (app.autoResumeGen === gen) {
      showToast('跨网已连回，但对方暂未在线（请确认已开机并运行 AirPane）');
    }
  } finally {
    clearResume();
  }
}

// ================= UNIFIED 2-CLICK CONNECT / PAIR MODAL =================
const FREE_EMAIL_DOMAINS = new Set([
  'gmail.com', 'qq.com', '163.com', '126.com', 'outlook.com', 'hotmail.com',
  'live.com', 'icloud.com', 'me.com', 'foxmail.com', 'yahoo.com', 'sina.com',
  'sohu.com', 'aliyun.com', 'yeah.net', 'proton.me', 'protonmail.com', 'pm.me',
]);

function isValidIPv4JS(h) {
  const parts = h.split('.');
  if (parts.length !== 4) return false;
  for (const p of parts) {
    if (!/^\d{1,3}$/.test(p)) return false;
    const n = Number(p);
    if (n < 0 || n > 255) return false;
  }
  return h !== '0.0.0.0';
}

function isValidPeerDomainJS(h) {
  const s = h.replace(/\.$/, '').toLowerCase();
  if (s.length < 3 || s.length > 253 || !s.includes('.')) return false;
  const labels = s.split('.');
  if (labels.every((l) => /^\d+$/.test(l))) return false;
  for (const l of labels) {
    if (!l || l.length > 63 || !/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(l)) return false;
  }
  return /[a-z]/.test(labels[labels.length - 1]);
}

function parsePeerServerTokenJS(raw) {
  let s = String(raw || '').trim().replace(/：/g, ':').replace(/。/g, '.').replace(/\/+$/, '');
  if (!s) return null;
  let scheme = '';
  const scIdx = s.indexOf('://');
  if (scIdx >= 0) {
    scheme = s.slice(0, scIdx).toLowerCase();
    if (!['tcp', 'udp', 'wg', 'ws', 'wss'].includes(scheme)) return null;
    s = s.slice(scIdx + 3);
    if (!s) return null;
  }
  if (/[\s"'`$;|&<>\\/?#@]/.test(s)) return null;
  let host = s;
  let port = 11010;
  let hasExplicitPort = false;
  if (s.startsWith('[')) {
    const closeIdx = s.indexOf(']');
    if (closeIdx <= 1) return null;
    host = s.slice(1, closeIdx);
    if (closeIdx < s.length - 1) {
      if (s[closeIdx + 1] !== ':') return null;
      const pStr = s.slice(closeIdx + 2);
      if (!/^\d{1,5}$/.test(pStr)) return null;
      port = Number(pStr);
      if (port < 1 || port > 65535) return null;
      hasExplicitPort = true;
    }
    if (!/^[0-9a-f:]+$/i.test(host) || !host.includes(':')) return null;
  } else if ((s.match(/:/g) || []).length > 1) {
    if (!/^[0-9a-f:]+$/i.test(s)) return null;
    host = s;
  } else if (s.includes(':')) {
    const idx = s.lastIndexOf(':');
    host = s.slice(0, idx);
    const pStr = s.slice(idx + 1);
    if (!/^\d{1,5}$/.test(pStr)) return null;
    port = Number(pStr);
    if (port < 1 || port > 65535) return null;
    hasExplicitPort = true;
  }
  if (scheme && !['tcp', 'udp'].includes(scheme) && !hasExplicitPort) return null;
  const isIP = host.includes(':') || isValidIPv4JS(host);
  if (!isIP && !isValidPeerDomainJS(host)) return null;
  const normHost = isIP ? host : host.replace(/\.$/, '').toLowerCase();
  const label = port === 11010 ? normHost : (normHost.includes(':') ? `[${normHost}]:${port}` : `${normHost}:${port}`);
  return { scheme, host: normHost, port, label, isIP, hasExplicitPort };
}

function splitPassphraseAndServerJS(raw) {
  const s = String(raw || '').trim();
  if (!s) return { phrase: '', server: null, badServer: false };
  const idx = Math.max(s.lastIndexOf('@'), s.lastIndexOf('＠'));
  if (idx < 0) return { phrase: s, server: null, badServer: false };
  const left = s.slice(0, idx).trim();
  const right = s.slice(idx + 1).trim();
  if (!right) return { phrase: s, server: null, badServer: false };
  const normRight = right.replace(/：/g, ':').replace(/。/g, '.').replace(/\.$/, '').toLowerCase();
  if (!normRight.includes('://') && !normRight.includes(':') && FREE_EMAIL_DOMAINS.has(normRight)) {
    return { phrase: s, server: null, badServer: false };
  }
  const srv = parsePeerServerTokenJS(right);
  if (srv) return { phrase: left, server: srv, badServer: false };
  const looksBad = normRight.includes('://')
    || (normRight.includes('.') && normRight.split(':')[0].split('.').every((p) => /^\d+$/.test(p)))
    || (/:\d+$/.test(normRight) && (normRight.includes('.') || normRight.startsWith('[')));
  if (looksBad) return { phrase: left, server: null, badServer: true };
  return { phrase: s, server: null, badServer: false };
}

function extractMeshURI(raw) {
  const s = String(raw || '').trim()
    .replace(/？/g, '?')
    .replace(/＆/g, '&')
    .replace(/＝/g, '=');
  const idx = s.toLowerCase().indexOf('airpane-mesh://');
  if (idx < 0) return '';
  let sub = s.slice(idx);
  const stop = sub.search(/[\s\u0000-\u0020\u007f-\uffff]/);
  if (stop > 0) sub = sub.slice(0, stop);
  return sub.replace(/[.,;:!?)"'`>\]]+$/, '');
}

function classifyConnectInput(raw) {
  const trimmed = String(raw || '').trim();
  if (!trimmed) return { kind: 'empty' };
  const invite = trimmed.match(/AP1-[A-Za-z0-9_-]{32,}/);
  if (invite) return { kind: 'invite', raw: invite[0] };

  const meshURI = extractMeshURI(trimmed);
  if (meshURI) {
    try {
      const u = new URL(meshURI.replace(/^airpane-mesh:/i, 'http:'));
      const n = (u.searchParams.get('n') || '').trim();
      const s = (u.searchParams.get('s') || '').trim();
      if (!n || !s) {
        return { kind: 'mesh_bad', message: '连接码不完整，请重新复制完整连接码' };
      }
      const pin = (u.searchParams.get('pin') || '').trim();
      const peerId = u.searchParams.get('id') || '';
      const token = u.searchParams.get('once') || '';
      const hostname = (u.searchParams.get('h') || '').trim();
      const lanAddr = (u.searchParams.get('l') || '').trim();
      const virtualIp = (u.searchParams.get('v') || '').trim();
      const cfg = app.meshState?.config;
      const switchesNetwork = !!(cfg?.enabled && cfg.network_name &&
        (cfg.network_name !== n || cfg.network_secret !== s));
      const canTryLAN = !!(hostname && (pin || token) && normAddr(lanAddr) && classifyAddrJS(lanAddr).kind === 'lan');
      return { kind: 'mesh', raw: meshURI, hasPin: !!pin, pin, peerId, token, hostname, lanAddr, virtualIp, switchesNetwork, canTryLAN };
    } catch (_) {
      return { kind: 'mesh_bad', message: '连接码格式有误，请重新复制' };
    }
  }

  const normText = trimmed.replace(/：/g, ':').replace(/。/g, '.');
  if (/^ap-[a-z0-9_-]+\s*\/\s*\S+$/i.test(normText)) {
    return { kind: 'mesh', raw: normText, hasPin: false };
  }

  // One-line "passphrase@server[:port]" syntax (must run BEFORE ipPinRe so the IP isn't misread as LAN direct!)
  if (!/\s/.test(trimmed) && (trimmed.includes('@') || trimmed.includes('＠'))) {
    const ps = splitPassphraseAndServerJS(trimmed);
    if (ps.server) {
      if ([...ps.phrase].length < 6) {
        return { kind: 'mesh_bad', message: '暗号至少需要 6 个字符（@ 前部分，如 home-pc-8866@服务器IP）' };
      }
      return {
        kind: 'phrase_server',
        raw: trimmed,
        phrase: ps.phrase,
        server: ps.server.label,
        port: ps.server.port,
        scheme: ps.server.scheme,
      };
    }
    if (ps.badServer) {
      return { kind: 'mesh_bad', message: '服务器地址格式无效，请填写正确的 IP 或域名（如 203.0.113.10）' };
    }
  }

  // Embedded "IP(:port) ... PIN:123456" inside chat message or "192.168.1.10:9477  PIN:828102"
  const ipPinRe = /(\[[0-9a-f:]+\](?::\d{1,5})?|(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?)(?:[\s,;]+(?:PIN\s*[:=]?\s*)([A-Za-z0-9_-]{3,16}))?/i;
  const mIP = normText.match(ipPinRe);
  if (mIP && mIP[1]) {
    const addr = normAddr(mIP[1]);
    if (addr) {
      let pin = (mIP[2] || '').trim();
      if (!pin && normText.startsWith(mIP[1])) pin = normText.slice(mIP[1].length).match(/^\s+(\d{6})$/)?.[1] || '';
      if (!pin) {
        const pm = normText.match(/\bPIN\s*[:=]\s*([A-Za-z0-9_-]{3,16})/i);
        if (pm) pin = pm[1].trim();
      }
      return { kind: 'direct', addr, pin };
    }
  }

  // Two tokens "host:port PIN:123456" or "host.local 123456"
  const pairM = normText.match(/^((?:https?:\/\/)?[^\s]+?)\s+(?:PIN\s*[:=]?\s*)?([A-Za-z0-9_-]{3,16})$/i);
  if (pairM && pairM[1] && (pairM[1].includes('.') || pairM[1].includes(':'))) {
    const addr = normAddr(pairM[1]);
    if (addr) return { kind: 'direct', addr, pin: pairM[2].trim() };
  }

  // Single token address (IPv6, host:port, domain.tld, host.local)
  if (!/\s/.test(normText) && (normText.includes('.') || normText.includes(':'))) {
    const addr = normAddr(normText);
    if (addr) return { kind: 'direct', addr, pin: '' };
  }

  // Plain word without dot/colon (could be a LAN hostname or a user typing a passphrase on the wrong tab)
  if (!/\s/.test(trimmed) && /^[a-zA-Z0-9_-]{1,64}$/.test(trimmed)) {
    const looksLikeHost = /^desktop-|^laptop-|^win-|^pc-/i.test(trimmed);
    const addr = normAddr(trimmed);
    if (addr) return { kind: 'direct', addr, pin: '', maybePhrase: !looksLikeHost && trimmed.length >= 6 };
  }

  return { kind: 'unknown', message: '若输入的是自定义暗号，请切到上方「暗号互通」标签' };
}

function setCmMessage(type, text, opts = {}) {
  if (!text) {
    app.cmMsg = null;
  } else {
    app.cmMsg = {
      type: type || '',
      text,
      showRefreshPeers: !!opts.showRefreshPeers,
      showImport: !!opts.showImport,
    };
  }
  renderConnectModal();
}

function openConnectModal(tab = 'code') {
  closeMoreMenu();
  app.cmOpen = true;
  app.cmTab = tab === 'phrase' ? 'phrase' : 'code';
  $('connectModal')?.classList.remove('hidden');
  switchConnectTab(app.cmTab);
  refreshState(false);
  refreshMeshStatus(true);
  renderConnectModal();
  setTimeout(() => {
    if (app.cmTab === 'phrase') $('cmPhraseInput')?.focus();
    else $('cmInput')?.focus();
  }, 40);
}

function closeConnectModal() {
  app.cmOpen = false;
  $('cmPinInput').value = '';
  $('connectModal')?.classList.add('hidden');
}

function switchConnectTab(tab) {
  app.cmTab = tab === 'phrase' ? 'phrase' : 'code';
  $('cmTabCode')?.classList.toggle('active', app.cmTab === 'code');
  $('cmTabPhrase')?.classList.toggle('active', app.cmTab === 'phrase');
  $('cmPaneCode')?.classList.toggle('hidden', app.cmTab !== 'code');
  $('cmPanePhrase')?.classList.toggle('hidden', app.cmTab !== 'phrase');
  renderConnectModal();
}

function updateConnectInputPreview() {
  const inp = $('cmInput');
  const hint = $('cmDetectHint');
  const pinRow = $('cmPinRow');
  const btnFiles = $('btnCmFiles');
  const btnConn = $('btnCmConnect');
  if (!inp || !hint) return;

  const parsed = classifyConnectInput(inp.value);
  $('btnCmBind').classList.toggle('hidden', !parsed.canTryLAN);
  $('btnCmBind').disabled = app.cmBusy;
  if (parsed.kind === 'empty') {
    hint.classList.add('hidden');
    pinRow?.classList.add('hidden');
    btnFiles?.classList.add('hidden');
    if (btnConn && !app.cmBusy) btnConn.textContent = '立即连接';
    return;
  }
  if (parsed.kind === 'invite') {
    hint.textContent = '一次性配对码 · 验证后记住这台电脑';
    hint.className = 'cm-detect-hint ok';
    pinRow.classList.add('hidden');
    btnFiles.classList.remove('hidden');
    if (!app.cmBusy) btnConn.textContent = '配对并进入桌面';
  } else if (parsed.kind === 'phrase_server') {
    const protoTxt = parsed.scheme ? `${parsed.scheme.toUpperCase()} ${parsed.port}` : `UDP+TCP ${parsed.port}`;
    hint.textContent = `已识别：暗号互通 · 专属服务器 ${parsed.server}（${protoTxt}）`;
    hint.className = 'cm-detect-hint ok';
    pinRow?.classList.add('hidden');
    btnFiles?.classList.add('hidden');
    if (btnConn && !app.cmBusy) btnConn.textContent = '启用暗号并连接';
  } else if (parsed.kind === 'mesh') {
    const who = parsed.hostname ? ` · ${parsed.hostname}` : '';
    let message = parsed.hasPin ? `异地连接码${who}（含 PIN）` : `异地连接码${who}（连接时需输入 PIN）`;
    if (parsed.token) message = `组网连接码${who}（附带一次性配对授权）`;
    if (parsed.canTryLAN) message = `优先在局域网连接${who}。需要以后在外面访问，请点「开通异地连接」。`;
    if (parsed.switchesNetwork) message += ' 切换异地网络后，原网络的电脑可能暂时离线。';
    hint.textContent = message;
    hint.className = 'cm-detect-hint ' + (parsed.switchesNetwork ? 'accent' : 'ok');
    pinRow?.classList.add('hidden');
    btnFiles?.classList.add('hidden');
    if (btnConn && !app.cmBusy) btnConn.textContent = parsed.canTryLAN ? '连接桌面' : '开通异地连接';
  } else if (parsed.kind === 'mesh_bad') {
    hint.textContent = parsed.message;
    hint.className = 'cm-detect-hint';
    pinRow?.classList.add('hidden');
    btnFiles?.classList.add('hidden');
    if (btnConn && !app.cmBusy) btnConn.textContent = '立即连接';
  } else if (parsed.kind === 'direct') {
    if (parsed.pin) {
      hint.textContent = `已识别：直连地址 ${parsed.addr}（含 PIN）`;
      hint.className = 'cm-detect-hint ok';
      pinRow?.classList.add('hidden');
    } else if (parsed.maybePhrase) {
      hint.textContent = '若是自定义暗号，请切到上方「暗号互通」标签；否则填 PIN 直连局域网主机';
      hint.className = 'cm-detect-hint accent';
      pinRow?.classList.remove('hidden');
    } else {
      hint.textContent = `已识别：直连地址 ${parsed.addr}`;
      hint.className = 'cm-detect-hint accent';
      pinRow?.classList.remove('hidden');
    }
    btnFiles?.classList.remove('hidden');
    if (btnConn && !app.cmBusy) btnConn.textContent = '连接桌面';
  } else {
    hint.textContent = parsed.message || '请粘贴完整连接码或 IP 地址';
    hint.className = 'cm-detect-hint';
    pinRow?.classList.add('hidden');
    btnFiles?.classList.add('hidden');
    if (btnConn && !app.cmBusy) btnConn.textContent = '立即连接';
  }
}

function renderConnectModal() {
  if (!app.cmOpen) return;
  const h = app.hostSnap;
  const st = app.meshState;
  const peers = (st && Array.isArray(st.peers)) ? st.peers : [];
  const activeDl = !!(st && ['checking', 'downloading', 'verifying', 'extracting'].includes(st.stage));
  const isStarting = !!(st && st.stage === 'starting');
  const busy = app.cmBusy || app.meshBusy || activeDl || isStarting;

  // Mini header status pill
  const pill = $('cmMeshPill');
  if (pill) {
    if (st && st.running) {
      pill.className = 'cm-pill online';
      pill.textContent = peers.length > 0 ? `跨网已连通 · ${peers.length}台` : '跨网已开启';
    } else if (activeDl || isStarting) {
      pill.className = 'cm-pill busy';
      pill.textContent = activeDl ? `准备组件 ${st.percent || 0}%` : '启动中';
    } else if (st && st.stage === 'needs_auth') {
      pill.className = 'cm-pill warn';
      pill.textContent = '待授权连回';
    } else if (st && st.stage === 'error') {
      pill.className = 'cm-pill warn';
      pill.textContent = '跨网异常';
    } else {
      pill.className = 'cm-pill hidden';
    }
  }

  // Local host summary in share card
  if ($('cmHostName')) $('cmHostName').textContent = (h && h.hostname) || '本机';
  if ($('cmHostMeta')) {
    $('cmHostMeta').textContent = h ? `${h.lan_ip}:${h.port}` : '--';
    $('inviteHint').textContent = h?.relay?.address && !h.lan_and_vpn_only
      ? '配对码 10 分钟内有效，包含个人异地中继地址。'
      : '配对码 10 分钟内有效。跨网时可使用组网连接码，或配置个人中继。';
  }
  if ($('btnCmCopyCode')) {
    $('btnCmCopyCode').disabled = app.cmBusy || app.meshBusy;
  }
  if ($('btnCmConnect')) $('btnCmConnect').disabled = app.cmBusy;
  if ($('btnCmFiles')) $('btnCmFiles').disabled = app.cmBusy;
  if ($('btnCmPhraseJoin')) $('btnCmPhraseJoin').disabled = app.cmBusy || app.meshBusy;

  updateConnectInputPreview();
  updatePassphraseHint();

  // Current relay line bar on passphrase tab
  const relayLbl = $('cmRelayLabel');
  if (relayLbl) {
    if (st && st.custom_relay && st.custom_server) {
      relayLbl.textContent = `当前线路：专属 ${st.custom_server}`;
      relayLbl.title = (st.config && st.config.peers ? st.config.peers.join(', ') : st.custom_server);
      if ($('btnCmRelayConfig')) $('btnCmRelayConfig').textContent = '管理';
      $('btnCmRelayReset')?.classList.remove('hidden');
    } else {
      relayLbl.textContent = '当前线路：默认公益节点';
      relayLbl.title = '';
      if ($('btnCmRelayConfig')) $('btnCmRelayConfig').textContent = '使用我的服务器';
      $('btnCmRelayReset')?.classList.add('hidden');
    }
  }

  // Active peers chips on passphrase tab
  const peersWrap = $('cmPeersWrap');
  if (peersWrap) {
    const showPeers = !!(st && st.running);
    peersWrap.classList.toggle('hidden', !showPeers);
    if (showPeers) {
      $('cmPeersLabel').textContent = peers.length > 0
        ? `当前已互通（${peers.length} 台，点击直达）`
        : '跨网互通已开启 · 等待其他电脑加入';
      $('btnCmMeshStop')?.classList.toggle('hidden', !st.running);
      const chips = $('cmPeersChips');
      if (peers.length === 0) {
        chips.innerHTML = `<div class="cm-peer-empty">在另一台电脑输入相同暗号或粘贴连接码后，约 5~15 秒会自动出现。</div>`;
      } else {
        chips.innerHTML = peers.map((p) => {
          const lat = p.latency_ms ? `${p.latency_ms}ms` : (p.direct ? '直连' : '中转');
          return `<button type="button" class="cm-peer-chip" data-cm-peer="${escHtml(p.ipv4)}" data-cm-host="${escHtml(p.hostname || '')}">
            <span class="cm-peer-dot"></span>
            <span>${escHtml(p.hostname || p.ipv4)}</span>
            <span class="cm-peer-sub">${escHtml(lat)}</span>
          </button>`;
        }).join('');
        chips.querySelectorAll('[data-cm-peer]').forEach((b) => {
          b.addEventListener('click', async () => {
            const ip = b.dataset.cmPeer;
            const host = b.dataset.cmHost;
            await runDiscover(false);
            const hit = findMatchingMergedDevice({ hostname: host, virtualIp: `${ip}:9477` });
            closeConnectModal();
            if (hit) {
              app.selectedId = hit.id;
              switchView('device');
              probeSelectedDevice(false);
            } else {
              openConnectModal('code');
              $('cmInput').value = `${ip}:9477`;
              updateConnectInputPreview();
              $('cmPinInput')?.focus();
            }
          });
        });
      }
      const showProxyTip = !!(st.proxy_tun_detected && peers.length === 0);
      $('cmProxyTip')?.classList.toggle('hidden', !showProxyTip);
      if (showProxyTip && $('cmProxyName')) $('cmProxyName').textContent = st.proxy_tun_name || 'TUN';
    }
  }

  // Shared contextual progress / status / elevated-nudge area
  const showProg = activeDl || isStarting;
  const showRelayWarn = !!(st && st.running && !st.virtual_ip && st.relay_warning);
  const showMeshErr = !!(st && st.stage === 'error' && (st.error || st.message));
  let msgObj = app.cmMsg;
  if (!msgObj && showRelayWarn) {
    msgObj = { type: 'err', text: st.relay_warning, showRefreshPeers: !st.custom_relay };
  } else if (!msgObj && showMeshErr) {
    msgObj = {
      type: 'err',
      text: `${st.message || '跨网启动失败'}${st.error ? '：' + st.error : ''}`,
      showImport: !st.installed,
    };
  }
  const showElev = !!(app.cmShowElevNudge && !(h && h.elevated_task) && !(st && st.elevated_task));

  $('cmProgWrap')?.classList.toggle('hidden', !showProg);
  if (showProg) {
    $('cmProgFill').style.width = `${st.percent || (isStarting ? 100 : 0)}%`;
    $('cmProgMsg').textContent = st.message || '准备跨网组件...';
    const sp = st.speed_bps > 0 ? ` · ${fmtUpdSpeed(st.speed_bps)}` : '';
    $('cmProgSpeed').textContent = isStarting ? '启动中' : `${st.percent || 0}%${sp}`;
    $('btnCmCancelDl')?.classList.toggle('hidden', !activeDl);
  }
  const msgRow = $('cmMsgRow');
  if (msgRow) {
    msgRow.classList.toggle('hidden', !msgObj);
    if (msgObj) {
      msgRow.className = 'cm-msg-row' + (msgObj.type ? ' ' + msgObj.type : '');
      $('cmMsgText').textContent = msgObj.text;
      $('btnCmRefreshPeers')?.classList.toggle('hidden', !msgObj.showRefreshPeers);
      $('btnCmImportZip')?.classList.toggle('hidden', !msgObj.showImport);
    }
  }
  $('cmElevNudge')?.classList.toggle('hidden', !showElev);
  $('cmStatusArea')?.classList.toggle('hidden', !showProg && !msgObj && !showElev);
}

function stopPendingPairWatcher() {
  if (app.pendingPairTimer) {
    clearInterval(app.pendingPairTimer);
    app.pendingPairTimer = null;
  }
  app.pendingPairHint = null;
}

function startPendingPairWatcher(hint) {
  stopPendingPairWatcher();
  const prevHosts = new Set(
    (app.meshState && Array.isArray(app.meshState.peers) ? app.meshState.peers : [])
      .map((p) => String(p.hostname || p.ipv4 || '').toLowerCase())
      .filter(Boolean)
  );
  app.pendingPairHint = {
    peerId: hint.peerId || '',
    token: hint.token || '',
    pin: String(hint.pin || '').trim(),
    hostname: String(hint.hostname || '').trim(),
    lanAddr: String(hint.lanAddr || '').trim(),
    virtualIp: String(hint.virtualIp || '').trim(),
    fromPassphrase: !!hint.fromPassphrase,
    startedAt: Date.now(),
    prevHosts,
    busy: false,
  };
  tryCompletePendingPair();
  app.pendingPairTimer = setInterval(tryCompletePendingPair, 1600);
}

async function finalizePairedDevice(targetAddr, pin, probe, fallbackAlias, mode = 'session') {
  const info = (probe && probe.info) || {};
  const alias = fallbackAlias || info.hostname || targetAddr;
  const gpu = (info.displays && info.displays[0] && info.displays[0].adapter_name) || '';
  const existing = findMatchingMergedDevice({
    id: info.peer_id ? 'peer:' + info.peer_id : '',
    hostname: info.hostname || fallbackAlias,
    mac: info.mac || '',
    addr: targetAddr,
  });
  const saveRes = await apiPost('/api/hub/devices/save', {
    id: (existing && existing.saved) ? existing.id : '',
    alias: (existing && existing.saved && existing.alias) ? existing.alias : alias,
    hostname: info.hostname || fallbackAlias || '',
    addr: (probe && probe.active_addr) || targetAddr,
    endpoints: info.endpoints,
    relay: verifiedRelay(info),
    pin: verifiedAuth(probe, pin),
    mac: info.mac || (existing && existing.mac) || '',
    favorite: existing ? !!existing.favorite : false,
    gpu,
    backend_label: (info.caps && info.caps.backend_label) || '',
    display_count: (info.displays && info.displays.length) || 1,
  });
  if (!saveRes.ok || !saveRes.device?.id) {
    setCmMessage('err', '保存设备失败，请重试');
    return;
  }
  app.discoverGen++;
  if (saveRes.devices) app.savedDevices = saveRes.devices;
  const savedId = (saveRes.device && saveRes.device.id) || (existing && existing.id) || '';
  if (savedId) {
    app.selectedId = savedId;
    probe._ts = Date.now();
    app.probeCache.set(savedId, probe);
  }
  rebuildMergedDevices(null);
  renderSidebarDevices(true);
  const modalWasOpen = app.cmOpen;
  stopPendingPairWatcher();
  if (modalWasOpen) {
    closeConnectModal();
    switchView('device');
    await triggerDeviceAction({ type: mode, displayId: 1, profile: app.defaultProfile, fromHero: true });
  } else {
    renderDeviceStage();
    showToast(`已添加 ${alias}，点击即可进入桌面`);
  }
}

async function tryCompletePendingPair() {
  const hint = app.pendingPairHint;
  if (!hint || hint.busy) return;
  const st = app.meshState;
  const downloading = !!(st && ['checking', 'downloading', 'verifying', 'extracting'].includes(st.stage));
  if (downloading) hint.readySince = null;
  else if (!hint.readySince) hint.readySince = Date.now();
  if (Date.now() - hint.startedAt > 600000 || (hint.readySince && Date.now() - hint.readySince > 50000)) {
    stopPendingPairWatcher();
    if (app.cmOpen) {
      setCmMessage('err', downloading ? '组件下载超时，请重新复制连接码' : '暂未找到对方，请确认对方电脑在线，再试一次');
    }
    return;
  }

  hint.busy = true;
  try {
    if (downloading) return;
    await refreshMeshStatus(true);
    if (app.pendingPairHint !== hint) return;
    const curSt = app.meshState;
    if (!curSt || !curSt.running) {
      if (curSt && curSt.stage === 'error') stopPendingPairWatcher();
      return;
    }

    await runDiscover(false);
    if (app.pendingPairHint !== hint) return;
    const peers = Array.isArray(curSt.peers) ? curSt.peers : [];

    // Locate target by hostname, virtual IP, LAN addr, or newly connected peer
    let candidate = findMatchingMergedDevice({
      hostname: hint.hostname,
      lanAddr: hint.lanAddr,
      virtualIp: hint.virtualIp,
    });
    let peerAddr = '';
    if (hint.hostname) {
      const pm = peers.find((p) => String(p.hostname || '').toLowerCase() === hint.hostname.toLowerCase());
      if (pm && pm.ipv4) {
        const port = normAddr(hint.virtualIp || hint.lanAddr).split(':').pop() || '9477';
        peerAddr = formatHostPort(pm.ipv4, port);
      }
    }
    if (!hint.hostname && !candidate && !peerAddr && peers.length > 0) {
      const freshPeer = peers.find((p) => !hint.prevHosts.has(String(p.hostname || p.ipv4 || '').toLowerCase())) || (peers.length === 1 ? peers[0] : null);
      if (freshPeer && freshPeer.ipv4) {
        peerAddr = `${freshPeer.ipv4}:9477`;
        candidate = findMatchingMergedDevice({ hostname: freshPeer.hostname, virtualIp: peerAddr });
      }
    }

    const probeAddr = peerAddr || candidate?.addr || hint.virtualIp;
    if (!probeAddr) return;

    if (hint.pin || hint.token) {
      const pr = await apiPost('/api/hub/probe', {
        addr: normAddr(probeAddr), pin: hint.pin, expected_host: hint.hostname, exact: true,
        peer_id: hint.peerId, token: hint.token,
      });
      if (app.pendingPairHint !== hint) return;
      if (pr && pr.online && pr.auth_ok) {
        await finalizePairedDevice(normAddr(probeAddr), hint.pin, pr, hint.hostname || (candidate && candidate.alias) || '');
        return;
      }
      if (pr?.online && hint.token) {
        stopPendingPairWatcher();
        setCmMessage('err', pr.error_hint || '配对码已失效，请重新复制');
        return;
      }
      if (pr && pr.online && pr.need_pin) {
        // Bundled PIN was changed on remote host after code was copied: jump straight to inline PIN bar.
        if (candidate) {
          app.selectedId = candidate.id;
          pr._ts = Date.now();
          app.probeCache.set(candidate.id, pr);
        }
        stopPendingPairWatcher();
        if (app.cmOpen) {
          closeConnectModal();
          switchView('device');
          $('inlinePinInput')?.focus();
        }
        showToast('已发现对方电脑，但 PIN 码已变更，请重新输入');
      }
      return;
    }

    // Passphrase or PIN-less code: as soon as a peer is discovered, surface it cleanly!
    if (candidate) {
      app.selectedId = candidate.id;
      const modalWasOpen = app.cmOpen;
      stopPendingPairWatcher();
      if (modalWasOpen) {
        setCmMessage('ok', `已发现 ${candidate.alias}，已加入左侧「我的设备」`);
        renderConnectModal();
        showToast(`已发现 ${candidate.alias}！双击即可进入桌面`);
      } else {
        renderDeviceStage();
        showToast(`已发现跨网设备 ${candidate.alias}`);
      }
    }
  } catch (_) {
    if (app.pendingPairHint === hint && app.cmOpen) setCmMessage('err', '搜索中断，正在重试…');
  } finally {
    hint.busy = false;
  }
}

async function handleCopyShareCode() {
  if (app.cmBusy || app.meshBusy) return;
  const includePin = !!($('chkCmIncludePin') && $('chkCmIncludePin').checked);
  const btn = $('btnCmCopyCode');
  app.cmBusy = true;
  if (btn) btn.textContent = '准备中...';
  renderConnectModal();
  try {
    const st0 = app.meshState;
    if (st0 && !st0.running && st0.installed && !st0.elevated_daemon) {
      showToast('请在弹出的系统权限窗口点「是」...');
    }
    const res = await apiPost('/api/hub/mesh/share-code', { include_pin: includePin, auto_start: true });
    if (res.status) updateMeshState(res.status);
    if (!res.ok || !res.code) {
      setCmMessage('err', res.error || '未能生成本机连接码', {
        showImport: !!(res.status && !res.status.installed),
      });
      return;
    }
    copyTextSafe(res.code);
    app.cmShowElevNudge = true;
    const srvTag = (res.status && res.status.custom_relay && res.status.custom_server)
      ? `（已自动附带专属服务器 ${res.status.custom_server}）`
      : '';
    if (res.downloading) {
      beginMeshStatusPoll();
      setCmMessage('accent', `已复制本机连接码${srvTag}！正在自动准备跨网组件，发给另一台电脑粘贴即可`);
    } else {
      setCmMessage('ok', includePin
        ? `已复制连接码（含 PIN）${srvTag}。在另一台电脑点「+」粘贴即可直接进桌面`
        : `已复制组网连接码${srvTag}。其中的设备授权 10 分钟内可使用一次。`);
    }
    showToast(srvTag ? '已复制连接码（含专属服务器）' : '已复制本机连接码');
  } finally {
    app.cmBusy = false;
    if (btn) btn.textContent = '复制组网连接码';
    renderConnectModal();
  }
}

async function handleConnectSubmit(mode = 'session', bindRemote = false) {
  if (app.cmBusy) return;
  const raw = ($('cmInput')?.value || '').trim();
  const parsed = classifyConnectInput(raw);
  if (parsed.kind === 'empty') {
    setCmMessage('err', '请先粘贴连接码或输入对方 IP 地址');
    $('cmInput')?.focus();
    return;
  }
  if (parsed.kind === 'mesh_bad' || parsed.kind === 'unknown') {
    setCmMessage('err', parsed.message || '无法识别输入内容');
    return;
  }

  app.cmBusy = true;
  stopPendingPairWatcher();
  const btn = $('btnCmConnect');
  const origTxt = btn ? btn.textContent : '立即连接';
  if (btn) btn.textContent = parsed.kind === 'phrase_server' ? '启用中...' : (parsed.kind === 'mesh' ? '绑定中...' : '连接中...');
  setCmMessage('', '');
  renderConnectModal();
  try {
    if (parsed.kind === 'invite') {
      setCmMessage('accent', '正在验证电脑身份并选择连接线路…');
      const res = await apiPost('/api/hub/pair', { code: parsed.raw });
      if (!res.ok) {
        setCmMessage('err', res.error || '配对失败，请重新复制配对码');
        return;
      }
      $('cmInput').value = '';
      await finalizePairedDevice(res.probe.active_addr, '', res.probe, res.probe.hostname, mode);
      return;
    }
    if (parsed.kind === 'phrase_server') {
      const st0 = app.meshState;
      if (st0 && st0.installed && !st0.running && !st0.elevated_daemon) {
        showToast('请在弹出的系统权限窗口点「是」...');
      }
      const res = await apiPost('/api/hub/mesh/join', { passphrase: parsed.raw, auto_start: true });
      if (res.status) updateMeshState(res.status);
      if (!res.ok) {
        setCmMessage('err', res.error || '启用暗号失败', {
          showImport: !!(res.status && !res.status.installed),
        });
        return;
      }
      $('cmInput').value = '';
      app.cmShowElevNudge = true;
      const srv = res.server || parsed.server;
      if (res.downloading) {
        beginMeshStatusPoll();
        setCmMessage('accent', `暗号已生效（专属服务器 ${srv}），正在自动准备跨网组件...`);
      } else {
        setCmMessage('ok', `已启用暗号互通（走专属服务器 ${srv}），正在搜索对方电脑...`);
      }
      showToast(`已切到专属服务器 ${srv}`);
      startPendingPairWatcher({ fromPassphrase: true });
      return;
    }

    if (parsed.kind === 'mesh') {
      // A LAN connection should work even if the optional network component
      // is unavailable or this PC already belongs to a different network.
      const lanAddr = normAddr(parsed.lanAddr);
      if (parsed.canTryLAN && !bindRemote) {
        setCmMessage('accent', `正在局域网查找 ${parsed.hostname}…`);
        const probe = await apiPost('/api/hub/probe', {
          addr: lanAddr, pin: parsed.pin, expected_host: parsed.hostname, exact: true,
          peer_id: parsed.peerId, token: parsed.token,
        });
        if (!app.cmOpen) return;
        if (probe.online && probe.auth_ok) {
          $('cmInput').value = '';
          $('cmPinInput').value = '';
          await finalizePairedDevice(lanAddr, parsed.pin, probe, parsed.hostname, mode);
          return;
        }
        if (probe.online && parsed.token) {
          setCmMessage('err', probe.error_hint || '请重新复制配对码');
          return;
        }
        if (probe.online && probe.need_pin) {
          $('cmInput').value = lanAddr;
          $('cmPinInput').value = '';
          setCmMessage('err', probe.error_hint || '已在局域网找到对方，请输入新的 PIN');
          $('cmPinInput').focus();
          return;
        }
        if (parsed.switchesNetwork) {
          setCmMessage('err', '局域网暂时连不上。点「开通异地连接」可切换到对方的网络。');
          return;
        }
      }
      const st0 = app.meshState;
      if (st0 && st0.installed && !st0.running && !st0.elevated_daemon) {
        showToast('请在弹出的系统权限窗口点「是」...');
      }
      const res = await apiPost('/api/hub/mesh/join', { invite_code: parsed.raw, auto_start: true });
      if (res.status) updateMeshState(res.status);
      if (!res.ok) {
        setCmMessage('err', res.error || '绑定失败，请重新复制完整连接码', {
          showImport: !!(res.status && !res.status.installed),
        });
        return;
      }
      $('cmInput').value = '';
      app.cmShowElevNudge = true;
      const hint = res.hint || {
        pin: parsed.pin || '',
        hostname: parsed.hostname || '',
        lan_addr: parsed.lanAddr || '',
        virtual_ip: parsed.virtualIp || '',
      };
      const who = hint.hostname ? ` ${hint.hostname} ` : '对方电脑';
      if (res.downloading) {
        beginMeshStatusPoll();
        setCmMessage('accent', hint.pin || hint.token
          ? `连接码已保存，准备完跨网组件后将自动免密连入${who}...`
          : `连接码已保存，正在自动准备跨网组件...`);
      } else {
        setCmMessage('accent', hint.pin || hint.token
          ? `已开启互通，正在等待${who}上线并自动进入桌面...`
          : `已开启互通，正在搜索${who}（约 5~15 秒）...`);
      }
      startPendingPairWatcher({
        peerId: hint.peer_id || '',
        token: hint.token || '',
        pin: hint.pin || '',
        hostname: hint.hostname || '',
        lanAddr: hint.lan_addr || '',
        virtualIp: hint.virtual_ip || '',
        fromPassphrase: false,
      });
      return;
    }

    // Direct IP / Hostname connection
    const addr = parsed.addr;
    const pin = parsed.pin || ($('cmPinInput')?.value || '').trim();
    setCmMessage('accent', `正在检测 ${addr}...`);
    const probe = await apiPost('/api/hub/probe', { addr, pin, exact: true });
    if (!probe.online) {
      setCmMessage('err', probe.error_hint || `无法连接到 ${addr}；若不在同一局域网，请改用连接码或「暗号互通」`);
      return;
    }
    if (probe.need_pin || !probe.auth_ok) {
      if (parsed.pin) {
        $('cmInput').value = addr;
        $('cmPinInput').value = '';
      }
      $('cmPinRow')?.classList.remove('hidden');
      setCmMessage('err', probe.error_hint || (pin ? 'PIN 码不正确，请核对后重试' : '请输入对方 6 位连接 PIN 码'));
      setTimeout(() => $('cmPinInput')?.focus(), 30);
      return;
    }

    $('cmInput').value = '';
    if ($('cmPinInput')) $('cmPinInput').value = '';
    setCmMessage('', '');
    await finalizePairedDevice(addr, pin, probe, '', mode);
  } catch (_) {
    setCmMessage('err', '连接请求失败，请检查本机 AirPane 是否正在运行，然后重试');
  } finally {
    app.cmBusy = false;
    if (btn) btn.textContent = origTxt;
    renderConnectModal();
  }
}

function updatePassphraseHint() {
  const inp = $('cmPhraseInput');
  const hint = $('cmPhraseHint');
  if (!inp || !hint) return;
  const raw = inp.value.trim();
  if (!raw) {
    hint.classList.add('hidden');
    return;
  }
  const ps = splitPassphraseAndServerJS(raw);
  if (ps.server) {
    const protoTxt = ps.server.scheme ? `${ps.server.scheme.toUpperCase()} ${ps.server.port}` : `UDP+TCP ${ps.server.port}`;
    hint.textContent = `将自动切到专属服务器：${ps.server.label}（${protoTxt}）`;
    hint.className = 'cm-detect-hint ok';
  } else if (ps.badServer) {
    hint.textContent = '服务器地址格式有误，请填正确 IP 或域名（如 203.0.113.10）';
    hint.className = 'cm-detect-hint';
  } else {
    hint.classList.add('hidden');
  }
}

async function handlePassphraseJoin() {
  if (app.cmBusy || app.meshBusy) return;
  const raw = ($('cmPhraseInput')?.value || '').trim();
  const ps = splitPassphraseAndServerJS(raw);
  if (ps.badServer) {
    setCmMessage('err', '服务器地址格式无效，请填写有效的 IP 或域名（例如 203.0.113.10）');
    $('cmPhraseInput')?.focus();
    return;
  }
  if ([...ps.phrase].length < 6) {
    setCmMessage('err', ps.server
      ? '暗号至少需要 6 个字符（@ 前部分，例如 home-pc-8866@服务器IP）'
      : '暗号至少需要 6 个字符（建议字母+数字，例如 home-pc-8866）');
    $('cmPhraseInput')?.focus();
    return;
  }
  app.cmBusy = true;
  const btn = $('btnCmPhraseJoin');
  if (btn) btn.textContent = '启用中...';
  setCmMessage('', '');
  renderConnectModal();
  try {
    const st0 = app.meshState;
    if (st0 && st0.installed && !st0.running && !st0.elevated_daemon) {
      showToast('请在弹出的系统权限窗口点「是」...');
    }
    const res = await apiPost('/api/hub/mesh/join', { passphrase: raw, auto_start: true });
    if (res.status) updateMeshState(res.status);
    if (!res.ok) {
      setCmMessage('err', res.error || '启用暗号失败', {
        showImport: !!(res.status && !res.status.installed),
      });
      return;
    }
    app.cmShowElevNudge = true;
    const srvTag = res.server ? `（走专属服务器 ${res.server}）` : '';
    if (res.downloading) {
      beginMeshStatusPoll();
      setCmMessage('accent', `暗号已生效${srvTag}，正在自动准备跨网组件（完成后自动搜索设备）...`);
    } else {
      setCmMessage('ok', res.server
        ? `暗号已启用${srvTag}！在另一台电脑输入同一行，约 5~15 秒自动出现在「我的设备」中`
        : '暗号已启用！在另一台电脑输入同一暗号，约 5~15 秒会自动出现在「我的设备」中');
    }
    showToast(res.server ? `已启用暗号并切到 ${res.server}` : '已启用暗号互通');
    startPendingPairWatcher({ fromPassphrase: true });
  } finally {
    app.cmBusy = false;
    if (btn) btn.textContent = '启用暗号并互通';
    renderConnectModal();
  }
}

// ================= SELF-HOSTED RELAY QUICK SETUP MODAL =================
async function openRelayModal() {
  app.rmOpen = true;
  const st = app.meshState;
  const inp = $('rmServerInput');
  if (inp) {
    if (st && st.custom_relay && st.custom_server && !st.custom_server.includes(' ')) {
      inp.value = st.custom_server;
    } else if (!inp.value.trim()) {
      inp.value = '';
    }
  }
  const probeBox = $('rmProbeResult');
  if (probeBox) {
    probeBox.className = 'rm-probe-box hidden';
    probeBox.innerHTML = '';
  }
  $('relayModal')?.classList.remove('hidden');
  renderRelayModal();
  await fetchRelayGuide(false);
  setTimeout(() => $('rmServerInput')?.focus(), 40);
}

function closeRelayModal() {
  app.rmOpen = false;
  clearTimeout(app.rmGuideTimer);
  app.rmGuideTimer = null;
  $('relayModal')?.classList.add('hidden');
}

function switchRelayTab(tab) {
  app.rmTab = ['linux', 'docker', 'bt'].includes(tab) ? tab : 'linux';
  document.querySelectorAll('[data-rm-tab]').forEach((b) => {
    b.classList.toggle('active', b.dataset.rmTab === app.rmTab);
  });
  renderRelayModal();
}

async function fetchRelayGuide(regenSecret = false) {
  const rawSrv = ($('rmServerInput')?.value || '').trim();
  const parsed = rawSrv ? parsePeerServerTokenJS(rawSrv) : null;
  const serverArg = parsed ? rawSrv : '';
  const wl = $('chkRmWhitelist') ? !!$('chkRmWhitelist').checked : true;
  if (regenSecret) app.rmSecret = '';
  try {
    const res = await apiPost('/api/hub/mesh/relay-guide', {
      server: serverArg,
      secret: app.rmSecret,
      whitelist: wl,
    });
    if (res.status) updateMeshState(res.status);
    if (res.ok && res.guide) {
      app.rmGuide = res.guide;
      app.rmSecret = res.guide.relay_secret || app.rmSecret;
      renderRelayModal();
    }
  } catch (_) {}
}

function currentRelayCmdText() {
  const g = app.rmGuide;
  if (!g) return '';
  if (app.rmTab === 'docker') return g.docker_cmd || '';
  if (app.rmTab === 'bt') return g.bt_cmd || '';
  return g.linux_cmd || '';
}

function renderRelayModal() {
  if (!app.rmOpen) return;
  const st = app.meshState;
  const g = app.rmGuide;

  const pill = $('rmStatusPill');
  if (pill) {
    if (st && st.custom_relay && st.custom_server) {
      pill.className = 'cm-pill online';
      pill.textContent = `当前：${st.custom_server}`;
    } else {
      pill.className = 'cm-pill';
      pill.textContent = '默认公益';
    }
  }
  const rawSrv = ($('rmServerInput')?.value || '').trim();
  const parsed = rawSrv ? parsePeerServerTokenJS(rawSrv) : null;
  const port = (parsed && parsed.port) || (g && g.port) || 11010;
  if ($('rmPortText')) $('rmPortText').textContent = String(port);
  if ($('rmWhitelistTag')) {
    $('rmWhitelistTag').textContent = (g && g.network_name) || (st && st.config && st.config.network_name) || '自动生成';
  }
  if ($('rmCmdBox')) {
    $('rmCmdBox').textContent = currentRelayCmdText() || '正在生成部署命令...';
  }
  $('btnRmDlLinux')?.classList.toggle('hidden', app.rmTab !== 'bt');
  const tip = $('rmCmdTip');
  if (tip) {
    if (app.rmTab === 'bt') {
      tip.textContent = `国内机拉不动 GitHub 时：先点右侧「下载 Linux 包」，解压出 easytier-core 上传到 /opt/easytier/（权限 755），将上方命令贴进宝塔「进程守护管理器」，并放行 ${port}（TCP/UDP）。`;
    } else if (app.rmTab === 'docker') {
      tip.textContent = `在已装 Docker 的服务器上粘贴执行即可开机自启，并在云控制台与系统防火墙放行 ${port}（TCP/UDP）。`;
    } else {
      tip.textContent = `以 root 粘贴执行即可自动安装并设置 systemd 开机自启；请在云控制台与系统防火墙放行 ${port}（TCP/UDP）。`;
    }
  }
  $('btnRmResetDefault')?.classList.toggle('hidden', !(st && st.custom_relay));
  if ($('btnRmProbe')) $('btnRmProbe').disabled = app.rmBusy;
  if ($('btnRmApply')) $('btnRmApply').disabled = app.rmBusy || app.meshBusy;
  if ($('btnRmResetDefault')) $('btnRmResetDefault').disabled = app.rmBusy || app.meshBusy;
}

async function handleProbeRelayServer() {
  if (app.rmBusy) return;
  const raw = ($('rmServerInput')?.value || '').trim();
  const box = $('rmProbeResult');
  if (!raw) {
    if (box) {
      box.className = 'rm-probe-box err';
      box.textContent = '请先填写服务器 IP 或域名（如 203.0.113.10）';
    }
    $('rmServerInput')?.focus();
    return;
  }
  app.rmBusy = true;
  const btn = $('btnRmProbe');
  if (btn) btn.textContent = '检测中...';
  if (box) {
    box.className = 'rm-probe-box';
    box.textContent = '正在测试 UDP / TCP 握手连通性（约 1~4 秒）...';
  }
  renderRelayModal();
  try {
    const res = await apiPost('/api/hub/mesh/probe-peer', { server: raw });
    if (!box) return;
    if (!res.ok || !res.result) {
      box.className = 'rm-probe-box err';
      box.textContent = res.error || '检测失败';
      return;
    }
    const r = res.result;
    const chips = (r.items || []).map((it) => {
      const proto = String(it.proto || 'tcp').toUpperCase();
      if (it.ok) {
        const lat = it.latency_ms ? `${it.latency_ms}ms` : '已通';
        const loss = it.loss_rate ? ` · 丢包 ${it.loss_rate}` : '';
        return `<span class="rm-probe-chip ok">${escHtml(proto)} ${escHtml(lat)}${escHtml(loss)}</span>`;
      }
      return `<span class="rm-probe-chip fail" title="${escHtml(it.error || '超时')}">${escHtml(proto)} 未通</span>`;
    }).join('');
    let note = '';
    if (r.any_ok) {
      const ver = (r.items.find((x) => x.ok && x.version) || {}).version || '';
      note = r.method === 'handshake'
        ? `真实 EasyTier 握手通过${ver ? `（${ver}）` : ''}，点「应用」即可切换。`
        : (r.proxy_tun_detected
          ? 'TCP 端口已通（检测到代理网卡，安装 EasyTier 后将进行真实握手校验）。'
          : 'TCP 端口已通（安装 EasyTier 后将支持 UDP 真实握手检测）。');
    } else {
      note = '未能连上服务器，请检查 easytier-core 是否已启动，以及云安全组/防火墙是否已放行对应 TCP 和 UDP 端口。';
    }
    box.className = 'rm-probe-box ' + (r.any_ok ? 'ok' : 'err');
    box.innerHTML = `<div class="rm-probe-chips">${chips}</div><div class="rm-probe-note">${escHtml(note)}</div>`;
  } finally {
    app.rmBusy = false;
    if (btn) btn.textContent = '测通';
    renderRelayModal();
  }
}

async function handleApplyRelayServer() {
  if (app.rmBusy || app.meshBusy) return;
  const raw = ($('rmServerInput')?.value || '').trim();
  const box = $('rmProbeResult');
  if (!raw) {
    if (box) {
      box.className = 'rm-probe-box err';
      box.textContent = '请填写服务器 IP 或域名；想用公益节点请点下方「恢复默认公益节点」';
    }
    $('rmServerInput')?.focus();
    return;
  }
  app.rmBusy = true;
  const btn = $('btnRmApply');
  if (btn) btn.textContent = '应用中...';
  renderRelayModal();
  try {
    const res = await apiPost('/api/hub/mesh/config', {
      peers: [raw],
      has_peers: true,
      restart: true,
    });
    if (res.status) {
      app.meshLastAdvSig = '';
      updateMeshState(res.status);
    }
    if (!res.ok) {
      if (box) {
        box.className = 'rm-probe-box err';
        box.textContent = res.error || '保存失败';
      }
      showToast('切换失败：' + (res.error || ''));
      return;
    }
    const lbl = (res.status && res.status.custom_server) || raw;
    showToast(`已切到专属服务器 ${lbl}（另一台粘贴连接码即可跟随）`);
    closeRelayModal();
  } finally {
    app.rmBusy = false;
    if (btn) btn.textContent = '应用';
    renderRelayModal();
  }
}

async function handleResetDefaultRelay() {
  if (app.rmBusy || app.meshBusy) return;
  app.rmBusy = true;
  renderRelayModal();
  try {
    const res = await apiPost('/api/hub/mesh/config', {
      peers: [],
      has_peers: true,
      restart: true,
    });
    if (res.status) {
      app.meshLastAdvSig = '';
      updateMeshState(res.status);
    }
    if (res.ok) {
      if ($('rmServerInput')) $('rmServerInput').value = '';
      showToast('已恢复默认公益节点');
      if (app.rmOpen) renderRelayModal();
    } else {
      showToast('恢复失败：' + (res.error || ''));
    }
  } finally {
    app.rmBusy = false;
    renderRelayModal();
  }
}

// Render This PC & Settings views
function revealLocalPin(visible) {
  clearTimeout(app.pinHideTimer);
  $('btnLocalPin').setAttribute('aria-pressed', String(visible));
  $('localPinValue').textContent = visible ? (app.hostSnap?.pin || '未设置') : '点击查看';
  app.pinHideTimer = visible ? setTimeout(() => revealLocalPin(false), 30000) : null;
}

function renderHostViews() {
  const h = app.hostSnap;
  if (!h) return;
  $('swPairedOnly').checked = !!h.paired_only;
  $('localIdentity').textContent = h.peer_id ? `本机指纹 ${h.peer_id.slice(0, 16)}` : '';
  const grants = $('trustedDevices');
  const signature = JSON.stringify(h.grants || []);
  if (signature !== grants.dataset.signature) {
    grants.dataset.signature = signature;
    grants.innerHTML = (h.grants || []).map(g => `
      <div class="set-row">
        <div class="set-info"><div class="set-title">${escHtml(g.name)}</div>
        <div class="set-desc">${escHtml(g.id.slice(0, 16))}</div></div>
        <button data-revoke="${escHtml(g.id)}" class="btn btn-danger xs">撤销授权</button>
      </div>`).join('') || '<div class="set-row set-desc">暂无授权</div>';
  }
  $('personalRelayState').textContent = h.lan_and_vpn_only ? '仅局域网' : (h.relay?.address || '可选');
  if ($('relayAddress').dataset.saved !== (h.relay?.address || '')) {
    $('relayAddress').dataset.saved = h.relay?.address || '';
    $('relayAddress').value = h.relay?.address || '';
    $('relayIdentity').value = h.relay?.id || '';
  }

  $('sbLocalIp').textContent = h.lan_ip ? formatHostPort(h.lan_ip, h.port) : h.hostname;
  $('sbBrandBox').title = `${h.hostname} · 点击复制本机地址`;
  if (app.pinHideTimer) $('localPinValue').textContent = h.pin || '未设置';
  $('btnLocalEncoder').classList.toggle('hidden', !!h.ffmpeg_path);
  $('btnInstallEncoder').classList.toggle('hidden', !!h.ffmpeg_path);
  const inCount = (h.sessions || []).length;
  const dot = $('sbThisPCDot');
  if (dot) {
    if (h.port_conflict) {
      dot.className = 'nav-dot';
    } else if (inCount > 0) {
      dot.className = 'nav-dot green';
    } else {
      dot.className = 'nav-dot hidden';
    }
  }

  if ($('tpHostname')) $('tpHostname').textContent = h.hostname || '--';
  const otherIps = (h.lan_ips || []).filter((ip) => ip !== h.lan_ip);
  if ($('tpExtraIps')) {
    $('tpExtraIps').textContent = otherIps.length
      ? `${h.lan_ip}:${h.port} · ${otherIps.map((ip) => `${ip}:${h.port}`).join(' · ')}`
      : `${h.lan_ip}:${h.port}`;
  }
  if (app.cmOpen) renderConnectModal();

  // Port conflict banner (crucial for diagnosing port jumps like 49307!)
  const portAlert = $('tpPortAlert');
  if (h.port_conflict) {
    portAlert.classList.remove('hidden');
    $('tpPortAlertText').textContent = `默认端口 ${h.expected_port || 9477} 已被其他程序占用，当前临时监听端口 ${h.port}。请关闭旧版远程软件后重启 AirPane 以恢复固定端口与自动发现。`;
  } else {
    portAlert.classList.add('hidden');
  }

  if (document.activeElement !== $('tpPinInput')) {
    $('tpPinInput').value = h.pin || '';
  }
  $('tpRecvDir').textContent = h.receive_dir || '';
  $('tpRecvDir').title = h.receive_dir || '';

  $('swAllowControl').checked = !!h.allow_control;
  $('swAllowPreview').checked = !!h.allow_preview;
  $('swAutoPrivacy').checked = !!h.auto_privacy_screen;
  $('swAudio').checked = !!h.audio_enabled;
  if ($('swLanAndVpnOnly')) $('swLanAndVpnOnly').checked = !!h.lan_and_vpn_only;
  $('swElevatedTask').checked = !!h.elevated_task;
  if (!$('swStandby').disabled) $('swStandby').checked = !!h.standby;
  $('swPreventSleep').checked = !!h.prevent_sleep;

  $('btnTpPrivacyTest').textContent = h.privacy_screen ? '关闭隐私屏' : '测试 5 秒';

  const sess = h.sessions || [];
  $('btnTpDisconnectAll').classList.toggle('hidden', sess.length === 0);
  $('tpSessionsSummary').textContent = sess.length
    ? sess.map((s) => `${s.remote_addr} (屏 #${s.display_id})`).join(' · ')
    : '当前无控制端连入';

  const caps = h.caps || {};
  const hwParts = [];
  if (caps.backend_label) hwParts.push(caps.backend_label);
  if (caps.has_hevc) hwParts.push('H.265');
  hwParts.push(`${(h.displays || []).length} 块屏幕`);
  hwParts.push(`守护内存 ${(h.host_mem_mb || 0).toFixed(1)} MB`);
  $('tpHardwareLine').textContent = h.ffmpeg_path ? hwParts.join(' · ')
    : '共享本机桌面需要 FFmpeg。可下载 Gyan Windows 版（约 114 MB），也可将 ffmpeg.exe 放在程序旁边后重新检测。';

  const inst = h.app_install || {};
  const fully = inst.installed_in_local_appdata && inst.has_desktop_shortcut && inst.has_start_menu_shortcut;
  $('installStatusText').textContent = fully
    ? '已安装到 %LOCALAPPDATA%\\AirPane，并创建桌面与开始菜单图标'
    : '绿色单文件运行中 · 可一键创建桌面与开始菜单图标（无需管理员权限）';
}

async function saveHostConfig(extraMsg) {
  const res = await apiPost('/api/hub/host/config', {
    pin: $('tpPinInput').value.trim(),
    allow_control: $('swAllowControl').checked,
    allow_preview: $('swAllowPreview').checked,
    paired_only: $('swPairedOnly').checked,
    auto_privacy_screen: $('swAutoPrivacy').checked,
    audio_enabled: $('swAudio').checked,
    lan_and_vpn_only: $('swLanAndVpnOnly') ? $('swLanAndVpnOnly').checked : false,
    prevent_sleep: $('swPreventSleep').checked,
    receive_dir: app.hostSnap ? app.hostSnap.receive_dir : '',
  });
  if (res.host) app.hostSnap = res.host;
  renderHostViews();
  if (extraMsg) showToast(extraMsg);
}

// Built-in EasyTier Mesh VPN UI (collapsed inside Settings -> General; everyday flow is in #connectModal)
function updateMeshState(st) {
  if (!st) return;
  const prevRunning = app.meshPrevRunning;
  const prevPeers = app.meshPrevPeerCount;
  const curPeers = Array.isArray(st.peers) ? st.peers.length : 0;
  app.meshState = st;
  app.meshPrevRunning = !!st.running;
  app.meshPrevPeerCount = curPeers;

  renderMeshSidebarBadge();
  renderMeshReconnectBanner();
  renderMeshView();
  if (app.cmOpen) renderConnectModal();
  if (app.rmOpen) renderRelayModal();
  if (app.view === 'device') renderDeviceStage();

  // Keep fast polling while downloading / verifying / extracting / starting
  const activeStage = ['checking', 'downloading', 'verifying', 'extracting', 'starting'].includes(st.stage);
  if (activeStage && !app.meshPollTimer) {
    beginMeshStatusPoll();
  }

  // When mesh transitions to running or a new peer joins, refresh local endpoints & auto-discover remote AirPane!
  if ((!prevRunning && st.running) || (st.running && curPeers > prevPeers)) {
    setTimeout(() => {
      refreshState(true);
      runDiscover();
    }, 900);
  }
}

function renderMeshSidebarBadge() {
  const st = app.meshState;
  const dot = $('sbMeshDot');
  if (!dot) return;
  if (!st) {
    dot.className = 'nav-dot hidden';
    return;
  }
  const activeDl = ['checking', 'downloading', 'verifying', 'extracting', 'starting'].includes(st.stage);
  if (st.running) {
    dot.className = 'nav-dot green';
    dot.title = '跨网互通已开启';
  } else if (activeDl) {
    dot.className = 'nav-dot accent';
    dot.title = '正在准备跨网组件';
  } else if (st.stage === 'needs_auth' || st.stage === 'error') {
    dot.className = 'nav-dot';
    dot.title = st.stage === 'needs_auth' ? '跨网连接待授权恢复' : '跨网连接异常';
  } else {
    dot.className = 'nav-dot hidden';
    dot.title = '';
  }
}

function renderMeshView() {
  const st = app.meshState;
  if (!st) return;
  const cfg = st.config || {};
  const peers = Array.isArray(st.peers) ? st.peers : [];
  const activeDl = ['checking', 'downloading', 'verifying', 'extracting'].includes(st.stage);
  const isStarting = st.stage === 'starting';
  const busy = activeDl || isStarting || app.meshBusy;
  const port = (app.hostSnap && app.hostSnap.port) || 9477;

  // Compact summary tag on the collapsed <details> row
  if ($('meshCompSummary')) {
    if (st.running) {
      $('meshCompSummary').textContent = peers.length > 0
        ? `已连通 · ${peers.length}台`
        : (st.virtual_ip ? '已开启' : '连接中');
    } else if (activeDl) {
      $('meshCompSummary').textContent = `下载中 ${st.percent || 0}%`;
    } else if (isStarting) {
      $('meshCompSummary').textContent = '启动中';
    } else if (st.stage === 'needs_auth') {
      $('meshCompSummary').textContent = '待授权';
    } else if (st.stage === 'error') {
      $('meshCompSummary').textContent = '异常';
    } else {
      $('meshCompSummary').textContent = st.installed ? '未开启' : '按需启用';
    }
  }

  if ($('meshAdvStatusDesc')) {
    if (st.running) {
      $('meshAdvStatusDesc').textContent = peers.length > 0
        ? `已互通 ${peers.length} 台设备（${st.direct_count > 0 ? '点对点直连' : '节点中转'}）`
        : (st.virtual_ip ? '已开启，等待其他电脑加入同一连接码或暗号' : '正在分配虚拟地址...');
    } else if (activeDl) {
      $('meshAdvStatusDesc').textContent = `${st.message || '正在下载 EasyTier...'} (${st.percent || 0}%)`;
    } else if (st.stage === 'needs_auth') {
      $('meshAdvStatusDesc').textContent = '已绑定过设备，点「开启」或直接点离线设备即可连回';
    } else {
      $('meshAdvStatusDesc').textContent = '平时直接点左侧「连接新电脑」即可自动管理';
    }
  }

  $('btnMeshStart')?.classList.toggle('hidden', !!st.running);
  if ($('btnMeshStart')) {
    $('btnMeshStart').disabled = busy;
    $('btnMeshStart').textContent = st.stage === 'needs_auth' ? '连回' : (st.installed ? '开启' : '下载并开启');
  }
  $('btnMeshStop')?.classList.toggle('hidden', !st.running);
  if ($('btnMeshStop')) $('btnMeshStop').disabled = busy;
  $('btnMeshRotate')?.classList.toggle('hidden', !(cfg.network_name && cfg.network_secret));
  if ($('btnMeshRotate')) $('btnMeshRotate').disabled = busy;

  // Error / relay warning inside advanced panel
  const showRelayWarn = !!(st.running && !st.virtual_ip && st.relay_warning);
  const showErr = (st.stage === 'error' && (st.error || st.message)) || showRelayWarn;
  $('meshAdvErrWrap')?.classList.toggle('hidden', !showErr);
  if (showErr) {
    if ($('meshAdvErrBox')) {
      $('meshAdvErrBox').textContent = showRelayWarn
        ? st.relay_warning
        : `${st.message || '操作失败'}${st.error ? '：' + st.error : ''}`;
    }
    $('btnMeshErrRefreshPeers')?.classList.toggle('hidden', !showRelayWarn || !!st.custom_relay);
    if ($('btnMeshErrRefreshPeers')) $('btnMeshErrRefreshPeers').disabled = busy;
    $('btnMeshErrImport')?.classList.toggle('hidden', !!st.installed || showRelayWarn);
    const showLog = !!st.last_log;
    $('meshAdvLogBox')?.classList.toggle('hidden', !showLog);
    if (showLog && $('meshAdvLogBox')) $('meshAdvLogBox').textContent = st.last_log;
  }

  if ($('meshVipVal')) {
    $('meshVipVal').textContent = st.running ? (st.virtual_ip ? `${st.virtual_ip}:${port}` : '分配中...') : '未分配';
  }
  $('btnMeshCopyVip')?.classList.toggle('hidden', !(st.running && st.virtual_ip));

  if ($('swMeshAutoStart')) $('swMeshAutoStart').checked = !!cfg.auto_start;
  if ($('meshAutoStartDesc')) {
    $('meshAutoStartDesc').textContent = (cfg.auto_start && st.elevated_task)
      ? '已配好高权限守护，重启电脑会静默自动连回（免弹窗）'
      : '打开 AirPane 后自动使用当前口令恢复连接';
  }

  if ($('meshCompTitle')) {
    $('meshCompTitle').textContent = st.installed
      ? `EasyTier 独立组件（${st.version || '已安装'}）`
      : 'EasyTier 独立组件（尚未下载）';
  }
  if ($('meshCompDesc')) {
    $('meshCompDesc').textContent = st.installed
      ? '已就绪，作为独立后台进程运行'
      : '约 31 MB，下载慢可手动导入官方 zip';
  }
  if ($('btnMeshDlUpdate')) {
    $('btnMeshDlUpdate').textContent = st.installed ? '更新' : '下载';
    $('btnMeshDlUpdate').disabled = busy;
  }
  if ($('btnMeshImportZip')) $('btnMeshImportZip').disabled = busy;
  if ($('btnMeshFetchPeers')) $('btnMeshFetchPeers').disabled = busy;
  $('meshOpenDirWrap')?.classList.toggle('hidden', !st.installed);
  $('btnMeshUninstall')?.classList.toggle('hidden', !st.installed);
  if ($('btnMeshUninstall')) $('btnMeshUninstall').disabled = busy;

  if ($('meshRelayDesc')) {
    $('meshRelayDesc').textContent = (st.custom_relay && st.custom_server)
      ? `当前：专属 ${st.custom_server} · 另一台粘贴连接码或输 暗号@${st.custom_server} 即可跟随`
      : '当前：默认公益节点 · 支持只填 IP 自动补 UDP/TCP 11010';
  }

  // Sync advanced inputs only when user is not actively typing in them
  const advSig = JSON.stringify([cfg.network_name || '', cfg.network_secret || '', (cfg.peers || []).join(', '), cfg.custom_ipv4 || '']);
  const focusedId = document.activeElement && document.activeElement.id;
  const editingAdv = ['meshAdvName', 'meshAdvSecret', 'meshAdvPeers', 'meshAdvIPv4'].includes(focusedId);
  if (!editingAdv && app.meshLastAdvSig !== advSig) {
    app.meshLastAdvSig = advSig;
    if ($('meshAdvName')) $('meshAdvName').value = cfg.network_name || '';
    if ($('meshAdvSecret')) $('meshAdvSecret').value = cfg.network_secret || '';
    if ($('meshAdvPeers')) $('meshAdvPeers').value = (cfg.peers || []).join(', ');
    if ($('meshAdvIPv4')) $('meshAdvIPv4').value = cfg.custom_ipv4 || '';
  }
}

function beginMeshStatusPoll() {
  clearInterval(app.meshPollTimer);
  app.meshPollTimer = setInterval(async () => {
    try {
      const res = await apiGet('/api/hub/mesh/status');
      if (res && res.status) {
        updateMeshState(res.status);
        const st = res.status.stage;
        if (!['checking', 'downloading', 'verifying', 'extracting', 'starting'].includes(st)) {
          clearInterval(app.meshPollTimer);
          app.meshPollTimer = null;
        }
      }
    } catch (_) {
      clearInterval(app.meshPollTimer);
      app.meshPollTimer = null;
    }
  }, 350);
}

async function refreshMeshStatus(force = false) {
  try {
    const res = await apiGet('/api/hub/mesh/status' + (force ? '?refresh=1' : ''));
    if (res && res.status) updateMeshState(res.status);
  } catch (_) {}
}

async function handleMeshStart() {
  if (app.meshBusy) return;
  const st = app.meshState;
  const needDl = !(st && st.installed);
  app.meshBusy = true;
  renderMeshView();
  try {
    if (!needDl && st && !st.elevated_daemon) {
      showToast('请在弹出的系统权限窗口点「是」...');
    }
    const res = await apiPost('/api/hub/mesh/start', {});
    if (res.status) updateMeshState(res.status);
    if (res.downloading) {
      showToast('正在从官方下载 EasyTier 组件，完成后将自动启动...');
      beginMeshStatusPoll();
    } else if (res.ok) {
      showToast('跨网自动互通已开启，正在发现设备...');
      setTimeout(() => { refreshState(true); runDiscover(); }, 1200);
    } else if (res.error) {
      showToast(res.error);
    }
  } finally {
    app.meshBusy = false;
    renderMeshView();
  }
}

async function handleMeshStop() {
  if (app.meshBusy) return;
  app.meshBusy = true;
  renderMeshView();
  try {
    const res = await apiPost('/api/hub/mesh/stop', {});
    if (res.status) updateMeshState(res.status);
    showToast(res.ok ? '已暂停跨网连接' : ('暂停失败：' + (res.error || '')));
    refreshState(true);
  } finally {
    app.meshBusy = false;
    renderMeshView();
  }
}

async function readSystemClipboardText() {
  if (window.hubReadClipboard) {
    try {
      const s = await window.hubReadClipboard();
      if (typeof s === 'string') return s.trim();
    } catch (_) {}
  }
  if (navigator.clipboard && navigator.clipboard.readText) {
    try {
      return (await navigator.clipboard.readText()).trim();
    } catch (_) {}
  }
  return '';
}

async function handleMeshImportZip() {
  if (!window.hubPickZipFile) {
    showToast('当前窗口不支持本地文件选择');
    return;
  }
  const zipPath = await window.hubPickZipFile();
  if (!zipPath) return;
  app.meshBusy = true;
  renderMeshView();
  showToast('正在校验并导入本地 EasyTier 压缩包...');
  try {
    const res = await apiPost('/api/hub/mesh/import', { zip_path: zipPath });
    if (res.status) updateMeshState(res.status);
    if (res.ok) {
      showToast(`导入成功（EasyTier ${res.version || ''}），现在可以点「一键开启组网」`);
    } else {
      showToast('导入失败：' + (res.error || ''));
    }
  } finally {
    app.meshBusy = false;
    renderMeshView();
  }
}

// Auto-Updater UI
function fmtUpdSpeed(bps) {
  if (!bps || bps <= 0) return '';
  if (bps < 1024 * 1024) return (bps / 1024).toFixed(0) + ' KB/s';
  return (bps / (1024 * 1024)).toFixed(1) + ' MB/s';
}

function renderUpdateUI(info, prog) {
  if (info) app.updateInfo = info;
  const u = app.updateInfo;
  const title = $('updStatusTitle');
  const summary = $('updSummaryText');
  const extra = $('updExtraArea');
  const notesBox = $('updNotesBox');
  const btnApply = $('btnApplyUpdate');
  const sbBadge = $('sbUpdateBadge');

  let showExtra = false;
  const verBtn = $('sbVersionBtn');
  if (u) {
    if (u.has_update) {
      title.textContent = `发现新版本 v${u.latest_version}`;
      const mb = u.asset_size ? ` (${(u.asset_size / (1024 * 1024)).toFixed(1)} MB)` : '';
      summary.textContent = `当前 v${u.current_version} → 最新 v${u.latest_version}${mb}，支持 SHA-256 校验后自动重启更新`;
      btnApply.classList.remove('hidden');
      sbBadge?.classList.remove('hidden');
      $('tabAboutDot')?.classList.remove('hidden');
      if (verBtn) {
        verBtn.textContent = `v${u.latest_version} 可更新`;
        verBtn.classList.add('has-update');
        verBtn.title = `发现新版本 v${u.latest_version}，点击前往立即更新`;
      }
      if (u.release_notes) {
        notesBox.textContent = u.release_notes.trim();
        notesBox.classList.remove('hidden');
        showExtra = true;
      } else {
        notesBox.classList.add('hidden');
      }
    } else {
      title.textContent = `已是最新版本 v${u.current_version}`;
      summary.textContent = '后续有新版本发布时，点检查更新即可原地自动升级';
      btnApply.classList.add('hidden');
      sbBadge?.classList.add('hidden');
      $('tabAboutDot')?.classList.add('hidden');
      notesBox.classList.add('hidden');
      if (verBtn) {
        verBtn.textContent = `v${u.current_version || app.currentVersion}`;
        verBtn.classList.remove('has-update');
        verBtn.title = '版本与更新';
      }
    }
  }

  if (prog) {
    const active = ['checking', 'downloading', 'verifying', 'applying', 'restarting'].includes(prog.stage);
    app.updateActive = active;
    const wrap = $('updProgWrap');
    if (active || prog.stage === 'error') {
      wrap.classList.remove('hidden');
      showExtra = true;
      $('updProgFill').style.width = `${prog.percent || 0}%`;
      $('updProgMsg').textContent = prog.stage === 'error' ? (`更新失败：${prog.error || prog.message}`) : (prog.message || '处理中...');
      const sp = prog.speed_bps > 0 ? ` · ${fmtUpdSpeed(prog.speed_bps)}` : '';
      $('updProgSpeed').textContent = prog.stage === 'error' ? '失败' : `${prog.percent || 0}%${sp}`;
    } else {
      wrap.classList.add('hidden');
    }
    $('btnApplyUpdate').disabled = active;
    $('btnCheckUpdate').disabled = active;
  }
  extra.classList.toggle('hidden', !showExtra);
}

function beginUpdateStatusPoll() {
  clearInterval(app.updatePollTimer);
  app.updatePollFails = 0;
  app.updatePollTimer = setInterval(async () => {
    try {
      const st = await apiGet('/api/hub/update/status');
      app.updatePollFails = 0;
      if (st.current_version) app.currentVersion = st.current_version;
      renderUpdateUI(st.info, st.progress);
      const stage = st.progress && st.progress.stage;
      if (stage === 'restarting') {
        clearInterval(app.updatePollTimer);
        showToast('更新完成，正在自动重启 AirPane...');
      } else if (stage === 'error' || stage === 'idle') {
        clearInterval(app.updatePollTimer);
      }
    } catch (_) {
      app.updatePollFails++;
      if (app.updatePollFails >= 6) {
        clearInterval(app.updatePollTimer);
        app.updateActive = false;
        $('btnApplyUpdate').disabled = false;
        $('btnCheckUpdate').disabled = false;
      }
    }
  }, 250);
}

async function syncUpdateStatusOnBoot() {
  try {
    const st = await apiGet('/api/hub/update/status');
    if (st.current_version) {
      app.currentVersion = st.current_version;
      if (!st.info) $('updStatusTitle').textContent = `AirPane v${st.current_version}`;
    }
    renderUpdateUI(st.info, st.progress);
    const stage = st.progress && st.progress.stage;
    if (['checking', 'downloading', 'verifying', 'applying'].includes(stage)) {
      beginUpdateStatusPoll();
    }
  } catch (_) {}
}

async function checkForUpdates(silent = false) {
  if (app.updateActive) return;
  if (!silent) $('btnCheckUpdate').disabled = true;
  try {
    const res = await apiPost('/api/hub/update/check', {});
    if (!res.ok) {
      if (!silent) showToast('检查更新失败：' + (res.error || '无法连接 GitHub'));
      return;
    }
    renderUpdateUI(res.info, res.progress);
    if (!silent) {
      showToast(res.info && res.info.has_update
        ? `发现新版本 v${res.info.latest_version}`
        : '当前已是最新版本');
    }
  } catch (e) {
    if (!silent) showToast('检查更新失败：' + e.message);
  } finally {
    if (!silent && !app.updateActive) $('btnCheckUpdate').disabled = false;
  }
}

async function startAutoUpdate() {
  const res = await apiPost('/api/hub/update/apply', { force: false });
  if (!res.ok) {
    showToast('启动更新失败：' + (res.error || ''));
    return;
  }
  showToast('正在后台下载并校验新版本...');
  beginUpdateStatusPoll();
}

async function refreshState(force = false) {
  const gen = app.discoverGen;
  try {
    const data = await apiGet('/api/hub/state' + (force ? '?refresh=1' : ''));
    if (gen !== app.discoverGen) return;
    app.hostSnap = data.host;
    if (data.mesh) updateMeshState(data.mesh);
    app.savedDevices = data.devices || [];
    app.outgoing = data.outgoing || [];
    if (data.current_version && !app.currentVersion) {
      app.currentVersion = data.current_version;
      if (!app.updateInfo) $('updStatusTitle').textContent = `AirPane v${data.current_version}`;
      if ($('sbVersionBtn') && !(app.updateInfo && app.updateInfo.has_update)) {
        $('sbVersionBtn').textContent = `v${data.current_version}`;
      }
    }
    rebuildMergedDevices(null);
    renderSidebarDevices();
    renderHostViews();
    if (app.view === 'device') renderDeviceStage();
  } catch (_) {}
}

async function runDiscover(clearDismissed = false, background = false) {
  if (clearDismissed && app.dismissedLiveIds) app.dismissedLiveIds.clear();
  if (app.discoverPromise) {
    if (!clearDismissed) return app.discoverPromise;
    await app.discoverPromise;
    if (app.discoverPromise) return app.discoverPromise;
  }
  app.discoverPromise = scanDevices(background);
  try {
    await app.discoverPromise;
  } finally {
    app.discoverPromise = null;
  }
}

async function scanDevices(background) {
  const gen = app.discoverGen;
  const startedAt = Date.now();
  const ic = $('scanIcon');
  if (!background) ic.classList.add('spinning');
  try {
    const res = await apiPost('/api/hub/discover' + (background ? '?background=1' : ''), {});
    if (gen !== app.discoverGen) return;
    app.savedDevices = res.saved || app.savedDevices;
    app.outgoing = res.outgoing || app.outgoing;
    if (res.probes) {
      const now = Date.now();
      Object.entries(res.probes).forEach(([id, pr]) => {
        const old = app.probeCache.get(id);
        if (old?._ts > startedAt) return;
        // Background checks omit the PIN. Keep a verified preview and its
        // original expiry time until the route or identity actually changes.
        if (background && pr.online && pr.need_pin && !pr.error_code && old?.online &&
            old.active_addr === pr.active_addr && old.hostname === pr.hostname) return;
        pr._ts = now;
        app.probeCache.set(id, pr);
      });
    }
    rebuildMergedDevices(res.live || []);
    renderSidebarDevices();
    if (app.view === 'device') {
      renderDeviceStage();
      if (background) return;
      const sel = getSelectedDevice();
      const fresh = sel && res.probes && res.probes[sel.id];
      if (!fresh) {
        probeSelectedDevice(false);
      } else if (fresh.online && fresh.auth_ok && fresh.info && fresh.info.allow_preview) {
        loadHeroThumbnail(sel, false);
      }
    }
  } catch (_) {
    if (!background) showToast('刷新失败，请稍后重试');
  } finally {
    ic.classList.remove('spinning');
  }
}

function bindEvents() {
  $('btnCmInvite').addEventListener('click', async () => {
    try {
      const res = await apiPost('/api/hub/invite', {});
      copyTextSafe(res.code);
      setCmMessage('ok', '已复制配对码。请在另一台电脑粘贴，10 分钟内可用一次。');
    } catch (_) {
      setCmMessage('err', '生成配对码失败，请重试');
    }
  });
  $('trustedDevices').addEventListener('click', async event => {
    const id = event.target.dataset.revoke;
    if (!id) return;
    const res = await apiPost('/api/hub/revoke', { id });
    showToast(res.ok ? '已撤销授权并断开该电脑的远控会话' : '撤销失败，请重试');
    await refreshState();
  });
  const saveRelay = async (clear) => {
    const config = clear ? {} : {
      address: $('relayAddress').value.trim(),
      id: $('relayIdentity').value.trim().toLowerCase(),
      key: $('relayKey').value.trim(),
    };
    if (!clear && !config.address) return showToast('请填写中继地址');
    const res = await apiPost('/api/hub/relay', config);
    if (!res.ok) return showToast(res.error);
    $('relayKey').value = '';
    delete $('relayAddress').dataset.saved;
    await refreshState(true);
    showToast(clear ? '已停用个人中继' : '已保存中继配置');
  };
  $('btnSaveRelay').addEventListener('click', () => saveRelay(false));
  $('btnClearRelay').addEventListener('click', () => saveRelay(true));
  $('swPairedOnly').addEventListener('change', () => saveHostConfig());
  $('deviceSearch').addEventListener('input', () => renderSidebarDevices(true));
  $('deviceSearch').addEventListener('keydown', (event) => {
    if (event.key !== 'Enter') return;
    const first = $('deviceList').querySelector('.dev-item');
    if (first) first.click();
  });
  $('btnLocalPin').addEventListener('click', () => revealLocalPin(!app.pinHideTimer));
  $('btnLocalEncoder').addEventListener('click', () => {
    switchView('settings', 'about');
    $('btnInstallEncoder').scrollIntoView({ block: 'center' });
  });
  $('btnInstallEncoder').addEventListener('click', async () => {
    if (app.encoderBusy) return;
    app.encoderBusy = true;
    const button = $('btnInstallEncoder');
    button.disabled = $('btnRecheckEncoder').disabled = true;
    button.textContent = '下载并校验中…';
    try {
      const result = await apiPost('/api/hub/host/install-encoder', {});
      if (!result.ok) {
        showToast(result.error || '下载失败，请重试');
        return;
      }
      app.hostSnap = result.host;
      renderHostViews();
      showToast('本机桌面组件已就绪');
    } catch (_) {
      showToast('下载中断，请重试');
    } finally {
      app.encoderBusy = false;
      button.disabled = $('btnRecheckEncoder').disabled = false;
      button.textContent = '下载安装';
    }
  });
  $('btnRecheckEncoder').addEventListener('click', async () => {
    const button = $('btnRecheckEncoder');
    button.disabled = true;
    button.textContent = '检测中…';
    try {
      const result = await apiPost('/api/hub/host/caps-reprobe', {});
      app.hostSnap = result.host;
      renderHostViews();
      showToast(result.host.ffmpeg_path ? '已检测到桌面组件' : '未找到 ffmpeg.exe，请检查存放位置');
    } catch (_) {
      showToast('检测失败，请稍后重试');
    } finally {
      button.disabled = false;
      button.textContent = '重新检测';
    }
  });
  $('btnRescan').addEventListener('click', () => runDiscover(true));
  $('btnAddDevice').addEventListener('click', () => openConnectModal('code'));
  $('btnSidebarConnect')?.addEventListener('click', () => openConnectModal('code'));
  $('btnEmptyConnect')?.addEventListener('click', () => openConnectModal('code'));
  $('btnMeshQuickResume')?.addEventListener('click', handleMeshStart);

  $('navSettings')?.addEventListener('click', () => { switchView('settings'); refreshState(true); refreshMeshStatus(false); });
  $('sbVersionBtn')?.addEventListener('click', () => { switchView('settings', 'about'); refreshState(true); });
  document.querySelectorAll('.set-tab').forEach((btn) => {
    btn.addEventListener('click', () => {
      switchSettingsTab(btn.dataset.tab);
      refreshState(false);
    });
  });
  $('sbBrandBox')?.addEventListener('click', () => {
    if (!app.hostSnap) return;
    copyTextSafe(`${app.hostSnap.lan_ip}:${app.hostSnap.port}`);
    showToast(`已复制本机地址 ${app.hostSnap.lan_ip}:${app.hostSnap.port}`);
  });

  // Global Esc closes active modal or overflow menu
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    if (app.rmOpen) { closeRelayModal(); return; }
    if (app.cmOpen) { closeConnectModal(); return; }
    if ($('detailModal') && !$('detailModal').classList.contains('hidden')) {
      $('detailModal').classList.add('hidden');
      return;
    }
    if ($('editModal') && !$('editModal').classList.contains('hidden')) {
      $('editModal').classList.add('hidden');
      return;
    }
    closeMoreMenu();
  });

  $('btnThemeDark')?.addEventListener('click', () => applyTheme('dark'));
  $('btnThemeLight')?.addEventListener('click', () => applyTheme('light'));
  $('btnThemeBebop')?.addEventListener('click', () => applyTheme('bebop'));
  $('btnSetHideTray').addEventListener('click', () => window.hubCloseToTray && window.hubCloseToTray());

  // Overflow menu
  $('btnDevMore').addEventListener('click', (e) => {
    e.stopPropagation();
    $('devMoreMenu').classList.toggle('hidden');
  });
  document.addEventListener('click', closeMoreMenu);

  $('btnDevRefresh').addEventListener('click', async () => {
    await probeSelectedDevice(true);
    showToast('已刷新设备状态与预览');
  });

  $('menuFav').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev) return;
    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias: dev.alias, hostname: dev.hostname, addr: dev.addr, pin: dev.pin, mac: dev.mac,
      favorite: !dev.favorite, gpu: dev.gpu, backend_label: dev.backendLabel, display_count: dev.displayCount,
    });
    if (res.devices) app.savedDevices = res.devices;
    if (res.device && res.device.id) app.selectedId = res.device.id;
    rebuildMergedDevices(null);
    renderSidebarDevices(true);
    renderDeviceStage();
    showToast(!dev.favorite ? '已置顶收藏' : '已取消收藏');
  });
  $('menuDetail')?.addEventListener('click', () => {
    const dev = getSelectedDevice();
    if (dev) openDetailModal(dev);
  });
  $('btnDetailClose')?.addEventListener('click', () => $('detailModal')?.classList.add('hidden'));
  $('btnDetailEdit')?.addEventListener('click', () => {
    $('detailModal')?.classList.add('hidden');
    const dev = getSelectedDevice();
    if (dev) openEditModal(dev);
  });
  $('detailModal')?.addEventListener('click', (e) => {
    if (e.target === $('detailModal')) $('detailModal').classList.add('hidden');
  });
  $('menuEdit').addEventListener('click', () => {
    const dev = getSelectedDevice();
    if (dev) openEditModal(dev);
  });
  $('menuWOL').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev || !dev.mac) return;
    const r = await apiPost('/api/hub/wol', { mac: dev.mac });
    showToast(r.ok ? `已向 ${dev.alias} 发送远程开机指令` : ('唤醒失败：' + (r.error || '')));
  });
  $('menuWindowsLogin').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev?.saved) return;
    const res = await apiPost('/api/hub/windows-login', { id: dev.id, addr: dev.addr });
    if (!res.ok) showToast(res.error);
  });
  $('menuDel').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev) return;
    // Bump discoverGen so any in-flight discover/probe cannot backfill stale error cache for this device!
    app.discoverGen++;
    if (dev.saved) {
      const res = await apiPost('/api/hub/devices/delete', { id: dev.id });
      app.savedDevices = res.devices || [];
    }
    app.probeCache.delete(dev.id);
    app.dismissedLiveIds.add(dev.id.toLowerCase());
    if (dev.mac) app.liveByKey.delete('mac:' + dev.mac.toLowerCase());
    if (dev.hostname) app.liveByKey.delete('host:' + dev.hostname.toLowerCase());
    if (dev.addr) app.liveByKey.delete('addr:' + normAddr(dev.addr));
    (dev.endpoints || []).forEach((ep) => {
      if (ep && ep.addr) app.liveByKey.delete('addr:' + normAddr(ep.addr));
    });
    app.lastMonitorsSig = '';
    rebuildMergedDevices(null);
    renderSidebarDevices(true);
    renderDeviceStage();
    showToast('已从列表移除');
  });

  // Hero & Dock Actions
  $('btnHeroEnter').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, fromHero: true }));
  $('btnHeroDisconnect')?.addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev) return;
    for (const session of getOutgoingForDevice(dev)) {
      const r = await apiPost('/api/hub/session/close', { id: session.id });
      app.outgoing = r.outgoing || [];
    }
    renderSidebarDevices(true);
    renderDeviceStage();
    showToast('已断开远程控制');
  });
  $('btnActFiles').addEventListener('click', () => triggerDeviceAction({ type: 'files', dir: 'desktop' }));
  $('btnActViewOnly').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: 'office', viewOnly: true }));
  $('btnActPrivacy').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, privacyScreen: true }));

  // Inline PIN & Diagnostic actions
  $('btnInlinePinVerify').addEventListener('click', verifyInlinePinAndConnect);
  $('inlinePinInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') verifyInlinePinAndConnect(); });
  $('btnDiagMesh')?.addEventListener('click', () => openConnectModal('code'));
  $('btnDiagRetry').addEventListener('click', async () => {
    showToast('正在重新检测...');
    await runDiscover(true);
  });

  // Edit Modal
  $('btnEditCancel').addEventListener('click', () => $('editModal').classList.add('hidden'));
  $('btnEditSave').addEventListener('click', saveEditModal);
  ['editAlias', 'editPin', 'editAddr'].forEach((id) => {
    $(id).addEventListener('keydown', (e) => {
      if (e.key === 'Enter') saveEditModal();
      if (e.key === 'Escape') $('editModal').classList.add('hidden');
    });
  });

  // Unified 2-Click Connect Modal
  $('btnCmClose')?.addEventListener('click', closeConnectModal);
  $('connectModal')?.addEventListener('click', (e) => {
    if (e.target === $('connectModal')) closeConnectModal();
  });
  document.querySelectorAll('[data-cm-tab]').forEach((btn) => {
    btn.addEventListener('click', () => {
      setCmMessage('', '');
      switchConnectTab(btn.dataset.cmTab);
      setTimeout(() => {
        if (app.cmTab === 'phrase') $('cmPhraseInput')?.focus();
        else $('cmInput')?.focus();
      }, 30);
    });
  });
  $('cmInput')?.addEventListener('input', () => {
    $('cmPinInput').value = '';
    if (app.cmMsg && app.cmMsg.type === 'err') setCmMessage('', '');
    updateConnectInputPreview();
  });
  $('cmInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') handleConnectSubmit('session');
  });
  $('cmPinInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') handleConnectSubmit('session');
  });
  $('btnCmPaste')?.addEventListener('click', async () => {
    const txt = await readSystemClipboardText();
    if (!txt) {
      showToast('剪贴板为空，请先在另一台电脑复制连接码或地址');
      $('cmInput')?.focus();
      return;
    }
    $('cmInput').value = txt;
    $('cmPinInput').value = '';
    setCmMessage('', '');
    updateConnectInputPreview();
    $('cmInput')?.focus();
    const parsed = classifyConnectInput(txt);
    if (parsed.kind === 'phrase_server') {
      showToast(`已识别暗号与专属服务器 ${parsed.server}，点「启用暗号并连接」即可`);
    } else if (parsed.kind === 'mesh') {
      showToast(parsed.canTryLAN ? '已粘贴连接码，可以直接连接桌面' : '已粘贴连接码，点「开通异地连接」即可');
    } else if (parsed.kind === 'direct') {
      showToast(parsed.pin ? '已识别地址与 PIN，点「连接桌面」即可' : '已粘贴地址，请输入 PIN 后连接');
    }
  });
  $('btnCmConnect')?.addEventListener('click', () => handleConnectSubmit('session'));
  $('btnCmBind').addEventListener('click', () => handleConnectSubmit('session', true));
  $('btnCmFiles')?.addEventListener('click', () => handleConnectSubmit('files'));
  $('btnCmCopyCode')?.addEventListener('click', handleCopyShareCode);
  $('btnCmCopyLan')?.addEventListener('click', () => {
    if (!app.hostSnap) return;
    copyTextSafe(`${app.hostSnap.lan_ip}:${app.hostSnap.port}  PIN:${app.hostSnap.pin}`);
    showToast('已复制局域网地址与 PIN 码');
  });
  $('btnCmPhraseToggle')?.addEventListener('click', () => {
    const inp = $('cmPhraseInput');
    if (!inp) return;
    const reveal = inp.type === 'password';
    inp.type = reveal ? 'text' : 'password';
    $('btnCmPhraseToggle').textContent = reveal ? '隐藏' : '显示';
  });
  $('cmPhraseInput')?.addEventListener('input', () => {
    if (app.cmMsg && app.cmMsg.type === 'err') setCmMessage('', '');
    updatePassphraseHint();
  });
  $('cmPhraseInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') handlePassphraseJoin();
  });
  $('btnCmPhraseJoin')?.addEventListener('click', handlePassphraseJoin);
  $('btnCmRelayConfig')?.addEventListener('click', openRelayModal);
  $('btnCmRelayReset')?.addEventListener('click', handleResetDefaultRelay);
  $('btnMeshOpenRelay')?.addEventListener('click', openRelayModal);

  // Self-Hosted Relay Quick Setup Modal
  $('btnRmClose')?.addEventListener('click', closeRelayModal);
  $('relayModal')?.addEventListener('click', (e) => {
    if (e.target === $('relayModal')) closeRelayModal();
  });
  document.querySelectorAll('[data-rm-tab]').forEach((btn) => {
    btn.addEventListener('click', () => switchRelayTab(btn.dataset.rmTab));
  });
  $('rmServerInput')?.addEventListener('input', () => {
    renderRelayModal();
    clearTimeout(app.rmGuideTimer);
    app.rmGuideTimer = setTimeout(() => fetchRelayGuide(false), 260);
  });
  $('rmServerInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') handleApplyRelayServer();
  });
  $('chkRmWhitelist')?.addEventListener('change', () => fetchRelayGuide(false));
  $('btnRmRegenSec')?.addEventListener('click', () => {
    fetchRelayGuide(true);
    showToast('已生成新的随机中转密钥');
  });
  $('btnRmCopyCmd')?.addEventListener('click', () => {
    const cmd = currentRelayCmdText();
    if (!cmd) return;
    copyTextSafe(cmd);
    const label = app.rmTab === 'docker' ? 'Docker 命令' : (app.rmTab === 'bt' ? '宝塔启动命令' : 'Linux 一键部署命令');
    showToast(`已复制 ${label}`);
  });
  $('btnRmDlLinux')?.addEventListener('click', () => {
    const u = (app.rmGuide && app.rmGuide.linux_dl_url) || 'https://github.com/EasyTier/EasyTier/releases';
    apiPost('/api/hub/open-url', { url: u });
  });
  $('btnRmProbe')?.addEventListener('click', handleProbeRelayServer);
  $('btnRmApply')?.addEventListener('click', handleApplyRelayServer);
  $('btnRmResetDefault')?.addEventListener('click', handleResetDefaultRelay);
  $('btnCmMeshStop')?.addEventListener('click', async () => {
    await handleMeshStop();
    renderConnectModal();
  });
  $('btnCmCancelDl')?.addEventListener('click', async () => {
    await apiPost('/api/hub/mesh/cancel', {});
    showToast('已取消下载');
  });
  $('btnCmImportZip')?.addEventListener('click', handleMeshImportZip);
  $('btnCmEnableElev')?.addEventListener('click', async () => {
    showToast('请在弹出的系统授权 (UAC) 窗口点「是」...');
    const r = await apiPost('/api/hub/host/elevated-task', { enable: true });
    showToast(r.ok ? '已启用高权限开机自启（下次免弹窗自动在线）' : ('启用失败：' + (r.error || '')));
    await refreshState(true);
    await refreshMeshStatus(true);
    renderConnectModal();
  });

  // This PC Host Controls
  $('btnTpSavePin').addEventListener('click', () => {
    const v = $('tpPinInput').value.trim();
    if (!v) {
      showToast('连接 PIN 码不能为空，已保留原 PIN 码');
      if (app.hostSnap) $('tpPinInput').value = app.hostSnap.pin || '';
      return;
    }
    saveHostConfig('PIN 码已更新');
  });
  $('btnTpOpenRecv').addEventListener('click', () => apiPost('/api/hub/host/open-recv', {}));
  $('btnTpFirewall').addEventListener('click', async () => {
    showToast('请在弹出的系统授权 (UAC) 窗口点「是」...');
    const r = await apiPost('/api/hub/host/firewall', {});
    showToast(r.ok ? 'Windows 防火墙规则已配置完成' : ('配置失败：' + (r.error || '')));
  });
  $('btnTpDisconnectAll').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/host/disconnect-all', {});
    if (r.host) app.hostSnap = r.host;
    renderHostViews();
    showToast('已断开全部连入控制端');
  });
  $('btnTpPrivacyTest').addEventListener('click', async () => {
    const next = !(app.hostSnap && app.hostSnap.privacy_screen);
    // Daemon-managed 5s auto-off timer + local Ctrl+Alt+Shift+P emergency escape: closing Hub can NEVER leave screen black!
    const r = await apiPost('/api/hub/host/privacy', { enabled: next, duration_sec: next ? 5 : 0 });
    if (!r.ok) { showToast('隐私屏切换失败：' + (r.error || '')); return; }
    refreshState(false);
    if (next) {
      showToast('本机隐私屏已开启（5 秒后自动恢复，也可按 Ctrl+Alt+Shift+P 立即退出）');
    }
  });

  ['swAllowControl', 'swAllowPreview', 'swAutoPrivacy', 'swAudio', 'swLanAndVpnOnly', 'swPreventSleep'].forEach((id) => {
    $(id)?.addEventListener('change', () => saveHostConfig('设置已生效'));
  });
  $('swStandby').addEventListener('change', async e => {
    const toggle = e.target;
    toggle.disabled = true;
    const enable = toggle.checked;
    try {
      const result = await apiPost('/api/hub/host/standby', { enable });
      if (!result.ok) throw new Error(result.error);
      showToast(enable ? '待机服务已安装，下次开机生效' : '待机服务已移除');
    } catch (err) {
      toggle.checked = !enable;
      showToast(err.message || '无法配置待机服务');
    } finally {
      toggle.disabled = false;
      refreshState(true);
    }
  });
  $('swElevatedTask').addEventListener('change', async (e) => {
    const want = e.target.checked;
    const r = await apiPost('/api/hub/host/elevated-task', { enable: want });
    if (r.ok) {
      showToast(want ? '已启用高权限常驻计划任务' : '已关闭高权限常驻计划任务');
    } else {
      showToast('设置失败：' + (r.error || ''));
    }
    refreshState(true);
  });

  // Built-in EasyTier Mesh VPN Controls (inside Settings -> General -> Advanced)
  $('btnMeshStart')?.addEventListener('click', handleMeshStart);
  $('btnMeshStop')?.addEventListener('click', handleMeshStop);
  $('btnMeshAdvOpenConnect')?.addEventListener('click', () => openConnectModal('code'));
  $('btnMeshErrImport')?.addEventListener('click', handleMeshImportZip);
  const handleMeshRefreshPeers = async () => {
    if (app.meshBusy) return;
    app.meshBusy = true;
    renderMeshView();
    renderConnectModal();
    showToast('正在测速筛选可用公益节点...');
    try {
      const res = await apiPost('/api/hub/mesh/refresh-peers', {});
      if (res.status) updateMeshState(res.status);
      if (res.ok) {
        const cnt = Array.isArray(res.peers) ? res.peers.length : 0;
        showToast(`已切换 ${cnt} 个可用节点；如对方节点不同，请重新复制连接码`);
        setTimeout(() => { refreshMeshStatus(true); runDiscover(); }, 2500);
      } else {
        showToast('获取失败：' + (res.error || '请检查网络'));
      }
    } finally {
      app.meshBusy = false;
      renderMeshView();
      renderConnectModal();
    }
  };
  $('btnMeshErrRefreshPeers')?.addEventListener('click', handleMeshRefreshPeers);
  $('btnMeshFetchPeers')?.addEventListener('click', handleMeshRefreshPeers);
  $('btnCmRefreshPeers')?.addEventListener('click', handleMeshRefreshPeers);

  $('btnMeshCopyVip')?.addEventListener('click', () => {
    const st = app.meshState;
    if (!st || !st.virtual_ip) return;
    const port = (app.hostSnap && app.hostSnap.port) || 9477;
    copyTextSafe(`${st.virtual_ip}:${port}`);
    showToast('已复制本机跨网虚拟地址');
  });
  $('btnMeshRotate')?.addEventListener('click', async () => {
    if (app.meshBusy) return;
    app.meshBusy = true;
    renderMeshView();
    try {
      const res = await apiPost('/api/hub/mesh/rotate', {});
      if (res.status) updateMeshState(res.status);
      showToast(res.ok ? '已生成新连接码（另一台电脑需重新绑定）' : ('更换失败：' + (res.error || '')));
    } finally {
      app.meshBusy = false;
      renderMeshView();
    }
  });
  $('swMeshAutoStart')?.addEventListener('change', async (e) => {
    const want = e.target.checked;
    const res = await apiPost('/api/hub/mesh/config', { auto_start: want });
    if (res.status) updateMeshState(res.status);
    showToast(want ? '已开启随 AirPane 自动连回' : '已关闭自动连回');
  });
  $('btnMeshDlUpdate')?.addEventListener('click', async () => {
    const res = await apiPost('/api/hub/mesh/download', { auto_start: false });
    if (res.status) updateMeshState(res.status);
    if (res.ok) {
      showToast('正在从官方 GitHub 下载 EasyTier 组件...');
      beginMeshStatusPoll();
    } else {
      showToast('下载失败：' + (res.error || ''));
    }
  });
  $('btnMeshImportZip')?.addEventListener('click', handleMeshImportZip);
  $('btnMeshOpenRel')?.addEventListener('click', () => {
    apiPost('/api/hub/open-url', { url: 'https://github.com/EasyTier/EasyTier/releases' });
  });
  $('btnMeshCreditLink')?.addEventListener('click', () => {
    apiPost('/api/hub/open-url', { url: 'https://github.com/EasyTier/EasyTier' });
  });
  $('btnMeshOpenDir')?.addEventListener('click', () => {
    apiPost('/api/hub/mesh/open-dir', {});
  });
  $('btnMeshUninstall')?.addEventListener('click', async () => {
    if (app.meshBusy) return;
    app.meshBusy = true;
    renderMeshView();
    try {
      const res = await apiPost('/api/hub/mesh/uninstall', {});
      if (res.status) updateMeshState(res.status);
      showToast(res.ok ? '已卸载 EasyTier 组件' : ('卸载失败：' + (res.error || '')));
      refreshState(true);
    } finally {
      app.meshBusy = false;
      renderMeshView();
    }
  });
  $('btnMeshResetPeer')?.addEventListener('click', () => {
    const defs = (app.meshState && Array.isArray(app.meshState.default_peers) && app.meshState.default_peers.length > 0)
      ? app.meshState.default_peers
      : ['tcp://et-cn-02.kivotos.online:11010', 'tcp://net.vpspersonxu.xyz:11010', 'tcp://et.sumnight.top:11010', 'tcp://183.230.36.171:11010'];
    $('meshAdvPeers').value = defs.join(', ');
    showToast('已填入默认多节点列表，点「保存并应用」生效');
  });
  $('btnMeshSaveAdv')?.addEventListener('click', async () => {
    const name = $('meshAdvName').value.trim();
    const secret = $('meshAdvSecret').value.trim();
    const peersRaw = $('meshAdvPeers').value.trim();
    const ipv4 = $('meshAdvIPv4').value.trim();
    const res = await apiPost('/api/hub/mesh/config', {
      network_name: name,
      network_secret: secret,
      peers: peersRaw ? [peersRaw] : [],
      has_peers: true,
      custom_ipv4: ipv4,
      restart: true,
    });
    if (res.status) {
      app.meshLastAdvSig = '';
      updateMeshState(res.status);
    }
    showToast(res.ok ? '高级参数已保存并应用' : ('保存失败：' + (res.error || '')));
  });

  // Settings
  document.querySelectorAll('#themeSeg .seg-btn').forEach((b) => b.addEventListener('click', () => applyTheme(b.dataset.theme)));
  document.querySelectorAll('.accent-dot').forEach((b) => b.addEventListener('click', () => applyAccent(b.dataset.accent)));
  document.querySelectorAll('#profileSeg .seg-btn').forEach((b) => b.addEventListener('click', () => {
    applyDefaultProfile(b.dataset.profile);
    showToast('默认模式已更新');
  }));

  $('btnCheckUpdate').addEventListener('click', () => checkForUpdates(false));
  $('btnApplyUpdate').addEventListener('click', startAutoUpdate);
  $('btnOpenReleases').addEventListener('click', () => {
    const u = (app.updateInfo && app.updateInfo.release_url) || 'https://github.com/Hukerr/airpane/releases';
    apiPost('/api/hub/open-url', { url: u });
  });
  $('btnInstallFull').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/app/install-shortcuts', { copy_to_local_appdata: true });
    if (r.ok) {
      showToast('已安装并创建桌面与开始菜单图标');
      refreshState(true);
    } else {
      showToast('安装失败：' + (r.error || ''));
    }
  });
  $('btnUninstallShortcuts').addEventListener('click', async () => {
    await apiPost('/api/hub/app/uninstall-shortcuts', {});
    showToast('已移除桌面与开始菜单图标');
    refreshState(true);
  });
  $('btnQuitDaemon').addEventListener('click', async () => {
    await apiPost('/api/hub/quit', {});
    window.hubCloseToTray && window.hubCloseToTray();
  });
}

async function boot() {
  // Prevent dragging files onto Hub WebView2 from replacing the UI with file:/// navigation
  window.addEventListener('dragover', (e) => e.preventDefault());
  window.addEventListener('drop', (e) => e.preventDefault());

  await loadPrefs();
  bindEvents();
  await Promise.all([refreshState(false), runDiscover(), syncUpdateStatusOnBoot()]);
  setTimeout(() => checkForUpdates(true), 1800);
  setInterval(() => refreshState(false), 3000);
  const refreshDevices = () => {
    if (document.hidden || app.view !== 'device' || app.cmOpen || app.autoResumeState || app.pendingPairHint) return;
    runDiscover(false, true);
  };
  setInterval(refreshDevices, 12000);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) revealLocalPin(false);
    else refreshDevices();
  });
  window.addEventListener('online', refreshDevices);
}

boot();
