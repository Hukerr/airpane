// AirPane LAN dashboard
const $ = (id) => document.getElementById(id);

const app = {
  view: 'device', // 'device' | 'settings'
  settingsTab: 'general', // 'general' | 'security' | 'about'
  discoverGen: 0,
  discoverPromise: null,
  pinEditing: false,
  probeInFlight: new Map(),
  pinDeviceId: '',
  selectionExplicit: false,
  scanning: false,
  pinHideTimer: null,
  encoderBusy: false,
  pendingAction: null,
  dismissedLiveIds: new Set(),
  hostSnap: null,
  cmOpen: false,
  cmBusy: false,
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
  checks: null,
  savingInterval: false,
  loginPending: false,
  adminPending: false,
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

function routeLabel(dev, probe) {
  const addr = probe?.active_addr || dev.addr;
  return addr?.startsWith('[') ? '局域网 IPv6' : '局域网';
}

function verifiedAuth(probe, fallback) {
  return probe?.info?.peer_id ? 'cert:' + probe.info.peer_id : fallback;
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
  shift.requests++;
  try {
    const r = await fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    });
    return await r.json();
  } finally {
    shift.requests--;
  }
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
  document.querySelectorAll('[data-profile]').forEach((b) => b.classList.toggle('active', b.dataset.profile === app.defaultProfile));
  if (persist) savePrefs({ defaultProfile: app.defaultProfile });
}

// Merge saved devices, LAN discovery replies and probe results.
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
    const isOnline = probe ? !!probe.online : !!live;
    const liveAddr = live ? formatHostPort(live.ip, live.port) : '';
    const useProbeAddr = probe && probe.online && probe.active_addr;
    const useLiveAddr = liveAddr && (!probe || probe.online);
    const resolvedAddr = useProbeAddr ? probe.active_addr : (useLiveAddr ? liveAddr : s.addr);
    const eps = (probe && probe.info && Array.isArray(probe.info.endpoints) && probe.info.endpoints.length)
      ? probe.info.endpoints
      : (s.endpoints || []);
    const mergedMAC = (live && live.mac) || s.mac || '';
    const mergedHostname = probe?.info?.hostname || (s.peer_id ? s.hostname : live?.hostname) || probe?.hostname || s.hostname || '';
    const hasNickname = s.alias && s.alias !== s.hostname && s.alias !== s.addr;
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
      alias: hasNickname ? s.alias : (mergedHostname || s.alias || s.addr),
      hostname: mergedHostname,
      addr: resolvedAddr,
      endpoints: eps,
      peerId: s.peer_id || live?.peer_id || '',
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
    if (a.online !== b.online) return a.online ? -1 : 1;
    if (a.favorite !== b.favorite) return a.favorite ? -1 : 1;
    return a.alias.localeCompare(b.alias);
  });

  app.mergedDevices = out;
  const current = getSelectedDevice();
  if (!current || (!app.selectionExplicit && !current.online && out[0]?.online)) {
    app.selectionExplicit = false;
    app.selectedId = out[0]?.id || '';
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
    if (probe.error_code === 'firewall_blocked' || probe.error_code === 'policy_blocked') {
      return { key: 'warn', online: false, probe, outgoing };
    }
    return { key: 'offline', online: false, probe, outgoing };
  }
  return { key: dev.online ? 'online' : 'offline', online: !!dev.online, probe: null, outgoing };
}

function closeMoreMenu() {
  $('devMoreMenu')?.classList.add('hidden');
}

async function copyTextSafe(text) {
  if (window.hubCopyText) return window.hubCopyText(text);
  return navigator.clipboard.writeText(text);
}

function renderNavigation() {
  const home = app.view === 'device';
  const security = !home && app.settingsTab === 'security';
  $('navHome').classList.toggle('active', home);
  $('navSecurity').classList.toggle('active', security);
  $('navSettings').classList.toggle('active', !home && !security);
  $('pageName').textContent = home ? '设备工作台' : (security ? '本机与授权' : '软件设置');
}

function switchSettingsTab(tab) {
  const valid = ['general', 'security', 'about'];
  app.settingsTab = valid.includes(tab) ? tab : 'general';
  document.querySelectorAll('.set-tab').forEach((b) => {
    b.classList.toggle('active', b.dataset.tab === app.settingsTab);
    b.setAttribute('aria-selected', String(b.dataset.tab === app.settingsTab));
  });
  $('setTabGeneral')?.classList.toggle('hidden', app.settingsTab !== 'general');
  $('setTabSecurity')?.classList.toggle('hidden', app.settingsTab !== 'security');
  $('setTabAbout')?.classList.toggle('hidden', app.settingsTab !== 'about');
  renderHostViews();
  renderNavigation();
}

function switchView(v, tab) {
  closeMoreMenu();
  if (v !== 'device') revealLocalPin(false);
  app.view = v;
  $('viewDevice')?.classList.toggle('hidden', v !== 'device');
  $('viewSettings')?.classList.toggle('hidden', v !== 'settings');

  renderNavigation();
  renderSidebarDevices();
  if (v === 'device') renderDeviceStage();
  if (v === 'settings') switchSettingsTab(tab || app.settingsTab);
}

function connectionHint(st) {
  if (st.key !== 'online') return deviceLabels[st.key];
  if (st.probe?.error_code === 'invite_required') return '需要一次性配对码';
  if (st.probe?.need_pin) return '需要 PIN';
  if (st.probe?.auth_ok) return '已配对 · 双击连接';
  return '在线';
}

function renderSummary() {
  const online = app.mergedDevices.filter(d => getDeviceState(d).online).length;
  const count = app.mergedDevices.length;
  $('summary').textContent = app.scanning ? '正在查找同一网络中的电脑…'
    : count ? `局域网内有 ${online} 台电脑在线` : '自动查找同一局域网内的电脑';
  $('emptyTitle').textContent = app.scanning ? '正在查找电脑…' : '还没发现其他电脑';
  $('btnRescan').disabled = app.scanning;
  $('scanIcon').classList.toggle('spinning', app.scanning);
}

function renderSidebarDevices(force = false) {
  const list = $('deviceList');
  const term = $('deviceSearch').value.trim().toLowerCase();
  const devices = app.mergedDevices.filter((d) => !term ||
    [d.alias, d.hostname, d.addr, ...(d.endpoints || []).map(ep => ep.addr)]
      .some(value => String(value || '').toLowerCase().includes(term)));
  $('sbDevCount').textContent = String(app.mergedDevices.length);
  renderSummary();
  const sig = JSON.stringify([term, devices.map(d => {
    const st = getDeviceState(d);
    return [d.id, d.alias, d.favorite, st.key, connectionHint(st)];
  })]);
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
    const dotCls = st.key === 'offline' ? '' : st.key;
    const isOff = st.key === 'offline' || st.key === 'warn';
    const hint = connectionHint(st);
    const tip = `${d.alias} · ${hint}`;
    const star = d.favorite ? '★ ' : '';
    return `<button class="dev-item ${active ? 'active' : ''} ${isOff ? 'is-offline' : ''}" data-id="${escHtml(d.id)}" title="${escHtml(tip)}">
      <span class="tile blue"><svg aria-hidden="true" class="icon " viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 4h18v13H3z M12 17v4 M8 21h8"/></svg></span>
      <span class="dev-item-txt"><strong>${star}${escHtml(d.alias)}</strong><small>${escHtml(hint)}</small></span>
      <span class="dev-lead-dot ${dotCls}"></span>
    </button>`;
  }).join('');

  list.querySelectorAll('.dev-item').forEach((btn) => {
    btn.addEventListener('click', () => {
      app.selectionExplicit = true;
      app.selectedId = btn.dataset.id;
      app.lastMonitorsSig = '';
      switchView('device');
      focusPairingField();
      const probe = app.probeCache.get(app.selectedId);
      if (!probe?.online || Date.now() - probe._ts > PROBE_TTL_MS) probeSelectedDevice(false);
    });
    btn.addEventListener('dblclick', (e) => {
      e.preventDefault();
      if (app.selectedId !== btn.dataset.id) return;
      if (!focusPairingField()) $('btnHeroEnter').click();
    });
  });
}

