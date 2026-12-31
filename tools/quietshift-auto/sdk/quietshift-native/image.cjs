'use strict';

const fs = require('node:fs');
const path = require('node:path');
const blocks = require('./blocks.cjs');
const { validateVersion } = require('../quietshift/engine/wire.cjs');
const LIMIT = 16 * 1024 * 1024 - 256;

function check(ok, why) { if (!ok) throw Error(why); }

function names(framework, entry, files) {
  check(Array.isArray(files) && files.length > 0 && files.length <= 256 &&
    files.includes(entry) && typeof entry === 'string' &&
    (framework === 'python' && entry.endsWith('.py') ||
     framework === 'tauri' && (process.platform !== 'win32' || entry.toLowerCase().endsWith('.exe'))),
  'Expected a python .py or tauri executable entry and an explicit resource list');
  const seen = new Set(), parents = new Set();
  for (const name of files) {
    check(typeof name === 'string' && name.length <= 180 && name === name.normalize('NFC') &&
      !/\.(?:key|pem|p12|pfx|env|qsb|qsu|qsapp)$/i.test(name) &&
      name.split('/').every(part =>
        /^[\p{L}\p{N}_-][\p{L}\p{N}_. -]*$/u.test(part) && !/[ .]$/.test(part) &&
        !/^(?:con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])(?: *\.|$)|^node_modules$|^quietshift$/i.test(part)),
    'Unsafe native resource path');
    const id = name.toUpperCase().normalize('NFC');
    check(!seen.has(id) && !parents.has(id), 'Conflicting native paths');
    seen.add(id);
    for (let dir = path.posix.dirname(id); dir !== '.'; dir = path.posix.dirname(dir)) {
      check(!seen.has(dir), 'Conflicting native paths');
      parents.add(dir);
    }
  }
}

function packApp({ root = '.', framework, entry, files = [entry], blockDir, seedDir, version, describe = blocks.describe }) {
  validateVersion(version);
  names(framework, entry, files);
  const base = fs.realpathSync.native(root);
  let total = 0;
  const sources = files.map(name => {
    let file = base;
    for (const part of name.split('/')) {
      file = path.join(file, part);
      check(!fs.lstatSync(file).isSymbolicLink(), 'Refusing linked native resource');
    }
    const stat = fs.statSync(file);
    check(stat.isFile() && stat.nlink === 1 && (file !== path.join(base, entry) || stat.size > 0),
      'Expected unlinked files and a nonempty entry');
    total += stat.size;
    check(total <= blocks.BUDGET, 'Application exceeds 2 GiB');
    return [name, file, stat.size];
  });
  check(blockDir, 'Expected output block directory');
  const save = blocks.writer(blockDir, seedDir);
  const entries = sources.map(([name, file, size]) => [name, describe(file, size, save)]);
  const doc = { format: blocks.FORMAT, version, origin: version, framework, entry,
    os: process.platform, arch: process.arch, entries };
  const bytes = Buffer.from(JSON.stringify(doc));
  parseImage(bytes, version);
  return bytes;
}

function parseImage(bytes, version) {
  check(bytes.length <= LIMIT, 'Oversized native manifest');
  validateVersion(version);
  const doc = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(bytes));
  check(doc?.format === blocks.FORMAT && doc.version === version &&
    doc.os === process.platform && doc.arch === process.arch &&
    !Object.hasOwn(doc, 'page') && Array.isArray(doc.entries) &&
    doc.entries.every(row => Array.isArray(row) && row.length === 2),
  'Wrong native format, version or target');
  validateVersion(doc.origin);
  check(doc.origin <= version, 'Invalid original build number');
  names(doc.framework, doc.entry, doc.entries.map(([name]) => name));
  blocks.validate(doc);
  check(doc.entries.find(([name]) => name === doc.entry)[1].size > 0, 'Empty native entry');
  return doc;
}

function reissue(bytes, from, version) {
  validateVersion(version);
  check(from < version, 'Expected a newer release');
  const out = Buffer.from(JSON.stringify({ ...parseImage(bytes, from), version }));
  parseImage(out, version);
  return out;
}

function unpack(doc, folder, dirs) {
  const root = path.join(folder, 'app');
  fs.mkdirSync(root, { mode: 0o700 });
  const read = blocks.reader(dirs);
  for (const [name, spec] of doc.entries) {
    const file = path.join(root, name);
    fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
    const fd = fs.openSync(file, 'wx', name === doc.entry && doc.framework === 'tauri' ? 0o700 : 0o600);
    try { blocks.assemble(spec, read, buf => fs.writeFileSync(fd, buf)); }
    finally { fs.closeSync(fd); }
  }
  return path.join(root, doc.entry);
}

module.exports = { packApp, parseImage, reissue, unpack, names, LIMIT };
