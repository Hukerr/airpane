'use strict';

const fs = require('node:fs/promises');
const { claim } = require('./owner.cjs');
const path = require('node:path');
const {
  publicKeys, validateId, validateVersion, sourceKind, readLocal, readSource, decode, commit,
  readValidator, saveValidator,
} = require('./wire.cjs');

const json = bytes => JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(bytes));

async function openUpdater(options) {
  const {
    id, source: input, publicKey, cacheDir, fallback, baseVersion = 0, mode = 'live',
    requireConfirmation = false, maxInstances = 0, intervalMs = 3600000, timeoutMs = 15000,
    prepare = json, dispose = () => {}, onError = () => {},
  } = options;
  validateId(id);
  if (typeof requireConfirmation !== 'boolean') throw Error('Invalid requireConfirmation');
  validateVersion(baseVersion, 0);
  if (!Number.isSafeInteger(maxInstances) || maxInstances < 0 || maxInstances === 1) {
    throw Error('maxInstances must be zero or at least two');
  }
  const remote = sourceKind(input) === 'https';
  const source = remote ? input : path.resolve(input);
  if (typeof cacheDir !== 'string' || !cacheDir.trim()) throw Error('Missing cache directory');
  if (!Object.hasOwn(options, 'fallback')) throw new Error('Missing fallback');
  if (!['live', 'next-start'].includes(mode)) throw new Error('Invalid update mode');
  if (![prepare, dispose, onError].every(f => typeof f === 'function')) throw new Error('Invalid callback');
  if (!Number.isInteger(intervalMs) || intervalMs < 0 || intervalMs > 2147483647) throw new Error('Invalid interval');
  if (!Number.isInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 2147483647) throw Error('Invalid timeout');
  const key = publicKeys(publicKey);
  const dir = path.resolve(cacheDir);
  const current = path.join(dir, 'current.qsu');
  const next = path.join(dir, 'next.qsu');
  const marker = path.join(dir, 'trial.qsu');
  const validator = path.join(dir, 'http.etag');
  await fs.mkdir(dir, { recursive: true, mode: 0o700 });

  let active = { value: fallback, version: baseVersion, users: 0 };
  let staged = null, etag = null, trial = null, floor = baseVersion;
  let retryStable = null;
  let mutations = Promise.resolve();
  let closed = false, closing, checking, timer, waiting = false;
  let tasks = 0, failures = 0, lastResult = null, lastCheckedAt = null;
  const drained = new Set();
  const report = error => {
    try { Promise.resolve(onError(error)).catch(() => {}); } catch { /* observer only */ }
  };

  // Once there is a trial, both it and its predecessor must stay resident.
  const full = () => maxInstances > 0 && drained.size + 1 + Number(!!trial) >= maxInstances;
  function pauseReason() {
    if (trial) return 'trial';
    return mode === 'live' && full() ? 'capacity' : null;
  }

  function wakePoller() {
    if (waiting && !closed && !pauseReason()) {
      waiting = false;
      schedule(0);
    }
  }

  // A retired generation stays valid until the last run() holding it finishes.
  function retire(slot) {
    let resolve;
    const done = new Promise(r => { resolve = r; });
    drained.add(done);
    slot.release = () => {
      slot.release = null;
      Promise.resolve().then(() => dispose(slot.value, slot.version)).catch(report).finally(() => {
        slot.value = undefined;
        drained.delete(done);
        resolve();
        wakePoller();
      });
    };
    if (!slot.users) slot.release();
  }

  // Only a stable bundle is restored from current.qsu. The signed trial file
  // is a high-water mark, never a startup candidate, even if prepare crashes.
  async function activate(bundle, persist) {
    // Startup may prepare a stable and a staged instance in sequence. There
    // are no users yet, but an asynchronous dispose can still own a slot.
    if (full()) await Promise.all(drained);
    const guarded = persist && requireConfirmation;
    if (guarded) {
      await commit(marker, bundle.raw);
      floor = bundle.version;
    }
    const value = await prepare(bundle.body, bundle.version);
    const candidate = { value, version: bundle.version, users: 0 };
    if (persist && !guarded) {
      try { await commit(current, bundle.raw); }
      catch (error) { retire(candidate); throw error; }
    }
    const previous = active;
    active = candidate;
    floor = Math.max(floor, bundle.version);
    if (guarded) trial = { previous, raw: bundle.raw };
    else retire(previous);
  }

  async function cached(file) {
    try { return decode(await readLocal(file), id, key); }
    catch (error) {
      if (error.code !== 'ENOENT') report(error);
      return null;
    }
  }

  async function restore() {
    const attempted = (await cached(marker))?.version ?? 0;
    const saved = await cached(current);
    const pending = await cached(next);
    // A crash after committing current but before removing the marker is safe.
    if (attempted && saved && attempted <= saved.version) {
      await fs.rm(marker, { force: true }).catch(report);
    }
    floor = Math.max(baseVersion, saved?.version ?? 0, attempted);
    const resume = async () => {
      if (saved && saved.version > active.version) {
        try { await activate(saved, false); }
        catch (error) {
          retryStable = saved.version;
          report(error);
        }
      }
    };
    // Guarded next-start needs a warm fallback before running any new code.
    if (requireConfirmation) await resume();
    if (pending && pending.version > floor) {
      try { await activate(pending, true); } catch (error) { report(error); }
    }
    if (pending) await fs.rm(next, { force: true }).catch(report);
    if (!requireConfirmation) await resume();
    if (remote && active.version > baseVersion) {
      const restored = active.version === saved?.version ? saved : pending;
      try { etag = await readValidator(validator, source, restored.raw); }
      catch (error) { report(error); }
    }
  }

  async function remember(fetched, existing) {
    if (!fetched.etag) return;
    try {
      // An equal serial alone doesn't prove a byte-for-byte match with disk.
      if (existing && !fetched.raw.equals(await readLocal(existing))) return;
      etag = fetched.etag;
      await saveValidator(validator, source, fetched.raw, etag);
    } catch (error) { report(error); }
  }

  async function refresh() {
    if (pauseReason()) return 'unchanged';
    const fetched = await readSource(source, etag, timeoutMs);
    if (!fetched) return 'unchanged';
    // Never associate a new validator with an unverified or rejected release.
    etag = null;
    const bundle = decode(fetched.raw, id, key);
    // A failed startup load can be transient. Only retry the exact confirmed
    // bytes, never a different payload reusing the same release number.
    if (mode === 'live' && bundle.version === retryStable && bundle.version > active.version &&
        fetched.raw.equals(await readLocal(current))) {
      await activate(bundle, false);
      retryStable = null;
      await remember(fetched);
      return 'activated';
    }
    if (bundle.version <= Math.max(floor, staged ?? 0)) {
      if (bundle.version === staged) await remember(fetched, next);
      else if (bundle.version === active.version && active.version > baseVersion) await remember(fetched, current);
      return 'unchanged';
    }
    if (mode === 'next-start') {
      await commit(next, bundle.raw);
      staged = bundle.version;
      await remember(fetched);
      return 'staged';
    }
    await activate(bundle, true);
    await remember(fetched);
    return 'activated';
  }

  // Serialize mutations without blocking normal tasks. A failed operation
  // must not poison the next check. Simultaneous check() callers share work.
  function mutate(operation) {
    if (closed) return Promise.reject(new Error('Updater closed'));
    const result = mutations.then(operation);
    mutations = result.catch(() => {});
    return result;
  }

  function check() {
    if (closed) return Promise.reject(new Error('Updater closed'));
    checking ??= mutate(async () => {
      try {
        const result = await refresh();
        failures = 0;
        lastResult = result;
        return result;
      } catch (error) {
        failures++;
        lastResult = 'failed';
        throw error;
      } finally {
        lastCheckedAt = new Date().toISOString();
      }
    }).finally(() => { checking = undefined; });
    return checking;
  }

  function decide(version, accept) {
    return mutate(async () => {
      validateVersion(version);
      if (!trial || active.version !== version) return false;
      const { raw, previous } = trial;
      if (accept) {
        // Use the original verified bytes even if the marker changed on disk.
        await commit(current, raw);
        await fs.rm(marker, { force: true }).catch(report);
        retire(previous);
      } else {
        const rejected = active;
        active = previous;
        etag = null;
        retire(rejected);
      }
      trial = null;
      wakePoller();
      return true;
    });
  }

  function acquire() {
    if (closed) throw new Error('Updater closed');
    active.users++;
    tasks++;
    return active;
  }

  function release(slot) {
    tasks--;
    slot.users--;
    if (!slot.users) slot.release?.();
  }

  async function run(task) {
    const slot = acquire();
    try { return await task(slot.value, slot.version); }
    finally { release(slot); }
  }

  // Pin at first next(), including the iterator's own return()/finally on cancellation.
  async function* stream(factory) {
    const slot = acquire();
    try {
      const items = await factory(slot.value, slot.version);
      if (items[Symbol.asyncIterator]) yield* items;
      else {
        // Node 20's async-from-sync delegation skips the generator's finally
        // on rejected promises. A synchronous loop closes the iterator on throw.
        for (const item of items) yield item;
      }
    } finally { release(slot); }
  }

  function status() {
    return Object.freeze({
      version: active.version, stagedVersion: staged, highestVersion: Math.max(floor, staged ?? 0),
      trialVersion: trial ? active.version : null,
      confirmedVersion: trial ? trial.previous.version : active.version,
      lastResult, lastCheckedAt, consecutiveFailures: failures, pauseReason: closed ? null : pauseReason(),
      activeTasks: tasks, retiring: drained.size, checking: Boolean(checking), closed,
    });
  }

  function close() {
    if (!closing) {
      closed = true;
      clearTimeout(timer);
      closing = (async () => {
        await mutations;
        if (trial) {
          retire(active);
          active = trial.previous;
          trial = null;
        }
        retire(active);
        await Promise.all(drained);
        await releaseOwner();
      })();
    }
    return closing;
  }

  function schedule(delay) {
    timer = setTimeout(async () => {
      if (pauseReason()) {
        waiting = true;
        return;
      }
      try { await check(); } catch (error) { report(error); }
      // Retry a transient failure sooner than the hourly poll. Jitter avoids
      // synchronizing an entire fleet after an outage.
      const retry = Math.min(intervalMs, 5000 * 2 ** Math.min(failures - 1, 20));
      if (!closed) schedule(failures ? Math.max(1, Math.round(retry * (0.8 + Math.random() * 0.2))) : intervalMs);
    }, delay);
    timer.unref();
  }
  const releaseOwner = await claim(dir);
  try {
    await restore();
    if (intervalMs) schedule(0);
  } catch (error) {
    await releaseOwner();
    throw error;
  }
  return Object.freeze({
    check, run, stream, status, close,
    confirm: version => decide(version, true),
    rollback: version => decide(version, false),
    get version() { return active.version; },
    get stagedVersion() { return staged; },
  });
}

exports.openUpdater = openUpdater;