function openDetailModal(dev) {
  if (!dev) return;
  const st = getDeviceState(dev);
  const probe = st.probe;
  const info = probe && probe.info;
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
    ['连接方式', st.online ? routeLabel(dev, probe) : '--', false],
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

function focusPairingField() {
  if ($('networkDialog').open || $('nameDialog').open || $('inlinePinBar').classList.contains('hidden')) return false;
  $('inlinePinInput').focus();
  return true;
}

function showPinError(message = '') {
  $('inlinePinError').textContent = message;
  $('inlinePinInput').setAttribute('aria-invalid', String(!!message));
}

function renderDeviceStage() {
  const dev = getSelectedDevice();
  const pinTarget = dev ? JSON.stringify([dev.id, dev.peerId]) : '';
  const changed = app.pinDeviceId !== pinTarget;
  if (changed) {
    app.pinDeviceId = pinTarget;
    app.pendingAction = null;
    $('inlinePinInput').value = '';
    showPinError();
    $('heroThumbImg').removeAttribute('src');
    $('heroThumbImg').classList.add('hidden');
    $('heroCard').classList.remove('has-thumb');
  }
  if (!dev) {
    $('deviceEmptyState').classList.remove('hidden');
    $('deviceDetailWrap').classList.add('hidden');
    for (const id of ['controllingStrip', 'inlinePinBar', 'inlineDiagBar', 'monitorsStrip']) {
      $(id).classList.add('hidden');
    }
    return;
  }
  $('deviceEmptyState').classList.add('hidden');
  $('deviceDetailWrap').classList.remove('hidden');

  const st = getDeviceState(dev);
  const { key: stateKey, online: isOnline, probe, outgoing } = st;
  const info = probe && probe.info;
  $('devTitle').textContent = dev.alias;
  $('devStatusPill').className = 'status-pill ' + stateKey;
  if ($('devStatusText')) {
    $('devStatusText').textContent = deviceLabels[stateKey];
  }

  // Overflow menu states
  $('menuFav').textContent = dev.favorite ? '取消置顶收藏' : '置顶收藏';
  $('menuWOL').disabled = !dev.mac;
  $('menuWindowsLogin').disabled = !dev.saved;
  $('menuDel').classList.toggle('hidden', !dev.saved && isOnline);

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

  const hasSession = outgoing.length > 0;
  const inviteOnly = isOnline && probe?.error_code === 'invite_required';
  const needPin = !hasSession && isOnline && !!probe?.need_pin;
  const missingEncoder = isOnline && probe?.auth_ok && info?.ffmpeg_found === false;
  const heroCard = $('heroCard');
  heroCard.classList.toggle('hidden', needPin);
  heroCard.classList.toggle('is-offline', !isOnline);
  $('heroDock').classList.toggle('hidden', !isOnline || inviteOnly);
  $('btnActViewOnly').disabled = $('btnActPrivacy').disabled = !!missingEncoder;
  $('btnHeroEnter').classList.toggle('hidden', !!missingEncoder && !hasSession);
  $('heroCtaLabel').textContent = hasSession ? '显示远控窗口'
    : inviteOnly ? '输入一次性配对码'
    : isOnline ? '连接桌面' : '重新连接';
  $('heroStateHint').textContent = hasSession ? deviceLabels[stateKey]
    : inviteOnly ? '对方仅允许通过一次性配对码连接'
    : missingEncoder ? '对方尚未安装桌面组件'
    : probe?.auth_ok ? '已配对，可直接连接'
    : isOnline ? '选择连接方式' : '请在对方电脑上打开 AirPane';
  if (!isOnline || !probe?.auth_ok || !info?.allow_preview) {
    $('heroThumbImg').classList.add('hidden');
    $('heroThumbImg').removeAttribute('src');
    heroCard.classList.remove('has-thumb');
  }

  const pinBar = $('inlinePinBar');
  const showingPin = !pinBar.classList.contains('hidden');
  pinBar.classList.toggle('hidden', !needPin);
  if (needPin) {
    const action = app.pendingAction;
    const label = action?.type === 'files' ? '传输文件'
      : action?.viewOnly ? '仅观看' : action?.privacyScreen ? '开启隐私屏' : '连接桌面';
    if (!$('btnInlinePinVerify').disabled) $('btnInlinePinVerify').textContent = label;
    $('inlinePinTitle').textContent = dev.pin ? '请重新输入对方 PIN' : '输入对方 PIN';
    if ((!showingPin || changed) && !app.cmOpen && document.activeElement === document.body &&
        app.view === 'device' && (app.selectionExplicit || app.mergedDevices.filter(d => d.online).length === 1)) {
      focusPairingField();
    }
  } else if (showingPin) {
    $('inlinePinInput').value = '';
    showPinError();
    app.pendingAction = null;
  }
  for (const [id, active] of [['btnActFiles', app.pendingAction?.type === 'files'],
    ['btnActViewOnly', app.pendingAction?.viewOnly], ['btnActPrivacy', app.pendingAction?.privacyScreen]]) {
    $(id).classList.toggle('active', needPin && !!active);
  }

  // Contextual Strip B: Plain-language offline / pairing bar
  const diagBar = $('inlineDiagBar');
  const needsUpgrade = probe?.error_code === 'upgrade';
  const showDiag = needsUpgrade || stateKey === 'locked' || missingEncoder || (!isOnline && probe && !probe.online && probe.error_hint);
  diagBar.classList.toggle('hidden', !showDiag);
  if (showDiag) {
    let title = '设备当前未在线';
    let desc = '请确认对方电脑已开机并运行 AirPane';
    if (needsUpgrade) {
      title = '对方需要更新 AirPane';
      desc = probe.error_hint;
    } else if (stateKey === 'locked') {
      title = '对方电脑已锁屏';
      desc = '解锁后会自动恢复画面。已开启 Windows 远程桌面时，可通过右上角菜单登录。';
    } else if (missingEncoder) {
      title = '这台电脑暂时只能传输文件';
      desc = '请在对方电脑点击「安装桌面组件」，安装完成后重试。';
    } else {
      title = ({
        host_mismatch: '设备身份或地址已变化',
        firewall_blocked: '已发现电脑，但连接被拦截',
        policy_blocked: '请确认两台电脑在同一局域网',
        invalid: '无法找到这台电脑',
      })[probe.error_code] || title;
      if (probe.error_code === 'firewall_blocked') {
        desc = '请在对方电脑点击「这台电脑」旁的「允许连接」，确认后重试。';
      } else if (probe.error_code === 'host_mismatch') {
        desc = '为保护你的 PIN，已停止连接。请重新查找并确认电脑名称。';
      } else if (probe.error_code === 'policy_blocked') {
        desc = '请检查两台电脑能否互访，访客 Wi-Fi 可能会隔离设备。';
      }
    }
    $('inlineDiagTitle').textContent = title;
    $('inlineDiagText').textContent = desc;
  }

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
    if (!cur || cur.id !== dev.id || cur.addr !== dev.addr ||
        !app.probeCache.get(dev.id)?.info?.allow_preview) return;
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
      peer_id: dev.pin ? undefined : dev.peerId,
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
  app.selectionExplicit = true;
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
    if (!probe?.online) {
      showToast(probe?.error_hint || '暂时连不上这台电脑，请确认对方已打开 AirPane');
      return;
    }
  }

  if (probe.error_code === 'invite_required') {
    openConnectModal();
    return;
  }
  if (probe.need_pin) {
    const repeat = app.pendingAction && action.type === app.pendingAction.type &&
      !!action.viewOnly === !!app.pendingAction.viewOnly && !!action.privacyScreen === !!app.pendingAction.privacyScreen;
    app.pendingAction = repeat ? null : action;
    renderDeviceStage();
    focusPairingField();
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
      showToast('请先在对方电脑安装桌面组件，文件传输仍可用');
      return;
    }
    const targetAddr = (probe && probe.online && probe.active_addr) || dev.addr;
    const r = await apiPost('/api/hub/launch-session', {
      device_id: dev.saved ? dev.id : '',
      addr: targetAddr,
      pin: verifiedAuth(probe, dev.pin),
      alias: dev.alias,
      hostname: dev.hostname,
      mac: dev.mac,
      display_id: action.displayId || 1,
      profile: action.profile || app.defaultProfile,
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
  if (!dev || $('inlinePinBar').classList.contains('hidden')) return;
  const input = $('inlinePinInput');
  const pin = input.value.trim();
  if (!pin) {
    showPinError('请输入对方电脑的 PIN');
    input.focus();
    return;
  }
  const btn = $('btnInlinePinVerify');
  if (btn.disabled) return;
  const action = app.pendingAction || { type: 'session', displayId: 1, profile: app.defaultProfile };
  app.selectionExplicit = true;
  showPinError();
  input.readOnly = btn.disabled = true;
  btn.textContent = '连接中…';
  try {
    const probe = await apiPost('/api/hub/probe', {
      device_id: dev.saved ? dev.id : '',
      addr: dev.addr,
      peer_id: dev.peerId,
      pin,
    });
    if (app.selectedId !== dev.id || getSelectedDevice()?.peerId !== dev.peerId) return;
    if (!probe.online || probe.error_code === 'invite_required') {
      probe._ts = Date.now();
      app.probeCache.set(dev.id, probe);
      renderSidebarDevices();
      return;
    }
    if (probe.need_pin || !probe.auth_ok) {
      showPinError(probe.error_hint || 'PIN 不正确，请核对后重试');
      input.select();
      return;
    }
    const verifiedAddr = probe.active_addr || dev.addr;
    const preserveAlias = dev.saved && dev.alias && dev.alias !== dev.hostname && normAddr(dev.alias) !== normAddr(dev.addr) && normAddr(dev.alias) !== normAddr(verifiedAddr);
    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias: preserveAlias ? dev.alias : ((probe.info && probe.info.hostname) || dev.alias),
      hostname: (probe.info && probe.info.hostname) || dev.hostname,
      addr: verifiedAddr,
      endpoints: probe.info?.endpoints,
      pin: verifiedAuth(probe, pin),
      mac: (probe.info && probe.info.mac) || dev.mac,
      favorite: dev.favorite,
      gpu: (probe.info && probe.info.displays && probe.info.displays[0] && probe.info.displays[0].adapter_name) || dev.gpu,
      backend_label: (probe.info && probe.info.caps && probe.info.caps.backend_label) || dev.backendLabel,
      display_count: (probe.info && probe.info.displays && probe.info.displays.length) || dev.displayCount,
    });
    if (!res.ok || !res.device?.id) return showPinError(res.error || '保存设备失败，请重试');
    if (res.devices) app.savedDevices = res.devices;
    if (app.selectedId !== dev.id || getSelectedDevice()?.peerId !== dev.peerId) return;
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
    if (!updated || updated.id !== newId) return;
    if (probe.info?.allow_preview) loadHeroThumbnail(updated, true);
    await triggerDeviceAction(action);
  } catch (_) {
    if (app.selectedId === dev.id) showPinError('连接中断，请重试');
  } finally {
    input.readOnly = btn.disabled = false;
    renderDeviceStage();
  }
}

