'use strict';
const path = require('node:path');
const fs = require('node:fs');
const os = require('node:os');
const crypto = require('node:crypto');
const {claim} = require('./sdk/quietshift/engine/owner.cjs');
const {init, project} = require('./sdk/project.cjs');
const {save,fresh,exists} = require('./sdk/support.cjs');
const install=require('./bootstrap/install.cjs');
const {duration}=require('./bootstrap/policy.cjs');
const {CONFIG,RELEASE,wire,data,sha,must,sdk,serial,repoName,address,target,settings,verified,directory} = require('./common.cjs');

function publicPart(key) {
  return crypto.createPublicKey(key).export({type:'spki',format:'pem'});
}
function defaultKey(id) {
  return path.join(os.homedir(),'.quietshift','auto-signing',id+'.pem');
}
function outside(root, name) {
  const relative = path.relative(root,name);
  return path.isAbsolute(relative) || relative === '..' || relative.startsWith('..'+path.sep);
}
function privateFile(root, file) {
  must(outside(root,file) && outside(root,fs.realpathSync.native(path.dirname(file))),
    '私钥必须保存在项目目录以外。');
  const key = crypto.createPrivateKey(data(file,8192));
  must(key.asymmetricKeyType === 'ed25519','需要 Ed25519 签名密钥。');
  return key;
}
function loadKey(root, config, file) {
  const secret = process.env.QUIETSHIFT_SIGNING_KEY;
  const key = file || !secret ? privateFile(root,path.resolve(file || defaultKey(config.id))) :
    crypto.createPrivateKey(secret);
  must(key.asymmetricKeyType === 'ed25519' && publicPart(key) === config.publicKey,
    '签名密钥与安装包公钥不匹配。');
  return key;
}
function setup(root, source, {kind,entry,files,id,key,sdk:setting,sdkInterval,interval,checksUI}={}) {
  root = fs.realpathSync.native(root);
  const repo = source?.startsWith('https://') ? null : repoName(source);
  const url = repo ? address(repo) : source;
  must(wire.sourceKind(url)==='https' && new URL(url).href === url && !url.includes('?') &&
    url.endsWith('/'+RELEASE),'请指定 owner/repo 或完整的 HTTPS 更新地址。');
  install.checked({sdkInterval},setting);
  if (interval!==undefined) duration(interval);
  must(checksUI===undefined || typeof checksUI==='boolean','checksUI 需要布尔值。');
  const configFile = fresh(path.join(root,CONFIG));
  let workflow;
  if (repo) {
    must(!path.relative(path.join(root,'quietshift-auto'),__dirname),
      '请把 quietshift-auto 文件夹放到仓库根目录并在根目录运行。');
    workflow = fresh(path.join(root,'.github/workflows/quietshift.yml'));
  }
  if (!exists(path.join(root,'quietshift.project.json'))) {
    const short = repo && 'app.'+repo.toLowerCase().replace('/','.');
    const inferred = short && short.length<=80 && !short.endsWith('.') ? short : null;
    init(root,{kind,entry,files,id:id || inferred || 'app.'+sha(url).slice(0,16)});
  }
  const {doc} = project(root);
  must((!id || doc.id === id) && (!kind || kind === doc.kind) && (!entry || doc.entry === entry),
    '请使用已有 quietshift.project.json 的项目 ID、平台和入口。');
  const platform = target(doc.kind);
  const runner = {electron:'ubuntu-latest','win32-x64':'windows-latest','linux-x64':'ubuntu-latest',
    'darwin-arm64':'macos-latest'}[platform];
  if (repo) must(runner, '当前目标需要自定义构建机。请使用静态 HTTPS 地址。');
  const file = path.resolve(key || defaultKey(doc.id));
  must(outside(root,file),'请把签名私钥放在仓库外。');
  directory(path.dirname(file));
  if (!exists(file)) {
    const pair = crypto.generateKeyPairSync('ed25519');
    save(file,pair.privateKey.export({type:'pkcs8',format:'pem'}));
  }
  const config = {format:'quietshift/auto/1',id:doc.id,kind:doc.kind,mode:doc.mode,target:platform,
    repository:repo,url,publicKey:publicPart(privateFile(root,file))};
  if (setting!==undefined) config.sdk=install.checked(config,setting);
  if(sdkInterval!==undefined) config.sdkInterval=sdkInterval;
  if(interval!==undefined) config.checkInterval=interval;
  if(checksUI) config.checksUI=true;
  save(configFile,config);
  if (repo) save(workflow,data(path.join(__dirname,'workflow.yml')).toString().replace('__RUNNER__',runner));
  return {id:doc.id,target:platform,url,keyFile:file,workflow:repo ? '.github/workflows/quietshift.yml' : null};
}

