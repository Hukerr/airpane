const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

// Load the embedded controllers without booting a window or contacting a PC.
function controller(name) {
  const elements = new Map();
  function element(id) {
    if (!elements.has(id)) {
      elements.set(id, {
        value: '', textContent: '', dataset: {}, style: {}, classList: new Set(),
        addEventListener(event, handler) { this[event] = handler; },
        querySelectorAll() { return []; },
        focus() {}, select() {}, removeAttribute() {}, setAttribute() {},
      });
      const classes = elements.get(id).classList;
      classes.remove = classes.delete;
      classes.contains = classes.has;
      classes.toggle = (key, enabled) => enabled ? classes.add(key) : classes.delete(key);
    }
    return elements.get(id);
  }
  const timers = new Map();
  const context = vm.createContext({
    URL, AbortController, structuredClone, window: { addEventListener() {} },
    document: { getElementById: element, addEventListener() {}, querySelectorAll() { return []; } },
    setInterval() {}, clearInterval() {},
    setTimeout(callback, delay) { timers.set(callback, delay); return callback; },
    clearTimeout(id) { timers.delete(id); },
  });
  vm.runInContext(fs.readFileSync(path.join(__dirname, '..', 'internal', 'ui', 'lan.js'), 'utf8'), context);
  const source = fs.readFileSync(path.join(__dirname, '..', 'internal', name, 'assets', 'app.js'), 'utf8');
  vm.runInContext(source.replace(/^(boot|init)\(\);\s*$/m, ''), context);
  return { context, element, timers, model: vm.runInContext(name === 'hub' ? 'app' : 'state', context) };
}

function hub() {
  const fixture = controller('hub');
  const { context, model } = fixture;
  const calls = [];
  const addr = '192.168.1.8:9477';
  const dev = { id: 'host:studio', hostname: 'studio', addr, online: true, alias: 'studio' };
  model.mergedDevices = [dev];
  model.selectedId = dev.id;
  model.probeCache.set(dev.id, { online: true, need_pin: true, _ts: Date.now() });
  context.apiPost = async (route, request) => {
    calls.push({ route, request });
    if (route.endsWith('/probe')) {
      return { online: true, auth_ok: true, active_addr: addr, info: {
        hostname: 'studio', endpoints: [{ addr }, { addr: '192.168.1.26:9477' }], ffmpeg_found: true,
      } };
    }
    if (route.endsWith('/devices/save')) {
      const device = { ...request, id: dev.id };
      return { ok: true, device, devices: [device] };
    }
    return { ok: true };
  };
  context.bindEvents();
  context.renderDeviceStage();
  return { ...fixture, calls, dev };
}

test('QuietShift uses all official presets and displays a custom interval without rewriting it', async () => {
  const { context, element, calls } = hub();
  const select = element('checkInterval');
  const initial = { revision:1, choice:'default', default:'15m', enabled:true, online:true,
    next_check_at:Date.now()+900000 };
  context.renderCheckInterval(initial);
  assert.equal(select.value,'default');
  assert.equal(element('checkDefault').textContent,'默认（15 分钟）');
  assert.match(element('checkIntervalHint').textContent,/预计下次检查/);
  context.renderCheckInterval({...initial,revision:2,choice:'7200s'});
  assert.equal(select.value,'7200s');
  assert.equal(element('checkSaved').textContent,'2 小时（已保存）');
  assert.equal(element('checkSaved').hidden,false);
  assert.equal(calls.length,0);
  const html = fs.readFileSync(path.join(__dirname,'../internal/hub/assets/index.html'),'utf8');
  const options = html.split('<select id="checkInterval"')[1].split('</select>')[0];
  const choices = [...options.matchAll(/value="([^"]+)"/g)].map(m => m[1]);
  const policy = require('../tools/quietshift-auto/bootstrap/policy.cjs');
  assert.deepEqual(choices,['default',...policy.PRESETS]);
  assert.equal(policy.duration(require('../quietshift.auto.json').checkInterval),900000);
  let revision=2;
  context.apiPost = async (path, req) => {
    assert.equal(path,'/api/hub/update/interval');
    assert.equal(req.choice,choices[revision-2]);
    return {ok:true,checks:{...initial,choice:req.choice,enabled:req.choice!=='off',revision:++revision}};
  };
  for(const choice of choices) {
    select.value=choice;
    await select.change();
    assert.equal(select.value,choice);
    assert.equal(element('checkSaved').hidden,true);
  }
  context.renderCheckInterval(initial);
  assert.equal(select.value,'off');
  assert.match(element('checkIntervalHint').textContent,/手动检查/);
  assert.match(element('checkIntervalHint').textContent,/已开始的更新/);
  assert.doesNotMatch(html, /sdkState|sdkInterval|SDK 检查/i);
  assert.doesNotMatch(element('checkIntervalHint').textContent, /QuietShift|SDK/);
});

test('QuietShift blocks handoff while saving, retains the acknowledged setting on error and permits manual checks', async () => {
  const {context, element, model} = hub();
  const select=element('checkInterval');
  const gate=vm.runInContext('shift',context);
  gate.lastInput=0;
  gate.waiting=true;
  model.hostSnap={sessions:[]};
  const saved={revision:4,choice:'off',default:'15m',enabled:false};
  context.renderCheckInterval(saved);
  let answer;
  context.apiPost=()=>new Promise(resolve=>{answer=resolve});
  select.value='1m';
  const writing=select.change();
  assert.equal(select.value,'off');
  assert.equal(select.disabled,true);
  assert.equal(context.dashboardSnapshot(),null);
  context.renderCheckInterval({...saved,revision:5});
  answer({ok:false,error:'只读'});
  await writing;
  assert.equal(select.disabled,false);
  assert.equal(select.value,'off');
  assert.equal(element('toast').textContent,'只读');
  let calls=0;
  context.apiPost=async path=>{
    assert.equal(path,'/api/hub/update/check');
    calls++;
    return {ok:true,progress:{stage:'checking'}};
  };
  await element('btnCheckUpdate').click();
  assert.equal(calls,1);
  assert.equal(select.value,'off');
  context.renderCheckInterval({...saved,revision:6,invalid:true});
  assert.equal(select.value,'');
  assert.match(element('checkIntervalHint').textContent,/暂停/);
  context.renderCheckInterval({...saved,revision:7,enabled:true,choice:'5m',online:false});
  assert.equal(select.value,'5m');
  assert.match(element('checkIntervalHint').textContent,/离线/);
});

test('only application checks reach desktop UI, including 6h and off', () => {
  for(const name of ['hub','client','filesui']){
    for(const file of ['app.js','index.html']){
      const body=fs.readFileSync(path.join(__dirname,'..','internal',name,'assets',file),'utf8');
      assert.doesNotMatch(body,/QuietShift|\bsdk\b|sdk(?:interval|state|status|_)/i);
    }
  }
  const {context,element}=hub();
  const base = { default_interval: '15m', online:true, enabled:true, choice:'6h', interval_ms:21600000, revision:1 };
  context.renderCheckInterval(base);
  assert.equal(element('checkInterval').value,'6h');
  context.renderCheckInterval({...base,enabled:false,choice:'off',revision:2});
  assert.equal(element('checkInterval').value,'off');
});

test('standby maintenance waits for edits and only retries from settings after a decline',async()=>{
  const {context,element,model,calls}=hub();
  context.document.body={};
  model.hostSnap={ pin:'',sessions:[],standby:true };
  const gate=vm.runInContext('shift',context);
  gate.standby=true;
  gate.lastInput=0;
  element('deviceSearch').value='draft';
  await context.handoffWhenIdle();
  assert.equal(calls.length,0);
  element('deviceSearch').value='';
  await context.handoffWhenIdle();
  await context.handoffWhenIdle();
  assert.equal(gate.frozen,false);
  assert.deepEqual(calls.map(v=>v.route),['/api/hub/update/idle']);
  const button=element('btnStandbyUpdate');
  context.renderHostViews();
  assert.ok(button.classList.contains('hidden'));
  model.standbyPending=true;
  context.renderHostViews();
  assert.equal(button.classList.contains('hidden'),false);
  context.refreshState=async()=>{};
  await button.click({currentTarget:button});
  assert.deepEqual(structuredClone(calls.at(-1)),{route:'/api/hub/host/standby-update',request:{confirm:true}});
});

test('QuietShift never takes an editor, credentials or active work through handoff', async () => {
  const { context, element, model, dev, calls } = hub();
  context.document.body = {};
  model.savedDevices = [dev];
  model.hostSnap = { pin: '144923', sessions: [] };
  element('tpPinInput').value = model.hostSnap.pin;
  element('viewDevice').scrollTop = 78;
  const gate = vm.runInContext('shift', context);
  gate.waiting = true;
  assert.equal(context.dashboardSnapshot(), null);
  gate.lastInput -= 35000;
  for (const [obj, prop, value] of [
    [gate, 'composing', true], [gate, 'requests', 1], [model, 'editBusy', true],
    [model, 'cmOpen', true], [model, 'outgoing', [{}]], [model.hostSnap, 'sessions', [{}]],
    [model, 'loginPending', true], [element('nameDialog'), 'open', true],
    [element('networkDialog'), 'open', true], [element('deviceSearch'), 'value', 'desk'],
    [element('inlinePinInput'), 'value', '12'], [element('tpPinInput'), 'value', 'new'],
  ]) {
    const prev = obj[prop];
    obj[prop] = value;
    assert.equal(context.dashboardSnapshot(), null, prop);
    obj[prop] = prev;
  }
  context.document.querySelector = () => element('editModal');
  assert.equal(context.dashboardSnapshot(), null);
  context.document.querySelector = () => null;
  await context.handoffWhenIdle();
  assert.equal(context.document.body.inert, true);
  assert.deepEqual(structuredClone(calls.at(-1)), { route: '/api/hub/update/idle',
    request: { tray: false, view: 'device', tab: 'general', selected: dev.id, scroll: 78 } });
  await context.handoffWhenIdle();
  assert.equal(calls.length, 1);
});

test('a PIN draft survives background refresh and unrelated settings until saved or cancelled', async () => {
  const { context, element, model, calls } = hub();
  const field = element('tpPinInput');
  model.hostSnap = { pin: '345678', sessions: [] };
  context.renderHostViews();
  field.value = 'editing';
  field.input();
  const gate = vm.runInContext('shift', context);
  gate.waiting = true;
  gate.lastInput = 0;
  context.renderHostViews();
  await context.saveHostConfig();
  assert.equal(calls.at(-1).request.pin, '');
  assert.equal(field.value, 'editing');
  assert.equal(context.dashboardSnapshot(), null);
  field.keydown({key:'Escape', isComposing:false});
  assert.equal(field.value, model.hostSnap.pin);
  assert.ok(context.dashboardSnapshot());
});