// Edit Modal
function openEditModal(dev) {
  $('editAlias').value = dev.alias || dev.hostname || '';
  $('editPin').value = '';
  $('editPin').placeholder = dev.saved && dev.peerId ? '已配对，无需 PIN' : '输入连接 PIN';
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
    errEl.textContent = '请输入有效的局域网 IP，可附加端口号';
    errEl.classList.remove('hidden');
    return;
  }

  app.editBusy = true;
  const saveBtn = $('btnEditSave');
  saveBtn.disabled = true;
  try {
    let probe = null;
    if (pin) {
      probe = await apiPost('/api/hub/probe', { addr, pin, peer_id: dev.peerId, exact: true });
      if (!probe.auth_ok) {
        errEl.textContent = probe.error_hint || 'PIN 码验证失败，请核对对方 PIN';
        errEl.classList.remove('hidden');
        return;
      }
    }

    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias,
      hostname: (probe && probe.hostname) || dev.hostname,
      addr,
      pin: probe ? verifiedAuth(probe, pin) : undefined,
      mac: (probe && probe.info && probe.info.mac) || dev.mac,
      favorite: dev.favorite,
      gpu: (probe && probe.info && probe.info.displays && probe.info.displays[0] && probe.info.displays[0].adapter_name) || dev.gpu,
      backend_label: (probe && probe.info && probe.info.caps && probe.info.caps.backend_label) || dev.backendLabel,
      display_count: (probe && probe.info && probe.info.displays && probe.info.displays.length) || dev.displayCount,
    });
    if (!res.ok) {
      errEl.textContent = res.error || '保存设备失败';
      errEl.classList.remove('hidden');
      return;
    }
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

function findMatchingMergedDevice(ref) {
  if (!ref) return null;
  const hostLow = String(ref.hostname || '').trim().toLowerCase();
  const macLow = String(ref.mac || '').trim().toLowerCase();
  const idLow = String(ref.id || '').trim().toLowerCase();
  const addr = normAddr(ref.addr);
  return app.mergedDevices.find((d) => {
    if (idLow.startsWith('peer:') && d.peerId) return idLow === 'peer:' + d.peerId;
    if (idLow && String(d.id || '').toLowerCase() === idLow) return true;
    if (macLow && d.mac) return d.mac.toLowerCase() === macLow;
    if (hostLow && d.hostname) return d.hostname.toLowerCase() === hostLow;
    if (!addr) return false;
    return [d.addr, ...(d.endpoints || []).map(ep => ep.addr)].some(a => normAddr(a) === addr);
  }) || null;
}

function classifyConnectInput(raw) {
  const text = String(raw || '').trim().replace(/：/g, ':');
  if (!text) return { kind: 'empty' };
  if (/^AP1-[A-Za-z0-9_-]{32,}$/.test(text)) return { kind: 'invite', raw: text };
  const parts = text.match(/^(\S+)(?:\s+(?:PIN\s*[:=]?\s*)?([A-Za-z0-9_-]{3,12}))?$/i);
  const addr = parts && normAddr(parts[1]);
  return addr ? { kind: 'direct', addr, pin: parts[2] || '' } : { kind: 'unknown' };
}

function setCmMessage(type, text) {
  const msg = $('cmMessage');
  msg.className = text ? type : 'hidden';
  msg.textContent = text;
}

function openConnectModal() {
  app.cmOpen = true;
  setCmMessage('', '');
  $('connectModal').classList.remove('hidden');
  renderConnectModal();
  $('cmInput').focus();
}

function closeConnectModal() {
  app.cmOpen = false;
  $('connectModal').classList.add('hidden');
  $('cmInput').value = $('cmPinInput').value = '';
}

function renderConnectModal() {
  const parsed = classifyConnectInput($('cmInput').value);
  $('cmPinRow').classList.toggle('hidden', parsed.kind !== 'direct' || !!parsed.pin);
  for (const id of ['cmInput', 'cmPinInput', 'btnCmPaste', 'btnCmConnect', 'btnCmFiles', 'btnCmInvite', 'btnNetworkHelp']) {
    $(id).disabled = app.cmBusy;
  }
}

async function copyInvite() {
  try {
    const res = await apiPost('/api/hub/invite', {});
    if (!res.code) throw new Error(res.error || '生成配对码失败');
    await copyTextSafe(res.code);
    const text = '本机配对码已复制，10 分钟内可使用一次。重新生成会使旧码失效。';
    if (app.cmOpen) setCmMessage('ok', text);
    else showToast(text);
  } catch (err) {
    showToast(err.message || '无法复制配对码，请重试');
  }
}

async function handleConnectSubmit(mode = 'session') {
  if (app.cmBusy) return;
  const parsed = classifyConnectInput($('cmInput').value);
  if (!['invite', 'direct'].includes(parsed.kind)) {
    setCmMessage('err', '请粘贴完整的一次性配对码，或输入局域网地址。');
    $('cmInput').focus();
    return;
  }
  app.cmBusy = true;
  renderConnectModal();
  setCmMessage('accent', '正在验证对方电脑…');
  try {
    const pin = parsed.pin || $('cmPinInput').value.trim();
    const invite = parsed.kind === 'invite';
    const result = invite
      ? await apiPost('/api/hub/pair', { code: parsed.raw })
      : await apiPost('/api/hub/probe', { addr: parsed.addr, pin, exact: true });
    if (!app.cmOpen) return;
    const probe = invite ? result.probe : result;
    if (!probe?.online || !probe.auth_ok) {
      setCmMessage('err', probe?.need_pin && !pin && !invite ? '请输入对方电脑的 PIN。'
        : probe?.error_hint || result.error || '连接失败，请检查地址和对方的网络。');
      if (probe?.need_pin && !invite) {
        $('cmInput').value = parsed.addr;
        $('cmPinInput').value = '';
        $('cmPinRow').classList.remove('hidden');
        app.cmBusy = false;
        renderConnectModal();
        $('cmPinInput').focus();
      }
      return;
    }
    await finalizePairedDevice(probe.active_addr || parsed.addr, invite ? '' : pin, probe, probe.hostname, mode);
  } catch (_) {
    setCmMessage('err', '连接请求失败，请检查两台电脑是否都已运行 AirPane。');
  } finally {
    app.cmBusy = false;
    renderConnectModal();
  }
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
    alias: existing?.saved && existing.alias && existing.alias !== existing.hostname ? existing.alias : alias,
    hostname: info.hostname || fallbackAlias || '',
    addr: (probe && probe.active_addr) || targetAddr,
    endpoints: info.endpoints,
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
    app.selectionExplicit = true;
    app.selectedId = savedId;
    probe._ts = Date.now();
    app.probeCache.set(savedId, probe);
  }
  rebuildMergedDevices(null);
  renderSidebarDevices(true);
  const modalWasOpen = app.cmOpen;
  if (modalWasOpen) {
    closeConnectModal();
    switchView('device');
    await triggerDeviceAction({ type: mode, displayId: 1, profile: app.defaultProfile, fromHero: true });
  } else {
    renderDeviceStage();
    showToast(`已添加 ${alias}，点击即可进入桌面`);
  }
}
// Render This PC & Settings views
function revealLocalPin(visible) {
  clearTimeout(app.pinHideTimer);
  visible = visible && !!app.hostSnap?.pin && !app.hostSnap.paired_only;
  $('btnLocalPin').setAttribute('aria-pressed', String(visible));
  $('localPinValue').textContent = visible ? app.hostSnap.pin : '点击查看';
  $('localPinHint').textContent = app.hostSnap?.paired_only
    ? '仅允许用一次性配对码新增授权。'
    : visible ? '30 秒后自动隐藏。请只告诉信任的人。' : '在另一台电脑上选中本机，输入此 PIN。';
  app.pinHideTimer = visible ? setTimeout(() => revealLocalPin(false), 30000) : null;
}

