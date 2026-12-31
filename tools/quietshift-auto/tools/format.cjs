'use strict';
const path=require('node:path');
const {entryName,trust,archive,need,policy,BUNDLED}=require('../bootstrap/format.cjs');
const files=require('./files.json');

const ID='org.quietshift.tools.v1',FORMAT='quietshift/auto-tools/1';
const CONFIG='quietshift.tools.json';
const required=[...files.bridge,...files.components,...files.native.map(n=>'native/'+n),
  'sdk/auto/components.cjs','tools/worker.cjs'];
function check(name) {
  if(typeof name==='string' && !/(?:^|\/)(?:con|prn|aux|nul|com\d|lpt\d|node_modules)(?:\.|$)/.test(name) &&
    name.length<=150 && (required.includes(name) ||
    /^(?:bootstrap|components|tools)\/[a-z][a-z0-9-]{0,57}\.cjs$/.test(name) ||
    /^native\/(?:acl\/)?[a-z][a-z0-9_]{0,57}\.(?:go|rs)$/.test(name))) return;
  entryName(name);
}
function unpack(raw,authority) {
  const image=archive(raw,authority,ID,FORMAT,check);
  need(required.every(n=>image.files.has(n)),'incomplete build tools');
  return image;
}

// A project may select a range, never a network endpoint or a signing key.
function options(setting,appKey,home=require('node:os').homedir()) {
  const rule=policy(setting);
  const pinned=require('../bootstrap/trust.json');
  const {source}=trust(pinned,appKey);
  need(source.endsWith('/auto-v1.qsu') || path.isAbsolute(source) && path.basename(source)==='auto-v1.qsu',
    'tools source');
  const authority=trust({...pinned,source:source.slice(0,-'auto-v1.qsu'.length)+'tools-v1.qsu'},appKey);
  const folder=path.join(home,'.quietshift','tools-v1',authority.identity);
  return {rule,authority,folder,unpack};
}
function exact(setting) {return !['off','patch','compatible',BUNDLED].includes(setting);}
function mayInstall(config,next) {
  if(!next) return false;
  return policy(config.sdk).accepts(next);
}
module.exports={ID,FORMAT,CONFIG,required,unpack,options,exact,mayInstall};
