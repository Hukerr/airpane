'use strict';

// One signed, bounded image. No archive extraction library, executable stub,
// globbing, dependency discovery or path supplied by the transport.
const fs = require('node:fs');
const path = require('node:path');
const { TextDecoder } = require('node:util');

const blocks = require('./blocks.cjs');
const LIMIT = 16 * 1024 * 1024 - 256;
const FORMAT = 'quietshift/electron/1';
const decoder = new TextDecoder('utf-8', { fatal: true });

function fileName(name) {
  if (typeof name !== 'string' || name.length > 180 || name.split('/').some(part =>
    !/^[\p{L}\p{N}_-][\p{L}\p{N}_. -]*$/u.test(part) || /[. ]$/.test(part) ||
    /^(?:con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])(?: *\.|$)|\.asar$|^node_modules$/i.test(part))) {
    throw Error('Unsafe or unsupported image path');
  }
  return name;
}
function list(names, main, page) {
  if (!Array.isArray(names) || !names.length || names.length > 256 ||
      !names.includes(main) || !names.includes(page) || !/\.(?:cjs|js)$/.test(main) ||
      !/\.html$/.test(page)) throw Error('List the main script and HTML page explicitly');
  const files = new Set();
  const folders = new Set();
  for (const name of names) {
    const key = fileName(name).normalize('NFC').toUpperCase();
    if (files.has(key) || folders.has(key)) throw Error('Conflicting image paths');
    files.add(key);
    for (let d = path.posix.dirname(key); d !== '.'; d = path.posix.dirname(d)) {
      if (files.has(d)) throw Error('Conflicting image paths');
      folders.add(d);
    }
  }
}
function versionNumber(version) {
  if (!Number.isSafeInteger(version) || version < 1) throw Error('Use a positive integer release number');
}
function locate(root, name, max) {
  const base = fs.realpathSync.native(root);
  const file = path.join(base, fileName(name));
  let cursor = base;
  for (const part of name.split('/')) {
    cursor = path.join(cursor, part);
    if (fs.lstatSync(cursor).isSymbolicLink()) throw Error('Refusing linked resource');
  }
  const stat = fs.statSync(file);
  if (stat.nlink !== 1) throw Error('Refusing linked resource');
  if (!stat.isFile() || stat.size > max) throw Error('Invalid or oversized image resource');
  return { file, size: stat.size };
}

function injection(version) {
  return '<script src="./quietshift-hooks.js" data-version="' + version + '"></script>\n';
}

function compose(options, validateOnly = false) {
  const { root = '.', main, page = 'index.html', files, hooks, version,
    transfer = 'inline', blockDir, seedDir, describe = blocks.describe } = options;
  versionNumber(version);
  if (!['auto', 'inline', 'blocks'].includes(transfer)) throw Error('Invalid image transfer mode');
  const adapter = path.posix.join(path.posix.dirname(fileName(page)), 'quietshift-hooks.js');
  const names = [...files, adapter];
  list(names, main, page);
  let size = 0;
  const sources = names.map(name => {
    const input = fileName(name === adapter ? hooks : name);
    if (/\.(?:pem|key|p12|pfx|env|qsu|qsapp|qsb)$/i.test(input)) throw Error('Refusing secret or package resource');
    const source = locate(root, input, transfer === 'inline' ? LIMIT : blocks.BUDGET);
    size += source.size;
    return source;
  });
  if (size > blocks.BUDGET) throw Error('Application exceeds 2 GiB');
  const chunked = transfer === 'blocks' || (transfer === 'auto' && size > 8 * blocks.MAX);
  if (chunked && !validateOnly && !blockDir) throw Error('Provide blockDir for large applications');
  const save = chunked && !validateOnly ? blocks.writer(blockDir, seedDir) : null;
  let left = LIMIT;
  const entries = names.map((name, i) => {
    const { file, size } = sources[i];
    if (chunked && name !== page) return [name, describe(file, size, save)];
    if (size > left || (chunked && size > blocks.MAX)) throw Error('Oversized inline resource or HTML page');
    let raw = fs.readFileSync(file);
    blocks.guard(raw);
    if (name === page) {
      const html = decoder.decode(raw);
      if (html.match(/<\/body\s*>/gi)?.length !== 1) throw Error('Expected one closing body tag');
      raw = Buffer.from(html.replace(/<\/body\s*>/i, injection(version) + '</body>'));
    }
    const data = raw.toString('base64');
    left -= data.length;
    if (left < 0) throw Error('Image too large');
    return [name, data];
  });
  const image = { format: chunked ? blocks.FORMAT : FORMAT, version, main, page, entries };
  if (chunked) blocks.validate(image);
  const raw = Buffer.from(JSON.stringify(image));
  if (raw.length > LIMIT) throw Error('Image too large');
  return raw;
}

function packApp(options) { return compose(options); }
function validateApp(options) { compose(options, true); }

function parseImage(bytes, version) {
  if (bytes.length > LIMIT) throw Error('Image too large');
  const image = JSON.parse(decoder.decode(bytes));
  versionNumber(image?.version);
  const chunked = image.format === blocks.FORMAT;
  if ((!chunked && image.format !== FORMAT) || image.version !== version || !Array.isArray(image.entries)) {
    throw Error('Unexpected Electron image or release number');
  }
  const { main, page, entries } = image;
  list(entries.map(entry => entry?.[0]), main, page);
  for (const entry of entries) {
    if (!Array.isArray(entry) || entry.length !== 2) throw Error('Bad entry');
    if (chunked && entry[0] !== page) continue;
    if (typeof entry[1] !== 'string') throw Error('Bad entry');
    const encoded = entry[1];
    if (Buffer.from(encoded, 'base64').toString('base64') !== encoded) throw Error('Invalid resource encoding');
  }
  if (chunked) blocks.validate(image);
  return image;
}

// Reissue the exact former files with a new monotonic serial. Only the
// version-bearing tag generated by packApp may change inside an entry.
function reissue(bytes, previous, version) {
  versionNumber(version);
  const image = parseImage(bytes, previous);
  const page = image.entries.find(([name]) => name === image.page);
  const html = decoder.decode(Buffer.from(page[1], 'base64'));
  const marker = injection(previous) + '</body>';
  if (html.split(marker).length !== 2) throw Error('Cannot identify the generated hook');
  page[1] = Buffer.from(html.replace(marker, injection(version) + '</body>')).toString('base64');
  image.version = version;
  const result = Buffer.from(JSON.stringify(image));
  if (result.length > LIMIT) throw Error('Image too large');
  return result;
}

function unpack(file, folder, version, dirs = [file + '.blocks']) {
  const info = locate(path.dirname(file), path.basename(file), LIMIT);
  const image = parseImage(fs.readFileSync(info.file), version);
  const { main, page, entries } = image;
  const read = image.format === blocks.FORMAT && blocks.reader(dirs);
  const root = path.join(folder, 'app');
  fs.mkdirSync(root, { mode: 0o700 });
  for (const [name, value] of entries) {
    const output = path.join(root, name);
    fs.mkdirSync(path.dirname(output), { recursive: true, mode: 0o700 });
    const fd = fs.openSync(output, 'wx', 0o600);
    try {
      if (read && name !== page) blocks.assemble(value, read, bytes => fs.writeFileSync(fd, bytes));
      else fs.writeFileSync(fd, Buffer.from(value, 'base64'));
    } finally { fs.closeSync(fd); }
  }
  return { main: path.join(root, main), page: path.join(root, page) };
}

module.exports = { packApp, validateApp, unpack, parseImage, reissue };