// Prompt once in the interactive dashboard. Never stack this with LAN consent.
const naming = { first: false, busy: false, offered: false };

function renderNameField() {
  const name = $('nameInput').value.trim();
  const count = Array.from(name).length;
  $('nameLength').textContent = count + ' / 32';
  $('nameLength').classList.toggle('err', count > 32);
  $('nameError').classList.add('hidden');
  $('btnNameSave').disabled = naming.busy || !count || count > 32;
}

function openNameDialog(first = false) {
  const h = app.hostSnap;
  if (!h || $('networkDialog').open || $('nameDialog').open || dashboardHidden()) return false;
  if (first && (naming.offered || h.name_prompted !== false || app.view !== 'device' ||
      app.cmOpen || $('inlinePinInput').value || document.querySelector?.('.modal-backdrop:not(.hidden)'))) return false;
  naming.first = first;
  naming.offered = true;
  $('nameTitle').textContent = first ? '给这台电脑起个名字？' : '修改本机名称';
  $('btnNameSkip').textContent = first ? '暂不设置' : '取消';
  $('nameDefault').textContent = '默认使用 ' + (h.system_name || h.hostname || 'Windows 计算机名');
  $('btnResetName').classList.toggle('hidden', !h.device_name);
  $('nameInput').value = h.device_name || '';
  renderNameField();
  $('nameDialog').showModal();
  $('nameInput').focus();
  $('nameInput').select();
  return true;
}

async function saveDeviceName(reset = false) {
  if (naming.busy || !$('nameDialog').open) return;
  const name = reset ? '' : $('nameInput').value.trim();
  if (!reset && (!name || Array.from(name).length > 32)) return;
  naming.busy = true;
  $('btnNameSave').disabled = $('nameInput').disabled = true;
  try {
    const result = await apiPost('/api/hub/host/name', { name });
    if (!result.ok || !result.host) throw new Error(result.error || '无法保存电脑名称');
    app.hostSnap = result.host;
    $('nameDialog').close();
    renderHostViews();
    if (naming.first) await checkNetwork();
    else showToast(reset ? '已恢复 Windows 计算机名' : '已更新本机名称');
  } catch (err) {
    $('nameError').textContent = err.message || '未能保存，请重试';
    $('nameError').classList.remove('hidden');
    // Even a read-only configuration must never block access to the app.
    if (reset && naming.first) {
      $('nameDialog').close();
      showToast('已跳过，暂时无法保存设置');
      checkNetwork();
    }
  } finally {
    naming.busy = false;
    $('nameInput').disabled = false;
    $('btnNameSave').disabled = !name || Array.from(name).length > 32;
  }
}

function dismissNameDialog() {
  if (naming.busy) return;
  if (naming.first) return saveDeviceName(true);
  $('nameDialog').close();
}

function offerSetup() {
  if (!openNameDialog(true)) return checkNetwork();
}

function renderLoginControls(h) {
  const installed = !!h.elevated_task;
  const active = installed && !!h.admin_login_ready;
  const current = !!h.running_as_admin;
  const busy = app.adminPending || app.loginPending || app.updateActive;
  const connected = !!h.sessions?.length;
  const toggle = $('swAutostart');
  toggle.checked = app.loginPending === 'regular' ? toggle.checked : !!h.autostart;
  toggle.disabled = !!busy || installed;
  $('loginStartupDesc').textContent = installed
    ? '管理员窗口控制已接管登录启动。关闭后可在此设置普通自启。'
    : '以普通用户权限启动，在托盘等待连接。';
  $('btnLoginSecurity').textContent = installed ? '管理登录权限' : '需要远程操作任务管理器？';
  const status = $('adminLoginState');
  status.classList.toggle('on', active && current && !!h.allow_control);
  status.textContent = installed
    ? !active ? '任务已停用' : !current ? '下次登录生效' : !h.allow_control ? '键鼠已关闭' : '已开启'
    : '未开启';
  const action = $('btnAdminLogin');
  action.disabled = !!busy || connected || (!installed && !h.allow_control);
  action.textContent = app.loginPending === 'admin' ? '等待确认…'
    : installed ? '关闭并重启' : '开启并重启';
  $('adminLoginDesc').textContent = app.loginPending === 'admin'
    ? '请在这台电脑上完成 Windows 和 AirPane 的确认。'
    : connected ? '切换权限前，请先断开下方的连入设备。'
    : installed && !active ? 'Windows 已停用登录任务。请先关闭此选项，再重新开启。'
    : !h.allow_control ? '请先允许远端操控键鼠。'
    : !installed ? '在本机授权一次，以后登录就能远程操作任务管理器。所有获准操控本机的设备都将获得此权限。'
    : !current ? '当前以普通权限运行。下次登录 Windows 生效，也可在下方临时重启。'
    : '登录 Windows 后自动生效。安全桌面上的确认仍需在本机完成。关闭会移除登录自启。';
  $('adminOnceRow').classList.toggle('hidden', installed && current);
  $('btnAdminRestart').classList.toggle('hidden', current);
  $('btnAdminRestart').disabled = !h.allow_control || !!busy;
  $('adminStatus').textContent = current
    ? '当前以管理员身份运行。彻底退出后普通启动即可恢复。'
    : !h.allow_control ? '请先允许远端操控键鼠。'
    : '重启 AirPane 会中断远控和文件传输，不更改登录设置。';
}

async function changeLogin(admin, enable) {
  const h = app.hostSnap;
  if (!h || app.adminPending || app.loginPending || app.updateActive) return;
  if (admin ? (enable === !!h.elevated_task || h.sessions?.length || (enable && !h.allow_control)) : h.elevated_task) {
    renderLoginControls(h);
    return;
  }
  app.loginPending = admin ? 'admin' : 'regular';
  renderLoginControls(h);
  try {
    const result = await apiPost('/api/hub/host/' + (admin ? 'elevated-task' : 'autostart'),
      admin ? { enable, confirm: true } : { enable });
    if (!result.ok) throw new Error(result.error || '登录设置未生效');
    if (admin) {
      showToast('正在切换权限并重启 AirPane…');
      return; // Keep both controls locked until the old window closes.
    }
    app.hostSnap = result.host || { ...app.hostSnap, autostart: enable };
    showToast(enable ? '已开启普通登录自启' : '已关闭普通登录自启');
  } catch (err) {
    showToast(err.message || '无法切换权限');
    refreshState(true);
  }
  app.loginPending = false;
  renderLoginControls(app.hostSnap);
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
  const localAddr = formatHostPort(h.lan_ip, h.port);
  $('localPC').textContent = h.hostname || '本机';
  $('settingPCName').textContent = h.hostname || '本机';
  $('btnRenamePC').title = (h.hostname || '本机') + ' · 修改本机名称';
  renderNetworkStatus();
  $('sbBrandBox').disabled = $('btnCopyAddr').disabled = !localAddr;
  $('btnLocalPin').classList.toggle('hidden', !!h.paired_only);
  $('btnInvite').classList.toggle('hidden', !h.paired_only);
  $('grantCount').textContent = `管理授权 · ${(h.grants || []).length} 台电脑`;
  $('memUsage').textContent = localAddr ? '局域网已连接' : '网络未连接';
  $('memUsage').classList.toggle('offline', !localAddr);
  if (!app.pinHideTimer || h.paired_only || h.pin !== $('localPinValue').textContent) revealLocalPin(false);
  const hideInstall = !!h.ffmpeg_path || h.detecting_encoder;
  $('btnLocalEncoder').classList.toggle('hidden', !!hideInstall);
  $('btnInstallEncoder').classList.toggle('hidden', !!hideInstall);
  const dot = $('sbThisPCDot');
  if (dot) {
    if (h.port_conflict) {
      dot.className = 'nav-dot';
    } else if (h.sessions?.length) {
      dot.className = 'nav-dot green';
    } else {
      dot.className = 'nav-dot hidden';
    }
  }

  if ($('tpHostname')) $('tpHostname').textContent = h.hostname || '--';
  $('tpExtraIps').textContent = [localAddr, ...(h.lan_ips || [])
    .filter(ip => ip !== h.lan_ip).map(ip => formatHostPort(ip, h.port))].filter(Boolean).join(' · ') || '暂无局域网地址';

  const portAlert = $('tpPortAlert');
  const limited = h.discover_ok === false;
  portAlert.classList.toggle('hidden', !h.port_conflict && !limited);
  if (h.port_conflict || limited) {
    const issues = [
      h.port_conflict ? `端口 ${h.expected_port || 9477} 正被占用，暂用 ${h.port}。` : '',
      limited ? '其他电脑暂时无法自动发现本机。' : '',
    ];
    $('tpPortAlertText').textContent = issues.join('') + '请退出旧版远控程序，端口释放后 AirPane 会自动恢复。';
  }

  if (!app.pinEditing && document.activeElement !== $('tpPinInput')) {
    $('tpPinInput').value = h.pin || '';
  }
  $('tpRecvDir').textContent = h.receive_dir || '';
  $('tpRecvDir').title = h.receive_dir || '';

  $('swAllowControl').checked = !!h.allow_control;
  renderLoginControls(h);
  $('swAllowPreview').checked = !!h.allow_preview;
  $('swAutoPrivacy').checked = !!h.auto_privacy_screen;
  $('swAudio').checked = !!h.audio_enabled;
  if (!$('swStandby').disabled) $('swStandby').checked = !!h.standby;
  $('btnStandbyUpdate')?.classList.toggle('hidden', !h.standby || !app.standbyPending);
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
  $('tpHardwareLine').textContent = h.detecting_encoder ? '正在检测桌面组件…' : h.ffmpeg_path ? hwParts.join(' · ')
    : '共享本机桌面需要 FFmpeg。可下载 Gyan Windows 版（约 114 MB），也可将 ffmpeg.exe 放在程序旁边后重新检测。';

  const inst = h.app_install || {};
  const linked = inst.has_desktop_shortcut && inst.has_start_menu_shortcut;
  $('installStatusText').textContent = linked
    ? '已创建桌面与开始菜单图标，请保留当前程序文件。'
    : '图标将指向当前程序，移动程序后请重新创建。';
}

