// AirPane Dual-Pane LAN File Manager · Minimalist Apple Finder Controller
const UI_PREFS_KEY = 'airpane_ui_prefs_v1';
const $ = (id) => document.getElementById(id);

const state = {
  local: { dir: 'desktop', parent: '', history: [], entries: [], selected: new Set(), filter: '', error: '' },
  remote: { dir: 'desktop', parent: '', history: [], entries: [], selected: new Set(), filter: '', error: '' },
  mkdirSide: 'local',
  prevUploadDone: 0,
  prevDownloadDone: 0,
  refreshTimers: { local: null, remote: null },
  userCollapsedQueue: null, // null = auto (expand when tasks exist, collapse when empty)
  hasTasks: false,
  toastTimer: null,
};

function escHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

function fmtSize(bytes) {
  if (!bytes || bytes < 0) return '--';
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB';
  if (bytes < 1024 * 1024 * 1024) return (bytes / (1024 * 1024)).toFixed(2) + ' MB';
  return (bytes / (1024 * 1024 * 1024)).toFixed(2) + ' GB';
}

function fmtSpeed(bps) {
  if (!bps || bps <= 0) return '';
  if (bps < 1024 * 1024) return (bps / 1024).toFixed(0) + ' KB/s';
  return (bps / (1024 * 1024)).toFixed(1) + ' MB/s';
}

