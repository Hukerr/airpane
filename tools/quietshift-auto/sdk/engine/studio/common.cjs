'use strict';
const crypto = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');

class Invalid extends Error {
  constructor(message, status = 400) { super(message); this.status = status; }
}
function ensure(ok, message, code) { if (!ok) throw new Invalid(message, code); }
const sha = bytes => crypto.createHash('sha256').update(bytes).digest('hex');
const token = (length = 16) => crypto.randomBytes(length).toString('hex');
const integer = (v, low = 1, high = Number.MAX_SAFE_INTEGER) =>
  Number.isSafeInteger(v) && v >= low && v <= high;
function label(value, max = 60, min = 1) {
  ensure(typeof value === 'string' && value.trim().length >= min && value.length <= max &&
    !/[\x00-\x08\x0b\x0c\x0e-\x1f\u202a-\u202e\u2066-\u2069]/u.test(value), '请检查名称或说明长度');
  return value.trim();
}
function fileName(name) {
  ensure(typeof name === 'string' && name.length <= 180 && name === name.normalize('NFC') &&
    !/\.(?:key|pem|crt|p12|pfx|env|qsb|qsu|qsapp|qsbak|studio\.json|sqlite)$/i.test(name) &&
    name.split('/').every(part => /^[\p{L}\p{N}_-][\p{L}\p{N}_. -]*$/u.test(part) && !/[ .]$/.test(part) &&
      !/^(?:con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³])(?: *\.|$)|^node_modules$|\.asar$/i.test(part)),
  '文件名不支持，或包含敏感文件。请仅选择程序所需资源。');
  return name;
}
function plain(file, max = 16777216) {
  const stat = fs.lstatSync(file);
  ensure(stat.isFile() && stat.nlink === 1 && stat.size <= max &&
    !path.relative(file, fs.realpathSync.native(file)), '不支持链接或过大文件');
  return fs.readFileSync(file);
}
function dir(folder) {
  fs.mkdirSync(folder, { recursive: true, mode: 0o700 });
  ensure(!path.relative(folder, fs.realpathSync.native(folder)) &&
    fs.lstatSync(folder).isDirectory(), '请使用无链接的独立工作目录');
  return folder;
}
module.exports = { Invalid, ensure, sha, token, integer, label, fileName, plain, dir };