async function saveHostConfig(extraMsg, pin = '') {
  // Only an explicit PIN save may commit the draft, never another switch.
  const res = await apiPost('/api/hub/host/config', {
    pin,
    allow_control: $('swAllowControl').checked,
    allow_preview: $('swAllowPreview').checked,
    paired_only: $('swPairedOnly').checked,
    auto_privacy_screen: $('swAutoPrivacy').checked,
    audio_enabled: $('swAudio').checked,
    prevent_sleep: $('swPreventSleep').checked,
    receive_dir: app.hostSnap ? app.hostSnap.receive_dir : '',
  });
  if (!res.ok) {
    showToast(res.error || '设置未保存');
    return;
  }
  if (res.host) app.hostSnap = res.host;
  if (pin && $('tpPinInput').value.trim() === pin && res.host?.pin === pin) app.pinEditing = false;
  renderHostViews();
  if (extraMsg) showToast(extraMsg);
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

// The daemon handles open session and transfer windows. A dashboard can
// volunteer a handoff only after all local edits have actually finished.
const shift = { lastInput: Date.now(), composing: false, requests: 0, frozen: false,
  waiting: false, trial: false, restored: false };

function dashboardSnapshot(now = Date.now()) {
  if ((!shift.waiting && !shift.standby) || !app.hostSnap || shift.trial || shift.frozen || shift.requests ||
      app.savingInterval || shift.composing || now - shift.lastInput < 30000 || app.scanning || app.discoverPromise ||
      app.pinHideTimer || app.cmOpen || app.cmBusy || app.editBusy || app.encoderBusy ||
      app.loginPending || app.adminPending || app.pendingAction || app.launchingKeys.size ||
      app.hostSnap.sessions?.length || app.outgoing.length || network.checking || network.busy ||
      naming.busy || $('networkDialog').open || $('nameDialog').open ||
      document.querySelector?.('.modal-backdrop:not(.hidden), [contenteditable=true]:focus') ||
      $('deviceSearch').value || $('inlinePinInput').value ||
      app.pinEditing || $('tpPinInput').value !== (app.hostSnap.pin || '') || document.activeElement === $('tpPinInput')) return null;
  const panel = $(app.view === 'device' ? 'viewDevice' : 'viewSettings');
  return { tray: false, view: app.view, tab: app.settingsTab,
    selected: app.savedDevices.some(d => d.id === app.selectedId) ? app.selectedId : '',
    scroll: Math.max(0, Math.round(panel.scrollTop || 0)) };
}

function setSwitching(on) {
  shift.frozen = on;
  document.body.inert = on;
  if (on) {
    showToast('已保存当前页面，正在切换版本…');
    clearTimeout(app.toastTimer);
  } else {
    $('toast').classList.add('hidden');
  }
}

async function handoffWhenIdle() {
  const snapshot = dashboardSnapshot();
  if (!snapshot) return;
  if (!shift.waiting) {
    shift.standby = false;
    await apiPost('/api/hub/update/idle', snapshot).catch(() => {});
    return;
  }
  setSwitching(true);
  let switching = false;
  try {
    switching = (await apiPost('/api/hub/update/idle', snapshot)).ok;
  } catch (_) {
    // The old daemon closes its IPC endpoint during handoff.
  } finally {
    if (!switching) setSwitching(false);
  }
}

async function restoreDashboard(data) {
  const state = data.restore;
  if (state && !shift.restored) {
    if (state.selected && app.savedDevices.some(d => d.id === state.selected)) {
      app.selectedId = state.selected;
      app.selectionExplicit = true;
    }
    app.settingsTab = state.tab;
    switchView(state.view, state.tab);
    $(state.view === 'device' ? 'viewDevice' : 'viewSettings').scrollTop = state.scroll;
    shift.restored = true;
  }
  if (!data.trial && !state && !shift.trial) return;
  if (data.trial) shift.trial = true;
  if (data.trial && !shift.frozen) setSwitching(true);
  const res = await apiPost('/api/hub/update/ready', {});
  if (res.ok && !res.testing && shift.frozen) {
    setSwitching(false);
    if (!dashboardHidden()) refreshDevices();
  }
  shift.trial = !!res.testing;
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
      summary.textContent = `当前 v${u.current_version} → v${u.latest_version}${mb}。验签后等待空闲时切换。`;
      btnApply.classList.remove('hidden');
      sbBadge?.classList.remove('hidden');
      $('tabAboutDot')?.classList.remove('hidden');
      if (verBtn) {
        verBtn.textContent = `v${u.latest_version} 可更新`;
        verBtn.classList.add('has-update');
        verBtn.title = '查看自动更新进度';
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
      summary.textContent = '更新通过验签后，将在远控、传输和编辑结束后切换。';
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
    if (active || prog.stage === 'error' || prog.stage === 'waiting') {
      wrap.classList.remove('hidden');
      showExtra = true;
      $('updProgFill').style.width = `${prog.percent || 0}%`;
      $('updProgMsg').textContent = prog.stage === 'error' ? (`更新失败：${prog.error || prog.message}`) : (prog.message || '处理中...');
      const sp = prog.speed_bps > 0 ? ` · ${fmtUpdSpeed(prog.speed_bps)}` : '';
      $('updProgSpeed').textContent = prog.stage === 'error' ? '失败' : `${prog.percent || 0}%${sp}`;
    } else {
      wrap.classList.add('hidden');
    }
    btnApply.classList.toggle('hidden', !u?.has_update || active || prog.stage === 'waiting');
    btnApply.disabled = active;
    $('btnCheckUpdate').disabled = active;
  }
  extra.classList.toggle('hidden', !showExtra);
}

// Only show acknowledged preferences. A delayed status response must not undo
// a newer save, and rendering a dashboard snapshot never starts a timer.
const checkChoices = ['default', '1m', '5m', '15m', '30m', '1h', '6h', '24h', 'off'];

function checkDuration(value) {
  const match = /^([1-9]\d{0,5})([smh])$/.exec(value);
  if (!match) return '关闭';
  const seconds = Number(match[1]) * ({ s: 1, m: 60, h: 3600 })[match[2]];
  if (seconds % 3600 === 0) return seconds / 3600 + ' 小时';
  if (seconds % 60 === 0) return seconds / 60 + ' 分钟';
  return seconds + ' 秒';
}

function renderCheckInterval(state) {
  if (!state?.revision || state.revision < (app.checks?.revision || 0)) return;
  app.checks = state;
  if (app.savingInterval) return;
  const field = $('checkInterval');
  const hint = $('checkIntervalHint');
  const saved = $('checkSaved');
  const value = state.invalid ? '' : state.choice;
  const custom = value && !checkChoices.includes(value);
  $('checkIntervalRow').classList.remove('hidden');
  $('checkDefault').textContent = '默认（' + checkDuration(state.default || '15m') + '）';
  saved.hidden = !custom;
  if (custom) {
    saved.value = value;
    saved.textContent = checkDuration(value) + '（已保存）';
  }
  field.value = value;
  field.disabled = false;
  hint.classList.toggle('warn', state.invalid);
  if (state.invalid) {
    hint.textContent = '无法读取设置，自动检查已暂停。请重新选择间隔。';
  } else if (!state.enabled) {
    hint.textContent = '可随时手动检查，已开始的更新会继续进行。';
  } else if (state.checking) {
    hint.textContent = '正在检查，完成后会按所选间隔安排下次检查。';
  } else if (!state.online) {
    hint.textContent = '当前离线，联网后自动补查。';
  } else if (state.next_check_at) {
    const when = new Date(state.next_check_at);
    const prefix = state.failures ? '上次检查未成功，预计重试时间 ' : '预计下次检查 ';
    hint.textContent = prefix + when.toLocaleString('zh-CN', {
      month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
    });
  } else {
    hint.textContent = '正在安排下次检查…';
  }
}

async function saveCheckInterval() {
  const field = $('checkInterval');
  const choice = field.value;
  if (app.savingInterval || !app.checks || shift.trial || shift.frozen ||
      !checkChoices.includes(choice)) return;
  app.savingInterval = true;
  field.value = app.checks.invalid ? '' : app.checks.choice;
  field.disabled = true;
  $('checkIntervalHint').textContent = '正在保存…';
  try {
    const result = await apiPost('/api/hub/update/interval', { choice });
    if (result.checks) renderCheckInterval(result.checks);
    if (!result.ok || !result.checks?.revision) throw new Error(result.error || '未能保存检查间隔');
    showToast(choice === 'off' ? '已关闭 AirPane 自动检查' : '检查间隔已生效');
  } catch (error) {
    showToast(error.message || '保存失败，请重试');
  } finally {
    app.savingInterval = false;
    renderCheckInterval(app.checks);
  }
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
      renderCheckInterval(st.checks);
      const stage = st.progress && st.progress.stage;
      if (stage === 'restarting') {
        clearInterval(app.updatePollTimer);
        showToast('更新完成，正在自动重启 AirPane...');
      } else if (stage === 'error' || stage === 'idle' || stage === 'waiting') {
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
  }, 750);
}