test('dashboard restores once, pulses through probation, unlocks on commit or a refused switch', async () => {
  const { context, element, model, dev } = hub();
  context.document.body = {};
  context.refreshDevices = () => {};
  model.hostSnap = {};
  model.savedDevices = [dev];
  let testing = true;
  context.apiPost = async () => ({ok:true, testing});
  await context.restoreDashboard({ trial: true, restore: { view:'settings', tab:'security', selected:dev.id, scroll:32 } });
  assert.equal(model.settingsTab, 'security');
  assert.equal(model.selectedId, dev.id);
  assert.equal(element('viewSettings').scrollTop, 32);
  assert.equal(context.document.body.inert, true);
  await context.restoreDashboard({trial:true});
  testing = false;
  await context.restoreDashboard({trial:false});
  assert.equal(context.document.body.inert, false);
  context.apiPost = async () => ({ok:false});
  const gate = vm.runInContext('shift', context);
  gate.waiting = true;
  gate.lastInput -= 32000;
  await context.handoffWhenIdle();
  assert.equal(gate.frozen, false);
});

test('manual retry asks for confirmation without forcing a switch', async () => {
  const { context, calls, element } = hub();
  let prompt = '';
  context.window.confirm = message => { prompt = message; return false; };
  await element('btnApplyUpdate').click();
  assert.match(prompt, /签名更新/);
  assert.match(prompt, /文件传输/);
  assert.equal(calls.length, 0);
  context.window.confirm = () => true;
  await element('btnApplyUpdate').click();
  assert.deepEqual(calls.map(c => c.route), ['/api/hub/update/apply']);
  assert.equal(calls[0].request.force, false);
});

test('an administrator restart requires an explicit local action and never changes login startup', async () => {
  const { context, element, model, calls } = hub();
  const button = element('btnAdminRestart');
  for (const [allow, elevated, updating] of [[false, false, false], [true, true, false], [true, false, true]]) {
    model.hostSnap = { allow_control: allow, running_as_admin: elevated };
    model.updateActive = updating;
    context.renderHostViews();
    assert.equal(button.classList.contains('hidden'), elevated);
    assert.ok(elevated || button.disabled);
    await button.click();
  }
  assert.equal(calls.length, 0);
  model.updateActive = false;
  context.renderHostViews();
  assert.equal(button.disabled, false);
  assert.match(element('adminStatus').textContent, /中断远控和文件传输/);
  const first = button.click();
  await button.click();
  await first;
  assert.deepEqual(calls.map(call => [call.route, JSON.stringify(call.request)]),
    [['/api/hub/host/restart-admin', '{"confirm":true}']]);
  assert.equal(button.disabled, false);
});

test('ordinary login and its migration never request administrative access', async () => {
  const { context, calls, model, element } = hub();
  model.hostSnap = { autostart: true, elevated_task: false, allow_control: true };
  context.renderHostViews();
  const toggle = element('swAutostart');
  assert.equal(toggle.checked, true);
  assert.equal(toggle.disabled, false);
  assert.match(element('loginStartupDesc').textContent, /普通用户/);
  assert.equal(calls.length, 0);
  for (const enabled of [false, true]) {
    toggle.checked = enabled;
    await toggle.change({ target: toggle });
    assert.equal(toggle.checked, enabled);
    assert.equal(model.hostSnap.autostart, enabled);
  }
  assert.deepEqual(calls.map(c => [c.route, JSON.stringify(c.request)]), [
    ['/api/hub/host/autostart', '{"enable":false}'],
    ['/api/hub/host/autostart', '{"enable":true}'],
  ]);
});

test('persistent control is explicit, exclusive and requires no active viewer or updater', async () => {
  const { context, calls, model, element } = hub();
  const button = element('btnAdminLogin');
  model.hostSnap = { allow_control: true };
  for (const [allow, connected, updating] of [[false, false, false], [true, true, false], [true, false, true]]) {
    model.hostSnap.allow_control = allow;
    model.hostSnap.sessions = connected ? [{}] : [];
    model.updateActive = updating;
    context.renderHostViews();
    assert.equal(button.disabled, true);
    await button.click();
  }
  assert.equal(calls.length, 0);
  model.updateActive = false;
  context.renderHostViews();
  assert.equal(button.disabled, false);
  assert.match(element('adminLoginDesc').textContent, /所有获准/);
  const first = button.click();
  assert.equal(element('btnAdminRestart').disabled, true);
  assert.equal(element('swAutostart').disabled, true);
  await button.click();
  await element('btnAdminRestart').click();
  await first;
  assert.equal(button.disabled, true);
  assert.deepEqual(calls.map(c => [c.route, JSON.stringify(c.request)]),
    [['/api/hub/host/elevated-task', '{"enable":true,"confirm":true}']]);
});

test('login ownership, current elevation and cancellation are independent', async () => {
  const { context, model, element, calls } = hub();
  const toggle = element('swAutostart');
  const button = element('btnAdminLogin');
  model.hostSnap = { allow_control: true, elevated_task: true, admin_login_ready: true, running_as_admin: false };
  context.renderHostViews();
  assert.match(element('adminLoginState').textContent, /下次登录/);
  assert.equal(toggle.disabled, true);
  await toggle.change({ target: { checked: true } });
  assert.equal(calls.length, 0);
  model.hostSnap.running_as_admin = true;
  context.renderHostViews();
  assert.equal(element('adminLoginState').textContent, '已开启');
  assert.ok(element('adminOnceRow').classList.contains('hidden'));
  model.hostSnap.admin_login_ready = false;
  model.hostSnap.allow_control = false;
  context.renderHostViews();
  assert.match(element('adminLoginState').textContent, /停用/);
  assert.equal(button.disabled, false);
  context.refreshState = () => {};
  const post = context.apiPost;
  context.apiPost = async () => ({ ok: false, error: '已取消' });
  await button.click();
  assert.equal(element('toast').textContent, '已取消');
  assert.equal(button.disabled, false);
  assert.equal(model.hostSnap.elevated_task, true);
  context.apiPost = post;
  await button.click();
  assert.deepEqual(calls.map(c => [c.route, JSON.stringify(c.request)]),
    [['/api/hub/host/elevated-task', '{"enable":false,"confirm":true}']]);
});

test('creating shortcuts does not request a second installation', async () => {
  const { context, calls, element } = hub();
  context.refreshState = () => {};
  await element('btnInstallFull').click();
  assert.equal(calls[0].route, '/api/hub/app/install-shortcuts');
  assert.equal(Object.keys(calls[0].request).length, 0);
});

function nameFixture() {
  const f = networkFixture('private');
  const { model, context, element } = f;
  Object.assign(model.hostSnap, { hostname: 'DESKTOP', system_name: 'DESKTOP', device_name: '', name_prompted: false });
  const name = element('nameDialog');
  name.showModal = () => { name.open = true; };
  name.close = () => { name.open = false; };
  const api = context.apiPost;
  const names = [];
  context.apiPost = async (url, body) => {
    if (url !== '/api/hub/host/name') return api(url, body);
    names.push(body.name);
    return { ok: true, host: { ...model.hostSnap, name_prompted: true, hostname: body.name || 'DESKTOP', device_name: body.name } };
  };
  return { ...f, name, names };
}

test('first run allows skip before LAN consent, later rename and reset without changing Windows', async () => {
  const { context, element, name, names, dialog, model } = nameFixture();
  await context.offerSetup();
  await context.checkNetwork();
  assert.equal(name.open, true);
  assert.equal(dialog.open, false);
  await element('btnNameSkip').click();
  assert.deepEqual(names, ['']);
  assert.equal(name.open, false);
  assert.equal(dialog.open, true);
  element('btnNetworkLater').click();
  await context.offerSetup();
  assert.equal(name.open, false);
  element('btnRenameSetting').click();
  const input = element('nameInput');
  input.value = '  研发电脑  ';
  await input.keydown({ key: 'Enter', isComposing: true });
  assert.equal(names.length, 1);
  await input.keydown({ key: 'Enter', preventDefault() {} });
  assert.equal(model.hostSnap.hostname, '研发电脑');
  assert.equal(element('localPC').textContent, '研发电脑');
  element('btnRenamePC').click();
  await element('btnResetName').click();
  assert.deepEqual(names, ['', '研发电脑', '']);
  assert.equal(element('localPC').textContent, 'DESKTOP');
});

test('rename keeps paired peers distinct and preserves an explicit local nickname', () => {
  const { context, model } = hub();
  model.savedDevices = ['a','b'].map(k => ({ id:'peer:' + k, peer_id:k, addr:'192.168.1.' + (k === 'a' ? 5 : 6) + ':9477', hostname:'old', alias:k === 'a' ? 'old' : '保留备注' }));
  for (const s of model.savedDevices) model.probeCache.set(s.id,{ online:true, info:{ hostname:'书房', peer_id:s.peer_id } });
  context.rebuildMergedDevices([]);
  assert.equal(model.mergedDevices.length, 2);
  assert.equal(model.mergedDevices.find(d => d.peerId === 'a').alias, '书房');
  assert.equal(model.mergedDevices.find(d => d.peerId === 'b').alias, '保留备注');
});

function networkFixture(category = 'public', ready = false) {
  const fixture = hub();
  const { context, model, element } = fixture;
  const profile = { name: '家庭网络', adapter: '以太网', token: 'a'.repeat(64), category, ready };
  const access = { networks: [profile] };
  const dialog = element('networkDialog');
  const writes = [];
  const checks = [];
  model.hostSnap = { lan_ip: '192.168.1.88', port: 9477 };
  dialog.open = false;
  dialog.showModal = () => { assert.equal(dialog.open, false); dialog.open = true; };
  dialog.close = () => { dialog.open = false; };
  context.apiPost = async (route, body) => {
    if (route === '/api/hub/host/network') return { ok: true, access: structuredClone(access) };
    assert.equal(route, '/api/hub/host/firewall');
    writes.push(body);
    if (fixture.onApprove) return fixture.onApprove(body);
    for (const p of access.networks) p.ready = p.token === body.token;
    return { ok: true };
  };
  fixture.reloadDashboard = context.refreshState;
  context.refreshState = async force => checks.push(['state', force]);
  context.runDiscover = async force => checks.push(['discover', force]);
  return Object.assign(fixture, { profile, access, writes, checks, dialog });
}

// Simulate a supported Windows account. Keep the controller offline.
function controlFixture(ready = false) {
  const f = networkFixture('private', ready);
  Object.assign(f.model.hostSnap, { allow_control: true, control_prompted: false, ffmpeg_path: 'fixture' });
  const post = f.context.apiPost;
  f.requests = [];
  f.context.apiPost = async (path, body) => {
    if (path.endsWith('/network')) return { ...await post(path, body), control_available: true };
    f.requests.push([path, structuredClone(body)]);
    if (path.endsWith('/elevated-task')) return f.onControl ? f.onControl() : { ok: true };
    if (path.endsWith('/dismiss-control')) return { ok: true };
    return post(path, body);
  };
  return f;
}

test('first LAN approval can cover the selected network and admin windows in one local request', async () => {
  const { model, context, requests, access, element, dialog } = controlFixture();
  access.networks.push({ name: '工作网络', adapter: 'Wi-Fi', token: 'b'.repeat(64), category: 'private' });
  await context.offerSetup();
  assert.equal(dialog.open, true);
  assert.equal(model.view, 'device');
  assert.equal(element('networkControlInfo').classList.contains('hidden'), false);
  assert.match(element('networkPairing').textContent, /PIN/);
  assert.equal(element('btnNetworkAllow').textContent, '普通连接');
  assert.equal(requests.length, 0);
  element('networkChoice').value = access.networks[1].token;
  element('networkChoice').change();
  const action = element('btnNetworkFull');
  const first = action.click();
  assert.ok(action.disabled && element('btnNetworkAllow').disabled && element('networkChoice').disabled);
  await element('btnNetworkAllow').click();
  await element('btnNetworkLater').click();
  await action.click();
  await first;
  assert.deepEqual(requests, [['/api/hub/host/elevated-task',
    { enable: true, confirm: true, network_token: access.networks[1].token }]]);
  assert.match(element('networkResult').textContent, /重启/);
  assert.ok(action.disabled);
});

