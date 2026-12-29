'use strict';

const fs = require('node:fs/promises');
const { randomUUID, verify, sign, createPublicKey, createHash } = require('node:crypto');
const path = require('node:path');
const { Readable } = require('node:stream');

const LIMIT = 16 * 1024 * 1024;
const MAGIC = 'quietshift/1\n';

function validateId(id) {
  if (typeof id !== 'string' || !/^[a-z0-9][a-z0-9._-]{0,127}$/.test(id)) {
    throw new Error('Invalid component ID');
  }
}

function validateVersion(version, min = 1) {
  if (!Number.isSafeInteger(version) || version < min) throw new Error('Invalid release number');
}

function encode(id, version, body, key) {
  validateId(id);
  validateVersion(version);
  if (key.asymmetricKeyType !== 'ed25519') throw new Error('Expected Ed25519 key');
  const message = Buffer.concat([Buffer.from(MAGIC + id + '\n' + version + '\n'), body]);
  if (message.length + 64 > LIMIT) throw new Error('Bundle too large');
  return Buffer.concat([sign(null, message, key), message]);
}

function publicKeys(input) {
  const list = Array.isArray(input) ? input : [input];
  if (list.length < 1 || list.length > 4) throw Error('Expected 1 to 4 trusted public keys');
  return Array.from(list, pem => {
    if (!(typeof pem === 'string' || Buffer.isBuffer(pem)) ||
        !String(pem).trimStart().startsWith('-----BEGIN PUBLIC KEY-----')) {
      throw Error('Expected a PEM public key');
    }
    const key = createPublicKey(pem);
    if (key.asymmetricKeyType !== 'ed25519') throw Error('Expected Ed25519 key');
    return key;
  });
}

function decode(raw, id, keys) {
  const message = raw.subarray(64);
  if (raw.length < 64 || raw.length > LIMIT ||
      !keys.some(key => verify(null, message, key, raw.subarray(0, 64)))) {
    throw new Error('Invalid bundle signature');
  }
  const prefix = Buffer.from(MAGIC + id + '\n');
  if (!message.subarray(0, prefix.length).equals(prefix)) throw new Error('Wrong component or format');
  const end = message.subarray(0, prefix.length + 17).indexOf(10, prefix.length);
  if (end < 0 || end - prefix.length > 16) throw new Error('Invalid release header');
  const n = message.toString('latin1', prefix.length, end);
  if (!/^[1-9][0-9]*$/.test(n)) throw new Error('Invalid release number');
  const version = Number(n);
  validateVersion(version);
  const payloadBytes = message.length - end - 1;
  return {
    version, raw, payloadBytes,
    // Skip the second allocation for a marker, an unchanged release or CLI
    // verification. Only prepare needs transferable storage isolated from raw.
    get body() {
      const body = Buffer.alloc(payloadBytes);
      raw.copy(body, 0, raw.length - payloadBytes);
      return body;
    },
  };
}

function sourceKind(source) {
  if (typeof source !== 'string' || !source.trim() || source.includes('\0')) throw new Error('Missing source');
  if (path.isAbsolute(source) && !source.startsWith('//')) return 'file';
  if (!/^[A-Za-z][A-Za-z0-9+.-]*:/.test(source) && !source.startsWith('//')) return 'file';
  const url = new URL(source);
  if (!/^https:\/\/[^/?#]+/i.test(source) || /[\s\\#]/.test(source) ||
      url.protocol !== 'https:' || url.port === '0' || url.username || url.password || source.split(/[/?]/)[2].includes('@')) {
    throw new Error('Expected HTTPS or a local file');
  }
  return 'https';
}

async function readBounded(stream, limit = LIMIT, expected = 0) {
  // Keep memory bounded even if a server sends millions of tiny chunks.
  let data = Buffer.allocUnsafe(expected), size = 0;
  for await (const chunk of stream) {
    const end = size + chunk.length;
    if (end > limit) throw new Error('Bundle too large');
    if (end > data.length) {
      const next = Buffer.allocUnsafe(Math.max(end, Math.min(limit, data.length * 2)));
      data.copy(next, 0, 0, size);
      data = next;
    }
    data.set(chunk, size);
    size = end;
  }
  return data.subarray(0, size);
}

async function readLocal(file, limit = LIMIT) {
  if (!(await fs.stat(file)).isFile()) throw Error('Not a regular file');
  const handle = await fs.open(file, 'r');
  try {
    const stat = await handle.stat();
    if (!stat.isFile() || stat.size > limit) throw new Error('Not a regular file or bundle too large');
    return await readBounded(handle.createReadStream({ autoClose: false }), limit, stat.size);
  } finally {
    await handle.close();
  }
}

const validTag = tag => typeof tag === 'string' && /^(?:W\/)?"[!#-~]{0,512}"$/.test(tag);
const sha256 = input => createHash('sha256').update(input).digest('hex');

// An optional HTTP optimization. Never persist a URL, never trust the marker
// as proof of a release. Call only after loading the signed bytes successfully.
async function readValidator(file, source, raw) {
  let bytes;
  try { bytes = await readLocal(file, 1024); }
  catch (error) { if (error.code === 'ENOENT') return null; throw error; }
  const fields = bytes.toString('latin1').split('\n');
  if (fields.length !== 4 || fields[0] !== 'quietshift/etag/1' || !validTag(fields[3]) ||
      fields[1] !== sha256(source) || fields[2] !== sha256(raw)) return null;
  return fields[3];
}

async function saveValidator(file, source, raw, tag) {
  const fields = ['quietshift/etag/1', sha256(source), sha256(raw), tag];
  await commit(file, Buffer.from(fields.join('\n'), 'ascii'));
}

async function readSource(source, etag, timeoutMs = 15000) {
  if (sourceKind(source) === 'file') return { raw: await readLocal(source), etag: null };
  const headers = { 'Accept-Encoding': 'identity' };
  if (etag) headers['If-None-Match'] = etag;
  const response = await fetch(source, {
    signal: AbortSignal.timeout(timeoutMs), redirect: 'error', cache: 'no-store', headers,
  });
  if (response.status === 304 && etag) return null;
  const length = response.headers.get('content-length');
  const encoding = response.headers.get('content-encoding');
  const transfer = response.headers.get('transfer-encoding');
  if (response.status !== 200 || !response.body || response.headers.has('content-range') ||
      (encoding !== null && encoding.toLowerCase() !== 'identity') ||
      (transfer !== null && (transfer.toLowerCase() !== 'chunked' || length !== null)) ||
      (length !== null && (!/^[0-9]+$/.test(length) || Number(length) > LIMIT))) {
    await response.body?.cancel();
    throw new Error('Invalid update response, HTTP ' + response.status);
  }
  const tag = response.headers.get('etag');
  const raw = await readBounded(Readable.fromWeb(response.body), LIMIT, Number(length));
  if (length !== null && raw.length !== Number(length)) throw Error('Truncated update response');
  return {
    raw,
    etag: validTag(tag) ? tag : null,
  };
}

async function commit(file, raw) {
  const temp = path.join(path.dirname(file), '.' + randomUUID() + '.tmp');
  try {
    const handle = await fs.open(temp, 'wx', 0o600);
    try {
      await handle.writeFile(raw);
      await handle.sync();
    } finally { await handle.close(); }
    await fs.rename(temp, file);
  } finally {
    await fs.rm(temp, { force: true }).catch(() => {});
  }
}

module.exports = {
  publicKeys, validateId, validateVersion, encode, decode, sourceKind, readLocal, readSource, commit,
  readValidator, saveValidator,
};