function fmtTime(sec) {
  if (!sec) return '--';
  const d = new Date(sec * 1000);
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}/${p(d.getMonth() + 1)}/${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

function showToast(msg) {
  const el = $('toast');
  el.textContent = msg;
  el.classList.remove('hidden');
  clearTimeout(state.toastTimer);
  state.toastTimer = setTimeout(() => el.classList.add('hidden'), 2400);
}

function applyThemeFromPrefs() {
  try {
    const raw = JSON.parse(localStorage.getItem(UI_PREFS_KEY) || '{}');
    const theme = raw.theme || 'dark';
    const accent = raw.accent || 'blue';
    document.documentElement.dataset.theme = theme;
    document.documentElement.dataset.accent = accent;
    if (window.filesSetDarkChrome) window.filesSetDarkChrome(theme !== 'light');
  } catch (_) {}
}

function toggleTheme() {
  const cur = document.documentElement.dataset.theme || 'dark';
  const next = cur === 'light' ? 'dark' : 'light';
  document.documentElement.dataset.theme = next;
  if (window.filesSetDarkChrome) window.filesSetDarkChrome(next !== 'light');
  try {
    const raw = JSON.parse(localStorage.getItem(UI_PREFS_KEY) || '{}');
    raw.theme = next;
    localStorage.setItem(UI_PREFS_KEY, JSON.stringify(raw));
  } catch (_) {}
}

const ICON_FOLDER = `<svg class="f-icon dir" viewBox="0 0 24 24" width="15" height="15" fill="currentColor"><path d="M3 6.5A2.5 2.5 0 0 1 5.5 4h4.1c.66 0 1.3.26 1.77.73l1.1 1.1c.19.19.44.29.7.29H18.5A2.5 2.5 0 0 1 21 8.62v8.88A2.5 2.5 0 0 1 18.5 20h-13A2.5 2.5 0 0 1 3 17.5v-11z"/></svg>`;
const ICON_FILE = `<svg class="f-icon file" viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H7a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/></svg>`;

function syncQueueCollapseState() {
  const shouldCollapse = state.userCollapsedQueue !== null ? state.userCollapsedQueue : !state.hasTasks;
  $('appShell').classList.toggle('queue-collapsed', shouldCollapse);
}

function scheduleSideRefresh(side) {
  clearTimeout(state.refreshTimers[side]);
  state.refreshTimers[side] = setTimeout(() => {
    loadSide(side, state[side].dir, false, true);
  }, 450);
}

function updateActionButtons() {
  const localSel = state.local.selected.size;
  const remoteSel = state.remote.selected.size;
  const localReady = state.local.dir && !state.local.dir.startsWith('此电脑') && !state.local.error;
  const remoteReady = state.remote.dir && !state.remote.dir.startsWith('此电脑') && !state.remote.error;

  const btnSend = $('btnSendToRemote');
  btnSend.disabled = localSel === 0 || !remoteReady;
  btnSend.querySelector('span').textContent = localSel > 0 ? `发送到远端 (${localSel})` : '发送到远端';

  const btnFetch = $('btnFetchToLocal');
  btnFetch.disabled = remoteSel === 0 || !localReady;
  btnFetch.querySelector('span').textContent = remoteSel > 0 ? `取回到本机 (${remoteSel})` : '取回到本机';
}

function renderSide(side) {
  const st = state[side];
  const tbody = $(side + 'Tbody');
  const filter = (st.filter || '').trim().toLowerCase();
  const rows = st.entries.filter((e) => !filter || e.name.toLowerCase().includes(filter));

  $(side + 'PathInput').value = st.dir;
  $(side + 'CheckAll').checked = rows.length > 0 && rows.every((e) => st.selected.has(e.path));
  $(side + 'FootInfo').textContent = st.error
    ? '读取失败'
    : (st.selected.size > 0 ? `共 ${rows.length} 项 · 已选 ${st.selected.size} 项` : `共 ${rows.length} 项`);
  $('btn' + (side === 'local' ? 'Local' : 'Remote') + 'Back').disabled = st.history.length === 0;
  $('btn' + (side === 'local' ? 'Local' : 'Remote') + 'Up').disabled = !st.parent;

  if (st.error) {
    tbody.innerHTML = `<tr class="empty-row"><td colspan="4">
      <div class="pane-err-box">
        <div class="pane-err-msg">${escHtml(st.error)}</div>
        <button class="btn btn-subtle xs" data-retry="${side}">重试连接</button>
      </div>
    </td></tr>`;
    const btn = tbody.querySelector('button[data-retry]');
    if (btn) btn.addEventListener('click', () => loadSide(side, st.dir || 'desktop', false));
    updateActionButtons();
    return;
  }

  if (!rows.length) {
    tbody.innerHTML = `<tr class="empty-row"><td colspan="4">${filter ? '没有匹配的文件' : '当前目录为空'}</td></tr>`;
    updateActionButtons();
    return;
  }

  const isDrives = st.dir.startsWith('此电脑');
  tbody.innerHTML = rows.map((e) => {
    const checked = st.selected.has(e.path);
    return `<tr data-path="${escHtml(e.path)}" data-isdir="${e.is_dir ? '1' : '0'}" class="${checked ? 'selected' : ''}">
      <td class="col-chk">${isDrives ? '' : `<input type="checkbox" class="row-chk" ${checked ? 'checked' : ''} />`}</td>
      <td><div class="name-cell">${e.is_dir ? ICON_FOLDER : ICON_FILE}<span title="${escHtml(e.name)}">${escHtml(e.name)}</span></div></td>
      <td class="col-date">${e.mod_time ? fmtTime(e.mod_time) : '--'}</td>
      <td class="col-size">${e.is_dir ? '--' : fmtSize(e.size)}</td>
    </tr>`;
  }).join('');

  tbody.querySelectorAll('tr[data-path]').forEach((tr) => {
    const p = tr.dataset.path;
    const isDir = tr.dataset.isdir === '1';
    const chk = tr.querySelector('.row-chk');
    if (chk) {
      chk.addEventListener('click', (ev) => ev.stopPropagation());
      chk.addEventListener('change', () => {
        if (chk.checked) st.selected.add(p); else st.selected.delete(p);
        tr.classList.toggle('selected', chk.checked);
        $(side + 'FootInfo').textContent = st.selected.size > 0
          ? `共 ${rows.length} 项 · 已选 ${st.selected.size} 项`
          : `共 ${rows.length} 项`;
        updateActionButtons();
      });
    }
    tr.addEventListener('click', () => {
      if (!chk) {
        if (isDir) loadSide(side, p, true);
        return;
      }
      const next = !st.selected.has(p);
      if (next) st.selected.add(p); else st.selected.delete(p);
      chk.checked = next;
      tr.classList.toggle('selected', next);
      $(side + 'FootInfo').textContent = st.selected.size > 0
        ? `共 ${rows.length} 项 · 已选 ${st.selected.size} 项`
        : `共 ${rows.length} 项`;
      updateActionButtons();
    });
    tr.addEventListener('dblclick', () => {
      if (isDir) loadSide(side, p, true);
    });
  });

  updateActionButtons();
}

async function loadSide(side, dir, pushHistory = false, preserveSelection = false) {
  const st = state[side];
  if (pushHistory && st.dir && st.dir !== dir) {
    st.history.push(st.dir);
    if (st.history.length > 30) st.history.shift();
  }
  const fn = side === 'local' ? window.filesListLocal : window.filesListRemote;
  try {
    const res = await fn(dir);
    if (res.error) {
      st.error = res.error;
      st.entries = [];
      st.selected.clear();
      renderSide(side);
      return;
    }
    const d = res.data;
    st.error = '';
    st.dir = d.dir;
    st.parent = d.parent || '';
    st.entries = d.entries || [];
    if (preserveSelection) {
      const validPaths = new Set(st.entries.map((e) => e.path));
      for (const p of Array.from(st.selected)) {
        if (!validPaths.has(p)) st.selected.delete(p);
      }
    } else {
      st.selected.clear();
    }

    document.querySelectorAll(`#${side}Places .place-tab`).forEach((btn) => {
      const k = btn.dataset.dir;
      const placePath = d.places && d.places[k];
      const active = (k === '__drives__' && d.dir.startsWith('此电脑')) ||
        (placePath && placePath.toLowerCase() === d.dir.toLowerCase());
      btn.classList.toggle('active', !!active);
    });

    renderSide(side);
  } catch (e) {
    st.error = '目录读取异常：' + e.message;
    renderSide(side);
  }
}

function renderQueue(tasks) {
  tasks = tasks || [];
  const body = $('queueBody');
  const running = tasks.filter((t) => t.status === 'running');
  const queued = tasks.filter((t) => t.status === 'queued');
  const uploadDone = tasks.filter((t) => t.direction === 'upload' && t.status === 'done').length;
  const downloadDone = tasks.filter((t) => t.direction === 'download' && t.status === 'done').length;
  const totalDone = uploadDone + downloadDone;

  let totalSpeed = 0;
  running.forEach((t) => { totalSpeed += (t.speed_bps || 0); });

  const speedText = $('globalSpeedText');
  if (running.length > 0) {
    speedText.textContent = totalSpeed > 0
      ? `直传中 · ${fmtSpeed(totalSpeed)} (${running.length})`
      : `传输中 (${running.length})...`;
    speedText.classList.add('active');
  } else {
    speedText.textContent = totalDone > 0 ? `已完成 ${totalDone} 项 · 就绪` : '局域网直连就绪';
    speedText.classList.remove('active');
  }

  const hadTasks = state.hasTasks;
  state.hasTasks = tasks.length > 0;
  if (!hadTasks && state.hasTasks) {
    // Auto-expand smoothly when first transfer is enqueued
    state.userCollapsedQueue = false;
  } else if (!state.hasTasks) {
    state.userCollapsedQueue = null;
  }
  syncQueueCollapseState();

  $('btnCancelAll').classList.toggle('hidden', running.length + queued.length === 0);
  $('btnClearDone').classList.toggle('hidden', tasks.every((t) => t.status === 'running' || t.status === 'queued'));

  $('queueSummary').textContent = tasks.length
    ? `共 ${tasks.length} 项 · 进行中 ${running.length + queued.length} · 已完成 ${totalDone}`
    : '勾选文件后点击发送或取回（支持多 GB 文件与整个文件夹）';

  // Targeted debounced refresh: ONLY reload destination pane without wiping the user's other-pane selection!
  if (uploadDone > state.prevUploadDone) scheduleSideRefresh('remote');
  if (downloadDone > state.prevDownloadDone) scheduleSideRefresh('local');
  state.prevUploadDone = uploadDone;
  state.prevDownloadDone = downloadDone;

  if (!tasks.length) {
    body.innerHTML = '';
    return;
  }

  const statusMap = {
    queued: '排队中',
    running: '传输中',
    done: '已完成',
    error: '失败',
    canceled: '已取消',
  };

  body.innerHTML = tasks.map((t) => {
    const pct = t.total_bytes > 0
      ? Math.min(100, Math.round((t.done_bytes / t.total_bytes) * 100))
      : (t.status === 'done' ? 100 : 0);
    const dirBadge = t.direction === 'upload'
      ? `<span class="dir-badge up">发送</span>`
      : `<span class="dir-badge down">取回</span>`;
    const speedStr = t.status === 'running' && t.speed_bps > 0 ? fmtSpeed(t.speed_bps) : `${pct}%`;
    const filesHint = t.is_dir && t.files_total > 0 ? ` · ${t.files_done}/${t.files_total}` : '';
    const stLabel = t.status === 'error' ? `失败：${t.error || '未知错误'}` : (statusMap[t.status] || t.status);
    const canCancel = t.status === 'running' || t.status === 'queued';
    return `<div class="q-row">
      <div class="q-name">${dirBadge}<span title="${escHtml(t.name)}">${escHtml(t.name)}</span></div>
      <div class="q-status ${escHtml(t.status)}" title="${escHtml(stLabel)}">${escHtml(stLabel)}</div>
      <div class="q-prog-wrap">
        <div class="q-bar"><div class="q-bar-fill ${escHtml(t.status)}" style="width:${pct}%"></div></div>
        <div class="q-prog-meta">
          <span>${fmtSize(t.done_bytes)} / ${fmtSize(t.total_bytes)}${filesHint}</span>
          <span>${speedStr}</span>
        </div>
      </div>
      <div class="q-dst" title="${escHtml(t.dst_path)}">${escHtml(t.dst_path)}</div>
      <div>${canCancel ? `<button class="btn btn-subtle xs" data-cancel="${escHtml(t.id)}">取消</button>` : ''}</div>
    </div>`;
  }).join('');

  body.querySelectorAll('button[data-cancel]').forEach((btn) => {
    btn.addEventListener('click', () => window.filesCancel(btn.dataset.cancel));
  });
}

window.__onTransferQueue = (tasks) => renderQueue(tasks);

function openMkdirModal(side) {
  const dir = state[side].dir;
  if (!dir || dir.startsWith('此电脑')) {
    showToast('请先进入具体磁盘目录再新建文件夹');
    return;
  }
  state.mkdirSide = side;
  $('mkdirTitle').textContent = side === 'local' ? '在本机新建文件夹' : '在远端新建文件夹';
  $('mkdirTargetPath').textContent = dir;
  $('mkdirNameInput').value = '';
  $('mkdirModal').classList.remove('hidden');
  setTimeout(() => $('mkdirNameInput').focus(), 40);
}

async function confirmMkdir() {
  const name = $('mkdirNameInput').value.trim();
  if (!name) return;
  const side = state.mkdirSide;
  const fn = side === 'local' ? window.filesMkdirLocal : window.filesMkdirRemote;
  const res = await fn(state[side].dir, name);
  if (res.error) {
    showToast('创建失败：' + res.error);
    return;
  }
  $('mkdirModal').classList.add('hidden');
  showToast('已创建文件夹：' + name);
  loadSide(side, state[side].dir, false);
}

async function boot() {
  applyThemeFromPrefs();

  $('btnThemeToggle').addEventListener('click', toggleTheme);
  $('queueHead').addEventListener('click', (e) => {
    if (e.target.closest('button') && !e.target.closest('#btnToggleQueue')) return;
    if (!state.hasTasks) return;
    const isCollapsed = $('appShell').classList.contains('queue-collapsed');
    state.userCollapsedQueue = !isCollapsed;
    syncQueueCollapseState();
  });

  document.querySelectorAll('.place-tab').forEach((btn) => {
    btn.addEventListener('click', () => loadSide(btn.dataset.side, btn.dataset.dir, true));
  });

  for (const side of ['local', 'remote']) {
    const cap = side === 'local' ? 'Local' : 'Remote';
    $('btn' + cap + 'Back').addEventListener('click', () => {
      const prev = state[side].history.pop();
      if (prev) loadSide(side, prev, false);
    });
    $('btn' + cap + 'Up').addEventListener('click', () => {
      if (state[side].parent) loadSide(side, state[side].parent, true);
    });
    $('btn' + cap + 'Refresh').addEventListener('click', () => loadSide(side, state[side].dir, false));
    $('btn' + cap + 'Mkdir').addEventListener('click', () => openMkdirModal(side));
    $('btn' + cap + 'Open').addEventListener('click', () => {
      if (side === 'local') window.filesOpenLocal(state.local.dir);
      else window.filesOpenRemote(state.remote.dir);
    });
    $(side + 'PathInput').addEventListener('keydown', (e) => {
      if (e.key === 'Enter') loadSide(side, e.target.value.trim(), true);
    });
    $(side + 'Filter').addEventListener('input', (e) => {
      state[side].filter = e.target.value;
      renderSide(side);
    });
    $(side + 'CheckAll').addEventListener('change', (e) => {
      const st = state[side];
      const filter = (st.filter || '').trim().toLowerCase();
      const visible = st.entries.filter((ent) => !filter || ent.name.toLowerCase().includes(filter));
      if (e.target.checked) visible.forEach((ent) => st.selected.add(ent.path));
      else st.selected.clear();
      renderSide(side);
    });
  }

  $('btnSendToRemote').addEventListener('click', async () => {
    const paths = Array.from(state.local.selected);
    if (!paths.length) return;
    const res = await window.filesUpload(JSON.stringify(paths), state.remote.dir);
    if (res.error) showToast('提交发送失败：' + res.error);
    else {
      showToast(`已开始发送 ${res.count} 项`);
      state.local.selected.clear();
      renderSide('local');
    }
  });

  $('btnFetchToLocal').addEventListener('click', async () => {
    const selectedSet = state.remote.selected;
    const items = state.remote.entries
      .filter((e) => selectedSet.has(e.path))
      .map((e) => ({ name: e.name, path: e.path, is_dir: e.is_dir, size: e.size }));
    if (!items.length) return;
    const res = await window.filesDownload(JSON.stringify(items), state.local.dir);
    if (res.error) showToast('提交取回失败：' + res.error);
    else {
      showToast(`已开始取回 ${res.count} 项`);
      state.remote.selected.clear();
      renderSide('remote');
    }
  });

  $('btnCancelAll').addEventListener('click', () => window.filesCancelAll());
  $('btnClearDone').addEventListener('click', () => window.filesClearDone());

  $('btnMkdirCancel').addEventListener('click', () => $('mkdirModal').classList.add('hidden'));
  $('btnMkdirConfirm').addEventListener('click', confirmMkdir);
  $('mkdirNameInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') confirmMkdir();
    if (e.key === 'Escape') $('mkdirModal').classList.add('hidden');
  });

  const info = await window.filesInit();
  $('localHostName').textContent = info.local_name || '本机电脑';
  $('remoteHostName').textContent = info.remote_name || info.remote_addr || '远端电脑';
  $('connMeta').textContent = `${info.local_name} ↔ ${info.remote_name} (${info.remote_addr})`;

  const initRemote = info.initial_remote_dir || 'desktop';
  await Promise.all([
    loadSide('local', 'desktop', false),
    loadSide('remote', initRemote, false),
  ]);
  const q = await window.filesGetQueue();
  renderQueue(q);
}

boot();
