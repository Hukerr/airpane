'use strict';

const fs = require('node:fs/promises');
const path = require('node:path');
const { createHash } = require('node:crypto');
const { Readable } = require('node:stream');
const { FORMAT, digest } = require('./blocks.cjs');
const { parseImage } = require('./image.cjs');

const cachePath = dir => path.resolve(dir, '.qs-blocks-v1');

async function directory(dir, create = false) {
  if (create) await fs.mkdir(dir, { recursive: true, mode: 0o700 });
  try {
    const info = await fs.lstat(dir);
    if (!info.isDirectory() || info.isSymbolicLink() || path.relative(dir, await fs.realpath(dir))) {
      throw Error('Expected a real block directory');
    }
    return true;
  } catch (error) { if (error.code !== 'ENOENT') throw error; return false; }
}

async function stat(file) {
  try {
    const info = await fs.lstat(file);
    if (!info.isFile() || info.nlink !== 1) throw Error('Unsafe block cache entry');
    return info;
  } catch (error) { if (error.code !== 'ENOENT') throw error; return null; }
}

async function valid(file, size, hash, repair = false) {
  const info = await stat(file);
  if (!info) return null;
  if (info.size === size) {
    const bytes = await fs.readFile(file);
    if (bytes.length === size && digest(bytes) === hash) return bytes;
  }
  if (repair) await fs.unlink(file);
  return null;
}

async function request(source, hash, size, offset, signal, stats, get = fetch) {
  // Generate the resource URL locally from the validated SHA-256. Never take
  // an origin, file name, redirect or query string from the release document.
  const url = new URL('blocks/' + hash + '.qsb', source);
  const headers = { 'Accept-Encoding': 'identity' };
  if (offset) {
    headers.Range = 'bytes=' + offset + '-';
    headers['If-Range'] = '"' + hash + '"';
  }
  stats.requests++;
  const response = await get(url, { headers, signal, redirect: 'error', cache: 'no-store' });
  const { status, body } = response;
  const header = name => response.headers.get(name);
  const encoding = header('content-encoding'), length = header('content-length');
  const range = header('content-range'), transfer = header('transfer-encoding');
  const start = status === 206 ? offset : 0;
  const rangeOk = status === 206 && offset > 0 && range ===
    'bytes ' + offset + '-' + (size - 1) + '/' + size;
  if (status === 416 && offset) {
    await body?.cancel();
    // Broken or disabled range support. One bounded full-block retry.
    return request(source, hash, size, 0, signal, stats, get);
  }
  if (!body || !(rangeOk || status === 200 && range === null) ||
      (length !== null && length !== String(size - start)) ||
      (encoding !== null && encoding.toLowerCase() !== 'identity') ||
      (transfer !== null && (transfer.toLowerCase() !== 'chunked' || length !== null))) {
    await body?.cancel();
    throw Error('Invalid resource response, HTTP ' + status);
  }
  return { stream: response.stream ?? Readable.fromWeb(body), start };
}

async function download(ctx, hash, size, dest, stats, notify) {
  const part = dest + '.part';
  let offset = (await stat(part))?.size ?? 0;
  if (offset >= size) {
    const complete = await valid(part, size, hash, true);
    if (complete) {
      await fs.rename(part, dest);
      stats.reusedBytes += size;
      return complete;
    }
    offset = 0;
  }
  const controller = new AbortController();
  const cancel = () => controller.abort(ctx.signal.reason);
  ctx.signal.throwIfAborted();
  ctx.signal.addEventListener('abort', cancel, { once: true });
  const timer = setTimeout(() => controller.abort(Error('Block request timed out')), ctx.timeoutMs);
  let stream;
  try {
    const response = await request(ctx.source, hash, size, offset, controller.signal, stats, ctx.fetchBlock);
    stream = response.stream;
    const { start } = response;
    stats.resumedBytes += start;
    let position = start;
    // A server may ignore Range. Reset to zero only on a full, valid 200.
    const fd = await fs.open(part, start ? 'a' : 'w', 0o600);
    try {
      for await (const raw of stream) {
        if (position + raw.length > size) throw Error('Oversized resource response');
        await fd.writeFile(raw);
        position += raw.length;
        stats.downloadedBytes += raw.length;
        notify('receiving');
      }
    } finally {
      try { await fd.sync(); } finally { await fd.close(); }
    }
    if (position !== size) throw Error('Truncated block');
    const result = await valid(part, size, hash, true);
    if (!result) throw Error('Block digest mismatch');
    await fs.rename(part, dest);
    return result;
  } finally {
    clearTimeout(timer);
    ctx.signal.removeEventListener('abort', cancel);
    stream?.destroy();
  }
}

