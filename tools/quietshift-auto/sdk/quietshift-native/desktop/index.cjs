'use strict';

const fs = require('node:fs/promises');
const path = require('node:path');
const { isDeepStrictEqual } = require('node:util');
const { setTimeout: delay } = require('node:timers/promises');
const { connect, protocol } = require('./peer.cjs');
const { inspect, materialize } = require('./image.cjs');

function integer(value, min = 1, max = 2147483647) {
  if (!Number.isSafeInteger(value) || value < min || value > max) throw Error('Invalid desktop option');
  return value;
}

// Only reclaim sessions we created, while holding the core cache claim.
// A child from an abrupt supervisor exit may still be processing EOF.
async function reclaim(dir, report) {
  for (const entry of await fs.readdir(dir, { withFileTypes: true })) {
    if (!entry.isDirectory() || !/^\.session-[A-Za-z0-9]{6}$/.test(entry.name)) continue;
    const folder = path.join(dir, entry.name);
    try {
      const file = path.join(folder, '.quietshift-session');
      const stat = await fs.lstat(file);
      if (!stat.isFile() || stat.size > 40) continue;
      const match = /^quietshift\/session\/1 ([1-9][0-9]{0,9})$/.exec(await fs.readFile(file, 'utf8'));
      if (!match || Number(match[1]) > 2147483647) continue;
      try { process.kill(Number(match[1]), 0); continue; }
      catch (error) { if (error.code !== 'ESRCH') continue; }
      await fs.rm(folder, { recursive: true, force: true, maxRetries: 3 });
    } catch (error) { if (error.code !== 'ENOENT') report(error); }
  }
}

function snapshot(data) {
  if (!data || !Object.hasOwn(data, 'state') || !Object.hasOwn(data, 'bounds')) {
    throw Error('Invalid host snapshot');
  }
  return { state: data.state, bounds: data.bounds };
}