async function syncUpdateStatusOnBoot() {
  try {
    const st = await apiGet('/api/hub/update/status');
    if (st.current_version) {
      app.currentVersion = st.current_version;
      if (!st.info) $('updStatusTitle').textContent = `AirPane v${st.current_version}`;
    }
    renderUpdateUI(st.info, st.progress);
    renderCheckInterval(st.checks);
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
    if (app.updateActive) beginUpdateStatusPoll();
    if (!silent) showToast(res.progress?.message || '已开始检查签名更新');
  } catch (e) {
    if (!silent) showToast('检查更新失败：' + e.message);
  } finally {
    if (!silent && !app.updateActive) $('btnCheckUpdate').disabled = false;
  }
}

async function startAutoUpdate() {
  if (app.loginPending || app.adminPending || app.updateActive) return;
  if (!window.confirm('将重新检查并下载签名更新。远控、文件传输和编辑期间不会切换。继续吗？')) return;
  app.updateActive = true;
  $('btnApplyUpdate').disabled = $('btnCheckUpdate').disabled = true;
  try {
    const res = await apiPost('/api/hub/update/apply', { force: false });
    if (!res.ok) throw new Error(res.error || '请稍后重试');
    showToast('正在后台下载并校验新版本...');
    beginUpdateStatusPoll();
  } catch (err) {
    app.updateActive = false;
    $('btnApplyUpdate').disabled = $('btnCheckUpdate').disabled = false;
    showToast('启动更新失败：' + err.message);
  }
}

// A restart can offer an action, but cannot consent on the user's behalf.
function showStartupResult(startup, host, version) {
  if (startup === 'updated' || startup === 'updated-retry') {
    network.retryControl = startup === 'updated-retry' && !!host.allow_control &&
      !host.elevated_task && !host.running_as_admin;
    showToast('已更新到 AirPane v' + version);
  } else if (startup === 'control-switch') {
    if (host.running_as_admin && host.elevated_task && host.admin_login_ready && host.allow_control) {
      showToast('完整控制已开启，可以远程操作任务管理器');
    } else if (!host.running_as_admin && !host.elevated_task) {
      showToast('已恢复普通权限');
    } else {
      showToast('请在「设置 → 安全」核对管理员窗口控制状态');
    }
  }
}

async function refreshState(force = false) {
  const gen = app.discoverGen;
  try {
    const data = await apiGet('/api/hub/state' + (force ? '?refresh=1' : ''));
    if (gen !== app.discoverGen) return;
    app.hostSnap = data.host;
    app.standbyPending = !!data.standby_pending && !data.standby_automatic;
    shift.standby = !!data.standby_automatic;
    if (data.startup) showStartupResult(data.startup, data.host, data.current_version);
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
    shift.waiting = !!data.update_waiting;
    if (data.update_status) {
      renderUpdateUI(data.update_status.info, data.update_status.progress);
      renderCheckInterval(data.update_status.checks);
    }
    if (data.trial || data.restore || shift.trial) await restoreDashboard(data);
    if (shift.waiting || shift.standby) await handoffWhenIdle();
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
  if (!background) {
    app.scanning = true;
    renderSummary();
  }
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
    if (!background) {
      app.scanning = false;
      renderSummary();
    }
  }
}

// Only a click on the dialog's confirmation button can request elevation.
// A network change invalidates the token, including while UAC is on screen.
const network = { access: null, checking: null, failed: false, busy: false, prompted: new Set(),
  controlAvailable: false, offerControl: false, retryControl: false, manual: false };

function canSetUpControl() {
  const h = app.hostSnap;
  return network.controlAvailable && h?.allow_control && !h.elevated_task && !h.running_as_admin &&
    !h.sessions?.length && !app.outgoing.length && !app.updateActive && !app.encoderBusy &&
    !app.pendingAction && !app.adminPending && !app.loginPending;
}

function offerFullControl(profile) {
  return canSetUpControl() && (network.manual || !app.hostSnap.control_prompted ||
    (network.retryControl && networkReady(profile)));
}
const networkKinds = { public: '公用', private: '专用', domain: '域网络' };

function networkReady(profile) {
  return profile?.ready === true;
}

function renderNetworkStatus() {
  const h = app.hostSnap;
  if (!h) return;
  const profiles = network.access?.networks || [];
  const ready = profiles.find(networkReady);
  const needsAccess = profiles.length > 0 && !ready;
  const connected = !!formatHostPort(h.lan_ip, h.port);
  const unavailable = network.failed || (connected && network.access && !profiles.length);
  const status = $('localState');
  $('btnLocalAdmin').classList.toggle('hidden', !ready || !canSetUpControl() || !h.ffmpeg_path);
  status.textContent = h.sessions?.length ? '有设备连入' : unavailable ? '检查网络'
    : needsAccess ? '允许连接' : !connected ? '网络未连接'
    : h.discover_ok === false ? '发现受限' : '在线';
  status.classList.toggle('needs-access', needsAccess || !!unavailable);
  status.classList.toggle('offline', !needsAccess && !unavailable && !connected);
  status.classList.toggle('warn', !needsAccess && !unavailable && connected && h.discover_ok === false);
  $('networkSummary').textContent = ready
    ? `已允许「${ready.name || ready.adapter}」内的设备连接本机（${ready.adapter} · ${networkKinds[ready.category]}）。新设备仍需配对。`
    : unavailable ? '暂时无法确认本机的共享状态。可重新检查网络，或继续连接其他电脑。'
    : needsAccess ? '如需共享本机桌面，请在可信网络上允许连接。只看其他电脑可跳过。'
    : '检查当前网络是否允许其他电脑连接本机。';
}

function networkMessage(message = '', error = false) {
  const result = $('networkResult');
  result.textContent = message;
  result.classList.toggle('hidden', !message);
  result.classList.toggle('err', error);
}

function selectedNetwork() {
  return network.access?.networks.find(p => p.token === $('networkChoice').value);
}

function renderNetworkChoice() {
  const profile = selectedNetwork();
  if (!profile) return;
  const ready = networkReady(profile);
  const switching = !ready && network.access.networks.some(networkReady);
  $('networkName').textContent = profile.name || profile.adapter;
  $('networkKind').textContent = profile.adapter + ' · ' + networkKinds[profile.category];
  const full = !switching && offerFullControl(profile);
  const retry = ready && full && network.retryControl;
  network.offerControl = full;
  $('networkTitle').textContent = ready
    ? retry ? '重新允许远程操作任务管理器？' : full ? '也允许远程操作任务管理器？' : '已允许局域网连接'
    : '允许其他电脑连接这台电脑？';
  $('networkControlInfo').classList.toggle('hidden', !full);
  $('networkGuide').classList.toggle('hidden', ready || switching);
  $('networkExplanation').textContent = ready
    ? retry ? 'AirPane 已更新。当前仍是普通连接。你可以重新申请完整控制，也可以保持现状。'
      : full ? '普通连接已开启。保留此选项可继续操作普通窗口。' : '只允许所选网络同一子网内的设备连接。Windows 网络类型和其他应用的防火墙规则保持不变。'
    : (profile.category === 'public' ? '请确认这是你信任的网络。' : '') +
      '仅向本子网开放 AirPane。保留 Windows 当前网络类型，不改其他应用的防火墙规则。' +
      (switching ? '切换后，原网络上的共享和传输会中断。' : '');
  $('networkPairing').textContent = (app.hostSnap?.paired_only
    ? '新设备仍需一次性配对码。' : '新设备仍需输入本机 PIN。') +
    (full ? '选择完整控制后，请在本机完成授权。' : ready ? '' : '如果 Windows 弹出授权窗口，请点「是」。');
  $('btnNetworkAllow').classList.toggle('hidden', !!ready);
  $('btnNetworkAllow').classList.toggle('btn-primary', !full);
  $('btnNetworkFull').classList.toggle('hidden', !full);
  $('btnNetworkFull').textContent = '允许完整控制';
  $('btnNetworkAllow').textContent = switching ? '切换并允许' : full ? '普通连接' : '允许连接';
  $('btnNetworkLater').textContent = ready ? full ? '保持普通连接' : '完成' : switching ? '取消' : '暂不允许';
  networkMessage();
}