test('a controller can skip, or explicitly allow only regular inbound connections without installing anything', async () => {
  const { context, profile, requests, element, model } = controlFixture();
  await context.offerSetup();
  await element('btnNetworkLater').click();
  assert.equal(requests.length, 0);
  assert.equal(profile.ready, false);
  await element('localState').click();
  await element('btnNetworkAllow').click();
  assert.deepEqual(requests, [['/api/hub/host/firewall', { confirm: true, token: profile.token, ordinary: true }]]);
  assert.equal(model.hostSnap.control_prompted, true);
  assert.equal(profile.ready, true);
  assert.equal(element('networkDialog').open, false);
});

test('already shared users get one optional upgrade and can reopen it from the device page after a restart', async () => {
  const f = controlFixture(true);
  await f.context.offerSetup();
  assert.equal(f.dialog.open, true);
  assert.match(f.element('networkTitle').textContent, /任务管理器/);
  assert.equal(f.element('btnNetworkLater').textContent, '保持普通连接');
  await f.element('btnNetworkLater').click();
  assert.deepEqual(f.requests, [['/api/hub/host/dismiss-control', {}]]);
  assert.equal(f.profile.ready, true);
  const next = controlFixture(true);
  next.model.hostSnap.control_prompted = f.model.hostSnap.control_prompted;
  await next.context.offerSetup();
  assert.equal(next.dialog.open, false);
  assert.equal(next.element('btnLocalAdmin').classList.contains('hidden'), false);
  await next.element('btnLocalAdmin').click();
  assert.equal(next.model.view, 'device');
  assert.equal(next.dialog.open, true);
  assert.equal(next.requests.length, 0);
  await next.element('btnNetworkFull').click();
  assert.deepEqual(next.requests, [['/api/hub/host/elevated-task',
    { enable: true, confirm: true, network_token: next.profile.token }]]);
});

test('update from a failed v1.4.0 setup offers an opt-in once without granting anything', async () => {
  const f = controlFixture(true);
  const { context, model, element, dialog, requests } = f;
  model.hostSnap.control_prompted = true; // clicked 保持普通连接 to reach the updater
  context.apiGet = async () => ({
    current_version: '1.4.1', startup: 'updated-retry', host: model.hostSnap,
  });
  await f.reloadDashboard(false);
  await context.offerSetup();
  assert.match(element('toast').textContent, /1\.4\.1/);
  assert.ok(dialog.open);
  assert.match(element('networkTitle').textContent, /重新.*任务管理器/);
  assert.equal(element('btnNetworkFull').textContent, '允许完整控制');
  assert.equal(requests.length, 0);
  assert.equal(f.writes.length, 0);
  await element('btnNetworkLater').click();
  f.profile.token = 'c'.repeat(64);
  await context.offerSetup();
  assert.equal(dialog.open, false);
  assert.equal(requests.length, 0);
  assert.equal(f.profile.ready, true);
  assert.ok(model.hostSnap.control_prompted);
});

test('a restart hint cannot elevate, revive an unrelated dismissal, or preselect another LAN', async () => {
  for (const [reason, change] of [
    ['updated', {}], ['updated-retry', { running_as_admin: true }],
    ['updated-retry', { elevated_task: true }], ['updated-retry', { allow_control: false }],
    ['updated-retry', { sessions: [{id: 'active'}] }],
  ]) {
    const f = controlFixture(true);
    Object.assign(f.model.hostSnap, { control_prompted: true }, change);
    f.context.showStartupResult(reason, f.model.hostSnap, '1.4.1');
    await f.context.offerSetup();
    assert.equal(f.dialog.open, false);
    assert.equal(f.requests.length, 0);
  }
  const other = controlFixture(false);
  other.model.hostSnap.control_prompted = true;
  other.context.showStartupResult('updated-retry', other.model.hostSnap, '1.4.1');
  await other.context.offerSetup();
  assert.ok(other.element('btnNetworkFull').classList.contains('hidden'));
  assert.equal(other.requests.length, 0);
});

test('switch success depends on live Windows state, never the restart flag alone', () => {
  const f = controlFixture(true);
  const h = f.model.hostSnap;
  h.elevated_task = true;
  h.admin_login_ready = true;
  f.context.showStartupResult('control-switch', h);
  assert.doesNotMatch(f.element('toast').textContent, /完整控制已开启/);
  h.running_as_admin = true;
  f.context.showStartupResult('control-switch', h);
  assert.match(f.element('toast').textContent, /完整控制已开启/);
  assert.equal(f.requests.length, 0);
});

test('one updater request at a time, and a failed start can be retried in-place', async () => {
  const { context, element, model } = hub();
  context.window.confirm = () => true;
  let finish, attempts = 0;
  context.apiPost = () => { attempts++; return new Promise(resolve => { finish = resolve; }); };
  const first = element('btnApplyUpdate').click();
  await element('btnApplyUpdate').click();
  assert.equal(attempts, 1);
  assert.equal(model.updateActive, true);
  finish({ ok: false, error: '稍后重试' });
  await first;
  assert.equal(element('btnApplyUpdate').disabled, false);
  const second = element('btnApplyUpdate').click();
  assert.equal(attempts, 2);
  finish({ ok: true });
  await second;
  assert.equal(model.updateActive, true);
});

test('existing LAN sharing survives a full-control permission error and a manual retry', async () => {
  const f = controlFixture(true);
  const message = '暂时无法使用当前账户的普通权限，请在本机桌面就绪后重试';
  f.model.hostSnap.control_prompted = true;
  f.context.showStartupResult('updated-retry', f.model.hostSnap, '1.4.1');
  f.onControl = async () => ({ ok: false, error: message });
  await f.context.offerSetup();
  await f.element('btnNetworkFull').click();
  await f.context.checkNetwork();
  assert.equal(f.element('networkResult').textContent, message);
  assert.equal(f.element('btnNetworkLater').textContent, '保持普通连接');
  assert.equal(f.element('btnNetworkFull').disabled, false);
  assert.equal(f.element('btnNetworkFull').textContent, '重试完整控制');
  assert.equal(f.profile.ready, true);
  assert.equal(f.model.loginPending, false);
  assert.equal(f.requests.length, 1);
  f.onControl = async () => ({ ok: true });
  await f.element('btnNetworkFull').click();
  assert.equal(f.requests.length, 2);
  assert.deepEqual(f.requests[0], f.requests[1]);
  assert.match(f.element('networkResult').textContent, /重启/);
});

test('denying full control neither opens the firewall nor silently retries after refresh', async () => {
  const f = controlFixture();
  f.onControl = async () => ({ ok: false, error: '已取消管理员授权' });
  await f.context.checkNetwork();
  await f.element('btnNetworkFull').click();
  await f.context.checkNetwork();
  assert.match(f.element('networkResult').textContent, /取消/);
  assert.ok(!f.element('btnNetworkAllow').disabled && !f.model.loginPending);
  assert.equal(f.profile.ready, false);
  assert.equal(f.model.hostSnap.control_prompted, false);
  assert.equal(f.requests.length, 1);
  await f.element('btnNetworkAllow').click();
  assert.equal(f.requests[1][0], '/api/hub/host/firewall');
  assert.equal(f.requests.length, 2);
});

test('changing LAN during full-control consent requires another explicit decision about the new network', async () => {
  const f = controlFixture();
  const original = f.profile.token;
  f.onControl = async () => {
    Object.assign(f.profile, { name: '新网络', token: 'c'.repeat(64) });
    return { ok: false, changed: true, error: '请重新确认网络名称' };
  };
  await f.context.offerSetup();
  await f.element('btnNetworkFull').click();
  assert.equal(f.requests[0][1].network_token, original);
  assert.equal(f.requests.length, 1);
  assert.equal(f.element('networkName').textContent, '新网络');
  assert.match(f.element('networkResult').textContent, /重新确认/);
  assert.equal(f.dialog.open, true);
  assert.equal(f.profile.ready, false);
});

test('do not offer or activate persistent control during a live session, a restricted mode or an update', async () => {
  for (const change of [
    m => { m.hostSnap.sessions = [{ id: 'viewer' }]; },
    m => { m.outgoing = [{}]; },
    m => { m.updateActive = true; },
    m => { m.hostSnap.running_as_admin = true; },
    m => { m.hostSnap.allow_control = false; },
    m => { m.hostSnap.elevated_task = true; },
  ]) {
    const f = controlFixture(true);
    change(f.model);
    await f.context.offerSetup();
    assert.equal(f.dialog.open, false);
    await f.element('localState').click();
    assert.ok(f.element('btnNetworkFull').classList.contains('hidden'));
    await f.element('btnNetworkFull').click();
    assert.equal(f.requests.length, 0);
    const race = controlFixture(true);
    await race.context.checkNetwork();
    change(race.model);
    await race.element('btnNetworkFull').click();
    assert.equal(race.requests.length, 0);
  }
});

test('LAN consent is optional and remains dismissed until requested or the network changes', async () => {
  const { context, element, dialog, writes, profile } = networkFixture();
  await context.checkNetwork();
  assert.equal(dialog.open, true);
  assert.equal(element('networkName').textContent, '家庭网络');
  assert.match(element('networkExplanation').textContent, /信任的网络/);
  assert.match(element('networkExplanation').textContent, /保留 Windows 当前网络类型，不改其他应用/);
  assert.doesNotMatch(element('networkExplanation').textContent, /设为.*专用/);
  assert.match(element('networkPairing').textContent, /PIN/);
  element('btnNetworkLater').click();
  await context.checkNetwork();
  assert.equal(dialog.open, false);
  assert.equal(element('localState').textContent, '允许连接');
  await element('localState').click();
  assert.equal(dialog.open, true);
  let cancelled = false;
  dialog.cancel({ preventDefault() { cancelled = true; } });
  assert.ok(cancelled);
  await element('btnNetworkAllow').click();
  assert.equal(writes.length, 0);
  profile.token = 'b'.repeat(64);
  await context.checkNetwork();
  assert.equal(dialog.open, true);
});

test('an already configured PC, a disconnected PC and an active PIN entry do not trigger a prompt', async () => {
  for (const category of ['public', 'private', 'domain']) {
    const { context, element, dialog, writes, access } = networkFixture(category, true);
    access.networks.unshift({ category: 'private', name: '第二张网卡', adapter: 'Wi-Fi', token: 'b'.repeat(64), ready: false });
    await context.checkNetwork();
    assert.equal(dialog.open, false);
    assert.equal(element('localState').textContent, '在线');
    await context.checkNetwork(true);
    assert.equal(dialog.open, true);
    assert.equal(element('networkChoice').value, 'a'.repeat(64));
    assert.ok(element('btnNetworkAllow').classList.contains('hidden'));
    assert.ok(element('networkGuide').classList.contains('hidden'));
    assert.equal(writes.length, 0);
  }
  const { context, element, dialog, access, profile } = networkFixture();
  access.networks = [];
  await context.checkNetwork();
  assert.equal(dialog.open, false);
  access.networks.push(profile);
  element('inlinePinInput').value = '123';
  await context.checkNetwork();
  assert.equal(dialog.open, false);
});

