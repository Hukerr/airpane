'use strict';
const path = require('node:path');
const fs = require('node:fs');
const os = require('node:os');
const crypto = require('node:crypto');
const {claim} = require('./sdk/quietshift/engine/owner.cjs');
const {init, project} = require('./sdk/project.cjs');
const {save,fresh,exists} = require('./sdk/support.cjs');
const install=require('./bootstrap/install.cjs');
const tools=require('./tools/index.cjs');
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
function setup(root, source, {kind,entry,files,id,key,sdk:setting,sdkInterval,interval,checksUI,tools:range}={}) {
  root = fs.realpathSync.native(root);
  const repo = source?.startsWith('https://') ? null : repoName(source);
  const url = repo ? address(repo) : source;
  must(wire.sourceKind(url)==='https' && new URL(url).href === url && !url.includes('?') &&
    url.endsWith('/'+RELEASE),'请指定 owner/repo 或完整的 HTTPS 更新地址。');
  install.checked({sdkInterval},setting);
  if (interval!==undefined) duration(interval);
  must(checksUI===undefined || typeof checksUI==='boolean','checksUI 需要布尔值。');
  const configFile = fresh(path.join(root,CONFIG));
  const toolPolicy=range!==undefined?tools.configuration(range):null;
  const toolsFile=toolPolicy && fresh(path.join(root,require('./tools/format.cjs').CONFIG));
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
  if(toolPolicy) require('./tools/format.cjs').options(range,config.publicKey);
  save(configFile,config);
  if(toolPolicy) save(toolsFile,toolPolicy);
  if (repo) save(workflow,data(path.join(__dirname,'workflow.yml')).toString().replace('__RUNNER__',runner));
  return {id:doc.id,target:platform,url,keyFile:file,workflow:repo ? '.github/workflows/quietshift.yml' : null};
}