async function checkNetwork(manual = false) {
  if (app.loginPending || app.adminPending || network.busy || $('networkDialog').open || $('nameDialog').open || dashboardHidden()) return;
  if (!network.checking) {
    network.checking = apiPost('/api/hub/host/network', {}).catch(() => null)
      .finally(() => { network.checking = null; });
  }
  const response = await network.checking;
  if (app.loginPending || app.adminPending || network.busy || $('networkDialog').open || $('nameDialog').open || dashboardHidden()) return;
  network.failed = !response?.ok || !Array.isArray(response.access?.networks);
  network.manual = manual;
  network.controlAvailable = !network.failed && response.control_available === true;
  if (network.failed) {
    network.access = null;
    renderNetworkStatus();
    if (manual) showToast(response?.error || '暂时无法检查网络，请稍后重试');
    return;
  }
  network.access = response.access;
  renderNetworkStatus();
  const profiles = network.access.networks;
  if (!profiles.length) {
    if (manual) showToast('请先连接 Wi-Fi 或插入网线，再检查本机网络');
    return;
  }
  // A confirmed public network is as ready as any other approved network.
  const choice = profiles.find(networkReady) || profiles.find(p => p.category !== 'public') || profiles[0];
  if (!manual && ((networkReady(choice) && !offerFullControl(choice)) || network.prompted.has(choice.token) ||
      app.view !== 'device' || app.cmOpen || app.hostSnap?.sessions?.length || app.outgoing.length ||
      app.pendingAction || app.updateActive || app.encoderBusy ||
      document.querySelector?.('.modal-backdrop:not(.hidden)') || $('inlinePinInput').value)) return;

  for (const p of profiles) network.prompted.add(p.token);
  const select = $('networkChoice');
  select.innerHTML = profiles.map(p =>
    `<option value="${escHtml(p.token)}">${escHtml(p.name || p.adapter)}${networkReady(p) ? ' · 已允许' : ''}</option>`).join('');
  select.value = choice.token;
  select.classList.toggle('hidden', profiles.length === 1);
  $('networkName').classList.toggle('hidden', profiles.length > 1);
  renderNetworkChoice();
  $('networkDialog').showModal();
}

function closeNetworkDialog() {
  if (network.busy || !$('networkDialog').open) return;
  const remember = network.offerControl && networkReady(selectedNetwork()) && !app.hostSnap?.control_prompted;
  $('networkDialog').close();
  network.retryControl = false;
  if (app.view === 'device' && getSelectedDevice()) focusPairingField();
  // This decision only suppresses the upgrade offer. It never changes the LAN grant.
  if (remember) {
    app.hostSnap.control_prompted = true;
    return apiPost('/api/hub/host/dismiss-control', {}).then(result => {
      if (!result.ok) showToast('未能记住选择，下次可能再次提示');
    }).catch(() => showToast('未能记住选择，下次可能再次提示'));
  }
}

async function allowNetwork(full = false) {
  const selected = selectedNetwork();
  if (network.busy || !$('networkDialog').open || !selected || app.loginPending || app.adminPending) return;
  if (full) {
    if (!network.offerControl) return;
    if (!canSetUpControl()) {
      networkMessage('请先结束远程连接或更新，再重试完整控制。', true);
      return;
    }
  } else if (networkReady(selected)) return;
  network.busy = true;
  const controls = [$('networkChoice'), $('btnNetworkLater'), $('btnNetworkAllow'), $('btnNetworkFull')];
  controls.forEach(el => { el.disabled = true; });
  networkMessage(full ? '请在本机确认 Windows 和 AirPane 的授权提示。' : '正在等待 Windows 确认…');
  let result;
  try {
    if (full) {
      app.loginPending = 'admin';
      renderLoginControls(app.hostSnap);
      result = await apiPost('/api/hub/host/elevated-task',
        { enable: true, confirm: true, network_token: selected.token });
      if (result.ok) {
        networkMessage('已授权，AirPane 将自动重启并打开主窗口。');
        return;
      }
    } else {
      const request = { confirm: true, token: selected.token };
      if (network.offerControl) request.ordinary = true;
      result = await apiPost('/api/hub/host/firewall', request);
      if (result.ok && request.ordinary) app.hostSnap.control_prompted = true;
    }
  } catch (_) {
    networkMessage('暂时无法确认配置结果，请稍后重新检查。', true);
    if (full) $('btnNetworkFull').textContent = '重试完整控制';
    return;
  } finally {
    if (!full || !result?.ok) {
      if (full) {
        app.loginPending = false;
        renderLoginControls(app.hostSnap);
      }
      network.busy = false;
      controls.forEach(el => { el.disabled = false; });
    }
  }
  if (!result.ok) {
    if (result.changed) {
      $('networkDialog').close();
      showToast(result.error);
      await checkNetwork(true);
      if ($('networkDialog').open) networkMessage(result.error, true);
      return;
    }
    networkMessage(result.error || '配置未完成，请重试。', true);
    if (full) $('btnNetworkFull').textContent = '重试完整控制';
    if (!full && !network.offerControl) $('btnNetworkAllow').textContent = '重试';
    return;
  }
  closeNetworkDialog();
  showToast(`已允许「${selected.name || selected.adapter}」连接，Windows 网络类型保持不变`);
  await Promise.all([refreshState(true), checkNetwork(), runDiscover(true)]);
}