test('one confirmation applies only to the selected network and triggers rediscovery without submitting a PIN', async () => {
  const { context, element, dialog, writes, checks, access, model } = networkFixture();
  access.networks.push({ category: 'private', name: '<home>', adapter: 'Wi-Fi', token: 'b'.repeat(64) });
  model.hostSnap.paired_only = true;
  await context.checkNetwork();
  assert.equal(element('networkChoice').value, 'b'.repeat(64));
  assert.match(element('networkChoice').innerHTML, /&lt;home&gt;/);
  assert.match(element('networkExplanation').textContent, /保留/);
  assert.match(element('networkPairing').textContent, /一次性配对码/);
  element('networkChoice').value = 'a'.repeat(64);
  element('networkChoice').change();
  assert.match(element('networkKind').textContent, /以太网/);
  const first = element('btnNetworkAllow').click();
  element('btnNetworkLater').click();
  assert.equal(dialog.open, true);
  await Promise.all([first, element('btnNetworkAllow').click()]);
  assert.equal(writes.length, 1);
  assert.deepEqual({ ...writes[0] }, { confirm: true, token: 'a'.repeat(64) });
  assert.deepEqual(checks, [['state', true], ['discover', true]]);
  assert.equal(dialog.open, false);
  assert.equal(element('localState').textContent, '在线');
  assert.equal(access.networks[0].category, 'public');
  assert.equal(access.networks[0].ready, true);
  assert.equal(access.networks[1].ready, false);
  assert.match(element('networkSummary').textContent, /家庭网络.*以太网 · 公用/);
});

test('switching to another adapter requires a click, leaves Windows categories intact and warns about active sessions', async () => {
  const { context, element, dialog, writes, access } = networkFixture('public', true);
  access.networks.push({ name: '公司', category: 'domain', adapter: 'Wi-Fi', token: 'c'.repeat(64), ready: false });
  await context.checkNetwork(true);
  assert.equal(element('networkChoice').value, 'a'.repeat(64));
  const switchToSecond = () => {
    element('networkChoice').value = 'c'.repeat(64);
    element('networkChoice').change();
  };
  switchToSecond();
  assert.match(element('networkExplanation').textContent, /原网络.*中断/);
  assert.equal(element('btnNetworkAllow').textContent, '切换并允许');
  element('btnNetworkLater').click();
  assert.equal(dialog.open, false);
  assert.equal(writes.length, 0);
  assert.equal(access.networks[0].ready, true);
  await context.checkNetwork(true);
  switchToSecond();
  await element('btnNetworkAllow').click();
  assert.equal(writes.length, 1);
  assert.equal(writes[0].token, 'c'.repeat(64));
  assert.deepEqual(access.networks.map(p => [p.category, p.ready]), [['public', false], ['domain', true]]);
  assert.match(element('networkSummary').textContent, /公司.*Wi-Fi · 域网络/);
});

test('missing network inspection clears the old ready state and never elevates', async () => {
  const { context, element, dialog, writes } = networkFixture('public', true);
  await context.checkNetwork();
  assert.equal(element('localState').textContent, '在线');
  context.apiPost = async path => {
    assert.equal(path, '/api/hub/host/network');
    throw new Error('offline');
  };
  await context.checkNetwork();
  assert.equal(element('localState').textContent, '检查网络');
  assert.equal(dialog.open, false);
  assert.equal(writes.length, 0);
});

test('cancelled Windows authorization can be retried without automatic elevation', async () => {
  const f = networkFixture('private');
  const { context, element, dialog, writes, checks } = f;
  f.onApprove = async () => ({ ok: false, error: '已取消管理员授权' });
  await context.checkNetwork();
  await element('btnNetworkAllow').click();
  assert.equal(dialog.open, true);
  assert.equal(checks.length, 0);
  assert.equal(element('networkResult').textContent, '已取消管理员授权');
  assert.equal(element('btnNetworkAllow').disabled, false);
  await context.checkNetwork();
  assert.equal(writes.length, 1);
  f.onApprove = null;
  await element('btnNetworkAllow').click();
  assert.equal(writes.length, 2);
  assert.equal(dialog.open, false);
});

test('network change during consent shows the new name and requires a second click', async () => {
  const f = networkFixture();
  const { context, element, dialog, profile, writes, checks } = f;
  f.onApprove = async () => {
    profile.name = '新网络';
    profile.token = 'f'.repeat(64);
    return { ok: false, changed: true, error: '当前网络已变化，请重新确认网络名称' };
  };
  await context.checkNetwork();
  await element('btnNetworkAllow').click();
  assert.equal(dialog.open, true);
  assert.equal(element('networkName').textContent, '新网络');
  assert.match(element('networkResult').textContent, /重新确认/);
  assert.equal(writes.length, 1);
  assert.equal(checks.length, 0);
});

for (const [button, expected, option] of [
  ['btnActViewOnly', 'launch-session', 'view_only'],
  ['btnActPrivacy', 'launch-session', 'privacy_screen'],
  ['btnActFiles', 'launch-files'],
]) {
  test(`first PIN preserves ${button}`, async () => {
    const { element, calls } = hub();
    await element(button).click();
    element('inlinePinInput').value = '123456';
    await element('btnInlinePinVerify').click();
    assert.equal(calls.at(-1).route, '/api/hub/' + expected);
    if (option) assert.equal(calls.at(-1).request[option], true);
    assert.equal(calls.find(c => c.route.endsWith('/save')).request.endpoints.length, 2);
  });
}

test('select a discovered PC, enter its PIN and press Enter to launch once', async () => {
  const { context, model, dev, element, calls } = hub();
  const id = 'e'.repeat(64);
  const key = 'peer:' + id;
  model.probeCache.set(key, { online: true, need_pin: true, _ts: Date.now() });
  context.rebuildMergedDevices([{ ip: '192.168.1.8', port: 9477, hostname: dev.hostname, peer_id: id }]);
  context.renderDeviceStage();
  const api = context.apiPost;
  context.apiPost = async (route, request) => {
    const result = await api(route, request);
    if (route.endsWith('/probe')) result.info.peer_id = id;
    if (route.endsWith('/save')) Object.assign(result.device, { id: key, peer_id: id, pin: '' });
    return result;
  };
  const input = element('inlinePinInput');
  assert.equal(element('inlinePinBar').classList.contains('hidden'), false);
  input.value = '100001';
  await input.keydown({ key: 'Enter', isComposing: true });
  assert.equal(calls.length, 0);
  await Promise.all([input.keydown({ key: 'Enter' }), input.keydown({ key: 'Enter' })]);
  assert.deepEqual(calls.map(c => c.route), ['/api/hub/probe', '/api/hub/devices/save', '/api/hub/launch-session']);
  assert.equal(calls[0].request.peer_id, id);
  assert.equal(calls[0].request.pin, '100001');
  assert.equal(calls[1].request.pin, 'cert:' + id);
  assert.equal(calls[2].request.pin, 'cert:' + id);
  assert.equal(input.value, '');
  assert.ok(element('inlinePinBar').classList.contains('hidden'));
});

test('one PIN field handles mistakes, then Enter retries without extra dialogs', async () => {
  const { context, calls, element } = hub();
  const input = element('inlinePinInput');
  const btn = element('btnInlinePinVerify');
  const api = context.apiPost;
  let attempts = 0;
  context.apiPost = async (route, req) => {
    if (route.endsWith('/probe') && ++attempts === 1) {
      return { online: true, need_pin: true, error_hint: 'PIN 码错误' };
    }
    return api(route, req);
  };
  assert.ok(element('heroCard').classList.contains('hidden'));
  await btn.click();
  assert.equal(attempts, 0);
  input.value = '000000';
  await input.keydown({ key: 'Enter' });
  assert.match(element('inlinePinError').textContent, /错误/);
  assert.equal(input.readOnly, false);
  assert.equal(btn.disabled, false);
  assert.equal(calls.length, 0);
  input.value = '323456';
  input.input();
  assert.equal(element('inlinePinError').textContent, '');
  await input.keydown({ key: 'Enter' });
  assert.equal(attempts, 2);
  assert.equal(calls.at(-1).route, '/api/hub/launch-session');
  assert.equal(input.value, '');
  assert.ok(!element('heroCard').classList.contains('hidden'));
});

test('switching PCs during verification clears the PIN and ignores late success', async () => {
  const { context, model, dev, element, calls } = hub();
  const other = { ...dev, id: 'host:living', addr: '192.168.1.9:9477', alias: 'living' };
  model.mergedDevices.push(other);
  model.probeCache.set(other.id, { online: true, need_pin: true, _ts: Date.now() });
  const api = context.apiPost;
  let resolve;
  context.apiPost = (path, req) => path.endsWith('/probe')
    ? new Promise(done => { resolve = done; }) : api(path, req);
  await element('btnActFiles').click();
  element('inlinePinInput').value = '314159';
  const verifying = element('btnInlinePinVerify').click();
  model.selectedId = other.id;
  context.renderDeviceStage();
  assert.equal(element('inlinePinInput').value, '');
  assert.equal(model.pendingAction, null);
  resolve({ online: true, auth_ok: true, info: { hostname: dev.hostname } });
  await verifying;
  assert.equal(calls.length, 0);
  assert.equal(element('btnInlinePinVerify').textContent, '连接桌面');
  assert.equal(element('btnInlinePinVerify').disabled, false);
});

test('an online PC takes priority over an offline favorite until the user chooses', () => {
  const { context, model, element, dev } = hub();
  const liveId = 'f'.repeat(64);
  model.savedDevices = [{ ...dev, favorite: true }];
  model.probeCache.set(dev.id, { online: false });
  model.probeCache.set('peer:' + liveId, { online: true, auth_ok: true });
  context.rebuildMergedDevices([{ ip: '192.168.1.9', hostname: 'Living', peer_id: liveId, port: 9477 }]);
  assert.equal(model.selectedId, 'peer:' + liveId);
  context.renderSidebarDevices();
  assert.match(element('deviceList').innerHTML, /已配对 · 双击连接/);
  assert.doesNotMatch(element('deviceList').innerHTML, /192\.168\.|:9477/);
  model.selectionExplicit = true;
  model.selectedId = dev.id;
  context.rebuildMergedDevices(null);
  assert.equal(model.selectedId, dev.id);
});

test('invitation-only peers do not ask for a PIN or launch a session without permission', async () => {
  const { context, model, element, calls, dev } = hub();
  model.probeCache.set(dev.id, { online: true, error_code: 'invite_required', _ts: Date.now() });
  context.renderDeviceStage();
  assert.ok(element('inlinePinBar').classList.contains('hidden'));
  assert.match(element('heroCtaLabel').textContent, /一次性配对码/);
  await element('btnHeroEnter').click();
  assert.equal(model.cmOpen, true);
  assert.ok(element('cmPinRow').classList.contains('hidden'));
  assert.equal(calls.length, 0);
  model.hostSnap = { hostname: 'Laptop', pin: '123456', paired_only: true };
  context.renderHostViews();
  assert.ok(element('btnLocalPin').classList.contains('hidden'));
  assert.ok(!element('btnInvite').classList.contains('hidden'));
});

