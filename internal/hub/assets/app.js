// AirPane v0.2 Unified Hub · Apple macOS Sequoia Controller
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
  probeCache: new Map(), // deviceId -> { online, rtt_ms, auth_ok, need_pin, info }
  pendingAction: null,   // action to run automatically after entering PIN in modal
  defaultProfile: 'office',
  updateInfo: null,
  updatePollTimer: null,
  toastTimer: null,
};

function escHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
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

// Appearance & Preferences (shared with Session & Files windows via localStorage)
function loadPrefs() {
  try {
    const raw = JSON.parse(localStorage.getItem(UI_PREFS_KEY) || '{}');
    applyTheme(raw.theme || 'dark', false);
    applyAccent(raw.accent || 'blue', false);
    app.defaultProfile = raw.defaultProfile || 'office';
    $('selDefaultProfile').value = app.defaultProfile;
  } catch (_) {
    applyTheme('dark', false);
    applyAccent('blue', false);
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
  document.querySelectorAll('.theme-card').forEach((b) => b.classList.toggle('active', b.dataset.theme === theme));
  if (persist) savePrefs({ theme });
}

function applyAccent(accent, persist = true) {
  document.documentElement.dataset.accent = accent;
  document.querySelectorAll('.accent-dot').forEach((b) => b.classList.toggle('active', b.dataset.accent === accent));
  if (persist) savePrefs({ accent });
}

// Merge saved devices + live UDP LAN discoveries cleanly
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
      (s.addr && app.liveByKey.get('addr:' + s.addr.toLowerCase())) || null;
    if (live) usedLive.add(`${live.ip}:${live.port}`);
    out.push({
      id: s.id,
      saved: true,
      online: !!live,
      alias: s.alias || s.hostname || s.addr,
      hostname: (live && live.hostname) || s.hostname || '',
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

  // Add newly discovered LAN devices not yet saved
  const seenAddr = new Set();
  for (const h of app.liveByKey.values()) {
    const addr = `${h.ip}:${h.port}`;
    if (usedLive.has(addr) || seenAddr.has(addr)) continue;
    seenAddr.add(addr);
    const id = h.mac ? ('mac:' + h.mac.toLowerCase()) : (h.hostname ? ('host:' + h.hostname.toLowerCase()) : ('addr:' + addr.toLowerCase()));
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

  // Sort: Favorite > Online > Alias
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
  return (app.outgoing || []).filter((s) => s.addr && s.addr.toLowerCase() === dev.addr.toLowerCase());
}

function switchView(v) {
  app.view = v;
  $('viewDevice').classList.toggle('hidden', v !== 'device');
  $('viewQuick').classList.toggle('hidden', v !== 'quick');
  $('viewThisPC').classList.toggle('hidden', v !== 'thispc');
  $('viewSettings').classList.toggle('hidden', v !== 'settings');

  $('navQuickConnect').classList.toggle('active', v === 'quick');
  $('navThisPC').classList.toggle('active', v === 'thispc');
  $('navSettings').classList.toggle('active', v === 'settings');
  renderSidebarDevices();
  if (v === 'device') renderDeviceStage();
  if (v === 'thispc' || v === 'settings') renderHostViews();
}

function renderSidebarDevices() {
  const list = $('deviceList');
  $('sbDevCount').textContent = String(app.mergedDevices.length);

  if (!app.mergedDevices.length) {
    list.innerHTML = `<div class="sb-empty">暂未发现其他局域网电脑</div>`;
    return;
  }

  list.innerHTML = app.mergedDevices.map((d) => {
    const active = app.view === 'device' && d.id === app.selectedId;
    const ctrl = getOutgoingForDevice(d).length > 0;
    const dotCls = ctrl ? 'controlling' : (d.online ? 'online' : '');
    const sub = ctrl ? '正在控制中' : (d.online ? (d.backendLabel || d.addr) : '离线 · 可唤醒');
    const starSvg = d.favorite ? `<svg viewBox="0 0 24 24" width="11" height="11" fill="#FFCC00" stroke="#FFCC00" stroke-width="1.5" style="margin-right:2px;vertical-align:-1px"><polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/></svg>` : '';
    return `<button class="dev-item ${active ? 'active' : ''}" data-id="${escHtml(d.id)}">
      <span class="dev-dot ${dotCls}"></span>
      <span class="dev-ic">
        <svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <rect x="2.5" y="4" width="19" height="13" rx="2.5"/><path d="M8.5 20.5h7M12 17v3.5"/>
        </svg>
      </span>
      <span class="dev-item-txt">
        <div class="dev-item-name">${starSvg}${escHtml(d.alias)}</div>
        <div class="dev-item-sub">${escHtml(sub)}</div>
      </span>
      <span class="dev-disp-pill">${d.displayCount || 1}屏</span>
    </button>`;
  }).join('');

  list.querySelectorAll('.dev-item').forEach((btn) => {
    btn.addEventListener('click', () => {
      app.selectedId = btn.dataset.id;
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

  // Header
  $('devTitle').textContent = dev.alias;
  const pill = $('devStatusPill');
  pill.className = 'status-pill ' + (outgoing.length ? 'controlling' : (isOnline ? 'online' : 'offline'));
  $('devStatusText').textContent = outgoing.length ? '控制中' : (isOnline ? '在线' : '离线');

  $('btnFavDevice').classList.toggle('starred', !!dev.favorite);
  $('btnDelDevice').classList.toggle('hidden', !dev.saved);

  const info = probe && probe.info;
  const metaChips = [];
  if (dev.hostname && dev.hostname !== dev.alias) metaChips.push(`<span class="meta-chip">${escHtml(dev.hostname)}</span>`);
  metaChips.push(`<span class="meta-chip">${escHtml(dev.addr)}</span>`);
  if (probe && typeof probe.rtt_ms === 'number' && isOnline) {
    metaChips.push(`<span class="meta-chip accent">延迟 ${probe.rtt_ms} ms</span>`);
  }
  const backend = (info && info.caps && info.caps.backend_label) || dev.backendLabel;
  if (backend) metaChips.push(`<span class="meta-chip accent">${escHtml(backend)}</span>`);
  if (dev.gpu) metaChips.push(`<span class="meta-chip">${escHtml(dev.gpu)}</span>`);
  if (info && info.privacy_active) metaChips.push(`<span class="meta-chip accent">隐私屏保护中</span>`);
  $('devMetaRow').innerHTML = metaChips.join('');

  // Active outgoing session banner
  if (outgoing.length > 0) {
    $('activeCtrlBanner').classList.remove('hidden');
    const first = outgoing[0];
    $('activeCtrlText').textContent = outgoing.length > 1
      ? `本机正在控制此电脑（共 ${outgoing.length} 个屏幕窗口）`
      : `本机正在控制此电脑 · 屏 #${first.display_id}${first.view_only ? '（仅观看）' : ''}`;
  } else {
    $('activeCtrlBanner').classList.add('hidden');
  }

  // Hero Card
  const img = $('heroThumbImg');
  if (!isOnline) {
    img.classList.add('hidden');
    $('heroTopBadge').textContent = dev.mac ? `已保存 MAC (${dev.mac}) · 支持局域网唤醒` : '设备当前离线';
    $('heroCtaLabel').textContent = dev.mac ? '局域网唤醒此电脑' : '尝试重新连接';
    $('heroSubHint').textContent = dev.mac ? '发送 Magic Packet 魔术包远程开机' : '请确认被控端已启动 AirPane.exe';
  } else if (probe && probe.auth_ok && info && info.allow_preview) {
    $('heroTopBadge').textContent = `实时预览 · ${(info.displays && info.displays.length) || dev.displayCount} 块屏幕`;
    $('heroCtaLabel').textContent = '进入桌面';
    $('heroSubHint').textContent = app.defaultProfile === 'game'
      ? '游戏超低延迟模式 · 0ms 本地硬件光标'
      : '办公省电超清 · 0ms 本地硬件光标 · 全显卡硬编';
  } else if (probe && probe.auth_ok && info && !info.allow_preview) {
    img.classList.add('hidden');
    $('heroTopBadge').textContent = '被控端已开启预览隐私保护（可直接连入）';
    $('heroCtaLabel').textContent = '进入桌面';
    $('heroSubHint').textContent = '点击立即建立 WebRTC 超低延迟连接';
  } else {
    img.classList.add('hidden');
    $('heroTopBadge').textContent = dev.pin ? '正在验证连接并获取画面预览...' : '输入 PIN 码后即可解锁实时预览与一键直连';
    $('heroCtaLabel').textContent = dev.pin ? '进入桌面' : '输入 PIN 并进入桌面';
    $('heroSubHint').textContent = '纯局域网直连 · 零中转限速';
  }

  // Action dock disabled states
  $('btnActFiles').disabled = !isOnline;
  $('btnActViewOnly').disabled = !isOnline;
  $('btnActGame').disabled = !isOnline;
  $('btnActPrivacy').disabled = !isOnline;
  $('btnActWOL').disabled = !dev.mac;

  // Multi-Monitor Direct Jump Cards
  const displays = (info && info.displays) || [];
  const monGrid = $('monitorsGrid');
  if (displays.length > 0) {
    $('monitorsHint').textContent = `共检测到 ${displays.length} 块物理屏幕 · 点击直达对应画面`;
    monGrid.innerHTML = displays.map((d) => `
      <div class="mon-card" data-disp="${d.id}">
        <div class="mon-top">
          <span class="mon-idx">${d.primary ? '主屏' : '副屏'} #${d.id}</span>
          <span class="mon-hz">${d.refresh_rate || 60} Hz</span>
        </div>
        <div class="mon-res">${d.width} × ${d.height}</div>
        <div class="mon-gpu" title="${escHtml(d.adapter_name || '')}">${escHtml(d.adapter_name || d.name)}</div>
        <button class="mon-pop" data-pop="${d.id}">独立窗口打开</button>
      </div>
    `).join('');
    monGrid.querySelectorAll('.mon-card').forEach((card) => {
      const id = parseInt(card.dataset.disp, 10);
      card.addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: id, profile: app.defaultProfile }));
      const pop = card.querySelector('.mon-pop');
      pop.addEventListener('click', (e) => {
        e.stopPropagation();
        triggerDeviceAction({ type: 'session', displayId: id, profile: app.defaultProfile, popout: true, muted: true });
      });
    });
  } else {
    $('monitorsHint').textContent = dev.pin ? '连接或验证 PIN 后将展示完整多屏排布' : '验证此设备 PIN 码即可列出全部屏幕并一键直达';
    monGrid.innerHTML = `<div class="mon-card" id="monPlaceholder">
      <div class="mon-top"><span class="mon-idx">主屏 #1</span><span class="mon-hz">${dev.displayCount || 1} 屏设备</span></div>
      <div class="mon-res">${isOnline ? '点击进入默认主屏' : '等待设备上线'}</div>
      <div class="mon-gpu">${escHtml(dev.gpu || dev.addr)}</div>
    </div>`;
    const ph = $('monPlaceholder');
    if (ph && isOnline) {
      ph.addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile }));
    }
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
  if (!dev) return;
  try {
    const res = await apiPost('/api/hub/probe', { addr: dev.addr, pin: dev.pin });
    app.probeCache.set(dev.id, res);
    if (res.auth_ok && res.info) {
      if (res.info.allow_preview) loadHeroThumbnail(dev, forceThumb);
    }
    if (app.view === 'device' && getSelectedDevice() && getSelectedDevice().id === dev.id) {
      renderDeviceStage();
    }
  } catch (_) {}
}

// Unified action launcher: asks for PIN cleanly if missing/wrong, then launches immediately!
async function triggerDeviceAction(action) {
  const dev = getSelectedDevice();
  if (!dev) return;

  if (!dev.online && !(app.probeCache.get(dev.id) && app.probeCache.get(dev.id).online)) {
    if (dev.mac) {
      const r = await apiPost('/api/hub/wol', { mac: dev.mac });
      showToast(r.ok ? `已向 ${dev.alias} 发送局域网唤醒魔术包` : ('唤醒失败：' + (r.error || '')));
    } else {
      showToast('设备当前离线，正在重新探测...');
      probeSelectedDevice(false);
    }
    return;
  }

  const probe = app.probeCache.get(dev.id);
  const needPin = !dev.pin || (probe && probe.need_pin);
  if (needPin) {
    app.pendingAction = action;
    openEditModal(dev, '验证连接 PIN 码', `首次连接 ${dev.alias} 需要输入其 6 位连接 PIN，验证通过后会自动记住并立即执行操作。`);
    return;
  }

  if (action.type === 'files') {
    const r = await apiPost('/api/hub/launch-files', {
      addr: dev.addr, pin: dev.pin, alias: dev.alias, dir: action.dir || 'desktop',
    });
    if (!r.ok) showToast('打开文件传输失败：' + (r.error || ''));
    else showToast(`已打开 ${dev.alias} 双栏文件传输`);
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
    }
  }
}

// Edit / PIN Verification Modal
function openEditModal(dev, title, sub) {
  $('editModalTitle').textContent = title || '编辑设备信息';
  $('editModalSub').textContent = sub || '修改备注名称或更新该被控端的连接 PIN 码。';
  $('editAlias').value = dev.alias || dev.hostname || '';
  $('editPin').value = dev.pin || '';
  $('editAddr').value = dev.addr || '';
  $('editErr').classList.add('hidden');
  $('editModal').classList.remove('hidden');
  setTimeout(() => ($('editPin').value ? $('editAlias') : $('editPin')).focus(), 40);
}

async function saveEditModal() {
  const dev = getSelectedDevice();
  if (!dev) return;
  const alias = $('editAlias').value.trim() || dev.hostname || dev.addr;
  const pin = $('editPin').value.trim();
  const addr = $('editAddr').value.trim() || dev.addr;
  const errEl = $('editErr');
  errEl.classList.add('hidden');

  // If online or pending action, verify PIN right away so user gets instant feedback
  if (pin) {
    const probe = await apiPost('/api/hub/probe', { addr, pin });
    if (probe.online && probe.need_pin) {
      errEl.textContent = 'PIN 码验证失败，请核对被控端界面上的 6 位 PIN 码';
      errEl.classList.remove('hidden');
      return;
    }
    app.probeCache.set(dev.id, probe);
  }

  const res = await apiPost('/api/hub/devices/save', {
    id: dev.saved ? dev.id : '',
    alias,
    hostname: dev.hostname,
    addr,
    pin,
    mac: dev.mac,
    favorite: dev.favorite,
    gpu: dev.gpu,
    backend_label: dev.backendLabel,
    display_count: dev.displayCount,
  });
  if (res.devices) app.savedDevices = res.devices;
  if (res.device && res.device.id) app.selectedId = res.device.id;

  $('editModal').classList.add('hidden');
  rebuildMergedDevices(null);
  renderSidebarDevices();
  renderDeviceStage();

  const updated = getSelectedDevice();
  if (updated) probeSelectedDevice(true);

  const nextAct = app.pendingAction;
  app.pendingAction = null;
  if (nextAct) {
    triggerDeviceAction(nextAct);
  } else {
    showToast('设备信息已保存');
  }
}

// Render This PC Host & Settings views
function renderHostViews() {
  const h = app.hostSnap;
  if (!h) return;

  $('sbLocalIp').textContent = `${h.lan_ip}:${h.port}`;
  const inCount = (h.sessions || []).length;
  const badge = $('sbIncomingBadge');
  badge.textContent = inCount > 0 ? `${inCount} 连入` : '待命';
  badge.classList.toggle('busy', inCount > 0);

  $('tpHostname').textContent = h.hostname || '';
  $('tpAddr').textContent = `${h.lan_ip}:${h.port}`;
  $('tpMemChip').textContent = `守护内存 ${(h.host_mem_mb || 0).toFixed(1)} MB`;
  if (document.activeElement !== $('tpPinInput')) {
    $('tpPinInput').value = h.pin || '';
  }
  $('tpRecvDir').textContent = h.receive_dir || '';
  $('tpRecvDir').title = h.receive_dir || '';

  // Switches
  $('swAllowControl').checked = !!h.allow_control;
  $('swAllowPreview').checked = !!h.allow_preview;
  $('swAutoPrivacy').checked = !!h.auto_privacy_screen;
  $('swAudio').checked = !!h.audio_enabled;
  $('swElevatedTask').checked = !!h.elevated_task;
  $('swPreventSleep').checked = !!h.prevent_sleep;

  // Privacy status
  const privChip = $('tpPrivacyStatus');
  privChip.textContent = h.privacy_screen ? '本机隐私屏已开启' : '隐私屏未开启';
  privChip.className = 'chip ' + (h.privacy_screen ? 'blue' : 'green');
  $('btnTpPrivacyTest').textContent = h.privacy_screen ? '关闭本机隐私屏' : '测试开启隐私屏';

  // Caps badges
  const caps = h.caps || {};
  const badges = [];
  if (caps.backend_label) badges.push(`<span class="chip blue">${escHtml(caps.backend_label)}</span>`);
  if (caps.has_hevc) badges.push(`<span class="chip green">H.265 硬件编码</span>`);
  if (h.has_opus) badges.push(`<span class="chip green">Opus 20ms 音频</span>`);
  if (!h.ffmpeg_path) badges.push(`<span class="chip red">未检测到 ffmpeg.exe</span>`);
  $('tpCapsBadges').innerHTML = badges.join('');

  // Local displays
  const disps = h.displays || [];
  $('tpDisplaysList').innerHTML = disps.map((d) =>
    `<div class="mini-row"><span>${escHtml(d.label)}</span><span class="muted">${escHtml(d.adapter_name || '')}</span></div>`
  ).join('') || `<div class="mini-row"><span class="muted">未检测到显示器</span></div>`;

  // Incoming sessions
  const sess = h.sessions || [];
  $('btnTpDisconnectAll').classList.toggle('hidden', sess.length === 0);
  $('tpSessionsList').innerHTML = sess.length
    ? sess.map((s) => `<div class="mini-row"><span>${escHtml(s.remote_addr)} · 屏 #${s.display_id}</span><span class="chip blue">${escHtml(s.encoder || '连接中')}</span></div>`).join('')
    : `<div class="mini-row"><span class="muted">当前无控制端连入</span></div>`;

  // App Install Status (Settings view)
  const inst = h.app_install || {};
  const fully = inst.installed_in_local_appdata && inst.has_desktop_shortcut && inst.has_start_menu_shortcut;
  $('installStateBadge').textContent = fully ? '已安装为桌面应用' : '绿色单文件运行中';
  $('installStateBadge').className = 'chip ' + (fully ? 'green' : 'blue');
  $('installStatusPills').innerHTML = [
    `<span class="chip ${inst.installed_in_local_appdata ? 'green' : ''}">应用目录 ${inst.installed_in_local_appdata ? '已安装' : '未复制'}</span>`,
    `<span class="chip ${inst.has_desktop_shortcut ? 'green' : ''}">桌面快捷方式 ${inst.has_desktop_shortcut ? '已创建' : '未创建'}</span>`,
    `<span class="chip ${inst.has_start_menu_shortcut ? 'green' : ''}">开始菜单 ${inst.has_start_menu_shortcut ? '已创建' : '未创建'}</span>`,
  ].join('');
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

function fmtUpdSpeed(bps) {
  if (!bps || bps <= 0) return '';
  if (bps < 1024 * 1024) return (bps / 1024).toFixed(0) + ' KB/s';
  return (bps / (1024 * 1024)).toFixed(1) + ' MB/s';
}

function renderUpdateUI(info, prog) {
  if (info) app.updateInfo = info;
  const u = app.updateInfo;
  const badge = $('updStatusBadge');
  const summary = $('updSummaryText');
  const notesBox = $('updNotesBox');
  const btnApply = $('btnApplyUpdate');
  const sbBadge = $('sbUpdateBadge');

  if (u) {
    if (u.has_update) {
      badge.textContent = `发现新版 v${u.latest_version}`;
      badge.className = 'chip green';
      const mb = u.asset_size ? ` (${(u.asset_size / (1024 * 1024)).toFixed(1)} MB)` : '';
      summary.textContent = `当前版本 v${u.current_version} → 最新版本 v${u.latest_version}${mb}，点击下方按钮即可自动下载、SHA-256 校验并原地重启更新。`;
      btnApply.textContent = `立即更新到 v${u.latest_version}`;
      btnApply.classList.remove('hidden');
      sbBadge.classList.remove('hidden');
      if (u.release_notes) {
        notesBox.textContent = u.release_notes.trim();
        notesBox.classList.remove('hidden');
      } else {
        notesBox.classList.add('hidden');
      }
    } else {
      badge.textContent = `已是最新 v${u.current_version}`;
      badge.className = 'chip blue';
      summary.textContent = `当前已运行最新版本的 AirPane (v${u.current_version})，后续发版时点击检查更新即可一键升级。`;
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
}

async function checkForUpdates(silent = false) {
  if (!silent) {
    $('updStatusBadge').textContent = '正在检查...';
    $('btnCheckUpdate').disabled = true;
  }
  try {
    const res = await apiPost('/api/hub/update/check', {});
    if (!res.ok) {
      if (!silent) {
        $('updStatusBadge').textContent = '检查失败';
        $('updStatusBadge').className = 'chip red';
        showToast('检查更新失败：' + (res.error || '无法连接 GitHub'));
      }
      return;
    }
    renderUpdateUI(res.info, res.progress);
    if (!silent) {
      showToast(res.info && res.info.has_update
        ? `发现新版本 v${res.info.latest_version}，可点击立即自动更新`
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
      // Old daemon exited as new version restarts!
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
    rebuildMergedDevices(res.live || []);
    renderSidebarDevices();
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
  $('btnEmptyQuick').addEventListener('click', () => switchView('quick'));
  $('btnEmptyThisPC').addEventListener('click', () => switchView('thispc'));

  $('navQuickConnect').addEventListener('click', () => switchView('quick'));
  $('navThisPC').addEventListener('click', () => { switchView('thispc'); refreshState(true); });
  $('navSettings').addEventListener('click', () => { switchView('settings'); refreshState(true); });

  $('btnThemeQuick').addEventListener('click', () => {
    const cur = document.documentElement.dataset.theme || 'dark';
    applyTheme(cur === 'light' ? 'dark' : 'light');
  });
  $('btnHideTray').addEventListener('click', () => window.hubCloseToTray && window.hubCloseToTray());
  $('btnSetHideTray').addEventListener('click', () => window.hubCloseToTray && window.hubCloseToTray());

  // Device Stage actions
  $('btnFavDevice').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev) return;
    const res = await apiPost('/api/hub/devices/save', {
      id: dev.saved ? dev.id : '',
      alias: dev.alias,
      hostname: dev.hostname,
      addr: dev.addr,
      pin: dev.pin,
      mac: dev.mac,
      favorite: !dev.favorite,
      gpu: dev.gpu,
      backend_label: dev.backendLabel,
      display_count: dev.displayCount,
    });
    if (res.devices) app.savedDevices = res.devices;
    if (res.device && res.device.id) app.selectedId = res.device.id;
    rebuildMergedDevices(null);
    renderSidebarDevices();
    renderDeviceStage();
    showToast(!dev.favorite ? '已置顶收藏此设备' : '已取消收藏');
  });

  $('btnEditDevice').addEventListener('click', () => {
    const dev = getSelectedDevice();
    if (dev) {
      app.pendingAction = null;
      openEditModal(dev);
    }
  });

  $('btnDelDevice').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev || !dev.saved) return;
    const res = await apiPost('/api/hub/devices/delete', { id: dev.id });
    app.savedDevices = res.devices || [];
    app.probeCache.delete(dev.id);
    rebuildMergedDevices(null);
    renderSidebarDevices();
    renderDeviceStage();
    showToast('已从我的设备移除');
  });

  $('btnRefreshThumb').addEventListener('click', () => probeSelectedDevice(true));
  $('btnHeroEnter').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile }));
  $('btnActFiles').addEventListener('click', () => triggerDeviceAction({ type: 'files', dir: 'desktop' }));
  $('btnActViewOnly').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: 'office', viewOnly: true }));
  $('btnActGame').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: 'game' }));
  $('btnActPrivacy').addEventListener('click', () => triggerDeviceAction({ type: 'session', displayId: 1, profile: app.defaultProfile, privacyScreen: true }));
  $('btnActWOL').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev || !dev.mac) return;
    const r = await apiPost('/api/hub/wol', { mac: dev.mac });
    showToast(r.ok ? `已向 ${dev.alias} 发送局域网唤醒包` : ('唤醒失败：' + (r.error || '')));
  });

  document.querySelectorAll('.qf-pill').forEach((btn) => {
    btn.addEventListener('click', () => triggerDeviceAction({ type: 'files', dir: btn.dataset.dir }));
  });

  $('btnFocusSession').addEventListener('click', () => {
    const out = getOutgoingForDevice(getSelectedDevice());
    if (out.length) apiPost('/api/hub/session/focus', { id: out[0].id });
  });
  $('btnStopAllSessions').addEventListener('click', async () => {
    const dev = getSelectedDevice();
    if (!dev) return;
    const r = await apiPost('/api/hub/session/close', { addr: dev.addr });
    app.outgoing = r.outgoing || [];
    renderSidebarDevices();
    renderDeviceStage();
    showToast('已断开远程控制');
  });

  // Edit Modal
  $('btnEditCancel').addEventListener('click', () => {
    app.pendingAction = null;
    $('editModal').classList.add('hidden');
  });
  $('btnEditSave').addEventListener('click', saveEditModal);
  $('editPin').addEventListener('keydown', (e) => { if (e.key === 'Enter') saveEditModal(); });
  $('editAlias').addEventListener('keydown', (e) => { if (e.key === 'Enter') saveEditModal(); });

  // Quick Connect
  $('btnQcConnect').addEventListener('click', async () => {
    const addr = $('qcAddr').value.trim();
    const pin = $('qcPin').value.trim();
    const alias = $('qcAlias').value.trim();
    const mode = $('qcProfile').value;
    if (!addr) { showToast('请输入被控端 IP 地址'); return; }
    const r = await apiPost('/api/hub/launch-session', {
      addr, pin, alias,
      display_id: 1,
      profile: mode === 'game' ? 'game' : 'office',
      view_only: mode === 'view',
      save_device: $('qcSave').checked,
    });
    if (!r.ok) showToast('启动失败：' + (r.error || ''));
    else {
      showToast('正在连接 ' + (alias || addr));
      refreshState(false);
    }
  });
  $('btnQcFiles').addEventListener('click', async () => {
    const addr = $('qcAddr').value.trim();
    const pin = $('qcPin').value.trim();
    const alias = $('qcAlias').value.trim() || addr;
    if (!addr) { showToast('请输入被控端 IP 地址'); return; }
    if ($('qcSave').checked) {
      await apiPost('/api/hub/devices/save', { alias, addr, pin });
      refreshState(false);
    }
    const r = await apiPost('/api/hub/launch-files', { addr, pin, alias, dir: 'desktop' });
    if (!r.ok) showToast('打开文件传输失败：' + (r.error || ''));
  });

  // This PC Host Controls
  $('btnTpCopyAddr').addEventListener('click', () => {
    if (!app.hostSnap) return;
    window.hubCopyText && window.hubCopyText(`${app.hostSnap.lan_ip}:${app.hostSnap.port}`);
    showToast('已复制本机局域网地址');
  });
  $('btnTpCopyBoth').addEventListener('click', () => {
    if (!app.hostSnap) return;
    window.hubCopyText && window.hubCopyText(`${app.hostSnap.lan_ip}:${app.hostSnap.port}  PIN:${app.hostSnap.pin}`);
    showToast('已复制本机地址与 PIN 码');
  });
  $('btnTpSavePin').addEventListener('click', () => saveHostConfig('PIN 码已更新'));
  $('btnTpOpenRecv').addEventListener('click', () => apiPost('/api/hub/host/open-recv', {}));
  $('btnTpFirewall').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/host/firewall', {});
    showToast(r.ok ? '已请求配置防火墙规则，请在系统 UAC 弹窗点击「是」' : ('失败：' + r.error));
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
      showToast('本机隐私屏已测试开启（5 秒后自动恢复以便查看）');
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
    showToast(r.ok ? '已请求注册高权限常驻任务，请在 UAC 弹窗点「是」' : ('设置失败：' + (r.error || '')));
    setTimeout(() => refreshState(true), 2500);
  });

  // Settings & Install
  document.querySelectorAll('.theme-card').forEach((b) => b.addEventListener('click', () => applyTheme(b.dataset.theme)));
  document.querySelectorAll('.accent-dot').forEach((b) => b.addEventListener('click', () => applyAccent(b.dataset.accent)));
  $('selDefaultProfile').addEventListener('change', (e) => {
    app.defaultProfile = e.target.value;
    savePrefs({ defaultProfile: app.defaultProfile });
    showToast('默认远控模式已更新');
  });

  $('btnCheckUpdate').addEventListener('click', () => checkForUpdates(false));
  $('btnApplyUpdate').addEventListener('click', startAutoUpdate);
  $('btnOpenReleases').addEventListener('click', () => {
    const u = (app.updateInfo && app.updateInfo.release_url) || 'https://github.com/Hukerr/airpane/releases';
    apiPost('/api/hub/open-url', { url: u });
  });

  $('btnInstallFull').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/app/install-shortcuts', { copy_to_local_appdata: true });
    if (r.ok) {
      showToast('已安装到本机应用目录，并在桌面与开始菜单创建了 AirPane 图标');
      refreshState(true);
    } else {
      showToast('安装失败：' + (r.error || ''));
    }
  });
  $('btnInstallShortcutOnly').addEventListener('click', async () => {
    const r = await apiPost('/api/hub/app/install-shortcuts', { copy_to_local_appdata: false });
    if (r.ok) {
      showToast('已在桌面与开始菜单创建快捷方式');
      refreshState(true);
    } else {
      showToast('创建失败：' + (r.error || ''));
    }
  });
  $('btnUninstallShortcuts').addEventListener('click', async () => {
    await apiPost('/api/hub/app/uninstall-shortcuts', {});
    showToast('已移除桌面与开始菜单快捷方式');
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
