'use strict';

// Started by a Node supervisor. Only the fixed, sandboxed preload speaks IPC.
const { app, BrowserWindow, ipcMain, session } = require('electron');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { createInterface } = require('node:readline');
const { unpack } = require('./image.cjs');

const { file, folder, version, idleTime, roots, tasks } = JSON.parse(process.env.QS_HOST_IMAGE);
delete process.env.QS_HOST_IMAGE;
const profile = path.join(folder, 'profile');
fs.mkdirSync(profile, { mode: 0o700 });
app.setPath('userData', profile);
app.setPath('sessionData', profile);
app.commandLine.appendSwitch('disable-background-networking');

// Leave stdout exclusively for protocol messages, including for apps that log.
const write = process.stdout.write.bind(process.stdout);
for (const method of ['log', 'info', 'debug', 'dir']) console[method] = console.error;
function send(data) {
  const line = JSON.stringify(data);
  if (Buffer.byteLength(line) > 1048576) throw Error('Host message too large');
  write(line + '\n');
}
function fatal(error) {
  console.error(error);
  app.exit(1);
}
process.stdout.on('error', fatal);
// On Windows, Electron may replace stdin with an empty stream while fd 0 works.
const input = process.platform === 'win32' ? fs.createReadStream('', { fd: 0, autoClose: false }) : process.stdin;
input.on('error', fatal);
const commands = createInterface({ input, crlfDelay: Infinity });
commands.on('close', () => app.exit(0));
let receive, greeted = false, waiting;
commands.on('line', line => {
  try {
    if (Buffer.byteLength(line) > 1048576) throw Error('Invalid request size');
    const msg = JSON.parse(line);
    if (receive) receive(msg);
    else if (!waiting && msg.method === 'hello') waiting = msg;
    else throw Error('Expected hello');
  } catch (error) { fatal(error); }
});

function geometry(win) {
  const { x, y, width, height } = win.getNormalBounds();
  return { x, y, width, height, maximized: win.isMaximized() };
}
function resize(win, b) {
  const { x, y, width, height } = b;
  if (![x, y, width, height].every(v => Number.isInteger(v) && Math.abs(v) < 1000000) ||
      width <= 0 || height <= 0) throw Error('Invalid window bounds');
  if (win.isMaximized() && !b.maximized) win.unmaximize();
  if (win.isMaximized()) return;
  win.setBounds({ x, y, width, height });
  const actual = win.getBounds();
  if (actual.width !== width || actual.height !== height) {
    win.setBounds({ x, y, width: width * 2 - actual.width, height: height * 2 - actual.height });
  }
}

async function start() {
  const { main, page } = unpack(file, folder, version, roots);
  const url = pathToFileURL(page).href;
  const preload = path.join(__dirname, 'preload.cjs');
  session.defaultSession.setPermissionRequestHandler((_, permission, done) => done(permission === 'clipboard-sanitized-write'));
  session.defaultSession.setPermissionCheckHandler((_, permission) => permission === 'clipboard-sanitized-write');
  const { createWindow } = require(main);
  if (typeof createWindow !== 'function') throw Error('Export createWindow({show, preload})');
  const win = createWindow({ show: false, preload });
  if (!(win instanceof BrowserWindow) || win.isVisible() || BrowserWindow.getAllWindows().length !== 1) {
    throw Error('Expected one hidden BrowserWindow');
  }
  const web = win.webContents;
  win.setBounds(win.getBounds());
  web.setBackgroundThrottling(false);
  web.setWindowOpenHandler(() => ({ action: 'deny' }));
  for (const name of ['will-navigate', 'will-attach-webview', 'will-frame-navigate']) {
    web.on(name, e => e.preventDefault());
  }
  web.on('render-process-gone', () => app.exit(2));
  web.on('did-fail-load', (_, code, reason) => fatal(Error('Renderer load ' + code + ' ' + reason)));
  win.on('close', e => {
    e.preventDefault();
    if (greeted) send({ event: 'quit' });
  });
  let maximize = false;
  function valid(e) {
    return e.sender === web && e.senderFrame && e.senderFrame === web.mainFrame && e.senderFrame.url === url;
  }
  ipcMain.on('quietshift:capabilities', e => { e.returnValue = Boolean(tasks && valid(e)); });
  let engaged = false, ticket = 0;
  const calls = new Map();
  ipcMain.handle('quietshift:task', (e, data) => {
    if (!tasks || !engaged || !valid(e)) throw Error('Task bridge is inactive');
    if (calls.size >= 12 || !data || typeof data !== 'object' || Buffer.byteLength(JSON.stringify(data)) > 40000) {
      throw Error('Invalid or excessive task requests');
    }
    const n = ++ticket;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => settle({ error: 'Task reply timeout' }), 8000);
      function settle(reply) {
        calls.delete(n);
        clearTimeout(timer);
        if (reply.error) reject(Error(reply.error));
        else resolve(reply.value);
      }
      calls.set(n, settle);
      try { send({ event: 'task', data: { ...data, ticket: n } }); }
      catch (error) { settle({ error: error.message }); }
    });
  });
  function command(message) {
    const { id, method, params } = message;
    try {
      if (method === 'task.reply') {
        calls.get(message.ticket)?.(message);
        return;
      }
      if (method === 'engage') engaged = true;
      if (['hide', 'freeze', 'restore'].includes(method)) {
        engaged = false;
        for (const settle of calls.values()) settle({ error: 'Task view detached' });
      }
      if (!greeted) {
        if (method !== 'hello' || params.protocol !== 'quietshift/desktop/1') throw Error('Invalid greeting');
        greeted = true;
        send({ id, result: { protocol: params.protocol, version, pid: process.pid } });
        return;
      }
      if (method === 'restore' && params?.bounds) {
        resize(win, params.bounds);
        maximize = params.bounds.maximized === true;
      }
      if (method === 'show') {
        if (win.isMinimized()) win.restore();
        if (maximize) win.maximize();
        win.show();
        if (params.takeFocus) { win.focus(); web.focus(); }
      }
      if (method === 'hide') {
        // Restoring a minimized Chromium window refreshes native foreground
        // ownership after rollback on Windows.
        if (process.platform === 'win32') win.minimize();
        win.hide();
      }
      const native = {
        version, idleTime, bounds: geometry(win), visible: win.isVisible(), focused: win.isFocused(),
        minimized: win.isMinimized(), fullScreen: win.isFullScreen(), modal: win.getChildWindows().length > 0,
      };
      web.send('quietshift:request', { id, method, params, native });
    } catch (error) { send({ id, error: error.message }); }
  }
  ipcMain.on('quietshift:ready', e => {
    if (!valid(e) || receive) return fatal(Error('Expected the packaged main page exactly once'));
    receive = command;
    if (waiting) { command(waiting); waiting = null; }
  });
  ipcMain.on('quietshift:response', (e, frame) => {
    if (!valid(e) || !greeted) return;
    try { send(frame); } catch (error) { fatal(error); }
  });
}
app.whenReady().then(start).catch(fatal);