test('refreshing this PC cannot postpone PIN hiding or suggest installing while probing', () => {
  const { context, model, element, timers } = hub();
  model.hostSnap = { hostname: 'Laptop', pin: '654321', detecting_encoder: true };
  context.renderHostViews();
  assert.ok(element('btnLocalEncoder').classList.contains('hidden'));
  element('btnLocalPin').click();
  const timer = model.pinHideTimer;
  assert.equal(timers.get(timer), 30000);
  context.renderHostViews();
  assert.equal(model.pinHideTimer, timer);
  assert.equal(element('localPinValue').textContent, '654321');
  timer();
  assert.equal(element('localPinValue').textContent, '点击查看');
  element('btnLocalPin').click();
  context.switchView('settings', 'security');
  assert.equal(element('localPinValue').textContent, '点击查看');
});

test('manual connection rejects public IPs, DNS names and old network links before probing', async () => {
  const { context, model, element, calls } = hub();
  model.cmOpen = true;
  for (const text of ['203.0.113.5:9477', '100.98.2.1', 'server.example', '192.168.1.999', '10.1.2.3:65536',
    'airpane-mesh://v1?n=test', '[2001:db8::1]:9477', 'https://192.168.1.8']) {
    element('cmInput').value = text;
    await context.handleConnectSubmit();
    assert.equal(element('cmMessage').className, 'err', text);
  }
  assert.equal(calls.length, 0);
  assert.equal(context.normAddr('fd02::60'), '[fd02::60]:9477');
  assert.equal(context.normAddr('[fd02::60]:9888'), '[fd02::60]:9888');
});

test('LAN PIN pairing remembers only the verified identity', async () => {
  const { context, model, element, calls } = hub();
  const id = 'c'.repeat(64);
  const api = context.apiPost;
  context.apiPost = async (path, req) => {
    const res = await api(path, req);
    if (path.endsWith('/probe')) res.info.peer_id = id;
    return res;
  };
  model.cmOpen = true;
  element('cmInput').value = '192.168.1.8 PIN:123456';
  await context.handleConnectSubmit();
  assert.deepEqual(calls.map(c => c.route), ['/api/hub/probe', '/api/hub/devices/save', '/api/hub/launch-session']);
  assert.equal(calls[0].request.pin, '123456');
  assert.equal(calls[1].request.pin, 'cert:' + id);
  assert.equal(calls[2].request.pin, 'cert:' + id);
});

test('Wi-Fi mode keeps ICE local and filters non-LAN candidates', async () => {
  const { context, model, requests } = session();
  model.profile = 'remote';
  await context.connect();
  assert.equal(model.pc.config.iceServers.length, 0);
  assert.equal(requests.some(r => r.url.endsWith('/ice')), false);
  const lan = 'a=candidate:1 1 udp 100 192.168.1.2 9479 typ host';
  const mdns = lan.replace('192.168.1.2', 'test-host.local');
  const sdp = [lan, mdns, lan.replace('192.168.1.2', '203.0.113.5'), lan.replace('host', 'relay'),
    lan.replace('udp', 'tcp'), 'a=end-of-candidates', ''].join('\r\n');
  assert.equal(context.lanSDP(sdp), lan + '\r\na=end-of-candidates\r\n');
  assert.equal(context.lanSDP(sdp, true), lan + '\r\n' + mdns + '\r\na=end-of-candidates\r\n');
});

test('background refresh shares one request and retains a verified device until its route changes', async () => {
  const { context, model, dev } = hub();
  const cached = { online: true, auth_ok: true, active_addr: dev.addr, hostname: dev.hostname, _ts: 1 };
  model.savedDevices = [{ ...dev, pin: '123456' }];
  model.probeCache.set(dev.id, cached);
  let scans = 0;
  let addr = dev.addr;
  context.apiPost = async route => {
    assert.equal(route, '/api/hub/discover?background=1');
    scans++;
    return { probes: { [dev.id]: { online: true, need_pin: true, active_addr: addr, hostname: dev.hostname } } };
  };
  await Promise.all([context.runDiscover(false, true), context.runDiscover(false, true)]);
  assert.equal(scans, 1);
  assert.equal(model.probeCache.get(dev.id), cached);
  addr = '192.168.1.20:9477';
  await context.runDiscover(false, true);
  assert.equal(model.probeCache.get(dev.id).active_addr, addr);
  assert.equal(model.mergedDevices[0].addr, addr);
});

test('missing FFmpeg blocks desktop only, and a window alone never means connected', async () => {
  const { context, model, dev, calls, element } = hub();
  model.probeCache.set(dev.id, { online: true, auth_ok: true, info: { ffmpeg_found: false }, _ts: Date.now() });
  await element('btnHeroEnter').click();
  await element('btnActFiles').click();
  assert.deepEqual(calls.map(c => c.route), ['/api/hub/launch-files']);
  model.outgoing = [{ addr: dev.addr, phase: 'connecting' }];
  assert.equal(context.getDeviceState(dev).key, 'connecting');
  model.outgoing[0].phase = 'failed';
  assert.equal(context.getDeviceState(dev).key, 'failed');
});

function session() {
  const fixture = controller('client');
  const { context, model, element } = fixture;
  const requests = [];
  model.managed = model.fromHub = true;
  element('inputHost').value = '192.168.1.8:9477';
  context.MediaStream = class {};
  context.RTCPeerConnection = class {
    constructor(config) { this.config = config; }
    iceGatheringState = 'complete';
    connectionState = 'new';
    addTransceiver() { return {}; }
    createDataChannel() { return { readyState: 'connecting', send() {} }; }
    async createOffer() { return { type: 'offer', sdp: '' }; }
    async setLocalDescription(offer) { this.localDescription = offer; }
    async setRemoteDescription() {}
    close() {}
  };
  context.fetch = async (url, options) => {
    requests.push({ url, body: JSON.parse(options.body) });
    const answer = url.endsWith('/resolve')
      ? { online: true, auth_ok: true, active_addr: '192.168.1.26:9477', network_kind: 'lan' }
      : { type: 'answer', sdp: '' };
    return { ok: true, json: async () => answer };
  };
  for (const fn of ['renderMonitorBar', 'configureVideoCodecPreference', 'syncStreamSelects',
    'applyUIPrefs', 'applyViewportStyle', 'updateStatsHUD', 'setGameMode', 'closePopovers']) {
    context[fn] = () => {};
  }
  return { ...fixture, requests };
}

function mouseSession() {
  const fixture = session();
  const { model, context } = fixture;
  const packets = [];
  const send = raw => {
    if (typeof raw === 'string') return packets.push(JSON.parse(raw));
    const view = new DataView(raw);
    const type = view.getUint8(0);
    const get = i => type === 1 ? view.getUint16(i) : view.getInt16(i);
    packets.push([type, get(1), get(3)]);
  };
  context.performance = { now: () => 100 };
  model.phase = 'connected';
  model.fastDC = { readyState: 'open', send, bufferedAmount: 0 };
  model.ctrlDC = { readyState: 'open', send, bufferedAmount: 0 };
  return { ...fixture, packets, fast: model.fastDC };
}

test('mouse moves share layout until resize, scrolling or a fresh button hit test', () => {
  const {element,context,model} = mouseSession();
  const video = element('remoteVideo'), vp = element('viewport');
  let reads = 0, resize;
  const bounds = { left: 10, top: 20, width: 1600, height: 1000 };
  video.getBoundingClientRect = () => { reads++; return bounds; };
  Object.assign(video, {videoWidth:1920, videoHeight:1080});
  context.ResizeObserver = context.window.ResizeObserver = class {
    constructor(callback) { resize = callback; }
    observe() {}
  };
  context.bindStageInput();
  model.pc = {};
  model.fitMode = 'contain';
  const move = (x,y) => context.getNormCoords(x,y,true,true);
  for(let i=0;i<500;i++) vp.mousemove({clientX:i,clientY:520});
  assert.equal(reads,1);
  assert.equal(move(810,520).y,.5);
  assert.equal(move(810,25).y,0);
  assert.equal(context.getNormCoords(810,25,false),null); // outside letterbox
  assert.equal(reads,2);
  Object.assign(bounds,{width:2000,height:900});
  resize();
  assert.equal(move(210,320).x,0);
  assert.equal(move(1010,320).x,.5);
  assert.equal(reads,3);
  bounds.left = 30; // click before the next resize observer notification
  assert.equal(context.getNormCoords(210,320,false),null);
  assert.equal(move(1030,320).x,.5);
  model.fitMode = 'none';
  context.syncNativeSize();
  assert.equal(move(130,320).x,.05);
  bounds.left = -170;
  vp.scroll();
  assert.equal(move(130,320).x,.15);
  model.fitMode = 'fill';
  context.syncNativeSize();
  assert.equal(move(1830,470).x,1);
  assert.equal(move(1830,470).y,.5);
  bounds.height = 0;
  resize();
  assert.equal(move(810,320),null);
  bounds.height = 900;
  assert.equal(move(810,470).y,.5);
});

test('mouse congestion retains only the last position and waits for drain once', () => {
  const { context, timers, fast, packets } = mouseSession();
  context.queueAbsoluteMouse(0, 0);
  context.queueAbsoluteMouse(.1, .2);
  assert.equal(timers.size, 1);
  fast.bufferedAmount = 80;
  for (let i = 0; i < 1000; i++) context.queueAbsoluteMouse(i / 999, .5);
  assert.equal(timers.size, 0);
  assert.deepEqual(packets, [[1, 0, 0]]);
  const drain = fast.onbufferedamountlow;
  fast.bufferedAmount = fast.bufferedAmountLowThreshold;
  drain();
  drain();
  assert.equal(fast.onbufferedamountlow, null);
  assert.deepEqual(packets, [[1, 0, 0], [1, 65535, 32768]]);
});

test('blocked game movement sums signed deltas and follows channel fallback', () => {
  const { context, timers, fast, packets } = mouseSession();
  context.queueRelativeMouse(2, -3);
  fast.bufferedAmount = 200;
  for (let i = 0; i < 100; i++) context.queueRelativeMouse(-2, 3);
  assert.equal(timers.size, 0);
  assert.equal(packets.length, 1);
  fast.readyState = 'closed';
  context.flushMouseQueue();
  assert.deepEqual(packets, [[2, 2, -3], [2, -200, 300]]);
  assert.equal(fast.onbufferedamountlow, null);
});

test('old mouse coordinates cannot override clicks or outlive a display or session change', () => {
  for (const msg of [{t: 'mouse_btn', hp: true, x: .4, y: .1}, {t: 'switch_display'}, {t: 'release_all_keys'}, {t: 'set_stream', pause: true}, null]) {
    const { context, fast, packets } = mouseSession();
    fast.bufferedAmount = 500;
    context.queueAbsoluteMouse(.7, .8);
    const drain = fast.onbufferedamountlow;
    if (msg) context.sendCtrl(msg);
    else context.releasePeer();
    assert.equal(fast.onbufferedamountlow, null);
    fast.bufferedAmount = 0;
    drain();
    assert.deepEqual(packets, msg ? [msg] : []);
  }
});

