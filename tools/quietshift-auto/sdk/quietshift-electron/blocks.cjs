'use strict';

// Work in bounded buffers. A rolling boundary lets an insertion near the
// beginning of one asset rejoin the previous sequence further down the file.
const fs = require('node:fs');
const path = require('node:path');
const { createHash, randomUUID } = require('node:crypto');

const FORMAT = 'quietshift/electron/2';
const MAX = 1024 * 1024;
const MIN = 128 * 1024;
const BUDGET = 2 * 1024 ** 3;
const HEX = /^[0-9a-f]{64}$/;
const digest = data => createHash('sha256').update(data).digest('hex');
const gear = Uint32Array.from({ length: 256 }, (_, i) =>
  createHash('sha256').update('quietshift/gear/1/' + i).digest().readUInt32LE());

function validate(image) {
  let total = 0;
  const sizes = new Map();
  for (const [name, file] of image.entries) {
    if (name === image.page) {
      if (typeof file !== 'string' || file.length > 2 * MAX) throw Error('Invalid manifest page');
      total += Buffer.byteLength(file, 'base64');
      continue;
    }
    if (!file || !Number.isSafeInteger(file.size) || file.size < 0 || !Array.isArray(file.blocks) ||
        typeof file.sha256 !== 'string' || !HEX.test(file.sha256) || file.blocks.length > 16384) {
      throw Error('Invalid file descriptor');
    }
    total += file.size;
    let bytes = 0;
    for (const [i, block] of file.blocks.entries()) {
      if (!Array.isArray(block) || block.length !== 2) throw Error('Invalid block');
      const [size, hash] = block;
      if (!Number.isInteger(size) || size < 1 || size > MAX || (i + 1 < file.blocks.length && size < MIN) ||
          typeof hash !== 'string' || !HEX.test(hash) || (sizes.has(hash) && sizes.get(hash) !== size)) {
        throw Error('Invalid block size or digest');
      }
      sizes.set(hash, size);
      bytes += size;
    }
    if (bytes !== file.size) throw Error('Incorrect block sum');
  }
  if (total > BUDGET) throw Error('Application exceeds 2 GiB');
}

function directory(dir, create) {
  if (create) fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const info = fs.lstatSync(dir, { throwIfNoEntry: false });
  if (!info && !create) return false;
  if (!info.isDirectory() || info.isSymbolicLink() || path.relative(dir, fs.realpathSync.native(dir))) {
    throw Error('Expected an unlinked block directory');
  }
  return true;
}

function checked(file, size, hash) {
  const info = fs.lstatSync(file, { throwIfNoEntry: false });
  if (!info) return null;
  if (!info.isFile() || info.nlink !== 1 || info.size !== size) throw Error('Invalid block file ' + hash);
  const bytes = fs.readFileSync(file);
  if (bytes.length !== size || digest(bytes) !== hash) throw Error('Incorrect block digest ' + hash);
  return bytes;
}

// Only the trusted build process writes here, while holding the release lock.
function store(dir, hash, bytes) {
  const file = path.join(dir, hash + '.qsb');
  if (checked(file, bytes.length, hash)) return false;
  const temp = path.join(dir, '.' + randomUUID() + '.tmp');
  const fd = fs.openSync(temp, 'wx', 0o600);
  try {
    try {
      fs.writeFileSync(fd, bytes);
      fs.fsyncSync(fd);
    } finally { fs.closeSync(fd); }
    fs.renameSync(temp, file);
  } finally { fs.rmSync(temp, { force: true }); }
  return true;
}

function guard(bytes, tail = Buffer.alloc(0)) {
  // Check across both read and content boundaries, even with a disguised suffix.
  const text = tail.length ? Buffer.concat([tail, bytes]) : bytes;
  if (text.includes('-----BEGIN ') && /-----BEGIN (?:[A-Z0-9]+ ){0,3}PRIVATE KEY-----/.test(text.toString('latin1'))) {
    throw Error('Refusing private key material in an image resource');
  }
  return Buffer.from(text.subarray(-128));
}

function describe(file, size, save) {
  const fd = fs.openSync(file, 'r');
  const hash = createHash('sha256');
  const blocks = [];
  const buffer = Buffer.allocUnsafe(MAX);
  let bytes = 0, tail;
  try {
    while (bytes < size) {
      const limit = Math.min(size - bytes, MAX);
      let end = 0;
      while (end < limit) {
        const n = fs.readSync(fd, buffer, end, limit - end, bytes + end);
        if (!n) throw Error('Resource truncated during build');
        end += n;
      }
      // Gear is used only for partitioning. SHA-256 authenticates every block
      // and the whole ordered file under the signed release manifest.
      let roll = 0;
      if (end > MIN) {
        let i = MIN - 32;
        for (; i < end; i++) {
          roll = ((roll << 1) + gear[buffer[i]]) >>> 0;
          if (i + 1 >= MIN && !(roll & 0x3ffff)) { end = i + 1; break; }
        }
      }
      const chunk = buffer.subarray(0, end);
      tail = guard(chunk, tail);
      hash.update(chunk);
      const sha = digest(chunk);
      blocks.push([end, sha]);
      if (save) save(sha, chunk);
      bytes += end;
    }
    if (fs.fstatSync(fd).size !== size) throw Error('Resource changed during build');
  } finally { fs.closeSync(fd); }
  return { size, sha256: hash.digest('hex'), blocks };
}

function writer(dir, seed) {
  if (!dir) return;
  directory(dir, true);
  const base = seed && directory(seed, false);
  return (hash, bytes) => {
    if (base && checked(path.join(seed, hash + '.qsb'), bytes.length, hash)) return;
    store(dir, hash, bytes);
  };
}

function reader(dirs) {
  const roots = dirs.filter(dir => dir && directory(dir, false));
  return (size, hash) => {
    for (const root of roots) {
      const bytes = checked(path.join(root, hash + '.qsb'), size, hash);
      if (bytes) return bytes;
    }
    throw Error('Missing block ' + hash);
  };
}

function assemble(file, read, output) {
  const whole = createHash('sha256');
  for (const [size, hash] of file.blocks) {
    const bytes = read(size, hash);
    whole.update(bytes);
    output?.(bytes, hash);
  }
  if (whole.digest('hex') !== file.sha256) throw Error('Incorrect file digest');
}

function copy(image, dirs, dest) {
  if (image.format !== FORMAT) return null;
  const read = reader(dirs);
  if (dest) directory(dest, true);
  const result = { resourceBytes: 0, blocks: 0, writtenBytes: 0 };
  for (const [name, file] of image.entries) {
    if (name === image.page) continue;
    result.resourceBytes += file.size;
    assemble(file, read, (bytes, hash) => {
      result.blocks++;
      if (dest && store(dest, hash, bytes)) result.writtenBytes += bytes.length;
    });
  }
  return result;
}

module.exports = { FORMAT, MAX, BUDGET, digest, guard, validate, describe, writer, reader, assemble, copy };
