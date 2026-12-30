'use strict';

const { spawn } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { openReleaseChannel } = require('../quietshift');
const { sourceKind, validateId } = require('../quietshift/engine/wire.cjs');
const { openDesktop } = require('./desktop/index.cjs');
const { taskBridge } = require('./task-bridge.cjs');
const { createTransfer, cachePath } = require('./transfer.cjs');
const { parseImage, unpack, packApp, LIMIT } = require('./image.cjs');

function local(file, max) {
  const stat = fs.lstatSync(file);
  if (!stat.isFile() || stat.nlink !== 1 || stat.size > max) throw Error('Invalid local resource');
  return fs.readFileSync(file);
}

// Trusted launch policy belongs to the installation, never the feed. Paths,
// interpreter, worker, environment and arguments cannot be supplied by a release.
function environment(meta) {
  const env = {};
  const allow = /^(?:path|pathext|windir|systemroot|programfiles(?:\(x86\))?|programdata|home|homedrive|homepath|username|userprofile|localappdata|appdata|temp|tmp|tmpdir|systemdrive|lang|lc_[a-z_]+|display|wayland_display|xdg_runtime_dir|dbus_session_bus_address)$/i;
  for (const [name, value] of Object.entries(process.env)) if (allow.test(name)) env[name] = value;
  env.QS_NATIVE_BOOT = JSON.stringify(meta);
  return env;
}

async function openNative(options) {
  const {
    appId: id, frameworks, python, baseFile: base, version = 1, publicKey, updateUrl: source, cacheDir,
    checkInterval = 1800000, idleTime = 700, quietMs = 750, observeMs = 3000, timeoutMs = 15000,
    jobTimeoutMs = 120000, initial = null, onError = console.error, onPhase, onRelease, onProgress, onHost,
  } = options;
  validateId(id);
  if (!Array.isArray(frameworks) || frameworks.length < 1 || frameworks.length > 2 ||
      !Array.from(frameworks).every(k => ['python', 'tauri'].includes(k)) ||
      new Set(frameworks).size !== frameworks.length ||
      !Number.isInteger(idleTime) || idleTime < 0 || idleTime > 2147483647 ||
      typeof onError !== 'function' ||
      [onPhase, onHost, onProgress].some(f => f !== undefined && typeof f !== 'function')) {
    throw Error('Invalid native options');
  }
  const enabled = new Set(frameworks);
  if (enabled.has('python') && !(typeof python === 'string' && path.isAbsolute(python) &&
      fs.statSync(python).isFile())) throw Error('Provide the absolute path to a trusted Python interpreter');
  const baseFile = path.resolve(base);
  const seed = baseFile + '.blocks';
  const bridge = taskBridge(options.tasks);
  let channel, transfer = null, stopping = false;
  function report(error) {
    try { Promise.resolve(onError(error)).catch(() => {}); } catch { /* observer */ }
  }
  function stop() {
    stopping = true;
    if (channel) setImmediate(() => channel.close().catch(report));
  }
  function permitted(bytes, serial) {
    const doc = parseImage(bytes, serial);
    if (!enabled.has(doc.framework)) throw Error('Framework not enabled at installation');
    return doc;
  }
  permitted(local(baseFile, LIMIT), version);
  const stage = createTransfer({ baseFile, report, onProgress: event => {
    transfer = event;
    return onProgress?.(event);
  } });
  channel = await (options.openAppChannel ?? openReleaseChannel)({
    id, source, publicKey, cacheDir, intervalMs: checkInterval, quietMs, timeoutMs, onError: report, onRelease,
    stageRelease(bytes, ctx) {
      permitted(bytes, ctx.version);
      return stage(bytes, ctx);
    },
  }, controlled => openDesktop({
    ...controlled, baseFile, baseVersion: version, initial, extension: '.qsapp',
    idlePollMs: 90, observeMs, timeoutMs, jobTimeoutMs, onError: report,
    onPhase(status) {
      if (status.failed) stop();
      return onPhase?.(status);
    },
    onEvent(name, data, serial) {
      if (name === 'quit') stop();
      if (name === 'task') bridge?.receive(data, serial);
    },
    launch({ file, folder, version }) {
      const doc = permitted(local(file, LIMIT), version);
      const entry = unpack(doc, folder, file === baseFile ? [seed] : [cachePath(cacheDir), seed]);
      const usePython = doc.framework === 'python';
      const env = environment({ version, origin: doc.origin, idleTime, tasks: Boolean(bridge) });
      const args = usePython ? ['-I', '-B', '-u', path.join(__dirname, 'python/driver.py'), entry] : [];
      const child = spawn(usePython ? python : entry, args, {
        cwd: folder, env, stdio: ['pipe', 'pipe', 'inherit'], windowsHide: usePython,
      });
      bridge?.attach(child, version);
      try {
        Promise.resolve(onHost?.(Object.freeze({ pid: child.pid, version, framework: doc.framework,
          origin: doc.origin }))).catch(report);
      } catch (error) { report(error); }
      return child;
    },
  }));
  if (stopping) stop();
  return Object.freeze({
    check: channel.check, close: channel.close, job: channel.target.job, checkpoint: channel.target.checkpoint,
    status: () => Object.freeze({ ...channel.target.status(), channel: channel.status(), transfer }),
  });
}

async function openProject({ root = '.', cacheDir, ...overrides } = {}) {
  root = fs.realpathSync.native(root);
  const dir = path.resolve(root, 'quietshift');
  if (path.relative(dir, fs.realpathSync.native(dir))) throw Error('Linked project directory');
  const { runtime } = JSON.parse(local(path.join(dir, 'config.json'), 262144));
  const { appId, version, frameworks, updateUrl } = runtime;
  validateId(appId);
  const source = sourceKind(updateUrl) === 'file' ? path.resolve(root, updateUrl) : updateUrl;
  const home = process.env.LOCALAPPDATA || path.join(os.homedir(), '.local/share');
  return openNative({ ...overrides, appId, version, frameworks, updateUrl: source,
    cacheDir: cacheDir ?? path.join(home, 'QuietShift', 'Native', 'app-' + appId),
    baseFile: path.join(dir, 'base.qsapp'), publicKey: local(path.join(dir, 'release.pem'), 8192).toString() });
}

module.exports = { openNative, openProject, packApp };