test('unavailable controls discard both queued and new mouse input', () => {
  for (const lock of ['hostLocked', 'viewOnly', 'controlDisabled']) {
    const { model, context, fast, packets } = mouseSession();
    fast.bufferedAmount = 90;
    context.queueRelativeMouse(-4, 2);
    model[lock] = true;
    fast.bufferedAmount = 0;
    fast.onbufferedamountlow();
    context.queueAbsoluteMouse(.3, .7);
    model[lock] = false;
    context.queueRelativeMouse(1, 1);
    assert.deepEqual(packets, [[2, 1, 1]]);
  }
});

test('a minimized dashboard hides the PIN and skips refresh until fully visible', () => {
  const { context, model } = hub();
  const work = [];
  Object.assign(model, { view: 'device', hostSnap: {}, minimized: true });
  context.revealLocalPin = reveal => work.push('pin:' + reveal);
  context.refreshState = () => work.push('state');
  context.offerSetup = () => work.push('setup');
  context.runDiscover = () => work.push('scan');
  context.dashboardVisibilityChanged();
  context.refreshDashboard();
  context.refreshDevices();
  context.document.hidden = true;
  model.minimized = false;
  context.dashboardVisibilityChanged();
  assert.deepEqual(work, ['pin:false']);
  context.document.hidden = false;
  context.dashboardVisibilityChanged();
  context.dashboardVisibilityChanged();
  assert.deepEqual(work, ['pin:false', 'state', 'setup', 'scan']);
});

test('an active session keeps discovery but avoids repeated firewall scans after LAN setup', async () => {
  const { context, model } = networkFixture('private', true);
  Object.assign(model, { view: 'device', hostSnap: { ...model.hostSnap, name_prompted: true } });
  const checks = [];
  const post = context.apiPost;
  context.apiPost = (...args) => { checks.push(args[0]); return post(...args); };
  const scans = [];
  context.runDiscover = (...args) => scans.push(args);
  await context.checkNetwork();
  const before = checks.length;
  model.hostSnap.sessions = [{ id: 'watcher' }];
  context.refreshDevices();
  model.hostSnap.sessions = [];
  model.outgoing = [{ id: 'controller' }];
  context.refreshDevices();
  assert.equal(checks.length, before);
  assert.deepEqual(scans, [[false, true], [false, true]]);
  await context.checkNetwork(true);
  assert.equal(checks.length, before + 1);
  context.closeNetworkDialog();
  model.outgoing = [];
  context.refreshDevices();
  assert.equal(checks.length, before + 2);
});

test('a late control channel pauses only video while minimized, restores once and releases all tracks on close', async () => {
  const { context, model, element, timers } = session();
  const messages = [], stopped = [];
  context.window.__onMinimized(true);
  await context.connect();
  const pc = model.pc, ctrl = model.ctrlDC;
  const video = element('remoteVideo'), audio = element('remoteAudio');
  const videoStream = video.srcObject, audioStream = audio.srcObject;
  videoStream.getTracks = () => [{ stop: () => stopped.push('video') }];
  audioStream.getTracks = () => [{ stop: () => stopped.push('audio') }];
  ctrl.send = raw => messages.push(JSON.parse(raw));
  pc.connectionState = 'connected';
  pc.onconnectionstatechange();
  ctrl.readyState = 'open';
  ctrl.onopen();
  model.iceWatchdogTimer();
  assert.equal(model.phase, 'connecting');
  assert.equal(timers.get(model.pauseTimer), 1200);
  model.pauseTimer();
  assert.equal(video.srcObject, null);
  assert.equal(audio.srcObject, audioStream);
  assert.deepEqual(stopped, []);
  context.document.hidden = true;
  context.window.__onMinimized(false);
  assert.equal(video.srcObject, null);
  context.document.hidden = false;
  context.syncSessionVisibility();
  context.syncSessionVisibility();
  assert.equal(video.srcObject, videoStream);
  model.iceWatchdogTimer();
  assert.equal(model.phase, 'connecting');
  assert.ok(timers.get(model.iceWatchdogTimer) > 11000);
  assert.deepEqual(messages, [{ t: 'set_stream', pause: true }, { t: 'set_stream', pause: false }]);
  context.window.__onMinimized(true);
  model.pauseTimer();
  context.disconnect(false);
  assert.deepEqual(stopped, ['video', 'audio']);
  for (const obj of [pc.ontrack, pc.onconnectionstatechange, ctrl.onmessage, ctrl.onclose,
    model.pc, model.videoStream, model.audioReceiver, model.videoReceiver, video.srcObject, audio.srcObject]) {
    assert.equal(obj, null);
  }
});

test('brief minimization and stale timers never pause a new session', async () => {
  const { context, model, element, timers } = session();
  await context.connect();
  const sent = [];
  model.ctrlDC.readyState = 'open';
  model.ctrlDC.send = raw => sent.push(JSON.parse(raw));
  context.window.__onMinimized(true);
  const first = model.pauseTimer;
  context.window.__onMinimized(false);
  assert.equal(timers.has(first), false);
  context.window.__onMinimized(true);
  const second = model.pauseTimer;
  first();
  assert.equal(model.pauseTimer, second);
  assert.equal(sent.length, 0);
  context.disconnect(false);
  assert.equal(timers.has(second), false);
  await context.connect();
  model.ctrlDC.readyState = 'open';
  second();
  assert.equal(element('remoteVideo').srcObject, model.videoStream);
  assert.equal(model.videoPaused, false);
});

test('screenshot sends one native PNG blob, clears its canvas and discards results from closed sessions', async () => {
  const { context, model, element } = session();
  model.screenshotToken = 'window';
  const video = element('remoteVideo');
  Object.assign(video, { videoWidth: 3840, videoHeight: 2160 });
  let finish, draws = 0;
  const calls = [], notices = [];
  const canvas = {
    getContext() { return { drawImage(v, x, y, w, h) {
      assert.equal(v, video);
      assert.deepEqual([x, y, w, h], [0, 0, 3840, 2160]);
      draws++;
    } }; },
    toBlob(done, type) { assert.equal(type, 'image/png'); finish = done; },
  };
  context.document.createElement = () => canvas;
  context.showToast = msg => notices.push(msg);
  context.fetch = async (url, req) => { calls.push({url, req}); return { ok: true }; };
  const png = new Blob(['bytes'], { type: 'image/png' });
  const first = context.captureScreenshotToClipboard();
  await context.captureScreenshotToClipboard();
  assert.equal(draws, 1);
  assert.deepEqual([canvas.width, canvas.height], [0, 0]);
  finish(png);
  await first;
  assert.equal(calls[0].url, '/api/screenshot');
  assert.equal(calls[0].req.headers['X-AirPane-Screenshot'], 'window');
  assert.equal(calls[0].req.body, png);
  assert.match(notices.at(-1), /3840×2160/);
  const second = context.captureScreenshotToClipboard();
  model.connGen++;
  finish(png);
  await second;
  assert.equal(calls.length, 1);
  assert.equal(model.capturing, false);
});

test('LAN presets use both refresh rates, native resolution and hardware limits', () => {
  const { context } = session();
  const nv = { backend: 'nvenc', max_fps_cap: 144, max_bitrate_kbps: 100000 };
  const qsv = { backend: 'qsv', max_fps_cap: 120, max_bitrate_kbps: 50000 };
  const full = { width: 1920, height: 1080, refresh_rate: 100 };
  const ultra = { width: 3840, height: 2160, refresh_rate: 144 };
  const preset = (...args) => ({ ...context.streamPreset(...args) });
  assert.deepEqual(preset('game', full, qsv, 144), { profile: 'game', fps: 100, bitrateKbps: 50000, maxHeight: 0 });
  assert.equal(preset('game', full, nv, 75).fps, 75);
  assert.equal(preset('game', full, qsv, 60).fps, 60);
  assert.deepEqual(preset('game', ultra, nv), { profile: 'game', fps: 60, bitrateKbps: 80000, maxHeight: 0 });
  assert.equal(preset('office', ultra, qsv).bitrateKbps, 50000);
  assert.deepEqual(preset('game', ultra, null), { profile: 'game', fps: 30, bitrateKbps: 20000, maxHeight: 0 });
  assert.deepEqual(preset('remote', full, nv), { profile: 'remote', fps: 60, bitrateKbps: 8000, maxHeight: 1080 });
});

test('first offer uses pinned bridge metadata, reconnect keeps a manual target', async () => {
  const { context, model, requests } = session();
  const original = context.fetch;
  Object.assign(model, { bridge: 'http://127.0.0.1:4200/window', profile: 'game', autoPreset: true, viewerHz: 100 });
  let reads = 0;
  context.fetch = async (url, options) => {
    if (!url.endsWith('/api/info')) return original(url, options);
    assert.equal(url, model.bridge + '/api/info');
    reads++;
    return { ok: true, json: async () => ({
      displays: [{ id: 1, width: 1920, height: 1080, refresh_rate: 120 }],
      caps: { backend: 'qsv', max_fps_cap: 120, max_bitrate_kbps: 50000 },
    }) };
  };
  await context.connect();
  assert.equal(requests.at(-1).body.config.fps, 100);
  assert.equal(requests.at(-1).body.config.bitrate_kbps, 50000);
  Object.assign(model, { fps: 30, bitrateKbps: 16000, autoPreset: false });
  await context.connect(true);
  assert.equal(requests.at(-1).body.config.bitrate_kbps, 16000);
  assert.equal(reads, 1);
  context.fetch = async () => { throw new Error('old host'); };
  assert.equal(await context.readPresetInfo(model.bridge), null);
});

test('quick mode changes undo the Wi-Fi resolution cap in one stream patch', () => {
  const { context, model } = session();
  model.displays = [{ id: 1, width: 2560, height: 1440, refresh_rate: 100 }];
  model.hostCaps = { backend: 'qsv', max_fps_cap: 120, max_bitrate_kbps: 50000 };
  model.ctrlDC = { readyState: 'open' };
  context.updateProfileBtn = () => {};
  context.applyProfileQuick('remote');
  assert.equal(model.streamPatch.mh, 1080);
  context.applyProfileQuick('game');
  assert.deepEqual({ ...model.streamPatch }, { t: 'set_stream', pr: 'game', fps: 100, br: 50000, mh: 0 });
});

test('switching displays recalculates auto targets once and keeps manual or temporary limits', () => {
  const { context, model } = session();
  const sent = [];
  Object.assign(model, {
    profile: 'game', autoPreset: true, viewerHz: 100, displayId: 1,
    displays: [{ id: 1, width: 1920, height: 1080, refresh_rate: 120 },
      { id: 2, width: 3840, height: 2160, refresh_rate: 60 }],
    hostCaps: { backend: 'nvenc', max_fps_cap: 144, max_bitrate_kbps: 100000 },
    ctrlDC: { readyState: 'open', send: raw => sent.push(JSON.parse(raw)) },
  });
  context.renderMinimap = context.updateProfileBtn = context.updateWindowTitle = () => {};
  context.switchToDisplay(2);
  assert.deepEqual(sent, [{ t: 'release_all_keys' }, { t: 'switch_display', disp: 2, fps: 60, br: 80000 }]);
  assert.equal(model.fps, 60);
  context.switchToDisplay(1);
  assert.deepEqual(sent.at(-1), { t: 'switch_display', disp: 1, fps: 100, br: 60000 });
  model.autoPreset = false;
  context.switchToDisplay(2);
  assert.deepEqual(sent.at(-1), { t: 'switch_display', disp: 2 });
  Object.assign(model, { autoPreset: true, abrActive: true, bitrateKbps: 12000 });
  context.switchToDisplay(1);
  assert.deepEqual(sent.at(-1), { t: 'switch_display', disp: 1 });
  assert.equal(model.bitrateKbps, 12000);
});

