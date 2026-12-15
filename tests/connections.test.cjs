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
        hostname: 'studio', endpoints: [{ addr }, { addr: '10.126.126.2:9477' }], ffmpeg_found: true,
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

test('same-LAN invitation connects without changing the active network', async () => {
  const { context, element, model, calls } = hub();
  model.cmOpen = true;
  element('cmInput').value = 'airpane-mesh://v1?n=studio&s=demo&h=studio&l=192.168.1.8%3A9477&pin=123456';
  await context.handleConnectSubmit();
  assert.deepEqual(calls.map(c => c.route), ['/api/hub/probe', '/api/hub/devices/save', '/api/hub/launch-session']);
  assert.equal(calls[0].request.expected_host, 'studio');
});

test('LAN PIN pairing learns the authenticated relay without retaining the PIN', async () => {
  const { context, model, element, calls } = hub();
  const id = 'c'.repeat(64);
  const relayID = 'd'.repeat(64);
  const api = context.apiPost;
  context.apiPost = async (path, req) => {
    const res = await api(path, req);
    if (path.endsWith('/probe')) {
      Object.assign(res.info, { peer_id: id, relay_address: 'relay.example:9480', relay_id: relayID });
    }
    return res;
  };
  model.cmOpen = true;
  element('cmInput').value = '192.168.1.8 PIN:123456';
  await context.handleConnectSubmit();
  const saved = calls.find(c => c.route.endsWith('/save')).request;
  assert.equal(saved.pin, 'cert:' + id);
  assert.equal(saved.relay.address, 'relay.example:9480');
  assert.equal(saved.relay.id, relayID);
});

test('mesh invite uses the one-time grant on the pinned LAN computer first', async () => {
  const { context, model, element, calls } = hub();
  const id = 'f'.repeat(64);
  model.cmOpen = true;
  element('cmInput').value = `airpane-mesh://v1?n=studio&s=demo&h=studio&l=192.168.1.8%3A9477&id=${id}&once=grant`;
  await context.handleConnectSubmit();
  assert.equal(calls[0].route, '/api/hub/probe');
  assert.equal(calls[0].request.token, 'grant');
  assert.equal(calls[0].request.peer_id, id);
  assert.equal(calls[0].request.pin, '');
});

test('remote pairing is still selectable on LAN, and a different network requires an explicit switch', async () => {
  const { context, element, model } = hub();
  model.cmOpen = true;
  model.meshState = { config: { enabled: true, network_name: 'home', network_secret: 'local' } };
  element('cmInput').value = 'airpane-mesh://v1?n=studio&s=demo&h=studio&l=192.168.1.8%3A9477&pin=123456';
  const calls = [];
  context.apiPost = async route => {
    calls.push(route);
    return { online: false, ok: false };
  };
  await element('btnCmConnect').click();
  assert.deepEqual(calls, ['/api/hub/probe']);
  await element('btnCmBind').click();
  assert.deepEqual(calls, ['/api/hub/probe', '/api/hub/mesh/join']);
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
      ? { online: true, auth_ok: true, active_addr: '10.126.126.2:9477', network_kind: 'vpn' }
      : { type: 'answer', sdp: '' };
    return { ok: true, json: async () => answer };
  };
  for (const fn of ['renderMonitorBar', 'configureVideoCodecPreference', 'syncStreamSelects',
    'applyUIPrefs', 'applyViewportStyle', 'updateStatsHUD', 'setGameMode', 'closePopovers']) {
    context[fn] = () => {};
  }
  return { ...fixture, requests };
}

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
  assert.equal(requests.at(-1).url, 'http://10.126.126.2:9477/api/signal/offer');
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
