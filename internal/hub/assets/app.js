// AirPane v0.3 Unified Hub · Minimalist Apple macOS Sequoia Controller
const UI_PREFS_KEY = 'airpane_ui_prefs_v1';
const $ = (id) => document.getElementById(id);

const app = {
  view: 'device', // 'device' | 'quick' | 'thispc' | 'settings'
  hostSnap: null,
  savedDevices: [],
  liveByKey: new Map(),
  mergedDevices: [],
  outgoing: [],
  selectedId: '',
  probeCache: new Map(), // deviceId -> ProbeResult
  launchingKeys: new Set(), // client-side rapid-click lock (prevents duplicate launches)
  defaultProfile: 'office',
  qcMode: 'office',
  lastSidebarSig: '',
  lastMonitorsSig: '',
  updateInfo: null,
  updatePollTimer: null,
  toastTimer: null,
};

function escHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

function normAddr(raw) {
  let a = String(raw || '').trim().replace(/^https?:\/\//i, '').replace(/\/+$/, '');
  if (!a) return '';
  if (!a.includes(':')) a += ':9477';
  return a.toLowerCase();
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

// Appearance & Preferences (shared across Hub / Session / Files windows)
function loadPrefs() {
  try {
    const raw = JSON.parse(localStorage.getItem(UI_PREFS_KEY) || '{}');
    applyTheme(raw.theme || 'dark', false);
    applyAccent(raw.accent || 'blue', false);
    applyDefaultProfile(raw.defaultProfile || 'office', false);
  } catch (_) {
    applyTheme('dark', false);
    applyAccent('blue', false);
    applyDefaultProfile('office', false);
  }
}

function savePrefs(patch) {
  try {
    const raw = JSON.parse(localStorage.getItem(UI_PREFS_KEY) || '{}');
    Object.assign(raw, patch);
    localStorage.setItem(UI_PREFS_KEY, JSON.stringify(raw));
  } catch (_) {}
}

function applyTheme(theme, persist = true) {
  document.documentElement.dataset.theme = theme;
  if (window.hubSetDarkChrome) window.hubSetDarkChrome(theme !== 'light');
  document.querySelectorAll('#themeSeg .seg-btn').forEach((b) => b.classList.toggle('active', b.dataset.theme === theme));
  if (persist) savePrefs({ theme });
}

function applyAccent(accent, persist = true) {
  document.documentElement.dataset.accent = accent;
  document.querySelectorAll('.accent-dot').forEach((b) => b.classList.toggle('active', b.dataset.accent === accent));
  if (persist) savePrefs({ accent });
}

function applyDefaultProfile(prof, persist = true) {
  app.defaultProfile = prof === 'game' ? 'game' : 'office';
  document.querySelectorAll('#profileSeg .seg-btn').forEach((b) => b.classList.toggle('active', b.dataset.profile === app.defaultProfile));
  if (persist) savePrefs({ defaultProfile: app.defaultProfile });
}

// Merge saved devices + live UDP LAN discoveries + HTTP probe cache
function rebuildMergedDevices(liveList) {
  if (liveList) {
    app.liveByKey.clear();
    liveList.forEach((h) => {
      const addr = `${h.ip}:${h.port}`;
      if (h.mac) app.liveByKey.set('mac:' + h.mac.toLowerCase(), h);
      if (h.hostname) app.liveByKey.set('host:' + h.hostname.toLowerCase(), h);
      app.liveByKey.set('addr:' + addr.toLowerCase(), h);
    });
  }

  const usedLive = new Set();
  const out = [];

  for (const s of app.savedDevices) {
    const live = (s.mac && app.liveByKey.get('mac:' + s.mac.toLowerCase())) ||
      (s.hostname && app.liveByKey.get('host:' + s.hostname.toLowerCase())) ||
      (s.addr && app.liveByKey.get('addr:' + normAddr(s.addr))) || null;
    if (live) usedLive.add(normAddr(`${live.ip}:${live.port}`));
    const probe = app.probeCache.get(s.id);
    const isOnline = !!live || !!(probe && probe.online);
    out.push({
      id: s.id,
      saved: true,
      online: isOnline,
      alias: s.alias || (live && live.hostname) || (probe && probe.hostname) || s.hostname || s.addr,
      hostname: (live && live.hostname) || (probe && probe.hostname) || s.hostname || '',
      addr: live ? `${live.ip}:${live.port}` : s.addr,
      pin: s.pin || '',
      mac: (live && live.mac) || s.mac || '',
      favorite: !!s.favorite,
      gpu: (live && live.gpu) || s.gpu || '',
      backendLabel: (live && live.backend_label) || s.backend_label || '',
      displayCount: (live && live.display_count) || s.display_count || 1,
      version: (live && live.version) || s.version || '',
    });
  }

  const seenAddr = new Set();
  for (const h of app.liveByKey.values()) {
    const addr = `${h.ip}:${h.port}`;
    const nAddr = normAddr(addr);
    if (usedLive.has(nAddr) || seenAddr.has(nAddr)) continue;
    seenAddr.add(nAddr);
    const id = h.mac ? ('mac:' + h.mac.toLowerCase()) : (h.hostname ? ('host:' + h.hostname.toLowerCase()) : ('addr:' + nAddr));
    out.push({
      id,
      saved: false,
      online: true,
      alias: h.hostname || addr,
      hostname: h.hostname || '',
      addr,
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
  const target = normAddr(dev.addr);
  return (app.outgoing || []).filter((s) => normAddr(s.addr) === target);
}

function closeMoreMenu() {
  $('devMoreMenu')?.classList.add('hidden');
}

function switchView(v) {
  closeMoreMenu();
  app.view = v;
  $('viewDevice').classList.toggle('hidden', v !== 'device');
  $('viewQuick').classList.toggle('hidden', v !== 'quick');
  $('viewThisPC').classList.toggle('hidden', v !== 'thispc');
  $('viewSettings').classList.toggle('hidden', v !== 'settings');

  $('navThisPC').classList.toggle('active', v === 'thispc');
  $('navSettings').classList.toggle('active', v === 'settings');
  renderSidebarDevices(true);
  if (v === 'device') renderDeviceStage();
  if (v === 'thispc' || v === 'settings') renderHostViews();
}

function renderSidebarDevices(force = false) {
  const list = $('deviceList');
  const sig = JSON.stringify(app.mergedDevices.map((d) => [
    d.id, d.alias, d.online, d.favorite, d.displayCount,
    app.view === 'device' && d.id === app.selectedId,
    getOutgoingForDevice(d).length,
    (app.probeCache.get(d.id) || {}).rtt_ms ?? -1,
  ]));
  if (!force && sig === app.lastSidebarSig) return;
  app.lastSidebarSig = sig;

  if (!app.mergedDevices.length) {
    list.innerHTML = `<div class="sb-empty">暂未发现其他电脑</div>`;
    return;
  }

  list.innerHTML = app.mergedDevices.map((d) => {
    const active = app.view === 'device' && d.id === app.selectedId;
    const ctrl = getOutgoingForDevice(d).length > 0;
    const dotCls = ctrl ? 'controlling' : (d.online ? 'online' : '');
    const probe = app.probeCache.get(d.id);
    const rtt = probe && probe.online && typeof probe.rtt_ms === 'number' ? ` · ${probe.rtt_ms}ms` : '';
    const multi = d.displayCount > 1 ? ` · ${d.displayCount}屏` : '';
    const sub = ctrl ? '正在控制' : (d.online ? `在线${rtt}${multi}` : (d.mac ? '离线 · 可唤醒' : '离线'));
    const star = d.favorite ? '★ ' : '';
    return `<button class="dev-item ${active ? 'active' : ''}" data-id="${escHtml(d.id)}">
      <span class="dev-dot ${dotCls}"></span>
      <span class="dev-ic">
        <svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <rect x="2.5" y="4" width="19" height="13" rx="2.5"/><path d="M8.5 20.5h7M12 17v3.5"/>
        </svg>
      </span>
      <span class="dev-item-txt">
        <div class="dev-item-name">${star}${escHtml(d.alias)}</div>
        <div class="dev-item-sub">${escHtml(sub)}</div>
      </span>
    </button>`;
  }).join('');

  list.querySelectorAll('.dev-item').forEach((btn) => {
    btn.addEventListener('click', () => {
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

  const probe = app.probeCache.get(dev.id);
  const isOnline = probe ? probe.online : dev.online;
  const outgoing = getOutgoingForDevice(dev);
  const info = probe && probe.info;

  // Minimalist Header
  $('devTitle').textContent = dev.alias;
  $('devStatusDot').className = 'status-dot ' + (outgoing.length ? 'controlling' : (isOnline ? 'online' : ''));

  const subParts = [];
  subParts.push(outgoing.length ? '正在控制' : (isOnline ? '在线' : '离线'));
  subParts.push(dev.addr);
  if (probe && isOnline && typeof probe.rtt_ms === 'number') subParts.push(`${probe.rtt_ms} ms`);
  const backend = (info && info.caps && info.caps.backend_label) || dev.backendLabel;
  if (backend) subParts.push(backend);
  if (info && info.privacy_active) subParts.push('隐私屏保护中');
  $('devSubtitle').textContent = subParts.join(' · ');

  // Overflow menu states
  $('menuFav').textContent = dev.favorite ? '取消置顶收藏' : '置顶收藏';
  $('menuWOL').disabled = !dev.mac;
  $('menuDel').classList.toggle('hidden', !dev.saved);

  // Hero Primary CTA (adapts cleanly to controlling / online / offline states)
  const img = $('heroThumbImg');
  const btnDisconnect = $('btnHeroDisconnect');
  if (outgoing.length > 0) {
    $('heroCtaLabel').textContent = '回到控制窗口';
    $('heroSubHint').textContent = outgoing.length > 1 ? `已打开 ${outgoing.length} 个远程屏幕窗口` : `正在控制 屏 #${outgoing[0].display_id}`;
    btnDisconnect.classList.remove('hidden');
  } else if (!isOnline) {
    img.classList.add('hidden');
    btnDisconnect.classList.add('hidden');
    $('heroCtaLabel').textContent = dev.mac ? '局域网唤醒' : '尝试连接';
    $('heroSubHint').textContent = dev.mac ? `向 ${dev.mac} 发送魔术包开机` : '点击重新探测并连接';
  } else {
    btnDisconnect.classList.add('hidden');
    $('heroCtaLabel').textContent = '进入桌面';
    if (probe && probe.auth_ok && info && !info.allow_preview) {
      img.classList.add('hidden');
      $('heroSubHint').textContent = '被控端已关闭桌面预览 · 可直接连入';
    } else {
      $('heroSubHint').textContent = app.defaultProfile === 'game' ? '游戏高刷模式 · 0ms 本地光标' : '办公超清模式 · 0ms 本地光标';
    }
  }

  // Contextual Strip A: Inline PIN Bar (ONLY when online & PIN needed)
  const needPin = isOnline && ((probe && probe.need_pin) || (!dev.pin && !(probe && probe.auth_ok)));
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
  if (showDiag) $('inlineDiagText').textContent = probe.error_hint;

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
  if (!dev || !dev.pin) return;
  const img = $('heroThumbImg');
  const url = `/api/hub/thumbnail?addr=${encodeURIComponent(dev.addr)}&pin=${encodeURIComponent(dev.pin)}&display=1&force=${force ? '1' : '0'}&t=${Date.now()}`;
  const loader = new Image();
  loader.onload = () => {
    const cur = getSelectedDevice();
    if (!cur || cur.id !== dev.id) return;
    img.src = url;
    img.classList.remove('hidden');
  };
  loader.onerror = () => {
    img.classList.add('hidden');
  };
  loader.src = url;
}

async function probeSelectedDevice(forceThumb = false) {
  const dev = getSelectedDevice();
  if (!dev) return null;
  try {
    const res = await apiPost('/api/hub/probe', { addr: dev.addr, pin: dev.pin });
    app.probeCache.set(dev.id, res);
    if (res.auth_ok && res.info && res.info.allow_preview) {
      loadHeroThumbnail(dev, forceThumb);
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

  // If already controlling this device (non-popout session) -> simply focus existing window!
  if (action.type === 'session' && !action.popout) {
    const existing = getOutgoingForDevice(dev).find((s) => !s.popout);
    if (existing) {
      await apiPost('/api/hub/session/focus', { id: existing.id });
      showToast('已切回当前控制窗口');
      return;
    }
  }

  const lockKey = `${action.type}:${normAddr(dev.addr)}:${action.popout ? action.displayId : 'main'}`;
  if (app.launchingKeys.has(lockKey)) return;
  app.launchingKeys.add(lockKey);
  setTimeout(() => app.launchingKeys.delete(lockKey), 750);

  // Pre-flight probe if offline or never probed yet
  let probe = app.probeCache.get(dev.id);
  if (!probe || !probe.online) {
    if (!dev.online && dev.mac && action.fromHero) {
      const r = await apiPost('/api/hub/wol', { mac: dev.mac });
      showToast(r.ok ? `已向 ${dev.alias} 发送局域网唤醒包` : ('唤醒失败：' + (r.error || '')));
      return;
    }
    showToast(`正在检测 ${dev.alias} 连通性...`);
    probe = await probeSelectedDevice(false);
    if (!probe || !probe.online) {
      showToast((probe && probe.error_hint) || '目标电脑当前无法连接');
      return;
    }
  }

  if (probe.need_pin || (!probe.auth_ok && !dev.pin)) {
    renderDeviceStage();
    const inp = $('inlinePinInput');
    if (inp) {
      inp.focus();
      showToast('请在下方输入 6 位连接 PIN 码');
    }
    return;
  }

  if (action.type === 'files') {
    const r = await apiPost('/api/hub/launch-files', {
      addr: dev.addr, pin: dev.pin, alias: dev.alias, dir: action.dir || 'desktop',
    });
    if (!r.ok) showToast('打开文件传输失败：' + (r.error || ''));
    else showToast(r.reused ? '已切回文件传输窗口' : `已打开 ${dev.alias} 文件传输`);
    return;
  }

  if (action.type === 'session') {
    const r = await apiPost('/api/hub/launch-session', {
      addr: dev.addr,
      pin: dev.pin,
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
    const probe = await apiPost('/api/hub/probe', { addr: dev.addr, pin });
    if (!probe.online) {
      showToast(probe.error_hint || '设备无法连接');
      return;
    }
    if (probe.need_pin || !probe.auth_ok) {
      showToast('PIN 码不正确，请重新核对');
      $('inlinePinInput').select();
      return;
    }
    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias: (probe.info && probe.info.hostname) || dev.alias,
      hostname: (probe.info && probe.info.hostname) || dev.hostname,
      addr: dev.addr,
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
  $('editModal').classList.remove('hidden');
  setTimeout(() => $('editAlias').focus(), 40);
}

async function saveEditModal() {
  const dev = getSelectedDevice();
  if (!dev) return;
  const alias = $('editAlias').value.trim() || dev.hostname || dev.addr;
  const pin = $('editPin').value.trim();
  const addr = normAddr($('editAddr').value.trim() || dev.addr);
  const errEl = $('editErr');
  errEl.classList.add('hidden');

  if (!addr) {
    errEl.textContent = '请输入有效的局域网地址';
    errEl.classList.remove('hidden');
    return;
  }

  let probe = null;
  if (pin) {
    probe = await apiPost('/api/hub/probe', { addr, pin });
    if (probe.online && probe.need_pin) {
      errEl.textContent = 'PIN 码验证失败，请核对被控端 6 位连接 PIN';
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
    gpu: dev.gpu,
    backend_label: dev.backendLabel,
    display_count: dev.displayCount,
  });
  if (res.devices) app.savedDevices = res.devices;
  const newId = (res.device && res.device.id) || dev.id;
  app.selectedId = newId;
  if (probe) app.probeCache.set(newId, probe);

  $('editModal').classList.add('hidden');
  rebuildMergedDevices(null);
  renderSidebarDevices(true);
  renderDeviceStage();
  probeSelectedDevice(true);
  showToast('设备信息已更新');
}

// Smart Paste for Quick Connect: supports "192.168.31.13:9477  PIN:828102"
function trySmartSplitAddrPin(raw) {
  const m = String(raw || '').match(/(\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?)\s+(?:PIN\s*[:：]?\s*)(\S+)/i);
  if (m) {
    $('qcAddr').value = m[1];
    $('qcPin').value = m[2];
    showToast('已自动识别并填入地址与 PIN 码');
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
    setQcStatus('err', '请输入被控端局域网 IP 地址（例如 192.168.1.100:9477）');
    return null;
  }
  setQcStatus('', `正在检测 ${addr} 连通性...`);
  const probe = await apiPost('/api/hub/probe', { addr, pin });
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

  const r = await apiPost('/api/hub/launch-session', {
    addr,
    pin,
    alias,
    hostname: info.hostname || '',
    mac: info.mac || '',
    display_id: 1,
    profile: app.qcMode === 'game' ? 'game' : 'office',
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
    : '其他电脑通过此地址连接本机';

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
    prevent_sleep: $('swPreventSleep').checked,
    receive_dir: app.hostSnap ? app.hostSnap.receive_dir : '',
  });
  if (res.host) app.hostSnap = res.host;
  renderHostViews();
  if (extraMsg) showToast(extraMsg);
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

async function checkForUpdates(silent = false) {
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
    if (!silent) $('btnCheckUpdate').disabled = false;
  }
}

async function startAutoUpdate() {
  const res = await apiPost('/api/hub/update/apply', { force: false });
  if (!res.ok) {
    showToast('启动更新失败：' + (res.error || ''));
    return;
  }
  showToast('正在后台下载并校验新版本...');
  clearInterval(app.updatePollTimer);
  app.updatePollTimer = setInterval(async () => {
    try {
      const st = await apiGet('/api/hub/update/status');
      renderUpdateUI(st.info, st.progress);
      const stage = st.progress && st.progress.stage;
      if (stage === 'restarting') {
        clearInterval(app.updatePollTimer);
        showToast('更新完成，正在自动重启 AirPane...');
      } else if (stage === 'error' || stage === 'idle') {
        clearInterval(app.updatePollTimer);
      }
    } catch (_) {
      clearInterval(app.updatePollTimer);
    }
  }, 220);
}

async function refreshState(force = false) {
  try {
    const data = await apiGet('/api/hub/state' + (force ? '?refresh=1' : ''));
    app.hostSnap = data.host;
    app.savedDevices = data.devices || [];
    app.outgoing = data.outgoing || [];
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
      Object.entries(res.probes).forEach(([id, pr]) => {
        app.probeCache.set(id, pr);
      });
    }
    rebuildMergedDevices(res.live || []);
    renderSidebarDevices(true);
    if (app.view === 'device') {
      renderDeviceStage();
      probeSelectedDevice(false);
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
  $('btnQuickBack').addEventListener('click', () => switchView('device'));

  $('navThisPC').addEventListener('click', () => { switchView('thispc'); refreshState(true); });
  $('navSettings').addEventListener('click', () => { switchView('settings'); refreshState(true); });

  $('btnThemeQuick').addEventListener('click', () => {
    const cur = document.documentElement.dataset.theme || 'dark';
    applyTheme(cur === 'light' ? 'dark' : 'light');
  });
  $('btnHideTray').addEventListener('click', () => window.hubCloseToTray && window.hubCloseToTray());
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
  $('btnDiagRetry').addEventListener('click', async () => {
    showToast('正在重新检测...');
    await probeSelectedDevice(true);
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
  $('btnTpSavePin').addEventListener('click', () => saveHostConfig('PIN 码已更新'));
  $('btnTpOpenRecv').addEventListener('click', () => apiPost('/api/hub/host/open-recv', {}));
  $('btnTpFirewall').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/host/firewall', {});
    showToast(r.ok ? '已请求配置防火墙规则，请在 UAC 弹窗点「是」' : ('失败：' + r.error));
  });
  $('btnTpDisconnectAll').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/host/disconnect-all', {});
    if (r.host) app.hostSnap = r.host;
    renderHostViews();
    showToast('已断开全部连入控制端');
  });
  $('btnTpPrivacyTest').addEventListener('click', async () => {
    const next = !(app.hostSnap && app.hostSnap.privacy_screen);
    const r = await apiPost('/api/hub/host/privacy', { enabled: next });
    if (!r.ok) { showToast('隐私屏切换失败：' + (r.error || '')); return; }
    refreshState(false);
    if (next) {
      showToast('本机隐私屏已开启（5 秒后自动恢复）');
      setTimeout(() => {
        if (app.hostSnap && app.hostSnap.privacy_screen && !(app.hostSnap.sessions || []).length) {
          apiPost('/api/hub/host/privacy', { enabled: false }).then(() => refreshState(false));
        }
      }, 5000);
    }
  });

  ['swAllowControl', 'swAllowPreview', 'swAutoPrivacy', 'swAudio', 'swPreventSleep'].forEach((id) => {
    $(id).addEventListener('change', () => saveHostConfig('设置已生效'));
  });
  $('swElevatedTask').addEventListener('change', async (e) => {
    const r = await apiPost('/api/hub/host/elevated-task', { enable: e.target.checked });
    showToast(r.ok ? '已请求更新高权限常驻任务，请在 UAC 弹窗点「是」' : ('设置失败：' + (r.error || '')));
    setTimeout(() => refreshState(true), 2500);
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
  loadPrefs();
  bindEvents();
  await refreshState(false);
  await runDiscover();
  setTimeout(() => checkForUpdates(true), 1800);
  setInterval(() => refreshState(false), 3000);
}

boot();