// Sign the exact image that the established QuietShift desktop SDK verifies.
// Build in isolation first. No application module runs inside the signing process.
function prepare(root,tag,folder,keyFile,seed=false,selected) {
  root = fs.realpathSync.native(root);
  const version = serial(tag);
  const config = settings(root);
  const {doc} = project(root);
  must(['id','mode','kind'].every(k=>doc[k] === config[k]),'应用身份已变化，请不要混用通道。');
  const engine = require(sdk(doc.kind)+'/image.cjs');
  const blockDir = path.join(folder,'blocks');
  const {kind,entry,page,hooks,files} = doc;
  const describe=selected?.describe(root,kind==='electron'?files.filter(name=>name!==page):files);
  const payload = engine.packApp(kind === 'electron'
    ? {root,main:entry,page,hooks,files:files.filter(s=>s!==hooks),version,transfer:'blocks',blockDir,describe}
    : {root,framework:kind,entry,files,version,blockDir,describe});
  const key = loadKey(root,config,keyFile);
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

// Existing projects stay on latest.qsu. Opt-in projects advance only the
// component pointer unless a final bridge or portable projection is requested.
function plan(root) {
  const groups=require('./components/manifest.cjs');
  return exists(path.join(root,groups.SPEC)) ? {...groups,name:groups.FILE} : {name:RELEASE,prepare,next};
}

// Check both signatures and monotonic histories before changing either pointer.
function decisions(mode,build,read) {
  const groups=require('./components/manifest.cjs');
  const grouped=mode.name===groups.FILE;
  const priorGroup=read(groups.FILE);
  const priorSingle=read(RELEASE);
  if(build.portable) {
    groups.verifyPair(build.raw,build.legacy.raw,build.config);
    if(priorSingle && priorGroup) groups.verifyPair(priorGroup,priorSingle,build.config);
  }
  // A missing build input must not silently put a modern host on the old
  // single-file channel. An out-of-order job may still be safely ignored.
  if(!grouped && priorGroup) {
    if(groups.decode(priorGroup,build.config).version>build.record.version) return {status:'older',list:[]};
    must(false,'已启用多组件发布，请恢复 quietshift.components.json。');
  }
  if(grouped && priorSingle && verified(priorSingle,build.config).version>build.record.version)
    return {status:'older',list:[]};
  const active=mode.next(grouped?priorGroup:priorSingle,build);
  const list=[{name:mode.name,status:active,raw:build.raw}];
  if(build.legacy) list.push({name:RELEASE,status:next(priorSingle,build.legacy),raw:build.legacy.raw});
  const status=list.some(p=>p.status==='older')?'older':
    list.some(p=>p.status==='published')?'published':'unchanged';
  return {status,list};
}

async function replacePointer(file,bytes) {
  for(let i=0; ;i++) {
    try {await wire.commit(file,bytes);return;}
    catch(e) {
      if(process.platform!=='win32' || i===6 || !['EPERM','EBUSY','EACCES'].includes(e.code)) throw e;
      await require('node:timers/promises').setTimeout(15*2**i);
    }
  }
}

// Local staging only. Unlike a Git tree, a filesystem has no two-name commit.
// Remove the legacy pointer while switching generations. The only recovery
// input is a pair of signed offers, never an operation or destination path.
const journal='.quietshift-pair';
async function recoverPair(feed,config) {
  const pending=path.join(feed,journal);
  if(!exists(pending)) return;
  directory(pending);
  const groups=require('./components/manifest.cjs');
  const raw=data(path.join(pending,groups.FILE),16<<20);
  const old=data(path.join(pending,RELEASE),16<<20);
  const record=groups.verifyPair(raw,old,config);
  require('./sdk/quietshift-native/blocks.cjs').copy(record.image,[path.join(feed,'blocks')]);
  const latest=path.join(feed,RELEASE),target=path.join(feed,groups.FILE);
  if(exists(latest)) must(next(data(latest,16<<20),{config,record,raw:old})!=='older','待恢复版本过旧。');
  if(exists(target)) must(groups.next(data(target,16<<20),{config,record,raw})!=='older','待恢复版本过旧。');
  // A crash after both commits but before retiring the journal needs no writes.
  if(!exists(latest)||!exists(target)||!data(target,16<<20).equals(raw)||!data(latest,16<<20).equals(old)) {
    fs.rmSync(latest,{force:true});
    await replacePointer(target,raw);
    await replacePointer(latest,old);
  }
  retire(feed);
}
function retire(feed) {
  const dir=path.join(feed,'.finished-'+crypto.randomUUID());
  fs.renameSync(path.join(feed,journal),dir);
  for(const file of [RELEASE,'components.qsu']) fs.unlinkSync(path.join(dir,file));
  fs.rmdirSync(dir);
}
async function pair(feed,build) {
  const dir=path.join(build.folder,'pair');
  fs.mkdirSync(dir);
  const latest=path.join(feed,RELEASE),target=path.join(feed,build.name);
  const before=f=>exists(f)?data(f,16<<20):null;
  const single=before(latest),set=before(target);
  for(const item of [[RELEASE,build.legacy.raw],[build.name,build.raw]])
    fs.writeFileSync(path.join(dir,item[0]),item[1],{flag:'wx',flush:true});
  fs.renameSync(dir,path.join(feed,journal));
  try {
    fs.rmSync(latest,{force:true});
    await replacePointer(target,build.raw);
    await replacePointer(latest,build.legacy.raw);
  } catch(error) {
    // Keep the journal if restoration itself cannot finish.
    if(set) await replacePointer(target,set);
    else fs.rmSync(target,{force:true});
    if(single) await replacePointer(latest,single);
    retire(feed);
    throw error;
  }
  retire(feed);
}

async function release(root,tag,output,key) {
  const selected=tools.select(root);
  const feed = directory(path.resolve(output));
  const unlock = await claim(feed);
  let tmp;
  try {
    tmp = fs.mkdtempSync(path.join(feed,'.build-'));
    const mode=plan(root);
    const build = mode.prepare(root,tag,tmp,key,false,selected);
    await recoverPair(feed,build.config);
    const {status,list}=decisions(mode,build,name=>{
      const file=path.join(feed,name);
      return exists(file)?data(file,16777216):null;
    });
    if (status !== 'older') {
      const codec = require(sdk(build.config.kind)+'/blocks.cjs');
      const doc = build.record.image??JSON.parse(build.record.body);
      codec.copy(doc,[path.join(tmp,'blocks')],path.join(feed,'blocks'));
      if(build.record.image) codec.copy(mode.decode(build.raw,build.config).image,[path.join(feed,'blocks')]);
      else verified(build.raw,build.config,path.join(feed,'blocks'));
      if(build.legacy) {
        if(!build.portable) codec.copy(build.legacy.image,[path.join(tmp,'blocks')],path.join(feed,'blocks'));
        verified(build.legacy.raw,build.config,path.join(feed,'blocks'));
      }
      if(build.portable && status==='published') await pair(feed,build);
      else for(const item of list) if(item.status==='published') {
        await replacePointer(path.join(feed,item.name),item.raw);
      }
    }
    return tools.result(selected,{status,tag:build.record.tag,sha256:build.record.hash,legacySha256:build.legacy?.record.hash});
  } finally {
    try { if (tmp) fs.rmSync(tmp,{recursive:true,force:true,maxRetries:4}); }
    finally { await unlock(); }
  }
}

function bundle(root,tag,output,key) {
  const dest = fresh(output);
  const selected=tools.select(root);
  const tmp = fs.mkdtempSync(path.join(path.dirname(dest),'.auto-'));
  try {
    const build = plan(root).prepare(root,tag,tmp,key,true,selected);
    const grouped=Boolean(build.record.image);
    if(grouped) fs.writeFileSync(path.join(tmp,'component-base.qsu'),build.raw,{flag:'wx',flush:true});
    else {
      fs.renameSync(path.join(tmp,RELEASE),path.join(tmp,'base.qsu'));
      fs.writeFileSync(path.join(tmp,'base.qsapp'),build.record.body);
    }
    fs.renameSync(path.join(tmp,'blocks'),path.join(tmp,grouped?'component-base.blocks':'base.qsapp.blocks'));
    save(path.join(tmp,CONFIG),build.config);
    install.checked(build.config,build.config.sdk);
    if(build.config.checkInterval!==undefined) duration(build.config.checkInterval);
    must(build.config.checksUI===undefined || typeof build.config.checksUI==='boolean','checksUI 需要布尔值。');
    if(!tools.install(selected,tmp,build.config,grouped)) {
      install.copy(tmp);
      if(grouped) install.copyComponents(tmp);
    }
    if(grouped) require('./components/slots.cjs').seedMachine(tmp,build.record);
    fs.renameSync(tmp,dest);
    return tools.result(selected,{tag:build.record.tag,output:dest,entry:'start.cjs',sha256:build.record.hash});
  } finally {fs.rmSync(tmp,{recursive:true,force:true,maxRetries:5});}
}
module.exports = {setup,prepare,next,plan,decisions,bundle,release,loadKey,defaultKey};