// Sign the exact image that the established QuietShift desktop SDK verifies.
// Build in isolation first. No application module runs inside the signing process.
function prepare(root,tag,folder,keyFile) {
  root = fs.realpathSync.native(root);
  const version = serial(tag);
  const config = settings(root);
  const key = loadKey(root,config,keyFile);
  const {doc} = project(root);
  must(['id','mode','kind'].every(k=>doc[k] === config[k]),'应用身份已变化，请不要混用通道。');
  const engine = require(sdk(doc.kind)+'/image.cjs');
  const blockDir = path.join(folder,'blocks');
  const {kind,entry,page,hooks,files} = doc;
  const payload = engine.packApp(kind === 'electron'
    ? {root,main:entry,page,hooks,files:files.filter(s=>s!==hooks),version,transfer:'blocks',blockDir}
    : {root,framework:kind,entry,files,version,blockDir});
  const raw = wire.encode(doc.id,version,payload,key);
  const record = verified(raw,config,blockDir);
  fs.writeFileSync(path.join(folder,RELEASE),raw,{flag:'wx'});
  return {config,record,folder,raw};
}

function next(old, build) {
  if (!old) return 'published';
  const previous = verified(old,build.config);
  if (previous.version > build.record.version) return 'older';
  if (previous.version < build.record.version) return 'published';
  must(old.equals(build.raw),'同一个标签已经签发过不同内容，请提升版本号。');
  return 'unchanged';
}

async function release(root,tag,output,key) {
  const feed = directory(path.resolve(output));
  const unlock = await claim(feed);
  let tmp;
  try {
    tmp = fs.mkdtempSync(path.join(feed,'.build-'));
    const build = prepare(root,tag,tmp,key);
    const latest = path.join(feed,RELEASE);
    const status = next(exists(latest) ? data(latest,16777216) : null,build);
    if (status !== 'older') {
      const codec = require(sdk(build.config.kind)+'/blocks.cjs');
      const doc = JSON.parse(build.record.body);
      codec.copy(doc,[path.join(tmp,'blocks')],path.join(feed,'blocks'));
      verified(build.raw,build.config,path.join(feed,'blocks'));
      if (status === 'published') {
        for (let i=0; ; i++) {
          try { await wire.commit(latest,build.raw); break; }
          catch (e) {
            if (process.platform!=='win32' || i===6 || !['EPERM','EBUSY','EACCES'].includes(e.code)) throw e;
            await require('node:timers/promises').setTimeout(15*2**i);
          }
        }
      }
    }
    return {status,tag:build.record.tag,sha256:build.record.hash};
  } finally {
    try { if (tmp) fs.rmSync(tmp,{recursive:true,force:true,maxRetries:4}); }
    finally { await unlock(); }
  }
}

function bundle(root,tag,output,key) {
  const dest = fresh(output);
  const tmp = fs.mkdtempSync(path.join(path.dirname(dest),'.auto-'));
  try {
    const build = prepare(root,tag,tmp,key);
    fs.renameSync(path.join(tmp,RELEASE),path.join(tmp,'base.qsu'));
    fs.renameSync(path.join(tmp,'blocks'),path.join(tmp,'base.qsapp.blocks'));
    fs.writeFileSync(path.join(tmp,'base.qsapp'),build.record.body);
    save(path.join(tmp,CONFIG),build.config);
    install.checked(build.config,build.config.sdk);
    if(build.config.checkInterval!==undefined) duration(build.config.checkInterval);
    must(build.config.checksUI===undefined || typeof build.config.checksUI==='boolean','checksUI 需要布尔值。');
    install.copy(tmp);
    fs.renameSync(tmp,dest);
    return {tag:build.record.tag,output:dest,entry:'start.cjs',sha256:build.record.hash};
  } finally {fs.rmSync(tmp,{recursive:true,force:true,maxRetries:5});}
}
module.exports = {setup,prepare,next,bundle,release,loadKey,defaultKey};
