// AirPane v0.3 Unified Hub · Minimalist Apple macOS Sequoia Controller
const UI_PREFS_KEY = 'airpane_ui_prefs_v1';
const $ = (id) => document.getElementById(id);

const app = {
  view: 'device', // 'device' | 'quick' | 'thispc' | 'mesh' | 'settings'
  hostSnap: null,
  meshState: null,
  meshRevealCode: true,
  meshBusy: false,
  meshPollTimer: null,
  meshPrevRunning: false,
  meshPrevPeerCount: 0,
  meshLastAdvSig: '',
  savedDevices: [],
  liveByKey: new Map(),
  mergedDevices: [],
  outgoing: [],
  selectedId: '',
  probeCache: new Map(), // deviceId -> ProbeResult & { _ts: number }
  launchingKeys: new Set(), // client-side rapid-click lock (prevents duplicate launches)
  defaultProfile: 'office',
  qcMode: 'office',
  qcBusy: false,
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
      if (h.mac) app.liveByKey.set('mac:' + h.mac.toLowerCase(), h);
      if (h.hostname) app.liveByKey.set('host:' + h.hostname.toLowerCase(), h);
      app.liveByKey.set('addr:' + normAddr(addr), h);
    });
  }

  const isSameIdentity = (a, b) => {
    if (!a || !b) return false;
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
    let live = (s.mac && app.liveByKey.get('mac:' + s.mac.toLowerCase())) || null;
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
      pin: s.pin || '',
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
    const id = h.mac ? ('mac:' + h.mac.toLowerCase()) : (h.hostname ? ('host:' + h.hostname.toLowerCase()) : ('addr:' + nAddr));
    if (
      usedKeys.has(id.toLowerCase()) ||
      (h.mac && usedKeys.has('mac:' + h.mac.toLowerCase())) ||
      (h.hostname && usedKeys.has('host:' + h.hostname.toLowerCase()))
    ) {
      continue;
    }
    seenAddr.add(nAddr);
    const probe = app.probeCache.get(id);
    const probeEps = (probe && probe.info && probe.info.endpoints) || [];
    const resolvedAddr = (probe && probe.online && probe.active_addr) || addr;
    markDeviceKeys(id, h.mac, h.hostname, resolvedAddr, probeEps);
    out.push({
      id,
      saved: false,
      online: probe ? !!probe.online : true,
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
  return (app.outgoing || []).filter((s) => targets.has(normAddr(s.addr)));
}

// Single source of truth for device reachability shared by Sidebar and Main Stage (never contradicts!)
function getDeviceState(dev) {
  if (!dev) return { key: 'offline', online: false, probe: null, outgoing: [] };
  const outgoing = getOutgoingForDevice(dev);
  const probe = app.probeCache.get(dev.id) || null;
  if (outgoing.length > 0) return { key: 'controlling', online: true, probe, outgoing };
  if (probe) {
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
  $('meshMoreMenu')?.classList.add('hidden');
}

function switchView(v) {
  closeMoreMenu();
  app.view = v;
  $('viewDevice').classList.toggle('hidden', v !== 'device');
  $('viewQuick').classList.toggle('hidden', v !== 'quick');
  $('viewThisPC').classList.toggle('hidden', v !== 'thispc');
  $('viewMesh')?.classList.toggle('hidden', v !== 'mesh');
  $('viewSettings').classList.toggle('hidden', v !== 'settings');

  $('navThisPC').classList.toggle('active', v === 'thispc');
  $('navMesh')?.classList.toggle('active', v === 'mesh');
  $('navSettings').classList.toggle('active', v === 'settings');
  renderSidebarDevices(true);
  if (v === 'device') renderDeviceStage();
  if (v === 'thispc' || v === 'settings') renderHostViews();
  if (v === 'mesh') renderMeshView();
}

function renderSidebarDevices(force = false) {
  const list = $('deviceList');
  const sig = JSON.stringify(app.mergedDevices.map((d) => {
    const st = getDeviceState(d);
    const rt = getRouteInfo(d, st.probe);
    return [
      d.id, d.alias, st.key, (st.probe && st.probe.error_code) || '', rt.label, d.favorite, d.displayCount,
      app.view === 'device' && d.id === app.selectedId,
      st.outgoing.length,
      (st.probe && st.probe.online && typeof st.probe.rtt_ms === 'number') ? st.probe.rtt_ms : -1,
    ];
  }));
  if (!force && sig === app.lastSidebarSig) return;
  app.lastSidebarSig = sig;

  if ($('sbDevCount')) $('sbDevCount').textContent = String(app.mergedDevices.length);

  if (!app.mergedDevices.length) {
    list.innerHTML = `<div class="sb-empty">暂未发现其他电脑</div>`;
    return;
  }

  list.innerHTML = app.mergedDevices.map((d) => {
    const active = app.view === 'device' && d.id === app.selectedId;
    const st = getDeviceState(d);
    const dotCls = st.key === 'offline' ? '' : st.key;
    const probe = st.probe;
    const rtt = probe && probe.online && typeof probe.rtt_ms === 'number' ? ` · ${probe.rtt_ms}ms` : '';
    const multi = d.displayCount > 1 ? ` · ${d.displayCount}屏` : '';
    const route = getRouteInfo(d, probe);
    let sub;
    if (st.key === 'controlling') {
      sub = route.remote ? `正在控制 · ${route.label}` : '正在控制';
    } else if (st.key === 'online') {
      sub = route.remote ? `${route.label}${rtt}${multi}` : `在线${rtt}${multi}`;
    } else if (st.key === 'warn') {
      if (probe && probe.error_code === 'nat_isolated') sub = '不同路由器 · 点此解决';
      else if (probe && probe.error_code === 'policy_blocked') sub = '公网受限 · 查被控端';
      else sub = '被防火墙拦截';
    } else {
      sub = d.mac ? '离线 · 可唤醒' : '离线';
    }
    const star = d.favorite ? '★ ' : '';
    return `<button class="dev-item ${active ? 'active' : ''}" data-id="${escHtml(d.id)}">
      <span class="dev-avatar">
        <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <rect x="2.5" y="4" width="19" height="13" rx="2.5"/><path d="M8.5 20.5h7M12 17v3.5"/>
        </svg>
        <span class="dev-avatar-dot ${dotCls}"></span>
      </span>
      <span class="dev-item-txt">
        <div class="dev-item-name">${star}${escHtml(d.alias)}</div>
        <div class="dev-item-sub">${escHtml(sub)}</div>
      </span>
    </button>`;
  }).join('');

  list.querySelectorAll('.dev-item').forEach((btn) => {
    btn.addEventListener('click', () => {
      if (app.selectedId !== btn.dataset.id) {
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
  });
}

function renderDeviceStage() {
  const dev = getSelectedDevice();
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
  const route = getRouteInfo(dev, probe);
  const isNAT = !!(probe && probe.error_code === 'nat_isolated');
  const isFirewall = !!(probe && probe.error_code === 'firewall_blocked');
  const isPolicyBlocked = !!(probe && probe.error_code === 'policy_blocked');

  // Crafted Header with crisp status pill & zero redundant IP duplication
  $('devTitle').textContent = dev.alias;
  const pill = $('devStatusPill');
  if (pill) pill.className = 'status-pill ' + stateKey;
  if ($('devStatusText')) {
    $('devStatusText').textContent = stateKey === 'controlling'
      ? '控制中'
      : (stateKey === 'online'
        ? (route.remote ? `${route.label} 在线` : '在线')
        : (stateKey === 'warn' ? (isNAT ? '不同路由器' : (isPolicyBlocked ? '公网受限' : '被防火墙拦住')) : '离线'));
  }

  const subParts = [];
  const sameAsAddr = normAddr(dev.alias) === normAddr(dev.addr);
  if (!sameAsAddr && dev.addr) subParts.push(dev.addr);
  if (probe && isOnline && typeof probe.rtt_ms === 'number') subParts.push(`延迟 ${probe.rtt_ms} ms`);
  const backend = (info && info.caps && info.caps.backend_label) || dev.backendLabel;
  if (backend) subParts.push(backend);
  if (info && info.displays && info.displays.length > 0) {
    const primary = info.displays.find((x) => x.primary) || info.displays[0];
    if (primary && primary.width > 0) subParts.push(`${primary.width}×${primary.height}`);
  }
  if (info && info.privacy_active) subParts.push('隐私屏保护中');
  if (Array.isArray(dev.endpoints) && dev.endpoints.length > 1) {
    subParts.push(`${dev.endpoints.length} 条路径自动切换`);
  }
  if (!subParts.length) {
    subParts.push(isOnline ? `${route.label}直连已就绪` : (dev.mac ? `已记录网卡 ${dev.mac} · 支持局域网唤醒` : '未配置备注名称 · 可点右上角编辑'));
  }
  $('devSubtitle').textContent = subParts.join(' · ');

  // Overflow menu states
  $('menuFav').textContent = dev.favorite ? '取消置顶收藏' : '置顶收藏';
  $('menuWOL').disabled = !dev.mac;
  $('menuDel').classList.toggle('hidden', !dev.saved);

  // Hero Display Chassis State & HUD Chips
  const heroCard = $('heroCard');
  if (heroCard) {
    heroCard.classList.toggle('is-controlling', stateKey === 'controlling');
    heroCard.classList.toggle('is-online', stateKey === 'online');
    heroCard.classList.toggle('is-warn', stateKey === 'warn');
    heroCard.classList.toggle('is-offline', stateKey === 'offline');
  }
  if ($('heroAddrChip')) $('heroAddrChip').textContent = dev.addr || '--';
  if ($('heroSpecText')) {
    if (outgoing.length > 0) {
      $('heroSpecText').textContent = outgoing.length > 1 ? `已连接 · ${outgoing.length} 个窗口` : `正在控制 · 屏 #${outgoing[0].display_id}`;
    } else if (isOnline) {
      const rttTxt = probe && typeof probe.rtt_ms === 'number' ? ` · ${probe.rtt_ms}ms` : '';
      const netTag = route.remote ? route.label : '局域网在线';
      $('heroSpecText').textContent = (info && info.allow_preview && heroCard && heroCard.classList.contains('has-thumb'))
        ? `实时预览${route.remote ? ' · ' + route.label : ''}${rttTxt}`
        : `${netTag}${rttTxt}`;
    } else if (stateKey === 'warn') {
      $('heroSpecText').textContent = isNAT ? '已发现 · 隔着副路由器' : (isPolicyBlocked ? '对方关闭了公网直连' : '已发现 · 被防火墙拦住');
    } else {
      $('heroSpecText').textContent = dev.mac ? '离线 · 支持唤醒' : '离线待机';
    }
  }

  // Hero Primary CTA (adapts cleanly to controlling / online / warn / offline states)
  const img = $('heroThumbImg');
  const btnDisconnect = $('btnHeroDisconnect');
  if (outgoing.length > 0) {
    $('heroCtaLabel').textContent = '回到控制窗口';
    $('heroSubHint').textContent = outgoing.length > 1 ? `已打开 ${outgoing.length} 个远程屏幕窗口` : `正在控制 屏 #${outgoing[0].display_id}`;
    btnDisconnect.classList.remove('hidden');
  } else if (stateKey === 'warn') {
    img.classList.add('hidden');
    heroCard?.classList.remove('has-thumb');
    btnDisconnect.classList.add('hidden');
    $('heroCtaLabel').textContent = '重新检测';
    $('heroSubHint').textContent = isNAT
      ? '两台电脑不在同一个路由器，点下方「去跨网组网」即可免费打通'
      : (isPolicyBlocked
        ? '被控端关闭了公网直连，点下方「去跨网组网」或改用局域网连接'
        : '已找到这台电脑，请在被控端「本机被控」点「一键配置防火墙」后重试');
  } else if (!isOnline) {
    img.classList.add('hidden');
    heroCard?.classList.remove('has-thumb');
    btnDisconnect.classList.add('hidden');
    $('heroCtaLabel').textContent = dev.mac ? '局域网唤醒' : '重新探测并连接';
    $('heroSubHint').textContent = dev.mac ? `向 ${dev.mac} 发送魔术包开机` : '目标设备当前离线，点击立即重新探测';
  } else {
    btnDisconnect.classList.add('hidden');
    $('heroCtaLabel').textContent = '进入桌面';
    if (probe && probe.auth_ok && info && !info.allow_preview) {
      img.classList.add('hidden');
      heroCard?.classList.remove('has-thumb');
      $('heroSubHint').textContent = '被控端已关闭桌面预览 · 可直接连入';
    } else {
      const effectiveProf = (route.remote && app.defaultProfile === 'office') ? 'remote' : app.defaultProfile;
      $('heroSubHint').textContent = effectiveProf === 'game'
        ? '游戏高刷模式 · 0ms 本地光标'
        : (effectiveProf === 'remote' ? `跨网省流模式（${route.label}）· H.265 自适应` : '办公超清模式 · 0ms 本地光标');
    }
  }

  // Contextual Strip A: Inline PIN Bar (ONLY when online & PIN is actually required!)
  const needPin = isOnline && !!(probe && probe.need_pin);
  if (needPin || !isOnline || !(probe && probe.auth_ok)) {
    img.classList.add('hidden');
    img.removeAttribute('src');
    heroCard?.classList.remove('has-thumb');
  }
  const pinBar = $('inlinePinBar');
  pinBar.classList.toggle('hidden', !needPin);
  if (needPin) {
    $('inlinePinTitle').textContent = (probe && probe.need_pin && dev.pin) ? 'PIN 码不正确' : '输入连接 PIN 码';
    $('inlinePinDesc').textContent = (probe && probe.error_hint) || '验证后自动保存，解锁实时预览与一键直连';
  }

  // Contextual Strip B: Diagnostic Bar (ONLY when offline/probe error)
  const diagBar = $('inlineDiagBar');
  const showDiag = !isOnline && probe && !probe.online && probe.error_hint;
  diagBar.classList.toggle('hidden', !showDiag);
  if (showDiag) {
    if ($('inlineDiagTitle')) {
      $('inlineDiagTitle').textContent = isNAT
        ? '两台电脑不在同一个路由器'
        : (isPolicyBlocked ? '对方关闭了公网直连' : (isFirewall ? '连接被对方防火墙拦住了' : '无法连接目标设备'));
    }
    $('inlineDiagText').textContent = probe.error_hint;
    const showMeshBtn = isNAT || isPolicyBlocked || probe.error_code === 'timeout' || probe.error_code === 'unreachable';
    if ($('btnDiagMesh')) {
      $('btnDiagMesh').classList.toggle('hidden', !showMeshBtn);
      $('btnDiagMesh').textContent = (app.meshState && app.meshState.running) ? '查看跨网组网' : '去跨网组网';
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
  const url = `/api/hub/thumbnail?addr=${encodeURIComponent(dev.addr)}&pin=${encodeURIComponent(dev.pin || '')}&display=1&force=${force ? '1' : '0'}&t=${Date.now()}`;
  const loader = new Image();
  loader.onload = () => {
    const cur = getSelectedDevice();
    if (!cur || cur.id !== dev.id) return;
    img.src = url;
    img.classList.remove('hidden');
    $('heroCard')?.classList.add('has-thumb');
    const probe = app.probeCache.get(dev.id);
    const rttTxt = probe && typeof probe.rtt_ms === 'number' ? ` · ${probe.rtt_ms}ms` : '';
    if ($('heroSpecText') && !getOutgoingForDevice(dev).length) {
      $('heroSpecText').textContent = `实时预览${rttTxt}`;
    }
  };
  loader.onerror = () => {
    img.classList.add('hidden');
    img.removeAttribute('src');
    $('heroCard')?.classList.remove('has-thumb');
  };
  loader.src = url;
}

async function probeSelectedDevice(forceThumb = false) {
  const dev = getSelectedDevice();
  if (!dev) return null;
  try {
    const res = await apiPost('/api/hub/probe', {
      device_id: dev.saved ? dev.id : '',
      addr: dev.addr,
      pin: dev.pin,
    });
    res._ts = Date.now();
    app.probeCache.set(dev.id, res);
    if (res.online && res.active_addr && normAddr(res.active_addr) !== normAddr(dev.addr)) {
      dev.addr = res.active_addr;
      rebuildMergedDevices(null);
    }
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

  const lockKey = `${action.type}:${normAddr(dev.addr)}:${action.popout ? action.displayId : 'main'}`;
  if (app.launchingKeys.has(lockKey)) return;
  app.launchingKeys.add(lockKey);
  setTimeout(() => app.launchingKeys.delete(lockKey), 750);

  // Pre-flight probe if offline, never probed yet, or cached probe is stale (>15s)
  let probe = app.probeCache.get(dev.id);
  const probeStale = !probe || !probe._ts || (Date.now() - probe._ts) > PROBE_TTL_MS;
  const isPoweredOnButBlocked = !!(probe && (probe.error_code === 'nat_isolated' || probe.error_code === 'firewall_blocked' || probe.error_code === 'refused'));
  if (!probe || !probe.online || probeStale) {
    if (!dev.online && (!probe || !probe.online) && !isPoweredOnButBlocked && dev.mac && action.fromHero) {
      const r = await apiPost('/api/hub/wol', { mac: dev.mac });
      showToast(r.ok ? `已向 ${dev.alias} 发送局域网唤醒包` : ('唤醒失败：' + (r.error || '')));
      return;
    }
    if (isPoweredOnButBlocked && action.fromHero) {
      showToast(`正在重新扫描并检测 ${dev.alias}...`);
      await runDiscover();
      probe = app.probeCache.get(dev.id);
      if (!probe || !probe.online) {
        showToast((probe && probe.error_hint) || '目标电脑当前无法连接');
        return;
      }
    } else {
      if (!probe || !probe.online) showToast(`正在检测 ${dev.alias} 连通性...`);
      probe = await probeSelectedDevice(false);
      if (!probe || !probe.online) {
        showToast((probe && probe.error_hint) || '目标电脑当前无法连接');
        return;
      }
    }
  }

  if (probe.need_pin) {
    renderDeviceStage();
    const inp = $('inlinePinInput');
    if (inp) {
      inp.focus();
      showToast(probe.error_hint || '请在下方输入 6 位连接 PIN 码');
    }
    return;
  }

  if (action.type === 'files') {
    const targetAddr = (probe && probe.online && probe.active_addr) || dev.addr;
    const r = await apiPost('/api/hub/launch-files', {
      addr: targetAddr, pin: dev.pin, alias: dev.alias, dir: action.dir || 'desktop',
    });
    if (!r.ok) showToast('打开文件传输失败：' + (r.error || ''));
    else showToast(r.reused ? '已切回文件传输窗口' : `已打开 ${dev.alias} 文件传输`);
    return;
  }

  if (action.type === 'session') {
    const targetAddr = (probe && probe.online && probe.active_addr) || dev.addr;
    const rt = getRouteInfo(dev, probe);
    let launchProf = action.profile || app.defaultProfile;
    if (rt.remote && launchProf === 'office' && !action.explicitProfile) {
      launchProf = 'remote';
    }
    const r = await apiPost('/api/hub/launch-session', {
      addr: targetAddr,
      pin: dev.pin,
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
  btn.disabled = true;
  btn.textContent = '验证中...';
  try {
    const probe = await apiPost('/api/hub/probe', {
      device_id: dev.saved ? dev.id : '',
      addr: dev.addr,
      pin,
    });
    if (!probe.online) {
      showToast(probe.error_hint || '设备无法连接');
      return;
    }
    if (probe.need_pin || !probe.auth_ok) {
      showToast('PIN 码不正确，请重新核对');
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
      pin,
      mac: (probe.info && probe.info.mac) || dev.mac,
      favorite: dev.favorite,
      gpu: (probe.info && probe.info.displays && probe.info.displays[0] && probe.info.displays[0].adapter_name) || dev.gpu,
      backend_label: (probe.info && probe.info.caps && probe.info.caps.backend_label) || dev.backendLabel,
      display_count: (probe.info && probe.info.displays && probe.info.displays.length) || dev.displayCount,
    });
    if (res.devices) app.savedDevices = res.devices;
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
    showToast('PIN 验证通过，正在进入桌面...');
    triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile });
  } finally {
    btn.disabled = false;
    btn.textContent = '验证并连接';
  }
}

// Edit Modal
function openEditModal(dev) {
  $('editAlias').value = dev.alias || dev.hostname || '';
  $('editPin').value = dev.pin || '';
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

// Smart Paste for Quick Connect: supports "192.168.31.13:9477  PIN:828102", hostnames, optional PIN label, or empty PIN
function trySmartSplitAddrPin(raw) {
  const s = String(raw || '').trim().replace(/：/g, ':');
  const m = s.match(/^((?:https?:\/\/)?[^\s]+?)\s+(?:PIN\s*[:=]?\s*)?([^\s]*)$/i);
  if (m && m[1]) {
    const cleanAddr = normAddr(m[1]);
    if (!cleanAddr) return false;
    const cleanPin = (m[2] || '').replace(/^pin[:=]?/i, '').trim();
    $('qcAddr').value = cleanAddr;
    if (cleanPin) $('qcPin').value = cleanPin;
    showToast(cleanPin ? '已自动识别并填入地址与 PIN 码' : '已自动识别地址');
    return true;
  }
  return false;
}

function setQcStatus(type, msg) {
  const box = $('qcStatusBox');
  if (!msg) {
    box.classList.add('hidden');
    return;
  }
  box.className = 'status-box' + (type ? ' ' + type : '');
  box.textContent = msg;
  box.classList.remove('hidden');
}

async function runQuickProbe() {
  const rawAddr = $('qcAddr').value.trim();
  trySmartSplitAddrPin(rawAddr);
  const addr = normAddr($('qcAddr').value.trim());
  const pin = $('qcPin').value.trim();
  if (!addr) {
    setQcStatus('err', '请输入有效的被控端地址（例如 192.168.1.100:9477、100.88.1.2 或 [240e::1]:9477）');
    return null;
  }
  setQcStatus('', `正在检测 ${addr} 连通性...`);
  const probe = await apiPost('/api/hub/probe', { addr, pin, exact: true });
  if (!probe.online) {
    setQcStatus('err', probe.error_hint || `无法连接到 ${addr}`);
    return probe;
  }
  if (probe.need_pin || !probe.auth_ok) {
    setQcStatus('err', probe.error_hint || '连接 PIN 码错误，请核对后重试');
    return probe;
  }
  const hostLabel = (probe.info && probe.info.hostname) || probe.hostname || addr;
  const enc = (probe.info && probe.info.caps && probe.info.caps.backend_label) ? ` · ${probe.info.caps.backend_label}` : '';
  setQcStatus('ok', `连通正常 · ${hostLabel} (${probe.rtt_ms} ms${enc})`);
  return probe;
}

async function runQuickLaunch(kind) {
  if (app.qcBusy) return;
  app.qcBusy = true;
  $('btnQcConnect').disabled = true;
  $('btnQcFiles').disabled = true;
  try {
    const probe = await runQuickProbe();
    if (!probe || !probe.online || !probe.auth_ok) return;

    const addr = normAddr($('qcAddr').value.trim());
    const pin = $('qcPin').value.trim();
    const info = probe.info || {};
    const alias = $('qcAlias').value.trim() || info.hostname || addr;
    const gpu = (info.displays && info.displays[0] && info.displays[0].adapter_name) || '';

    const saveRes = await apiPost('/api/hub/devices/save', {
      alias,
      hostname: info.hostname || '',
      addr,
      pin,
      mac: info.mac || '',
      gpu,
      backend_label: (info.caps && info.caps.backend_label) || '',
      display_count: (info.displays && info.displays.length) || 1,
    });
    if (saveRes.devices) app.savedDevices = saveRes.devices;
    const savedId = saveRes.device && saveRes.device.id;
    if (savedId) {
      app.selectedId = savedId;
      probe._ts = Date.now();
      app.probeCache.set(savedId, probe);
    }
    rebuildMergedDevices(null);

    if (kind === 'files') {
      const r = await apiPost('/api/hub/launch-files', { addr, pin, alias, dir: 'desktop' });
      if (!r.ok) showToast('打开文件传输失败：' + (r.error || ''));
      else {
        showToast(r.reused ? '已切回文件传输窗口' : `已打开 ${alias} 文件传输`);
        switchView('device');
      }
      return;
    }

    const quickRoute = classifyAddrJS(addr);
    let quickProf = app.qcMode === 'game' ? 'game' : (app.qcMode === 'remote' ? 'remote' : 'office');
    if (quickRoute.remote && quickProf === 'office' && app.qcMode !== 'view') {
      quickProf = 'remote';
    }
    const r = await apiPost('/api/hub/launch-session', {
      addr,
      pin,
      alias,
      hostname: info.hostname || '',
      mac: info.mac || '',
      display_id: 1,
      profile: quickProf,
      view_only: app.qcMode === 'view',
      save_device: true,
    });
    if (!r.ok) {
      setQcStatus('err', '启动控制窗口失败：' + (r.error || ''));
    } else {
      app.outgoing = r.outgoing || app.outgoing;
      switchView('device');
      showToast(r.reused ? '已切回控制窗口' : `正在连接 ${alias}`);
    }
  } finally {
    app.qcBusy = false;
    $('btnQcConnect').disabled = false;
    $('btnQcFiles').disabled = false;
  }
}

// Render This PC & Settings views
function renderHostViews() {
  const h = app.hostSnap;
  if (!h) return;

  $('sbLocalIp').textContent = `${h.lan_ip}:${h.port}`;
  const inCount = (h.sessions || []).length;
  $('sbIncomingBadge').textContent = inCount > 0 ? `${inCount} 连入` : '';
  const dot = $('sbThisPCDot');
  if (h.port_conflict) {
    dot.className = 'nav-dot';
  } else if (inCount > 0) {
    dot.className = 'nav-dot green';
  } else {
    dot.className = 'nav-dot hidden';
  }

  $('tpHostname').textContent = h.hostname || '';
  $('tpAddr').textContent = `${h.lan_ip}:${h.port}`;
  const otherIps = (h.lan_ips || []).filter((ip) => ip !== h.lan_ip);
  $('tpExtraIps').textContent = otherIps.length
    ? `本机其他局域网 IP：${otherIps.map((ip) => `${ip}:${h.port}`).join(' · ')}`
    : '同局域网电脑通过此地址直连本机';

  // Render Mesh VPN (Tailscale / EasyTier / ZeroTier / WireGuard) & Public IPv6 endpoints
  const remoteBox = $('tpRemoteAddrsBox');
  if (remoteBox) {
    const remoteEps = (h.endpoints || []).filter((ep) => ep.kind !== 'lan');
    const sig = JSON.stringify(remoteEps.map((e) => [e.kind, e.label, e.addr, e.encrypted])) + '|' + (h.pin || '');
    if (remoteBox.dataset.sig !== sig) {
      remoteBox.dataset.sig = sig;
      if (remoteEps.length === 0) {
        remoteBox.innerHTML = `<div class="set-row">
          <div class="set-info">
            <div class="set-title">跨网连接</div>
            <div class="set-desc">不同路由器或外地连接，可在「跨网组网」一键生成口令互通</div>
          </div>
          <div class="set-ctrl">
            <button id="btnTpOpenMesh" class="btn btn-primary xs">去跨网组网</button>
          </div>
        </div>`;
        $('btnTpOpenMesh')?.addEventListener('click', () => {
          switchView('mesh');
          refreshMeshStatus(true);
        });
      } else {
        remoteBox.innerHTML = remoteEps.map((ep, idx) => {
          const badgeCls = ep.encrypted ? 'enc' : 'pub';
          const badgeTxt = ep.encrypted ? '加密隧道' : '公网直连';
          const desc = ep.encrypted
            ? `${ep.interface ? ep.interface + ' · ' : ''}异地 / 跨网加密直连`
            : `${ep.interface ? ep.interface + ' · ' : ''}宽带公网直连（请确保已设 PIN 并放行防火墙）`;
          return `<div class="set-row">
            <div class="set-info">
              <div class="set-title">${escHtml(ep.label || ep.kind)}<span class="net-badge ${badgeCls}">${badgeTxt}</span></div>
              <div class="set-desc">${escHtml(desc)}</div>
            </div>
            <div class="set-ctrl">
              <span class="addr-val compact" title="${escHtml(ep.addr)}">${escHtml(ep.addr)}</span>
              <button class="btn btn-secondary xs" data-copy-ep="${idx}">复制</button>
              <button class="btn btn-secondary xs" data-copy-ep-pin="${idx}">复制+PIN</button>
            </div>
          </div>`;
        }).join('');
        remoteBox.querySelectorAll('[data-copy-ep]').forEach((btn) => {
          btn.addEventListener('click', () => {
            const ep = remoteEps[Number(btn.dataset.copyEp)];
            if (!ep) return;
            window.hubCopyText && window.hubCopyText(ep.addr);
            showToast(`已复制 ${ep.label} 地址`);
          });
        });
        remoteBox.querySelectorAll('[data-copy-ep-pin]').forEach((btn) => {
          btn.addEventListener('click', () => {
            const ep = remoteEps[Number(btn.dataset.copyEpPin)];
            if (!ep) return;
            window.hubCopyText && window.hubCopyText(`${ep.addr}  PIN:${h.pin || ''}`);
            showToast(`已复制 ${ep.label} 地址与 PIN（可在对方直接粘贴）`);
          });
        });
      }
    }
  }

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
  if (!h.ffmpeg_path) hwParts.push('未检测到 ffmpeg.exe');
  $('tpHardwareLine').textContent = hwParts.join(' · ');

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

// Built-in EasyTier Mesh VPN UI
function maskInviteCode(code) {
  if (!code) return '';
  if (app.meshRevealCode) return code;
  const idx = code.indexOf('?');
  if (idx > 0) return code.slice(0, idx) + '?n=••••••••&s=••••••••••••';
  return 'airpane-mesh://••••••••••••';
}

function updateMeshState(st) {
  if (!st) return;
  const prevRunning = app.meshPrevRunning;
  const prevPeers = app.meshPrevPeerCount;
  const curPeers = Array.isArray(st.peers) ? st.peers.length : 0;
  app.meshState = st;
  app.meshPrevRunning = !!st.running;
  app.meshPrevPeerCount = curPeers;

  renderMeshSidebarBadge();
  if (app.view === 'mesh') renderMeshView();
  if (app.view === 'device' && $('btnDiagMesh') && !$('inlineDiagBar').classList.contains('hidden')) {
    $('btnDiagMesh').textContent = st.running ? '查看跨网组网' : '去跨网组网';
  }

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
  const badge = $('sbMeshBadge');
  if (!dot || !badge) return;
  if (!st) {
    dot.className = 'nav-dot hidden';
    badge.textContent = '';
    return;
  }
  const activeDl = ['checking', 'downloading', 'verifying', 'extracting', 'starting'].includes(st.stage);
  if (st.running) {
    dot.className = 'nav-dot green';
    const cnt = (st.peers || []).length;
    badge.textContent = cnt > 0 ? `${cnt} 台` : '已开';
  } else if (activeDl) {
    dot.className = 'nav-dot accent';
    badge.textContent = st.stage === 'downloading' ? `${st.percent || 0}%` : '准备中';
  } else if (st.stage === 'needs_auth' || st.stage === 'error') {
    dot.className = 'nav-dot';
    badge.textContent = st.stage === 'needs_auth' ? '待授权' : '';
  } else {
    dot.className = 'nav-dot hidden';
    badge.textContent = '';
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

  // Header status pill + stop button
  const pill = $('meshStatusPill');
  const pillTxt = $('meshStatusPillText');
  if (pill && pillTxt) {
    if (st.running) {
      if (peers.length > 0) {
        pill.className = 'status-pill online';
        pillTxt.textContent = st.direct_count > 0 ? `已连通 · 直连 (${peers.length}台)` : `已连通 · 中转 (${peers.length}台)`;
      } else if (st.virtual_ip) {
        pill.className = 'status-pill online';
        pillTxt.textContent = '已开启 · 等待加入';
      } else if (st.relay_warning) {
        pill.className = 'status-pill warn';
        pillTxt.textContent = '节点未连通';
      } else {
        pill.className = 'status-pill online';
        pillTxt.textContent = '分配地址中';
      }
    } else if (activeDl || isStarting) {
      pill.className = 'status-pill controlling';
      pillTxt.textContent = activeDl ? '下载中' : '启动中';
    } else if (st.stage === 'needs_auth' || st.stage === 'error') {
      pill.className = 'status-pill warn';
      pillTxt.textContent = st.stage === 'needs_auth' ? '等待授权' : '启动失败';
    } else {
      pill.className = 'status-pill offline';
      pillTxt.textContent = '未开启';
    }
  }
  $('btnMeshStop').classList.toggle('hidden', !st.running);
  $('btnMeshStop').disabled = busy;

  // Contextual Progress / Error Banner (hidden in normal calm states)
  const progArea = $('meshProgArea');
  const progWrap = $('meshProgWrap');
  const errWrap = $('meshErrWrap');
  const errBox = $('meshErrBox');
  const logBox = $('meshLogBox');
  const showProg = activeDl || isStarting;
  const showRelayWarn = !!(st.running && !st.virtual_ip && st.relay_warning);
  const showErr = (st.stage === 'error' && (st.error || st.message)) || showRelayWarn;
  progWrap.classList.toggle('hidden', !showProg);
  if (showProg) {
    $('meshProgFill').style.width = `${st.percent || (isStarting ? 100 : 0)}%`;
    $('meshProgMsg').textContent = st.message || '处理中...';
    const sp = st.speed_bps > 0 ? ` · ${fmtUpdSpeed(st.speed_bps)}` : '';
    $('meshProgSpeed').textContent = isStarting ? '启动中' : `${st.percent || 0}%${sp}`;
    $('btnMeshCancelDl').classList.toggle('hidden', !activeDl);
  }
  errWrap.classList.toggle('hidden', !showErr);
  if (showErr) {
    errBox.textContent = showRelayWarn
      ? st.relay_warning
      : `${st.message || '操作失败'}${st.error ? '：' + st.error : ''}`;
    $('btnMeshErrRefreshPeers')?.classList.toggle('hidden', !showRelayWarn);
    if ($('btnMeshErrRefreshPeers')) $('btnMeshErrRefreshPeers').disabled = busy;
    $('btnMeshErrImport').classList.toggle('hidden', !!st.installed || showRelayWarn);
    const showLog = !!st.last_log;
    logBox.classList.toggle('hidden', !showLog);
    if (showLog) logBox.textContent = st.last_log;
  }
  progArea.classList.toggle('hidden', !showProg && !showErr);

  // Switch cleanly between State A (2 side-by-side cards) and State B (Focused active card)
  $('meshSetupView').classList.toggle('hidden', !!st.running);
  $('meshActiveView').classList.toggle('hidden', !st.running);

  if (!st.running) {
    $('btnMeshStart').textContent = st.stage === 'needs_auth'
      ? '授权并开启'
      : (st.installed ? '开启并生成口令' : '下载并开启');
    $('btnMeshStart').disabled = busy;
    $('btnMeshSetupJoin').disabled = busy;
    $('btnMeshSetupPaste').disabled = busy;
    $('meshSetupJoinInput').disabled = busy;
    const foot = $('meshStartFoot');
    if (foot) {
      if (st.stage === 'needs_auth') {
        foot.textContent = '组件已就绪，点击上方按钮并在系统弹窗点「是」即可连回';
      } else if (st.installed) {
        foot.textContent = `组件已就绪（${st.version || 'EasyTier'}），点开启时会弹一次权限确认`;
      } else {
        foot.innerHTML = '首次自动下载约 31 MB 并确认一次权限 · <button id="btnMeshQuickImport" type="button" class="link-btn">导入本地 zip</button>';
        $('btnMeshQuickImport')?.addEventListener('click', handleMeshImportZip);
      }
    }
  } else {
    const port = (app.hostSnap && app.hostSnap.port) || 9477;
    $('meshVipVal').textContent = st.virtual_ip ? `${st.virtual_ip}:${port}` : '分配中...';
    $('btnMeshCopyVip').classList.toggle('hidden', !st.virtual_ip);

    const codeInp = $('meshInviteVal');
    const displayCode = maskInviteCode(st.invite_code || '');
    if (codeInp && codeInp.value !== displayCode) {
      codeInp.value = displayCode;
    }
    if ($('menuMeshToggleCode')) {
      $('menuMeshToggleCode').textContent = app.meshRevealCode ? '隐藏完整口令' : '显示完整口令';
    }
    $('btnMeshActiveJoin').disabled = busy;
    $('btnMeshActivePaste').disabled = busy;
    $('meshActiveJoinInput').disabled = busy;

    // Connected peers list
    $('meshPeersCount').textContent = String(peers.length);
    const list = $('meshPeersList');
    if (peers.length === 0) {
      list.innerHTML = `<div class="mesh-peer-empty">等待另一台电脑加入… 对方粘贴上方口令并点「加入」后，约 5~15 秒会自动出现在这里和左侧「我的设备」中。</div>`;
    } else {
      list.innerHTML = peers.map((p) => {
        const bCls = p.direct ? 'enc' : 'pub';
        const lat = p.latency_ms ? ` · ${p.latency_ms} ms` : '';
        return `<div class="set-row">
          <div class="set-info">
            <div class="set-title">${escHtml(p.hostname || p.ipv4)}<span class="net-badge ${bCls}">${escHtml(p.mode_label || (p.direct ? '点对点直连' : '公益节点中转'))}</span></div>
            <div class="set-desc mono">${escHtml(p.ipv4)}:9477${escHtml(lat)}</div>
          </div>
          <div class="set-ctrl">
            <button class="btn btn-primary xs" data-mesh-connect="${escHtml(p.ipv4)}">连接桌面 →</button>
          </div>
        </div>`;
      }).join('');
      list.querySelectorAll('[data-mesh-connect]').forEach((btn) => {
        btn.addEventListener('click', async () => {
          const targetIP = btn.dataset.meshConnect;
          showToast('正在定位该设备...');
          await runDiscover();
          const hit = app.mergedDevices.find((d) =>
            normAddr(d.addr).startsWith(targetIP + ':') ||
            (d.endpoints || []).some((e) => normAddr(e.addr).startsWith(targetIP + ':'))
          );
          if (hit) {
            app.selectedId = hit.id;
            switchView('device');
          } else {
            $('qcAddr').value = `${targetIP}:9477`;
            $('qcPin').value = '';
            setQcStatus('', '已填入对方跨网地址，请输入 PIN 码后连接');
            switchView('quick');
            setTimeout(() => $('qcPin').focus(), 40);
          }
        });
      });
    }

    // Only surface proxy TUN tip when running & waiting for peers (never clutters setup screen!)
    const showProxyTip = !!st.proxy_tun_detected && peers.length === 0;
    $('meshProxyTip').classList.toggle('hidden', !showProxyTip);
    if (showProxyTip) $('meshProxyName').textContent = st.proxy_tun_name || 'TUN';
  }

  // Calm bottom auto-start row (only reveal elevated-task nudge when auto_start is ON and not yet elevated!)
  $('swMeshAutoStart').checked = !!cfg.auto_start;
  const elevOn = !!st.elevated_task;
  $('meshAutoStartDesc').textContent = cfg.auto_start
    ? (elevOn ? '已配好高权限守护，重启电脑会静默自动连回（免弹窗）' : '重启后自动连回当前组网口令')
    : '重启电脑后自动使用当前口令重新连接';
  $('meshElevRow').classList.toggle('hidden', !cfg.auto_start || elevOn);

  // Collapsed component & advanced settings
  $('meshCompSummary').textContent = st.installed
    ? `EasyTier ${st.version || '已安装'}`
    : 'EasyTier · 尚未下载';
  $('meshCompTitle').textContent = st.installed
    ? `EasyTier 核心组件（${st.version || '已安装'}）`
    : 'EasyTier 核心组件（尚未下载）';
  $('meshCompDesc').textContent = st.installed
    ? '已就绪，作为独立后台进程运行'
    : '约 31 MB，下载慢可手动导入官方 zip';
  $('btnMeshDlUpdate').textContent = st.installed ? '更新' : '下载';
  $('btnMeshDlUpdate').disabled = busy;
  $('btnMeshImportZip').disabled = busy;
  $('meshOpenDirWrap').classList.toggle('hidden', !st.installed);
  $('btnMeshUninstall').classList.toggle('hidden', !st.installed);
  $('btnMeshUninstall').disabled = busy;

  // Sync advanced inputs only when user is not actively typing in them
  const advSig = JSON.stringify([cfg.network_name || '', cfg.network_secret || '', (cfg.peers || []).join(', '), cfg.custom_ipv4 || '']);
  const focusedId = document.activeElement && document.activeElement.id;
  const editingAdv = ['meshAdvName', 'meshAdvSecret', 'meshAdvPeers', 'meshAdvIPv4'].includes(focusedId);
  if (!editingAdv && app.meshLastAdvSig !== advSig) {
    app.meshLastAdvSig = advSig;
    $('meshAdvName').value = cfg.network_name || '';
    $('meshAdvSecret').value = cfg.network_secret || '';
    $('meshAdvPeers').value = (cfg.peers || []).join(', ');
    $('meshAdvIPv4').value = cfg.custom_ipv4 || '';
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
      showToast('跨网组网已启动，正在自动发现设备...');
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
    showToast(res.ok ? '已停止跨网组网' : ('停止失败：' + (res.error || '')));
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

async function pasteIntoMeshInput(inputId, errId) {
  const txt = await readSystemClipboardText();
  if (!txt) {
    showToast('剪贴板为空，请先在另一台电脑点「复制口令」');
    $(inputId)?.focus();
    return;
  }
  const inp = $(inputId);
  if (inp) {
    inp.value = txt;
    inp.focus();
  }
  $(errId)?.classList.add('hidden');
  showToast('已粘贴，点击「加入」即可连接');
}

async function submitMeshJoin(inputId, errId, btnId) {
  if (app.meshBusy) return;
  const inp = $(inputId);
  const errEl = $(errId);
  const btn = $(btnId);
  const raw = (inp && inp.value || '').trim();
  errEl?.classList.add('hidden');
  if (!raw) {
    if (errEl) {
      errEl.textContent = '请先粘贴另一台电脑的组网口令';
      errEl.classList.remove('hidden');
    }
    inp?.focus();
    return;
  }
  app.meshBusy = true;
  const origLabel = btn ? btn.textContent : '';
  if (btn) btn.textContent = '加入中...';
  renderMeshView();
  try {
    const st = app.meshState;
    if (st && st.installed && !st.elevated_daemon) {
      showToast('请在弹出的系统权限窗口点「是」...');
    }
    const res = await apiPost('/api/hub/mesh/join', { invite_code: raw, auto_start: true });
    if (res.status) updateMeshState(res.status);
    if (!res.ok) {
      if (errEl) {
        errEl.textContent = res.error || '口令格式不对，请重新复制完整口令';
        errEl.classList.remove('hidden');
      }
      return;
    }
    if (inp) inp.value = '';
    if (res.downloading) {
      showToast('口令已保存，正在下载 EasyTier 组件并自动加入...');
      beginMeshStatusPoll();
    } else {
      showToast('已加入组网，正在自动发现对方电脑...');
      setTimeout(() => { refreshState(true); runDiscover(); }, 1500);
    }
  } finally {
    app.meshBusy = false;
    if (btn && origLabel) btn.textContent = origLabel;
    renderMeshView();
  }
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
  if (u) {
    if (u.has_update) {
      title.textContent = `发现新版本 v${u.latest_version}`;
      const mb = u.asset_size ? ` (${(u.asset_size / (1024 * 1024)).toFixed(1)} MB)` : '';
      summary.textContent = `当前 v${u.current_version} → 最新 v${u.latest_version}${mb}，支持 SHA-256 校验后自动重启更新`;
      btnApply.classList.remove('hidden');
      sbBadge.classList.remove('hidden');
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
      sbBadge.classList.add('hidden');
      notesBox.classList.add('hidden');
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
  try {
    const data = await apiGet('/api/hub/state' + (force ? '?refresh=1' : ''));
    app.hostSnap = data.host;
    if (data.mesh) updateMeshState(data.mesh);
    app.savedDevices = data.devices || [];
    app.outgoing = data.outgoing || [];
    if (data.current_version && !app.currentVersion) {
      app.currentVersion = data.current_version;
      if (!app.updateInfo) $('updStatusTitle').textContent = `AirPane v${data.current_version}`;
      if ($('sbVersionBtn')) $('sbVersionBtn').textContent = `v${data.current_version}`;
    }
    rebuildMergedDevices(null);
    renderSidebarDevices();
    renderHostViews();
    if (app.view === 'device') renderDeviceStage();
  } catch (_) {}
}

async function runDiscover() {
  const ic = $('scanIcon');
  ic.classList.add('spinning');
  try {
    const res = await apiPost('/api/hub/discover', {});
    app.savedDevices = res.saved || app.savedDevices;
    app.outgoing = res.outgoing || app.outgoing;
    if (res.probes) {
      const now = Date.now();
      Object.entries(res.probes).forEach(([id, pr]) => {
        pr._ts = now;
        app.probeCache.set(id, pr);
      });
    }
    rebuildMergedDevices(res.live || []);
    renderSidebarDevices(true);
    if (app.view === 'device') {
      renderDeviceStage();
      const sel = getSelectedDevice();
      const fresh = sel && res.probes && res.probes[sel.id];
      if (!fresh) {
        probeSelectedDevice(false);
      } else if (fresh.online && fresh.auth_ok && fresh.info && fresh.info.allow_preview) {
        loadHeroThumbnail(sel, false);
      }
    }
  } catch (_) {} finally {
    ic.classList.remove('spinning');
  }
}

function bindEvents() {
  $('btnRescan').addEventListener('click', runDiscover);
  $('btnEmptyRescan').addEventListener('click', runDiscover);
  $('btnAddDevice').addEventListener('click', () => { setQcStatus('', ''); switchView('quick'); setTimeout(() => $('qcAddr').focus(), 40); });
  $('btnEmptyQuick').addEventListener('click', () => { setQcStatus('', ''); switchView('quick'); setTimeout(() => $('qcAddr').focus(), 40); });
  $('btnEmptyMesh')?.addEventListener('click', () => { switchView('mesh'); refreshMeshStatus(true); });
  $('btnQuickBack').addEventListener('click', () => switchView('device'));

  $('navThisPC').addEventListener('click', () => { switchView('thispc'); refreshState(true); });
  $('navMesh')?.addEventListener('click', () => { switchView('mesh'); refreshMeshStatus(true); });
  $('navSettings').addEventListener('click', () => { switchView('settings'); refreshState(true); });
  $('sbVersionBtn')?.addEventListener('click', () => { switchView('settings'); refreshState(true); });
  $('sbBrandBox')?.addEventListener('click', () => {
    if (!app.hostSnap) return;
    window.hubCopyText && window.hubCopyText(`${app.hostSnap.lan_ip}:${app.hostSnap.port}`);
    showToast(`已复制本机地址 ${app.hostSnap.lan_ip}:${app.hostSnap.port}`);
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
    showToast('已刷新设备状态与画面预览');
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
  $('menuEdit').addEventListener('click', () => {
    const dev = getSelectedDevice();
    if (dev) openEditModal(dev);
  });
  $('menuWOL').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev || !dev.mac) return;
    const r = await apiPost('/api/hub/wol', { mac: dev.mac });
    showToast(r.ok ? `已向 ${dev.alias} 发送局域网唤醒包` : ('唤醒失败：' + (r.error || '')));
  });
  $('menuDel').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev || !dev.saved) return;
    const res = await apiPost('/api/hub/devices/delete', { id: dev.id });
    app.savedDevices = res.devices || [];
    app.probeCache.delete(dev.id);
    app.lastMonitorsSig = '';
    rebuildMergedDevices(null);
    renderSidebarDevices(true);
    renderDeviceStage();
    showToast('已从列表移除');
  });

  // Hero & Dock Actions
  $('btnHeroEnter').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, fromHero: true }));
  $('btnHeroDisconnect').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev) return;
    const r = await apiPost('/api/hub/session/close', { addr: dev.addr });
    app.outgoing = r.outgoing || [];
    renderSidebarDevices(true);
    renderDeviceStage();
    showToast('已断开远程控制');
  });
  $('btnActFiles').addEventListener('click', () => triggerDeviceAction({ type: 'files', dir: 'desktop' }));
  $('btnActViewOnly').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: 'office', viewOnly: true }));
  $('btnActGame').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: 'game' }));
  $('btnActPrivacy').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, privacyScreen: true }));

  // Inline PIN & Diagnostic actions
  $('btnInlinePinVerify').addEventListener('click', verifyInlinePinAndConnect);
  $('inlinePinInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') verifyInlinePinAndConnect(); });
  $('btnDiagMesh')?.addEventListener('click', () => {
    switchView('mesh');
    refreshMeshStatus(true);
  });
  $('btnDiagRetry').addEventListener('click', async () => {
    showToast('正在重新扫描并检测...');
    await runDiscover();
  });
  $('btnDiagEdit').addEventListener('click', () => {
    const dev = getSelectedDevice();
    if (dev) openEditModal(dev);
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

  // Quick Connect
  $('qcAddr').addEventListener('paste', (e) => {
    const text = (e.clipboardData || window.clipboardData)?.getData('text') || '';
    if (trySmartSplitAddrPin(text)) e.preventDefault();
  });
  $('qcAddr').addEventListener('keydown', (e) => { if (e.key === 'Enter') runQuickLaunch('session'); });
  $('qcPin').addEventListener('keydown', (e) => { if (e.key === 'Enter') runQuickLaunch('session'); });
  document.querySelectorAll('#qcModeSeg .seg-btn').forEach((b) => {
    b.addEventListener('click', () => {
      app.qcMode = b.dataset.mode;
      document.querySelectorAll('#qcModeSeg .seg-btn').forEach((x) => x.classList.toggle('active', x === b));
    });
  });
  $('btnQcProbe').addEventListener('click', runQuickProbe);
  $('btnQcConnect').addEventListener('click', () => runQuickLaunch('session'));
  $('btnQcFiles').addEventListener('click', () => runQuickLaunch('files'));

  // This PC Host Controls
  $('btnTpCopyAddr').addEventListener('click', () => {
    if (!app.hostSnap) return;
    window.hubCopyText && window.hubCopyText(`${app.hostSnap.lan_ip}:${app.hostSnap.port}`);
    showToast('已复制局域网地址');
  });
  $('btnTpCopyBoth').addEventListener('click', () => {
    if (!app.hostSnap) return;
    window.hubCopyText && window.hubCopyText(`${app.hostSnap.lan_ip}:${app.hostSnap.port}  PIN:${app.hostSnap.pin}`);
    showToast('已复制地址与 PIN 码（可在对方快速直连直接粘贴）');
  });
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

  // Built-in EasyTier Mesh VPN Controls
  $('btnMeshStart')?.addEventListener('click', handleMeshStart);
  $('btnMeshStop')?.addEventListener('click', handleMeshStop);
  $('btnMeshQuickImport')?.addEventListener('click', handleMeshImportZip);
  $('btnMeshErrImport')?.addEventListener('click', handleMeshImportZip);
  const handleMeshRefreshPeers = async () => {
    if (app.meshBusy) return;
    app.meshBusy = true;
    renderMeshView();
    showToast('正在测速筛选可用公益节点...');
    try {
      const res = await apiPost('/api/hub/mesh/refresh-peers', {});
      if (res.status) updateMeshState(res.status);
      if (res.ok) {
        const cnt = Array.isArray(res.peers) ? res.peers.length : 0;
        showToast(`已切换 ${cnt} 个可用节点；如对方节点不同，请重新复制口令发给对方`);
        setTimeout(() => { refreshMeshStatus(true); runDiscover(); }, 2500);
      } else {
        showToast('获取失败：' + (res.error || '请检查网络'));
      }
    } finally {
      app.meshBusy = false;
      renderMeshView();
    }
  };
  $('btnMeshErrRefreshPeers')?.addEventListener('click', handleMeshRefreshPeers);
  $('btnMeshFetchPeers')?.addEventListener('click', handleMeshRefreshPeers);

  $('btnMeshSetupPaste')?.addEventListener('click', () => pasteIntoMeshInput('meshSetupJoinInput', 'meshSetupJoinErr'));
  $('btnMeshSetupJoin')?.addEventListener('click', () => submitMeshJoin('meshSetupJoinInput', 'meshSetupJoinErr', 'btnMeshSetupJoin'));
  $('meshSetupJoinInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') submitMeshJoin('meshSetupJoinInput', 'meshSetupJoinErr', 'btnMeshSetupJoin');
  });

  $('btnMeshActivePaste')?.addEventListener('click', () => pasteIntoMeshInput('meshActiveJoinInput', 'meshActiveJoinErr'));
  $('btnMeshActiveJoin')?.addEventListener('click', () => submitMeshJoin('meshActiveJoinInput', 'meshActiveJoinErr', 'btnMeshActiveJoin'));
  $('meshActiveJoinInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') submitMeshJoin('meshActiveJoinInput', 'meshActiveJoinErr', 'btnMeshActiveJoin');
  });

  $('btnMeshMore')?.addEventListener('click', (e) => {
    e.stopPropagation();
    $('meshMoreMenu')?.classList.toggle('hidden');
  });
  $('meshInviteVal')?.addEventListener('click', (e) => {
    if (app.meshRevealCode) e.target.select();
  });

  $('btnMeshRescan')?.addEventListener('click', async () => {
    showToast('正在刷新组网节点与设备列表...');
    await refreshMeshStatus(true);
    await runDiscover();
  });
  $('btnMeshCancelDl')?.addEventListener('click', async () => {
    await apiPost('/api/hub/mesh/cancel', {});
    showToast('已取消下载');
  });
  $('btnMeshCopyVip')?.addEventListener('click', () => {
    const st = app.meshState;
    if (!st || !st.virtual_ip) return;
    const port = (app.hostSnap && app.hostSnap.port) || 9477;
    window.hubCopyText && window.hubCopyText(`${st.virtual_ip}:${port}`);
    showToast('已复制本机跨网虚拟地址');
  });
  $('menuMeshCopyVipPin')?.addEventListener('click', () => {
    const st = app.meshState;
    if (!st || !st.virtual_ip) return;
    const port = (app.hostSnap && app.hostSnap.port) || 9477;
    const pin = (app.hostSnap && app.hostSnap.pin) || '';
    window.hubCopyText && window.hubCopyText(`${st.virtual_ip}:${port}  PIN:${pin}`);
    showToast('已复制虚拟地址与 PIN 码');
  });
  $('btnMeshCopyCode')?.addEventListener('click', () => {
    const st = app.meshState;
    if (!st || !st.invite_code) return;
    window.hubCopyText && window.hubCopyText(st.invite_code);
    showToast('已复制组网口令，发给另一台电脑粘贴加入即可');
  });
  $('menuMeshToggleCode')?.addEventListener('click', () => {
    app.meshRevealCode = !app.meshRevealCode;
    renderMeshView();
  });
  $('menuMeshRotateCode')?.addEventListener('click', async () => {
    if (app.meshBusy) return;
    app.meshBusy = true;
    renderMeshView();
    try {
      const res = await apiPost('/api/hub/mesh/rotate', {});
      if (res.status) updateMeshState(res.status);
      showToast(res.ok ? '已生成新口令（另一台电脑需重新粘贴新口令）' : ('更换失败：' + (res.error || '')));
    } finally {
      app.meshBusy = false;
      renderMeshView();
    }
  });
  $('swMeshAutoStart')?.addEventListener('change', async (e) => {
    const want = e.target.checked;
    const res = await apiPost('/api/hub/mesh/config', { auto_start: want });
    if (res.status) updateMeshState(res.status);
    showToast(want ? '已开启随 AirPane 自动连回组网' : '已关闭自动连回组网');
  });
  $('btnMeshEnableElev')?.addEventListener('click', async () => {
    showToast('请在弹出的系统授权 (UAC) 窗口点「是」...');
    const r = await apiPost('/api/hub/host/elevated-task', { enable: true });
    showToast(r.ok ? '已启用高权限开机常驻守护（下次开机免弹窗自动连）' : ('启用失败：' + (r.error || '')));
    await refreshState(true);
    await refreshMeshStatus(true);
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
  await refreshState(false);
  await syncUpdateStatusOnBoot();
  await runDiscover();
  setTimeout(() => checkForUpdates(true), 1800);
  setInterval(() => refreshState(false), 3000);
}

boot();
