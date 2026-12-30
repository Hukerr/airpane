'use strict';

const fs = require('node:fs/promises');
const path = require('node:path');
const { createHash } = require('node:crypto');
const { pipeline } = require('node:stream/promises');

// A .qsu can contain a complete single-file host, or (only in assetDir mode)
// a signed reference to one locally staged, content-addressed large artifact.
function descriptor(size, sha256) {
  if (!Number.isSafeInteger(size) || size <= 0 || !/^[a-f0-9]{64}$/.test(sha256)) {
    throw Error('Invalid desktop artifact');
  }
  return { format: 'quietshift/image/1', size, sha256 };
}

async function inspect(file) {
  const stat = await fs.stat(file);
  if (!stat.isFile()) throw Error('Not a regular file');
  const hash = createHash('sha256');
  const handle = await fs.open(file, 'r');
  try {
    for await (const chunk of handle.createReadStream()) hash.update(chunk);
  } finally { await handle.close(); }
  return descriptor(stat.size, hash.digest('hex'));
}

async function materialize(file, body, assetDir, maxBytes) {
  if (!assetDir) {
    if (!body.length || body.length > maxBytes) throw Error('Invalid host size');
    await fs.writeFile(file, body, { flag: 'wx', mode: 0o700 });
    return;
  }
  if (body.length > 512) throw Error('Oversized desktop reference');
  const spec = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(body));
  if (spec?.format !== 'quietshift/image/1' || typeof spec.sha256 !== 'string' ||
      spec.size > maxBytes) throw Error('Invalid desktop reference');
  const { size, sha256 } = descriptor(spec.size, spec.sha256);
  const input = path.join(assetDir, sha256 + '.blob');
  const stat = await fs.lstat(input);
  if (!stat.isFile() || stat.size !== size) throw Error('Incorrect artifact size');
  const hash = createHash('sha256');
  let count = 0;
  const streams = require('node:fs');
  await pipeline(streams.createReadStream(input), async function* (chunks) {
    for await (const chunk of chunks) {
      count += chunk.length;
      if (count > size) throw Error('Artifact grew');
      hash.update(chunk);
      yield chunk;
    }
  }, streams.createWriteStream(file, { flags: 'wx', mode: 0o700 }));
  if (count !== size || hash.digest('hex') !== sha256) throw Error('Incorrect artifact digest');
}

module.exports = { materialize, inspect };
