'use strict';
const {createPublicKey,createHash}=require('node:crypto');
const {decode,publicKeys,sourceKind}=require('../sdk/quietshift/engine/wire.cjs');
const path=require('node:path');

const FORMAT='quietshift/auto-runtime/1', ID='org.quietshift.auto.v1';
const DIGEST=bytes=>createHash('sha256').update(bytes).digest('hex');
const BUNDLED=require('../package.json').version;
const MODES=['off','compatible','patch'];

function need(ok,what) {
  if(!ok) throw Error('SDK '+what);
}

// 4 decimal places per minor/patch, RC 1..999, stable sorts last.
// Changes to ABI, major or the built-in trust root require a new installer.
function version(s) {
  const m=typeof s==='string' && /^(0|[1-9]\d{0,2})\.(0|[1-9]\d{0,3})\.(0|[1-9]\d{0,3})(?:-rc\.([1-9]\d{0,2}))?$/.exec(s);
  need(m && m[0]===s,'version');
  const [major,minor,patch,rc]=[+m[1],+m[2],+m[3],Number(m[4]||1000)];
  return {major,minor,patch,rc,n:((major*10000+minor)*10000+patch)*1000+rc};
}

function policy(setting='off') {
  const baseline=version(BUNDLED);
  const pin=MODES.includes(setting)?null:version(setting);
  if(pin) need(pin.major===baseline.major && pin.n>=baseline.n,'pin');
  function accepts(release) {
    const v=version(release);
    return setting!=='off' && v.major===baseline.major && v.n>baseline.n &&
      (pin ? v.n===pin.n : (setting!=='patch' || v.minor===baseline.minor) && v.rc===1000);
  }
  return Object.freeze({setting,accepts,enabled:setting!=='off' && setting!==BUNDLED});
}

function trust(config,appKey) {
  need(config.format==='quietshift/sdk-trust/1','trust');
  const source=config.source;
  need(typeof source==='string' && (path.isAbsolute(source) && !source.startsWith('//') ||
    sourceKind(source)==='https' && !source.includes('?') && new URL(source).href===source),'source');
  need(typeof config.publicKey==='string','key');
  const [key]=publicKeys(config.publicKey);
  need(key.export({type:'spki',format:'pem'})===config.publicKey &&
    (!appKey || !key.equals(createPublicKey(appKey))),'independent key');
  return Object.freeze({key,source,identity:DIGEST(config.publicKey).slice(0,20)});
}

// Only ordinary source files in a fresh private directory. No paths or hooks
// from the application feed, and never overwrite the installed bootstrap.
function entryName(name) {
  const segment=/^[a-z0-9_][a-z0-9_.-]{0,62}$/;
  need(typeof name==='string' && name.length<=150 &&
    (/^(sdk|diagnostics)\//.test(name) || ['runtime.cjs','common.cjs','native.cjs','package.json','LICENSE'].includes(name)) &&
    (name==='LICENSE' || /\.(?:cjs|js|json|py|ps1)$/.test(name)) &&
    name.split('/').every(k=>segment.test(k) && !k.endsWith('.') &&
      !/^(?:con|prn|aux|nul|com\d|lpt\d|node_modules)(?:\.|$)/.test(k) || k==='LICENSE' && name===k),'entry path');
}

function unpack(raw,authority) {
  return archive(raw,authority,ID,FORMAT,entryName);
}

function archive(raw,authority,id,format,checkName) {
  need(Buffer.isBuffer(raw) && raw.length<=4194304,'size');
  const signed=decode(raw,id,[authority.key]);
  const doc=JSON.parse(new TextDecoder('utf-8',{fatal:true}).decode(signed.body));
  need(doc?.format===format && doc.api===1 && version(doc.version).n===signed.version &&
    version(doc.version).major===version(BUNDLED).major && Array.isArray(doc.files) &&
    doc.files.length<=160,'compatibility');
  need(version(doc.node).rc===1000 && version(doc.node).n<=version(process.versions.node).n,'Node.js version');
  const files=new Map(), parents=new Set();
  for(const pair of doc.files) {
    need(Array.isArray(pair)&&pair.length===2,'entry');
    const [name,encoded]=pair;
    checkName(name);
    need(!files.has(name) && !parents.has(name) && typeof encoded==='string' && encoded.length<=1400000,'entry');
    for(let parent=path.posix.dirname(name);parent!=='.';parent=path.posix.dirname(parent)) {
      need(!files.has(parent),'overlapping entries');
      parents.add(parent);
    }
    const contents=Buffer.from(encoded,'base64');
    need(contents.toString('base64')===encoded,'encoding');
    files.set(name,contents);
  }
  for(const name of ['runtime.cjs','common.cjs','native.cjs','diagnostics/index.cjs',
    'sdk/quietshift-native/index.cjs','sdk/quietshift-electron/index.cjs','package.json']) need(files.has(name),'incomplete');
  const meta=JSON.parse(files.get('package.json'));
  need(meta.name==='quietshift-auto' && meta.version===doc.version && meta.private===true,'identity');
  return {version:doc.version,n:signed.version,hash:DIGEST(raw),files,raw};
}

module.exports={BUNDLED,ID,FORMAT,version,trust,policy,unpack,entryName,need,DIGEST,archive};