test('temporary congestion limits only the current session when settings are saved', () => {
  const { context, model } = session();
  const saved = [];
  model.fromHub = false;
  context.window.clientSaveConfig = (...args) => saved.push(args);
  context.setUserStreamTarget('game', 50000);
  Object.assign(model, { profile: 'remote', bitrateKbps: 12000, autoPreset: true, abrActive: true });
  context.persistClientConfig();
  assert.equal(saved[0][4], 50000);
  assert.equal(saved[0][7], 'game');
  assert.equal(saved[0][11], true);
  assert.equal(model.bitrateKbps, 12000);
  assert.equal(model.profile, 'remote');
  context.disconnect(false);
  assert.equal(model.profile, 'game');
  assert.equal(model.bitrateKbps, 50000);
});

test('VBR recovery waits for active clean video, restores the requested profile, and expires a congestion ceiling', () => {
  const { context, model } = session();
  context.setUserStreamTarget('game', 50000);
  Object.assign(model, { profile: 'remote', bitrateKbps: 40000, abrActive: true, abrCeilingKbps: 40000, abrLastStepUpAt: 1000 });
  const tick = (ms, mbps = 5) => context.recoverStreamQuality(ms, mbps, 2, 0, 2);
  for (let i = 0; i < 20; i++) assert.equal(tick(30000 + i * 1000), null);
  for (let i = 0; i < 20; i++) assert.equal(tick(122000 + i * 1000, 0), null);
  for (let i = 0; i < 11; i++) assert.equal(tick(145000 + i * 1000), null);
  assert.deepEqual({ ...tick(156000) }, { t: 'set_stream', br: 50000, pr: 'game' });
  assert.equal(model.abrActive, false);
  assert.equal(context.computeAutoBitrateStep('game', 50000, 2, 3, 0, 2), null);
  assert.equal(context.computeAutoBitrateStep('game', 50000, 25, 6, 0.15, 2).severity, 'severe');
  assert.equal(context.computeDynamicJitterTargets('game', 2, 0, 4).videoMs, 0);
  assert.equal(context.computeDynamicJitterTargets('game', 20, 2, 4).videoMs, 12);
});

test('native pixel view accounts for Windows DPI and releases the override on fit', () => {
  const { context, model, element } = session();
  const video = element('remoteVideo');
  Object.assign(video, { videoWidth: 1920, videoHeight: 1080 });
  model.fitMode = 'none';
  for (const scale of [1, 1.25, 1.5, 2]) {
    context.window.devicePixelRatio = scale;
    context.syncNativeSize();
    assert.equal(video.style.width, (1920 / scale) + 'px');
    assert.equal(video.style.height, (1080 / scale) + 'px');
  }
  model.fitMode = 'contain';
  context.syncNativeSize();
  assert.equal(video.style.width, '');
  assert.equal(video.style.height, '');
});

test('standalone discovery keeps the selected identity and saves no PIN', async () => {
  const { context, model, element } = session();
  model.standalone = true;
  model.managed = model.fromHub = false;
  const peer = 'd'.repeat(64);
  const host = { ip: '192.168.1.10', port: 9477, peer_id: peer, hostname: 'Desktop' };
  element('inputHost').value = '';
  context.window.__onDiscoveredHosts([host]);
  assert.equal(element('inputHost').value, '192.168.1.10:9477');
  assert.doesNotMatch(element('discoveredList').innerHTML, /GPU|块屏幕/);
  element('inputPin').value = '213456';
  const saved = [];
  context.window.clientSaveConfig = (...args) => saved.push(args);
  const next = context.fetch;
  let submitted;
  context.fetch = async (url, options) => {
    if (url !== '/api/direct') return next(url, options);
    submitted = JSON.parse(options.body);
    return { ok: true, json: async () => ({ bridge: 'http://127.0.0.1:5178/local', peer_id: peer }) };
  };
  await context.connect();
  assert.deepEqual(submitted, { addr: '192.168.1.10:9477', pin: '213456', peer_id: peer });
  assert.equal(saved[0][2], peer);
  assert.equal(saved[0].includes('213456'), false);
  assert.equal(model.pin, 'cert:' + peer);
  assert.equal(element('inputPin').value, '');
  element('inputPin').value = '123456';
  context.selectDirectHost({ ...host, peer_id: 'e'.repeat(64) });
  assert.equal(element('inputPin').value, '');
});

test('standalone wrong PIN releases the connect button for a retry', async () => {
  const { context, model, element } = session();
  model.standalone = true;
  model.managed = model.fromHub = false;
  element('stageView').classList.add('hidden');
  element('inputPin').value = '000000';
  context.fetch = async () => ({ ok: false, text: async () => '请核对 PIN 或重新配对' });
  await context.connect();
  assert.match(element('connectError').textContent, /核对对方 PIN/);
  assert.equal(element('btnConnect').disabled, false);
  assert.equal(element('btnConnect').textContent, '连接桌面');
});

test('invitation-only revocation stops automatic session retries', async () => {
  const { context, model } = session();
  model.bridge = 'http://127.0.0.1:5178/session';
  context.fetch = async () => ({ ok: true, json: async () => ({ online: true, error_code: 'invite_required' }) });
  await assert.rejects(context.resolveReconnectRoute(), e => e.revoked && /一次性配对码/.test(e.message));
});

test('wait for picture and control, then re-resolve the device on reconnect', async () => {
  const { context, model, element, requests } = session();
  await context.connect();
  model.pc.connectionState = 'connected';
  model.pc.onconnectionstatechange();
  model.ctrlDC.readyState = 'open';
  model.ctrlDC.onopen();
  assert.equal(model.phase, 'connecting');
  assert.equal(element('connOverlay').classList.contains('hidden'), false);
  const video = element('remoteVideo');
  video.videoWidth = 1920;
  video.readyState = 2;
  video.onloadeddata();
  assert.equal(model.phase, 'connected');
  assert.equal(element('connOverlay').classList.contains('hidden'), true);
  model.pc.connectionState = 'disconnected';
  model.pc.onconnectionstatechange();
  assert.equal(model.phase, 'reconnecting');
  await context.connect(true);
  assert.equal(requests.find(r => r.url.endsWith('/resolve')).body.failed_addr, '192.168.1.8:9477');
  assert.equal(requests.at(-1).url, 'http://192.168.1.26:9477/api/signal/offer');
});

test('a successful handshake without a picture ends with a retry prompt', async () => {
  const { context, model, element, timers } = session();
  await context.connect();
  model.pc.connectionState = 'connected';
  model.pc.onconnectionstatechange();
  assert.equal(timers.get(model.iceWatchdogTimer), 12000);
  model.iceWatchdogTimer();
  assert.equal(model.phase, 'failed');
  assert.equal(element('connOverlayActions').classList.contains('hidden'), false);
});

test('picture changes coalesce without delaying key release or leaking into another session', () => {
  const { context, model, timers } = session();
  const sent = [];
  model.ctrlDC = { readyState: 'open', send: raw => sent.push(JSON.parse(raw)) };
  context.sendCtrl({ t: 'set_stream', fps: 60, br: 25000 });
  context.sendCtrl({ t: 'set_stream', br: 16000 });
  model.pendingRelDX = 44;
  context.sendCtrl({ t: 'release_all_keys' });
  assert.equal(model.pendingRelDX, 0);
  assert.equal(timers.size, 1);
  assert.deepEqual(sent, [{ t: 'release_all_keys' }]);
  context.flushStreamPatch();
  assert.deepEqual(sent.at(-1), { t: 'set_stream', fps: 60, br: 16000 });
  context.sendCtrl({ t: 'set_stream', fps: 90 });
  context.disconnect(false);
  assert.equal(model.streamPatch, null);
  assert.equal(timers.size, 0);
});

test('one-time invitation keeps a public identity reference and launches the chosen action', async () => {
  const { context, model, element, calls } = hub();
  model.cmOpen = true;
  const peerID = 'a'.repeat(64);
  const backend = context.apiPost;
  context.apiPost = async (route, req) => {
    if (route !== '/api/hub/pair') return backend(route, req);
    return { ok: true, probe: {
      active_addr: '192.168.1.8:9477', hostname: 'studio', online: true, auth_ok: true,
      info: { peer_id: peerID, hostname: 'studio', ffmpeg_found: true },
    } };
  };
  element('cmInput').value = 'AP1-' + 'b'.repeat(64);
  await context.handleConnectSubmit('files');
  assert.equal(calls[0].request.pin, 'cert:' + peerID);
  assert.equal(calls.at(-1).route, '/api/hub/launch-files');
  assert.equal(calls.at(-1).request.pin, 'cert:' + peerID);
});

test('a Windows lock defers the first-frame timeout until the host is unlocked', async () => {
  const { context, model, element, timers } = session();
  await context.connect();
  model.pc.connectionState = 'connected';
  model.pc.onconnectionstatechange();
  model.ctrlDC.readyState = 'open';
  model.ctrlDC.onopen();
  const status = locked => model.ctrlDC.onmessage({
    data: JSON.stringify({ t: 'status', status: { display_id: 1, locked } }),
  });
  status(true);
  assert.equal(model.phase, 'locked');
  model.iceWatchdogTimer();
  assert.equal(timers.get(model.iceWatchdogTimer), 12000);
  status(false);
  const video = element('remoteVideo');
  video.videoWidth = 1920;
  video.readyState = 2;
  video.onloadeddata();
  assert.equal(model.phase, 'connected');
});

function voiceSession() {
  const fixture = session();
  const { context, model, element } = fixture;
  const sent = [], local = [], notices = [], actions = [];
  Object.assign(model, {
    phase: 'connected', pc: {}, hostAlias: '工作电脑', clipboardAck: true,
    ctrlDC: { readyState: 'open', send: data => sent.push(JSON.parse(data)) },
  });
  const draft = element('voiceDraft');
  const modal = element('voiceDialog');
  modal.showModal = () => { modal.open = true; };
  modal.close = () => { modal.open = false; };
  draft.selectionStart = draft.selectionEnd = 0;
  draft.focus = () => { context.document.activeElement = draft; };
  context.TextEncoder = TextEncoder;
  context.showToast = s => notices.push(s);
  Object.assign(context.window, {
    clientSetLocalInput: async on => { actions.push(on ? 'local' : 'remote'); },
    clientCopySessionText: async txt => { local.push(txt); },
  });
  context.bindVoiceInput();
  const receive = msg => context.handleHostControl(JSON.stringify(msg));
  const ack = (ts, err) => receive({ t: 'clipboard_ack', ts, err });
  return { ...fixture, sent, local, notices, actions, draft, modal, receive, ack };
}

