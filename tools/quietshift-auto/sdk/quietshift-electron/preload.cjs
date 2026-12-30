'use strict';

// Sandbox preload. No generic send, invoke, filesystem, command or eval bridge.
const { contextBridge, ipcRenderer } = require('electron');
if (!process.contextIsolated || !process.sandboxed || !process.isMainFrame) {
  throw Error('A sandboxed, isolated main frame is required');
}
const send = frame => ipcRenderer.send('quietshift:response', frame);
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
let hooks, enabled = false, composing = false, dragging = false, last = 0;
let loaded = false, registered = false, focusTarget;
const pointers = new Set();

function connect() {
  if (loaded && hooks && !registered) {
    registered = true;
    ipcRenderer.send('quietshift:ready');
  }
}

function capture() {
  const state = hooks.capture();
  if (state === undefined || typeof state?.then === 'function') throw Error('capture() must be synchronous');
  const json = JSON.stringify(state, (_, v) => {
    if (typeof v === 'number' && !Number.isFinite(v) ||
        ['undefined','symbol','function','bigint'].includes(typeof v)) {
      throw Error('Use JSON data only');
    }
    return v;
  });
  if (new TextEncoder().encode(json).length > 900000) throw Error('Snapshot exceeds 900000 bytes');
  return JSON.parse(json);
}

let flushPending = false;
function changed() {
  if (!enabled || !hooks) return;
  last = performance.now();
  if (flushPending) return;
  flushPending = true;
  queueMicrotask(() => {
    flushPending = false;
    if (enabled && !composing) {
      try { send({ event: 'state', data: capture() }); }
      catch (error) { console.error(error); }
    }
  });
}
function registerState(value) {
  if (hooks || !value || typeof value.capture !== 'function' || typeof value.restore !== 'function' ||
      ['isBusy', 'healthCheck', 'onJob', 'onActive'].some(k => value[k] !== undefined && typeof value[k] !== 'function')) {
    throw Error('Register one state adapter with capture and restore');
  }
  hooks = value;
  connect();
}
function task(data) {
  if (!enabled) return Promise.reject(Error('Task view inactive'));
  try {
    const json = JSON.stringify(data, (_, v) => {
      if (typeof v === 'number' && !Number.isFinite(v) ||
          ['function', 'undefined', 'symbol'].includes(typeof v)) throw Error('Use task JSON');
      return v;
    });
    if (new TextEncoder().encode(json).length > 40000) throw Error('Task request too large');
    return ipcRenderer.invoke('quietshift:task', JSON.parse(json));
  } catch (error) { return Promise.reject(error); }
}
const tasks = {
  list: (limit = 50) => task({ op: 'list', limit }),
  get: key => task({ op: 'get', key }),
  submit: request => task({ op: 'submit', request }),
  read: (key, after = 0, limit = 32) => task({ op: 'read', key, after, limit }),
  cancel: key => task({ op: 'cancel', key }),
};
const stateBridge = { registerState, changed };
if (ipcRenderer.sendSync('quietshift:capabilities')) stateBridge.tasks = tasks;
contextBridge.exposeInMainWorld('quietshift', stateBridge);
function setActive(value) {
  if (enabled === value) return;
  enabled = value;
  try { Promise.resolve(hooks?.onActive?.(value)).catch(console.error); }
  catch (error) { console.error(error); }
}
window.addEventListener('DOMContentLoaded', () => { loaded = true; connect(); }, { once: true });

for (const name of ['pointerdown','pointerup','pointercancel','mousedown','mouseup','click','dblclick',
  'keydown','keyup','beforeinput','cut','paste','wheel','dragstart','dragend','drop',
  'compositionstart','compositionend','input','scroll','selectionchange']) {
  window.addEventListener(name, e => {
    if (!enabled) {
      if (e.isTrusted && e.cancelable) { e.preventDefault(); e.stopImmediatePropagation(); }
      return;
    }
    if (name === 'compositionstart') composing = true;
    if (name === 'compositionend') composing = false;
    if (name === 'dragstart') dragging = true;
    if (name === 'drop' || name === 'dragend') dragging = false;
    if (name === 'pointerdown') pointers.add(e.pointerId);
    if (name === 'pointerup' || name === 'pointercancel') pointers.delete(e.pointerId);
    if (name === 'keydown' || name === 'keyup' || name === 'wheel') last = performance.now();
    else changed();
  }, { capture: true, passive: false });
}
window.addEventListener('blur', () => { pointers.clear(); dragging = false; });
function busy(native, final) {
  if (composing || dragging || pointers.size || document.querySelector('dialog[open]') ||
      native.minimized || native.fullScreen || native.modal) return true;
  if (!final && (!native.focused || !document.hasFocus() || performance.now() - last < native.idleTime)) return true;
  const value = hooks.isBusy?.() ?? false;
  if (typeof value !== 'boolean') throw Error('isBusy() must return a boolean synchronously');
  return value;
}
function seal() {
  setActive(false);
  pointers.clear();
  composing = dragging = false;
  focusTarget = document.activeElement;
  document.body.inert = true;
}
function snapshot(native) {
  return { state: capture(), bounds: native.bounds };
}
async function handle({ method, params, native }) {
  switch (method) {
    case 'restore':
      setActive(false);
      document.body.inert = false;
      try {
        if (params && await hooks.restore(params.state) === false) throw Error('State rejected');
      } finally { seal(); }
      return true;
    case 'snapshot': {
      const final = Boolean(params?.afterFocus);
      if (busy(native, final)) return { busy: true };
      const saved = snapshot(native);
      if (final) seal();
      return saved;
    }
    case 'show':
      if (params?.verifyFocus) {
        for (let n = 0; n < 24 && !document.hasFocus(); n++) await pause(16);
        return document.hasFocus();
      }
      return true;
    case 'hide':
      if (enabled) seal();
      return true;
    case 'engage':
      document.body.inert = false;
      setActive(true);
      if (!focusTarget || focusTarget === document.body || !focusTarget.isConnected) {
        focusTarget = document.querySelector('[autofocus]');
      }
      focusTarget?.focus({ preventScroll: true });
      changed();
      return true;
    case 'health':
      return enabled && !document.body.inert && (native.visible || native.minimized) &&
        (!hooks.healthCheck || await hooks.healthCheck() === true);
    case 'freeze': {
      const latest = snapshot(native);
      seal();
      return latest;
    }
    case 'job':
      if (!hooks.onJob) throw Error('No onJob handler registered');
      return hooks.onJob(params);
    default: throw Error('Unknown host command');
  }
}
ipcRenderer.on('quietshift:request', async (_, message) => {
  const { id } = message;
  try {
    const result = await handle(message);
    if (result === undefined) throw Error('Expected a JSON result');
    send({ id, result });
  } catch (error) { send({ id, error: String(error?.message ?? error).slice(0, 300) }); }
});