async function openDesktop(options) {
  const {
    openUpdater = require('../../quietshift').openUpdater,
    id, publicKey, source, cacheDir, baseFile, baseVersion = 1, launch,
    extension = process.platform === 'win32' ? '.exe' : '',
    assetDir, maxBytes = 512 * 1024 * 1024,
    initial = null, intervalMs = 3600000, timeoutMs = 15000, jobTimeoutMs = 120000,
    observeMs = 3000, idlePollMs = 250, onEvent, onError, onPhase,
  } = options;
  for (const f of [openUpdater, launch, onEvent, onError, onPhase]) {
    if (f !== undefined && typeof f !== 'function') throw Error('Invalid callback');
  }
  if (!launch || typeof extension !== 'string' || !/^(?:\.[a-zA-Z0-9]{1,12})?$/.test(extension) ||
      typeof baseFile !== 'string' || !baseFile.trim() || typeof cacheDir !== 'string' || !cacheDir.trim()) {
    throw Error('Invalid launcher or host path');
  }
  integer(baseVersion, 1, Number.MAX_SAFE_INTEGER);
  integer(intervalMs, 0);
  integer(timeoutMs);
  integer(jobTimeoutMs);
  integer(observeMs, 0);
  integer(idlePollMs);
  integer(maxBytes, 1, Number.MAX_SAFE_INTEGER);
  const dir = path.resolve(cacheDir);
  const assets = assetDir === undefined ? undefined : path.resolve(assetDir);
  const base = path.resolve(baseFile);
  const fallback = { version: baseVersion, peer: null, jobs: new Set() };
  let checkpoint = initial === null ? null : snapshot(structuredClone(initial));
  let active, pending, preflight, closing, updater, timer, trials = 0;
  const failedAtStartup = new Set();
  let phase = 'starting', closed = false, fatal = null, collecting = true;
  const controller = new AbortController();
  const { signal } = controller;

  function report(error) {
    try { Promise.resolve(onError?.(error)).catch(() => {}); } catch { /* observers only */ }
  }
  function notify(fn, ...args) {
    try { Promise.resolve(fn?.(...args)).catch(report); } catch (error) { report(error); }
  }
  function status() {
    return Object.freeze({
      version: active?.version ?? null, pid: active?.peer?.pid ?? null,
      phase, closed, failed: Boolean(fatal), updater: updater?.status() ?? null,
    });
  }
  function change(value) {
    phase = value;
    notify(onPhase, status());
  }
  function failed(error) {
    if (!closed && !fatal) {
      fatal = error;
      clearTimeout(timer);
      change('failed');
      report(error);
    }
  }

  function receive(slot, name, data) {
    if (closed || slot !== active) return;
    if (name === 'state') checkpoint = { state: data, bounds: checkpoint?.bounds ?? null };
    notify(onEvent, name, structuredClone(data), slot.version);
  }

  async function dispose(slot) {
    if (!slot.peer && !slot.folder) return;
    // A check may have advanced the component before the UI transfer. Jobs
    // are therefore pinned to the actual foreground process independently.
    await Promise.allSettled(slot.jobs);
    await slot.peer?.close();
    if (slot.folder) {
      await fs.rm(slot.folder, { recursive: true, force: true, maxRetries: 6, retryDelay: 100 });
      slot.folder = null;
    }
  }

  async function start(slot, body) {
    if (collecting) {
      collecting = false;
      await reclaim(dir, report).catch(report);
    }
    const folder = slot.folder = await fs.mkdtemp(path.join(dir, '.session-'));
    try {
      const file = body ? path.join(folder, 'host' + extension) : base;
      if (body) await materialize(file, body, assets, maxBytes);
      const child = launch({ file, folder, version: slot.version });
      if (!child?.stdin || !child.stdout || !child.once) {
        child?.kill?.();
        throw Error('launch must return a ChildProcess with piped stdin/stdout');
      }
      slot.peer = connect(child, slot.version, timeoutMs,
        (name, data) => receive(slot, name, data),
        error => {
          if (active === slot && !pending && phase !== 'starting') failed(error);
        });
      if (child.pid) await fs.writeFile(path.join(folder, '.quietshift-session'),
        'quietshift/session/1 ' + child.pid, { flag: 'wx', mode: 0o600 });
      await slot.peer.handshake();
      await command(slot, 'restore', checkpoint);
      return slot;
    } catch (error) {
      await dispose(slot).catch(report);
      throw error;
    }
  }

  async function prepare(body, version) {
    // The core can retry a confirmed component without guarding it. A desktop
    // fallback must stay warm for the *entire* session after a bad cold start.
    if (failedAtStartup.has(version)) throw Error('Restart or publish a newer host');
    try { return await start({ version, jobs: new Set() }, body); }
    catch (error) {
      if (!updater) failedAtStartup.add(version);
      throw error;
    }
  }

  async function command(slot, name, data) {
    if (await slot.peer.request(name, data) !== true) throw Error('Host rejected ' + name);
  }

  async function wait(ms, slot, stop = signal) {
    if (slot.peer.error) throw slot.peer.error;
    try { await delay(ms, undefined, { signal: stop }); }
    catch (error) { stop.throwIfAborted(); throw error; }
    if (slot.peer.error) throw slot.peer.error;
  }

  async function handover(old, next, stop) {
    // Preload offscreen. The old host remains editable until the new window
    // has focus, and the new one is read-only until the final state matches.
    for (;;) {
      stop.throwIfAborted();
      if (next.peer.error) throw next.peer.error;
      const before = await old.peer.request('snapshot');
      if (before?.busy === true) {
        if (phase !== 'waiting') change('waiting');
        await wait(idlePollMs, next, stop);
        continue;
      }
      stop.throwIfAborted();
      const saved = snapshot(before);
      checkpoint = saved;
      await command(next, 'restore', saved);
      stop.throwIfAborted();
      const current = await old.peer.request('snapshot');
      if (current?.busy === true || !isDeepStrictEqual(saved, snapshot(current))) {
        change('waiting');
        await wait(idlePollMs, next, stop);
        continue;
      }
      // No await between this decision and switching. Once we show a window,
      // only shutdown or an actual handover failure may interrupt the transfer.
      stop.throwIfAborted();
      change('switching');
      await command(next, 'show', { takeFocus: true, verifyFocus: true });
      const final = await old.peer.request('snapshot', { afterFocus: true });
      if (final?.busy === true || !isDeepStrictEqual(saved, snapshot(final))) {
        await command(old, 'show', { takeFocus: true });
        await command(old, 'engage');
        await command(next, 'hide');
        change('waiting');
        await wait(idlePollMs, next, stop);
        continue;
      }
      await command(old, 'hide');
      active = next;
      await command(next, 'engage');
      return;
    }
  }

  async function recover(old, next) {
    change('recovering');
    if (active === next) {
      // On a clean rejection capture any final edits. After a crash only
      // checkpoints already delivered to the supervisor are available.
      if (!next.peer.error) {
        try {
          const latest = await next.peer.request('freeze');
          if (!latest?.busy) checkpoint = snapshot(latest);
        } catch (error) { report(error); }
      }
    }
    // An installation transaction can also own services or a data backup.
    // Restore them after capturing edits but before the old window resumes.
    if (updater.beforeRestore) await updater.beforeRestore(next.version);
    if (active === next) {
      await command(old, 'restore', checkpoint);
      active = old;
    }
    // A dead GUI process can still own the native foreground window until
    // its exit has completed. Avoid restoring into a closing window group.
    if (next.peer.error) {
      await next.peer.close();
      await delay(90);
    }
    await command(old, 'show', { takeFocus: true });
    await command(old, 'engage');
    if (!next.peer.error) await command(next, 'hide').catch(report);
  }

  async function refresh() {
    const stop = preflight.signal;
    stop.throwIfAborted();
    const old = active;
    change('preparing');
    const result = await updater.check();
    if (result !== 'activated') return result;
    const next = await updater.run(value => value);
    const guarded = updater.status().trialVersion === next.version;
    try {
      // A confirmed cold-start retry has no rollback slot.
      await handover(old, next, guarded ? stop : signal);
      change('observing');
      const deadline = performance.now() + observeMs;
      do {
        const remaining = deadline - performance.now();
        if (remaining > 0) await wait(Math.min(250, Math.ceil(remaining)), next);
        await command(next, 'health');
      } while (performance.now() < deadline);
      signal.throwIfAborted();
      if (guarded && !await updater.confirm(next.version)) throw Error('Lost desktop trial');
      return 'activated';
    } catch (error) {
      if (!guarded) { failed(error); throw error; }
      try {
        if (!closed && (phase === 'switching' || active === next)) await recover(old, next);
      } catch (restoreError) {
        failed(restoreError);
      } finally {
        await updater.rollback(next.version);
      }
      throw error;
    }
  }

  function check({ signal: withdraw } = {}) {
    if (closed || fatal) return Promise.reject(fatal ?? Error('Desktop closed'));
    if (pending) return pending;
    if (withdraw !== undefined && !(withdraw instanceof AbortSignal)) {
      return Promise.reject(new TypeError('Expected an AbortSignal'));
    }
    if (withdraw?.aborted) return Promise.reject(withdraw.reason);
    const attempt = preflight = new AbortController();
    const cancel = () => attempt.abort(withdraw.reason);
    withdraw?.addEventListener('abort', cancel, { once: true });
    pending = Promise.resolve().then(refresh).finally(() => {
      withdraw?.removeEventListener('abort', cancel);
      preflight = pending = undefined;
      if (active.peer.error) failed(active.peer.error);
      if (!closed && !fatal) change('idle');
    });
    return pending;
  }

  function schedule(ms) {
    if (!intervalMs || closed || fatal) return;
    timer = setTimeout(async () => {
      try { await check(); trials = 0; }
      catch (error) { if (!closed) report(error); trials++; }
      const paused = updater.status().pauseReason === 'capacity';
      const retry = Math.min(intervalMs, 5000 * 2 ** Math.min(20, trials - 1));
      schedule(paused ? Math.min(1000, intervalMs) : trials ? retry : intervalMs);
    }, ms);
    timer.unref();
  }

  async function job(data) {
    if (closed || fatal) throw fatal ?? Error('Desktop closed');
    const slot = active;
    const work = slot.peer.request('job', data, jobTimeoutMs);
    slot.jobs.add(work);
    try { return { version: slot.version, pid: slot.peer.pid, result: await work }; }
    finally { slot.jobs.delete(work); }
  }

  function close() {
    if (!closing) {
      closed = true;
      clearTimeout(timer);
      controller.abort();
      preflight?.abort();
      closing = (async () => {
        await pending?.catch(() => {});
        await updater.close();
        change('closed');
      })();
    }
    return closing;
  }

  async function boot() {
    updater = await openUpdater({
      id, source, publicKey, cacheDir: dir, fallback, baseVersion, timeoutMs,
      intervalMs: 0, maxInstances: 2, requireConfirmation: true,
      prepare,
      dispose, onError: report,
    });
    // This private directory must never promote a next-start trial on boot.
    const trial = updater.status().trialVersion;
    if (trial !== null) await updater.rollback(trial);
    active = await updater.run(value => value);
    if (!active.peer) await start(active);
    await command(active, 'show', { takeFocus: true });
    await command(active, 'engage');
    await command(active, 'health');
    if (active.peer.error) throw active.peer.error;
  }

  try {
    try { await boot(); }
    catch (error) {
      // A previously confirmed host might fail only at first paint on this
      // machine. Retry once on the bundled version, retaining the signed floor.
      if (!active || active === fallback) throw error;
      failedAtStartup.add(active.version);
      report(error);
      await updater.close();
      updater = active = undefined;
      await boot();
    }
    change('idle');
    schedule(0);
    return Object.freeze({ check, job, status, close, checkpoint: () => structuredClone(checkpoint) });
  } catch (error) {
    closed = true;
    await updater?.close().catch(report);
    throw error;
  }
}

module.exports = { openDesktop, inspect, protocol };
