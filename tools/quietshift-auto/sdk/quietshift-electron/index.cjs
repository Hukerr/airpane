'use strict';

const { spawn } = require('node:child_process');
const path = require('node:path');
const fs = require('node:fs');
const { openReleaseChannel } = require('../quietshift');
const { openDesktop } = require('./desktop/index.cjs');
const { taskBridge } = require('./task-bridge.cjs');
const { packApp } = require('./image.cjs');
const { createTransfer, cachePath } = require('./transfer.cjs');

function key(pem) {
  if (Array.isArray(pem)) return pem.map(key);
  if (typeof pem !== 'string' || !pem.trim()) throw Error('Missing public key');
  return pem.includes('-----BEGIN') ? pem : fs.readFileSync(pem, 'utf8');
}

class QuietShift {
  #options;
  #opening;
  #channel;
  #transfer = null;
  #closed = false;
  #closing;
  constructor(options) { this.#options = { ...options }; }

  async #open() {
    const {
      appId: id, version = 1, baseFile, updateUrl: source, publicKey, cacheDir,
      electron, autoCheck = true, checkInterval = 1800000, autoRollback = true,
      idleTime = 2000, quietMs = 750, observeMs = 3000, timeoutMs = 15000,
      jobTimeoutMs = 120000, initial = null, onError = console.error, onPhase, onRelease, onProgress,
    } = this.#options;
    if ((onProgress !== undefined && typeof onProgress !== 'function') ||
        typeof autoCheck !== 'boolean' || autoRollback !== true ||
        !Number.isInteger(idleTime) || idleTime < 0 || idleTime > 2147483647 ||
        typeof electron !== 'string' || !path.isAbsolute(electron) ||
        typeof onError !== 'function' || !Number.isInteger(checkInterval) ||
        checkInterval < 1 || checkInterval > 2147483647) throw Error('Invalid Electron options');
    const bridge = taskBridge(this.#options.tasks);
    const stop = () => { setImmediate(() => this.close().catch(report)); };
    const report = error => {
      try { Promise.resolve(onError(error)).catch(() => {}); } catch { /* observer */ }
    };
    this.#channel = await (this.#options.openAppChannel ?? openReleaseChannel)({
      id, source, publicKey: key(publicKey), cacheDir,
      stageRelease: createTransfer({ baseFile, report, onProgress: progress => {
        this.#transfer = progress;
        return onProgress?.(progress);
      } }),
      intervalMs: autoCheck ? checkInterval : 0, quietMs, timeoutMs, onError: report, onRelease,
    }, options => openDesktop({
      ...options, baseFile, baseVersion: version, initial, extension: '.qsapp',
      idlePollMs: 100, observeMs, timeoutMs, jobTimeoutMs, onError: report,
      onPhase: status => {
        if (status.failed) stop();
        return onPhase?.(status);
      },
      onEvent(name, data, version) {
        if (name === 'quit') stop();
        if (name === 'task') bridge?.receive(data, version);
      },
      launch({ file, folder, version }) {
        const env = { ...process.env };
        for (const k of ['ELECTRON_RUN_AS_NODE', 'NODE_OPTIONS', 'NODE_PATH', 'ELECTRON_ENABLE_LOGGING']) {
          delete env[k];
        }
        const seed = path.resolve(baseFile) + '.blocks';
        // The original startup path is completely independent of update storage.
        const roots = file === path.resolve(baseFile) ? [seed] : [cachePath(cacheDir), seed];
        env.QS_HOST_IMAGE = JSON.stringify({ file, folder, version, idleTime, roots, tasks: Boolean(bridge) });
        const child = spawn(electron, [path.join(__dirname, 'host.cjs')], {
          cwd: folder, env, stdio: ['pipe', 'pipe', 'inherit'], windowsHide: false,
        });
        bridge?.attach(child, version);
        return child;
      },
    }));
    return this;
  }
  start() {
    if (this.#closed) return Promise.reject(Error('QuietShift closed'));
    return this.#opening ??= this.#open();
  }
  #active() {
    if (!this.#channel || this.#closed) throw Error('QuietShift is not running');
    return this.#channel;
  }
  async check() { return this.#active().check(); }
  async job(data) { return this.#active().target.job(data); }
  checkpoint() { return this.#channel?.target.checkpoint() ?? null; }
  status() {
    if (!this.#channel) return null;
    return Object.freeze({ ...this.#channel.target.status(), channel: this.#channel.status(), transfer: this.#transfer });
  }
  close() {
    this.#closed = true;
    return this.#closing ??= (async () => {
      await this.#opening?.catch(() => {});
      await this.#channel?.close();
    })();
  }
}

exports.QuietShift = QuietShift;
exports.packApp = packApp;
exports.openDesktop = openDesktop;