async function collect(dir, image, retained) {
  const keep = new Set();
  function mark(doc) {
    if (doc.format === FORMAT) {
      for (const [name, spec] of doc.entries) {
        if (name !== doc.page) for (const [, hash] of spec.blocks) keep.add(hash);
      }
    }
  }
  mark(image);
  for (const { body, version } of await retained()) mark(parseImage(body, version));
  for (const name of await fs.readdir(dir)) {
    if (/^[0-9a-f]{64}\.qsb(?:\.part)?$/.test(name) && !keep.has(name.slice(0, 64))) {
      const file = path.join(dir, name);
      if (await stat(file)) await fs.unlink(file);
    }
  }
}

// The channel invokes this only after Ed25519, component and version checks.
// No host process or trial marker is created until the entire set verifies.
function createTransfer({ baseFile, onProgress, report }) {
  const seed = path.resolve(baseFile) + '.blocks';
  return async (bytes, ctx) => {
    const image = parseImage(bytes, ctx.version);
    if (image.format !== FORMAT) return;
    const dir = cachePath(ctx.cacheDir);
    const local = path.isAbsolute(ctx.source);
    const feed = local && path.join(path.dirname(ctx.source), 'blocks');
    const seeded = await directory(seed);
    await directory(dir, true);
    if (!ctx.offline) {
      await ctx.begin();
      // A failed sweep must not break an otherwise valid update.
      await collect(dir, image, ctx.retained).catch(report);
    }
    const files = image.entries.filter(([name]) => name !== image.page);
    const stats = { version: ctx.version, offline: ctx.offline, manifestBytes: bytes.length,
      totalBytes: files.reduce((sum, [, file]) => sum + file.size, 0), verifiedBytes: 0,
      reusedBytes: 0, resumedBytes: 0, downloadedBytes: 0, localBytes: 0, requests: 0 };
    let last = -Infinity;
    function notify(phase) {
      if (!onProgress) return;
      const now = performance.now();
      if (phase === 'receiving' && now - last < 60) return;
      last = now;
      try { Promise.resolve(onProgress(Object.freeze({ phase, ...stats }))).catch(report); }
      catch (error) { report(error); }
    }
    notify('starting');
    try {
      for (const [, spec] of files) {
        const whole = createHash('sha256');
        for (const [size, hash] of spec.blocks) {
          ctx.signal.throwIfAborted();
          const name = hash + '.qsb';
          const dest = path.join(dir, name);
          let block = await valid(dest, size, hash, true);
          if (!block && seeded) block = await valid(path.join(seed, name), size, hash);
          if (block) stats.reusedBytes += size;
          else if (ctx.offline) throw Error('Incomplete cached release');
          else if (local) {
            if (await directory(feed)) block = await valid(path.join(feed, name), size, hash);
            if (!block) throw Error('Missing or damaged local block ' + hash);
            const part = dest + '.part';
            await stat(part);
            const fd = await fs.open(part, 'w', 0o600);
            try { await fd.writeFile(block); await fd.sync(); } finally { await fd.close(); }
            await fs.rename(part, dest);
            stats.localBytes += size;
          } else block = await download(ctx, hash, size, dest, stats, notify);
          whole.update(block);
          stats.verifiedBytes += size;
          notify('receiving');
          if (!ctx.offline) await ctx.probe();
        }
        if (whole.digest('hex') !== spec.sha256) throw Error('Incorrect assembled resource digest');
      }
      if (!ctx.offline) await ctx.probe(true);
      notify('verified');
    } catch (error) {
      notify('interrupted');
      throw error;
    }
  };
}

module.exports = { createTransfer, cachePath };
