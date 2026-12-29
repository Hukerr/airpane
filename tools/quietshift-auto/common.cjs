'use strict';
const path = require('node:path');
const fs = require('node:fs');
const {appId, must, data, json, sha, plain} = require('./sdk/support.cjs');
const wire = require('./sdk/quietshift/engine/wire.cjs');
const BRANCH = 'quietshift-updates';
const CONFIG = 'quietshift.auto.json';
const RELEASE = 'latest.qsu';
const sdk = kind => kind === 'electron' ? './sdk/quietshift-electron' : './sdk/quietshift-native';

function serial(tag) {
  must(typeof tag === 'string' && /^v?(?:0|[1-9]\d{0,3})(?:\.(?:0|[1-9]\d{0,5})){2}$/.test(tag),
    '请使用正式版本标签，例如 v1.2.3。');
  const [major, minor, patch] = tag.replace(/^v/, '').split('.').map(Number);
  const value = 1 + major * 1e12 + minor * 1e6 + patch;
  must(Number.isSafeInteger(value), '版本号超出范围。');
  return value;
}

function releaseTag(version) {
  wire.validateVersion(version);
  const n = version - 1;
  return 'v'+[Math.floor(n/1e12), Math.floor(n/1e6)%1e6, n%1e6].join('.');
}

function repoName(name) {
  must(typeof name === 'string' && /^[a-z\d][a-z\d-]{0,38}\/[a-z\d_.-]{1,100}$/i.test(name) &&
    !/^\.{1,2}$/.test(name.split('/')[1]) && !name.endsWith('.git'), '需要公开仓库名 owner/repo。');
  return name;
}

function address(repo) {
  return 'https://raw.githubusercontent.com/'+repoName(repo)+'/'+BRANCH+'/'+RELEASE;
}

function target(kind) {
  must(['python','tauri','electron'].includes(kind), '不支持此平台。');
  return kind === 'electron' ? 'electron' : process.platform+'-'+process.arch;
}

function settings(root) {
  const c = json(path.join(root,CONFIG));
  appId(c.id);
  must(c.format === 'quietshift/auto/1' && c.target === target(c.kind) &&
    (c.mode === 'standard' || (c.kind === 'python' && c.mode === 'assist')), '项目或目标平台不匹配。');
  must(typeof c.publicKey === 'string' &&
    wire.publicKeys(c.publicKey)[0].export({format:'pem',type:'spki'}) === c.publicKey, '签名公钥无效。');
  must(wire.sourceKind(c.url) === 'https' && c.url.endsWith('/'+RELEASE) &&
    new URL(c.url).href === c.url && !c.url.includes('?') &&
    (c.repository === null || c.url === address(c.repository)), '需要 HTTPS 地址，结尾为 /latest.qsu。');
  return c;
}

function verified(raw, config, blocks) {
  const {version,body} = wire.decode(raw, config.id, wire.publicKeys(config.publicKey));
  const doc = require(sdk(config.kind)+'/image.cjs').parseImage(body,version);
  must(config.kind === 'electron' || doc.framework === config.kind, '程序类型不匹配。');
  if (blocks) require(sdk(config.kind)+'/blocks.cjs').copy(doc, [blocks]);
  return {version,body,tag:releaseTag(version),hash:sha(raw)};
}

function directory(dir) {
  fs.mkdirSync(dir,{recursive:true,mode:0o700});
  must(fs.lstatSync(dir).isDirectory() && !path.relative(dir, fs.realpathSync.native(dir)), '请使用独立的真实目录。');
  return dir;
}

module.exports = {BRANCH,CONFIG,RELEASE,wire,data,json,sha,plain,must,sdk,serial,releaseTag,repoName,
  address,target,settings,verified,directory};
