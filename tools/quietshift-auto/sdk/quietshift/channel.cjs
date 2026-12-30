'use strict';

const { rm } = require('node:fs/promises');
const path = require('node:path');

function duration(ms, min = 0) {
  if (!Number.isInteger(ms) || ms < min || ms > 2147483647) throw Error('Invalid channel timer');
  return ms;
}

const retry = n => Math.min(30000, 250 * 2 ** Math.min(n, 7));

// Keep download, durable publication and GUI activation independent. The target
// owns the cache lock and reads only selected.qsu. It MUST reverify that file.
module.exports = function channelAPI(wire) {
  return async function openReleaseChannel(options, openTarget) {
    const {
      id, publicKey, cacheDir, source: input, intervalMs = 1800000, quietMs = 750,
      timeoutMs = 15000, onRelease, onError, stageRelease,
    } = options;
    wire.validateId(id);
    const keys = wire.publicKeys(publicKey);
    const local = wire.sourceKind(input) === 'file';
    const source = local ? path.resolve(input) : input;
    if (typeof cacheDir !== 'string' || !cacheDir.trim() || typeof openTarget !== 'function' ||
        [onError, onRelease, stageRelease].some(cb => cb !== undefined && typeof cb !== 'function')) {
      throw Error('Invalid release channel options');
    }
    duration(intervalMs);
    duration(quietMs);
    duration(timeoutMs, 1);
    const dir = path.resolve(cacheDir);
    const queue = path.join(dir, 'queued.qsu');
    const chosen = path.join(dir, 'selected.qsu');
    const download = path.join(dir, 'download.qsu');
    const validator = path.join(dir, 'release.etag');
    const lifecycle = new AbortController();
    const signal = lifecycle.signal;
    if (local && [queue, chosen, download, validator, 'current.qsu', 'trial.qsu', 'next.qsu'].some(name =>
      path.relative(path.resolve(dir, name), source) === '')) throw Error('Use a separate feed');
    const target = await openTarget({ id, publicKey, cacheDir: dir, source: chosen, intervalMs: 0 });
    let high = target.status().updater.highestVersion;
    let closed = false, restored = false, failures = 0, etag = null;
    let next, checking, processing, attempt, pollTimer, applyTimer, closing;
    let reservation;
    // A staged resource set can be shared with a host that has not completed
    // its handshake yet. Include in-memory work in the retention snapshot.
    async function retained() {
      const list = [attempt?.raw, next?.raw].filter(Boolean);
      for (const file of [queue, chosen, 'trial.qsu', 'current.qsu']) {
        try { list.push(await wire.readLocal(path.resolve(dir, file))); }
        catch (error) { if (error.code !== 'ENOENT') throw error; }
      }
      return list.map(raw => wire.decode(raw, id, keys));
    }

    function report(error) {
      try { Promise.resolve(onError?.(error)).catch(() => {}); } catch { /* observer */ }
    }
    function emit(type, version, extra = {}) {
      try { Promise.resolve(onRelease?.({ type, version, ...extra })).catch(report); }
      catch (error) { report(error); }
    }
    function status() {
      return Object.freeze({ highestVersion: high, queuedVersion: next?.version ?? null,
        attemptingVersion: attempt?.version ?? null, checking: Boolean(checking), failures, closed });
    }
    function dispatch(ms = 0) {
      if (closed || processing || !next) return;
      clearTimeout(applyTimer);
      applyTimer = setTimeout(() => {
        if (closed || !next) return;
        const ready = next.ready - performance.now();
        if (ready > 0) return dispatch(Math.ceil(ready));
        const state = target.status();
        if (state.failed || state.closed) return;
        if (state.updater.pauseReason) return dispatch(100);
        const entry = next;
        next = null;
        processing = apply(entry).catch(report).finally(() => {
          processing = null;
          dispatch();
        });
      }, ms);
    }
    async function apply(entry) {
      const { raw, version } = entry;
      const controller = new AbortController();
      attempt = { version, controller, raw };
      try {
        await wire.commit(chosen, raw);
        if (closed || next) return;
        emit('selected', version);
        const result = await target.check({ signal: controller.signal });
        if (result === 'activated') emit('activated', version);
        else if (!next && target.status().updater.highestVersion < version) {
          entry.ready = performance.now() + 100;
          next = entry;
        }
      } catch (error) {
        if (closed) return;
        if (controller.signal.aborted && error === controller.signal.reason) {
          emit('superseded', version, { by: high });
          return;
        }
        if (target.status().updater.highestVersion >= version) {
          emit('quarantined', version);
        } else if (!next) {
          entry.ready = performance.now() + retry(entry.failures++);
          next = entry;
        }
        report(error);
      } finally {
        attempt = null;
        await rm(chosen, { force: true }).catch(report);
      }
    }

    async function offer(bundle, offline) {
      const { raw, version } = bundle;
      if (closed) return null;
      if (!offline) await wire.commit(queue, raw);
      if (closed) return null;
      high = Math.max(high, version);
      if (reservation && reservation.version <= version) {
        reservation = null;
        await rm(download, { force: true }).catch(report);
      }
      next = { version, raw, ready: performance.now() + quietMs, failures: 0 };
      attempt?.controller.abort();
      emit('queued', version, { offline });
      dispatch(quietMs);
      return version;
    }
    async function existing(file) {
      try { return wire.decode(await wire.readLocal(file), id, keys); }
      catch (error) {
        // Never overwrite a temporarily inaccessible higher release.
        if (error.code && error.code !== 'ENOENT') throw error;
        if (error.code !== 'ENOENT') report(error);
        return null;
      }
    }
    async function restore() {
      if (restored || closed) return;
      const bundle = await existing(queue);
      if (stageRelease) reservation = await existing(download);
      if (bundle && bundle.version > high) {
        try {
          if (stageRelease) await stageRelease(bundle.body, {
            version: bundle.version, offline: true, signal, source, timeoutMs, cacheDir: dir,
          });
          await offer(bundle, true);
        } catch (error) {
          if (!reservation || reservation.version < bundle.version) reservation = bundle;
          report(error);
        }
      }
      if (!local && stageRelease && !reservation && bundle && bundle.version === high) {
        etag = await wire.readValidator(validator, source, bundle.raw).catch(report);
      }
      restored = true;
    }
    async function scan() {
      await restore();
      if (closed) return null;
      // Only a verified signed intent can turn a 304 into resumed work. Bind
      // the validator to both the precise URL and those signed bytes.
      const resume = !local && reservation?.version > high
        ? await wire.readValidator(validator, source, reservation.raw).catch(report) : null;
      let fetched;
      try { fetched = await wire.readSource(source, resume || etag, timeoutMs); }
      catch (error) {
        if (local && error.code === 'ENOENT') return null;
        throw error;
      }
      if (!fetched && resume) fetched = { raw: reservation.raw, etag: resume };
      if (!fetched || closed) return null;
      etag = null;
      for (let chase = 0; chase < 8; chase++) {
        const bundle = wire.decode(fetched.raw, id, keys);
        const { version, raw } = bundle;
        const updater = target.status().updater;
        if (version <= Math.max(high, updater.highestVersion)) {
          etag = fetched.etag;
          return null;
        }
        if (reservation) {
          if (version < reservation.version) return null;
          if (version === reservation.version && !raw.equals(reservation.raw)) {
            throw Error('Changed signed content at a reserved release number');
          }
        }
        if (stageRelease) {
          let previous = performance.now(), newer;
          const advance = Error('Newer release available');
          // Persist the signed intent separately. The previous usable queue,
          // active host and trial floor remain intact until staging succeeds.
          async function begin() {
            if (!reservation || reservation.version !== version) await wire.commit(download, raw);
            reservation = bundle;
            if (!local && fetched.etag && fetched.etag !== resume) {
              await wire.saveValidator(validator, source, raw, fetched.etag).catch(report);
            }
          }
          async function probe(final = false) {
            signal.throwIfAborted();
            if (!final && performance.now() - previous < 1000) return;
            const update = await wire.readSource(source, fetched.etag, timeoutMs);
            previous = performance.now();
            if (!update || raw.equals(update.raw)) return;
            const other = wire.decode(update.raw, id, keys);
            if (other.version <= version) throw Error('Feed changed to an older or conflicting release');
            newer = update;
            emit('superseded', version, { by: other.version });
            throw advance;
          }
          try {
            await stageRelease(bundle.body, {
              version, offline: false, signal, source, timeoutMs, cacheDir: dir, begin, probe, retained,
            });
          } catch (error) {
            if (error !== advance) throw error;
            fetched = newer;
            continue;
          }
        }
        const result = await offer(bundle, false);
        etag = fetched.etag;
        return result;
      }
      throw Error('Feed changed repeatedly during transfer. Retry later.');
    }
    function schedule(ms) {
      if (closed || !intervalMs) return;
      clearTimeout(pollTimer);
      pollTimer = setTimeout(() => check().catch(report), ms);
      pollTimer.unref();
    }
    function check() {
      if (closed) return Promise.reject(Error('Release channel closed'));
      if (!checking) {
        clearTimeout(pollTimer);
        checking = scan().then(value => { failures = 0; return value; }, error => {
          failures++;
          throw error;
        }).finally(() => {
          checking = null;
          schedule(failures ? Math.min(intervalMs, retry(failures - 1)) : intervalMs);
        });
      }
      return checking;
    }
    function close() {
      if (!closing) {
        closed = true;
        lifecycle.abort();
        clearTimeout(pollTimer);
        clearTimeout(applyTimer);
        attempt?.controller.abort();
        closing = (async () => {
          await Promise.allSettled([checking, processing]);
          await target.close();
        })();
      }
      return closing;
    }
    try { await restore(); }
    catch (error) { report(error); }
    schedule(0);
    return Object.freeze({ target, status, check, close });
  };
};