test('elevated foreground warns without closing video and offers a manual desktop action', () => {
  const { context, model, sent, receive, element, timers } = voiceSession();
  context.bindStageInput();
  const pc = model.pc;
  const notice = element('inputNotice');
  receive({ t: 'status', status: { warning: '视频提示' } });
  receive({ t: 'input_status', txt: 'higher' });
  assert.equal(notice.classList.contains('hidden'), false);
  assert.match(element('inputNoticeTitle').textContent, /权限高于/);
  assert.match(element('inputNoticeHelp').textContent, /被控电脑.*管理员/);
  assert.match(element('inputNoticeHelp').textContent, /首页.*允许完整控制/);
  assert.doesNotMatch(element('inputNoticeHelp').textContent, /设置 → 安全/);
  receive({ t: 'input_status', txt: 'higher' });
  assert.deepEqual(sent, [{ t: 'release_all_keys' }]);
  element('btnShowDesktop').click();
  assert.deepEqual(sent.at(-1), { t: 'show_desktop' });
  const hint = model.desktopHint;
  assert.equal(timers.get(hint), 2200);
  hint();
  assert.match(element('inputNoticeHelp').textContent, /Alt .* Tab/);
  receive({ t: 'input_status' });
  assert.equal(timers.has(hint), false);
  assert.ok(notice.classList.contains('hidden'));
  assert.equal(model.phase, 'connected');
  assert.equal(pc, model.pc);
  assert.equal(element('stageNotice').textContent, '视频提示');
  element('btnShowDesktop').click();
  assert.equal(sent.length, 2);
});

test('blocked input never triggers elevation or a desktop action on its own or in a restricted session', () => {
  for (const guard of [{viewOnly:true}, {hostLocked:true}, {controlDisabled:true}, {popout:true}, {phase:'reconnecting'}]) {
    const { context, model, element, sent, receive } = voiceSession();
    Object.assign(model, guard);
    receive({ t: 'input_status', txt: 'blocked' });
    assert.ok(element('inputNotice').classList.contains('hidden'));
    context.requestRemoteDesktop();
    assert.deepEqual(sent, []);
  }
  const { context, model, receive, element, sent, timers } = voiceSession();
  receive({ t: 'input_status', txt: 'blocked' });
  assert.match(element('inputNoticeTitle').textContent, /未接收/);
  assert.deepEqual(sent, [{ t: 'release_all_keys' }]);
  context.requestRemoteDesktop();
  const hint = model.desktopHint;
  context.releasePeer();
  assert.equal(timers.has(hint), false);
  assert.equal(model.inputIssue, '');
  assert.ok(element('inputNotice').classList.contains('hidden'));
  assert.equal(sent.length, 2);
});

test('dictation stays on the controller until copy, waits for the correct receipt and never pastes or presses Enter', async () => {
  const { context, modal, draft, element, actions, sent, local, notices, ack, timers, model } = voiceSession();
  await element('btnVoice').click();
  assert.deepEqual(actions, ['local']);
  assert.equal(context.document.activeElement, draft);
  assert.equal(element('voiceTarget').textContent, '工作电脑');
  assert.equal(element('btnVoiceCopy').disabled, true);
  draft.value = '请检查这个项目\n不要提交 🎙️';
  draft.input();
  assert.equal(element('btnVoiceCopy').disabled, false);
  assert.deepEqual(sent, [{ t: 'release_all_keys' }]);
  assert.deepEqual(local, []);
  let prevented = false;
  await draft.keydown({ ctrlKey: true, code: 'KeyC', target: draft, preventDefault() { prevented = true; } });
  assert.ok(prevented);
  await element('btnVoiceCopy').click();
  assert.deepEqual(local, ['请检查这个项目\r\n不要提交 🎙️']);
  assert.deepEqual(sent.slice(1), [{ t: 'clipboard', txt: local[0], ts: 1 }]);
  assert.equal(timers.get(model.voice.timer), 3500);
  ack(99);
  assert.ok(modal.open && draft.readOnly);
  ack(1);
  assert.equal(modal.open, false);
  assert.equal(draft.value, '');
  assert.deepEqual(actions, ['local', 'remote']);
  assert.match(notices.at(-1), /Ctrl \+ V/);
  assert.equal(sent.length, 2);
});

test('third-party IME composition, shortcut keys and paste stay in the draft until confirmation', async () => {
  const { context, draft, modal, element, sent, local, receive, actions } = voiceSession();
  const listeners = {};
  context.window.addEventListener = (type, handler) => { listeners[type] = handler; };
  context.bindStageInput();
  const applied = [];
  context.window.clientApplyClipboard = text => applied.push(text);
  context.window.clientPullClipboardImage = () => applied.push('image');
  await context.openVoice();
  const shortcut = code => ({ code, ctrlKey: true, preventDefault: () => assert.fail('captured local key') });
  for (const code of ['ControlLeft', 'MetaLeft', 'Space', 'KeyV', 'Enter']) {
    listeners.keydown(shortcut(code));
    listeners.keyup(shortcut(code));
  }
  context.window.__onNativeKey(0x5B, 0, true, true);
  context.window.__onLocalClipboard('input method paste');
  receive({ t: 'clipboard', txt: 'remote' });
  receive({ t: 'clipboard_img' });
  assert.deepEqual(applied, []);
  draft.compositionstart();
  draft.value = '请帮我jian cha';
  draft.input();
  assert.equal(element('btnVoiceCopy').disabled, true);
  await draft.keydown(shortcut('KeyC'));
  await draft.copy({ preventDefault() {} });
  await element('btnVoiceCopy').click();
  modal.cancel({ preventDefault() {} });
  assert.equal(modal.open, true);
  assert.deepEqual(local, []);
  assert.deepEqual(sent, [{ t: 'release_all_keys' }]);
  draft.value = '请帮我检查这个项目。';
  draft.compositionend();
  assert.equal(element('btnVoiceCopy').disabled, false);
  assert.deepEqual(actions, ['local']);
  assert.deepEqual(local, []);
  await element('btnVoiceCopy').click();
  assert.deepEqual(local, [draft.value]);
  assert.deepEqual(sent.slice(1), [{ t: 'clipboard', txt: draft.value, ts: 1 }]);
});

test('the IME is enabled before focus and a late native response cannot reopen a closed editor', async () => {
  const { context, modal, actions, sent, notices } = voiceSession();
  let resolve;
  context.window.clientSetLocalInput = async active => {
    if (active) await new Promise(done => { resolve = done; });
    else actions.push('remote');
  };
  const ready = context.openVoice();
  assert.ok(!modal.open);
  context.closeVoice();
  resolve();
  await ready;
  assert.equal(modal.open, false);
  assert.deepEqual(actions, ['remote']);
  context.window.clientSetLocalInput = async () => { throw Error('unavailable'); };
  await context.openVoice();
  assert.equal(modal.open, false);
  assert.match(notices.at(-1), /本机输入/);
  assert.deepEqual(sent.map(m => m.t), ['release_all_keys', 'release_all_keys']);
});

test('holding Ctrl from the local copy pastes exactly once on V, normal Ctrl presses keep their side', async () => {
  const { context, sent, draft, ack, element } = voiceSession();
  const listeners = {};
  context.window.addEventListener = (type, handler) => { listeners[type] = handler; };
  context.bindStageInput();
  const key = (code, down, ctrlKey = true, repeat = false) => listeners[down ? 'keydown' : 'keyup']({
    code, ctrlKey, repeat, preventDefault() {},
  });
  await context.openVoice();
  key('ControlLeft', true);
  draft.value = '待粘贴';
  await context.copyVoiceText();
  ack(1);
  context.document.activeElement = element('viewport');
  assert.deepEqual(sent.map(m => m.t), ['release_all_keys', 'clipboard']);
  key('KeyV', true);
  key('KeyV', true, true, true);
  key('KeyV', false);
  assert.deepEqual(sent.slice(2).map(m => [m.vk, m.dn]), [[162,true],[86,true],[86,false],[162,false]]);
  sent.length = 0;
  key('ControlRight', true);
  key('KeyV', true);
  key('KeyV', false);
  key('ControlRight', false, false);
  assert.deepEqual(sent.map(m => [m.vk, m.dn]), [[163,true],[86,true],[86,false],[163,false]]);
});

test('dictation handles permission changes, locked screen and disconnection without sending a pending draft', async () => {
  for (const block of [{ viewOnly: true }, { controlDisabled: true }, { hostLocked: true }, { phase: 'reconnecting' }]) {
    const f = voiceSession();
    Object.assign(f.model, block);
    await f.context.openVoice();
    assert.equal(f.actions.length + f.sent.length + f.local.length, 0);
  }
  for (const status of [{ locked: true }, { control_disabled: true }, null]) {
    const { context, receive, sent, draft, modal, actions } = voiceSession();
    await context.openVoice();
    draft.value = '待复制';
    let finish;
    context.window.clientCopySessionText = () => new Promise(resolve => { finish = resolve; });
    const copy = context.copyVoiceText();
    if (status) receive({ t: 'status', status });
    else context.reportSession('reconnecting');
    finish();
    await copy;
    assert.equal(modal.open, false);
    assert.equal(draft.value, '');
    assert.equal(actions.at(-1), 'remote');
    assert.equal(sent.length, 1);
  }
});

test('clipboard errors and delayed receipts retain an editable draft, legacy hosts never claim an ack', async () => {
  const { context, model, draft, element, sent, modal, ack, notices } = voiceSession();
  await context.openVoice();
  assert.equal(element('voiceStatus').textContent, '');
  draft.value = '测'.repeat(4097);
  await context.copyVoiceText();
  assert.match(element('voiceStatus').textContent, /12 KB/);
  draft.value = '保留';
  context.window.clientCopySessionText = async () => { throw Error('busy'); };
  await context.copyVoiceText();
  assert.equal(sent.length, 1);
  assert.match(element('voiceStatus').textContent, /本机剪贴板正忙/);
  context.window.clientCopySessionText = async () => {};
  await context.copyVoiceText();
  ack(sent.at(-1).ts, '对方剪贴板正忙');
  assert.ok(modal.open && !draft.readOnly);
  assert.match(element('voiceStatus').textContent, /对方剪贴板正忙/);
  await context.copyVoiceText();
  const expired = sent.at(-1).ts;
  model.voice.timer();
  assert.equal(draft.value, '保留');
  assert.match(element('voiceStatus').textContent, /未收到/);
  await context.copyVoiceText();
  ack(expired);
  assert.ok(modal.open);
  ack(sent.at(-1).ts);
  assert.equal(modal.open, false);
  model.clipboardAck = false;
  await context.openVoice();
  draft.value = '兼容旧版';
  await context.copyVoiceText();
  assert.equal(sent.at(-1).txt, '兼容旧版');
  assert.match(notices.at(-1), /不支持确认/);
});

test('partial copies and cuts stay local, cancelling or switching sessions cannot leak a voice draft', async () => {
  const { context, model, modal, draft, local, sent } = voiceSession();
  await context.openVoice();
  draft.value = '检查一下';
  draft.selectionEnd = 2;
  await draft.copy({ preventDefault() {} });
  draft.setRangeText = (value, a, b) => { draft.value = draft.value.slice(0, a) + value + draft.value.slice(b); };
  await draft.cut({ preventDefault() {} });
  assert.equal(draft.value, '一下');
  assert.deepEqual(local, ['检查', '检查']);
  context.window.clientCopySessionText = async () => { model.ctrlDC = { readyState: 'open', send: () => assert.fail() }; };
  await context.copyVoiceText();
  assert.ok(modal.open);
  modal.cancel({ preventDefault() {} });
  assert.equal(draft.value, '');
  assert.equal(sent.length, 1);
});