function bindEvents() {
  $('btnRenamePC').addEventListener('click', () => openNameDialog());
  $('btnRenameSetting').addEventListener('click', () => openNameDialog());
  $('nameInput').addEventListener('input', renderNameField);
  $('nameInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      return saveDeviceName();
    }
  });
  $('btnNameSave').addEventListener('click', () => saveDeviceName());
  $('btnResetName').addEventListener('click', () => saveDeviceName(true));
  $('btnNameSkip').addEventListener('click', dismissNameDialog);
  $('nameDialog').addEventListener('cancel', (e) => {
    e.preventDefault();
    return dismissNameDialog();
  });
  $('btnCmInvite').addEventListener('click', copyInvite);
  $('btnInvite').addEventListener('click', copyInvite);
  $('navHome').addEventListener('click', () => switchView('device'));
  $('navReceive').addEventListener('click', () => $('btnTpOpenRecv').click());
  $('tray').addEventListener('click', () => $('btnSetHideTray').click());
  for (const id of ['navSecurity', 'localSecurity']) {
    $(id).addEventListener('click', () => switchView('settings', 'security'));
  }
  $('trustedDevices').addEventListener('click', async event => {
    const id = event.target.dataset.revoke;
    if (!id) return;
    const res = await apiPost('/api/hub/revoke', { id });
    showToast(res.ok ? '已撤销授权并断开该电脑的远控会话' : '撤销失败，请重试');
    await refreshState();
  });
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
  $('btnAddDevice').addEventListener('click', openConnectModal);
  $('btnEmptyConnect').addEventListener('click', openConnectModal);
  $('btnCopyAddr').addEventListener('click', () => $('sbBrandBox').click());
  $('btnNetworkHelp').addEventListener('click', () => {
    closeConnectModal();
    checkNetwork(true);
  });
  $('navSettings').addEventListener('click', () => { switchView('settings', 'general'); refreshState(true); });
  $('sbVersionBtn')?.addEventListener('click', () => { switchView('settings', 'about'); refreshState(true); });
  document.querySelectorAll('.set-tab').forEach((btn) => {
    btn.addEventListener('click', () => {
      switchSettingsTab(btn.dataset.tab);
      refreshState(false);
    });
  });
  $('sbBrandBox').addEventListener('click', async () => {
    const addr = formatHostPort(app.hostSnap?.lan_ip, app.hostSnap?.port);
    if (!addr) return;
    try {
      await copyTextSafe(addr);
      showToast('已复制本机地址 ' + addr);
    } catch (_) {
      showToast('复制失败，请检查剪贴板');
    }
  });

  // Global Esc closes active modal or overflow menu
  document.addEventListener('keydown', (e) => {
    if ($('networkDialog').open || $('nameDialog').open) return;
    if (e.ctrlKey && e.key.toLowerCase() === 'k' && !document.querySelector?.('.modal-backdrop:not(.hidden)')) {
      e.preventDefault();
      $('deviceSearch').focus();
      $('deviceSearch').select();
    }
    if (e.key !== 'Escape') return;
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
    if (!res.ok) return showToast(res.error || '保存设备失败');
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
    if (dev.peerId) app.liveByKey.delete('peer:' + dev.peerId);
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
  $('btnHeroEnter').addEventListener('click', () => {
    const st = getDeviceState(getSelectedDevice());
    if (!st.outgoing.length && st.probe?.error_code === 'invite_required') return openConnectModal();
    return triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, fromHero: true });
  });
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
  $('inlinePinInput').addEventListener('input', () => {
    app.selectionExplicit = true;
    showPinError();
  });
  $('inlinePinInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing) return verifyInlinePinAndConnect();
  });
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

  $('btnCmClose')?.addEventListener('click', closeConnectModal);
  $('connectModal')?.addEventListener('click', (e) => {
    if (e.target === $('connectModal')) closeConnectModal();
  });
  $('cmInput').addEventListener('input', () => {
    $('cmPinInput').value = '';
    setCmMessage('', '');
    renderConnectModal();
  });
  $('cmInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing) handleConnectSubmit('session');
  });
  $('cmPinInput')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing) handleConnectSubmit('session');
  });
  $('btnCmPaste')?.addEventListener('click', async () => {
    const txt = await readSystemClipboardText();
    if (!txt) {
      showToast('剪贴板为空，请先复制配对码或局域网地址');
      $('cmInput')?.focus();
      return;
    }
    $('cmInput').value = txt;
    $('cmPinInput').value = '';
    setCmMessage('', '');
    renderConnectModal();
    $('cmInput').focus();
  });
  $('btnCmConnect')?.addEventListener('click', () => handleConnectSubmit('session'));
  $('btnCmFiles')?.addEventListener('click', () => handleConnectSubmit('files'));

  // This PC Host Controls
  $('tpPinInput').addEventListener('input', () => {
    app.pinEditing = $('tpPinInput').value !== (app.hostSnap?.pin || '');
  });
  $('tpPinInput').addEventListener('keydown', (event) => {
    if (event.key !== 'Escape' || event.isComposing) return;
    app.pinEditing = false;
    $('tpPinInput').value = app.hostSnap?.pin || '';
  });
  $('btnTpSavePin').addEventListener('click', () => {
    const v = $('tpPinInput').value.trim();
    if (!v) {
      showToast('连接 PIN 码不能为空，已保留原 PIN 码');
      app.pinEditing = false;
      if (app.hostSnap) $('tpPinInput').value = app.hostSnap.pin || '';
      return;
    }
    saveHostConfig('PIN 码已更新', v);
  });
  $('btnTpOpenRecv').addEventListener('click', () => apiPost('/api/hub/host/open-recv', {}));
  for (const id of ['btnTpFirewall', 'localState', 'btnLocalAdmin']) {
    $(id).addEventListener('click', () => checkNetwork(true));
  }
  $('networkChoice').addEventListener('change', renderNetworkChoice);
  $('btnNetworkAllow').addEventListener('click', () => allowNetwork(false));
  $('btnNetworkFull').addEventListener('click', () => allowNetwork(true));
  $('btnNetworkLater').addEventListener('click', closeNetworkDialog);
  $('networkDialog').addEventListener('cancel', (e) => {
    e.preventDefault();
    closeNetworkDialog();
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

  $('btnAdminRestart').addEventListener('click', async () => {
    const h = app.hostSnap;
    if (!h?.allow_control || h.running_as_admin || app.adminPending || app.loginPending || app.updateActive) return;
    app.adminPending = true;
    renderLoginControls(h);
    try {
      const result = await apiPost('/api/hub/host/restart-admin', { confirm: true });
      if (!result.ok) throw new Error(result.error || '无法请求管理员权限');
      showToast('请在本机确认是否重启 AirPane');
    } catch (err) {
      showToast(err.message || '无法请求管理员权限');
    } finally {
      app.adminPending = false;
      renderLoginControls(app.hostSnap);
    }
  });

  ['swAllowControl', 'swAllowPreview', 'swAutoPrivacy', 'swAudio', 'swPreventSleep'].forEach((id) => {
    $(id)?.addEventListener('change', () => saveHostConfig('设置已生效'));
  });
  $('btnStandbyUpdate')?.addEventListener('click', async e => {
    const button = e.currentTarget;
    if (!app.standbyPending || button.disabled) return;
    button.disabled = true;
    try {
      const result = await apiPost('/api/hub/host/standby-update', { confirm: true });
      if (!result.ok) throw new Error(result.error);
      showToast('待机服务已更新');
    } catch (err) {
      showToast(err.message || '待机服务未更新，可稍后重试');
    } finally {
      button.disabled = false;
      refreshState(true);
    }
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
  $('btnLoginSecurity').addEventListener('click', () => {
    switchView('settings', 'security');
    $('adminLoginRow').scrollIntoView?.({ block: 'center' });
    $('btnAdminLogin').focus();
  });
  $('swAutostart').addEventListener('change', (e) => changeLogin(false, e.target.checked));
  $('btnAdminLogin').addEventListener('click', () => changeLogin(true, !app.hostSnap?.elevated_task));

  // Settings
  document.querySelectorAll('#themeSeg .seg-btn').forEach((b) => b.addEventListener('click', () => applyTheme(b.dataset.theme)));
  document.querySelectorAll('.accent-dot').forEach((b) => b.addEventListener('click', () => applyAccent(b.dataset.accent)));
  document.querySelectorAll('[data-profile]').forEach((b) => b.addEventListener('click', () => {
    applyDefaultProfile(b.dataset.profile);
    showToast('默认模式已更新');
  }));

  $('checkInterval').addEventListener('change', saveCheckInterval);
  $('btnCheckUpdate').addEventListener('click', () => checkForUpdates(false));
  $('btnApplyUpdate').addEventListener('click', startAutoUpdate);
  $('btnOpenReleases').addEventListener('click', () => {
    const u = (app.updateInfo && app.updateInfo.release_url) || 'https://github.com/Hukerr/airpane/releases';
    apiPost('/api/hub/open-url', { url: u });
  });
  $('btnInstallFull').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/app/install-shortcuts', {});
    if (r.ok) {
      showToast('已创建桌面与开始菜单图标');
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

function dashboardHidden() {
  return app.minimized || document.hidden;
}

function refreshDashboard() {
  if ((dashboardHidden() || shift.frozen) && !shift.trial) return;
  refreshState(false);
}

function refreshDevices() {
  if (shift.frozen || dashboardHidden() || app.view !== 'device' || app.cmOpen) return;
  // The network prompt is suppressed during control. Avoid enumerating all
  // Windows firewall rules for an already configured PC on these ticks.
  // Explicit checks and the host's live LAN authorization remain independent.
  const busy = app.hostSnap?.sessions?.length || app.outgoing.length;
  if (!busy || !network.access?.networks?.some(networkReady)) offerSetup();
  runDiscover(false, true);
}

let wasDashboardHidden = false;
function dashboardVisibilityChanged() {
  const hidden = !!dashboardHidden();
  if (hidden === wasDashboardHidden) return;
  wasDashboardHidden = hidden;
  if (hidden) {
    revealLocalPin(false);
    return;
  }
  if (!app.hostSnap) {
    // First launch while minimized. Ask about naming before networking.
    refreshState(false).then(offerSetup);
    runDiscover();
    return;
  }
  refreshDashboard();
  refreshDevices();
}

async function boot() {
  // Prevent dragging files onto Hub WebView2 from replacing the UI with file:/// navigation
  window.addEventListener('dragover', (e) => e.preventDefault());
  window.addEventListener('drop', (e) => e.preventDefault());

  const active = () => { shift.lastInput = Date.now(); };
  for (const type of ['keydown', 'input', 'pointerdown', 'pointermove', 'wheel', 'paste']) {
    document.addEventListener(type, active, { passive: true, capture: true });
  }
  document.addEventListener('compositionstart', () => { shift.composing = true; active(); });
  document.addEventListener('compositionend', () => { shift.composing = false; active(); });
  await loadPrefs();
  bindEvents();
  window.__onMinimized = minimized => {
    app.minimized = minimized;
    dashboardVisibilityChanged();
  };
  if (window.hubIsMinimized) {
    try { app.minimized = await window.hubIsMinimized(); } catch (_) {}
  }
  wasDashboardHidden = !!dashboardHidden();
  document.addEventListener('visibilitychange', dashboardVisibilityChanged);
  await refreshState(false);
  if (!dashboardHidden() && !shift.trial && !shift.frozen) {
    await Promise.all([offerSetup(), runDiscover(), syncUpdateStatusOnBoot()]);
  }
  setInterval(refreshDashboard, 3000);
  setInterval(refreshDevices, 12000);
  window.addEventListener('online', refreshDevices);
}

boot();
