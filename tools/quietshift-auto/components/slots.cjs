'use strict';
const path=require('node:path'),fs=require('node:fs');
const {randomUUID}=require('node:crypto');
const {directory,data,plain,wire,sha,must}=require('../common.cjs');
const {createTransfer,cachePath}=require('../sdk/quietshift-native/transfer.cjs');
const blocks=require('../sdk/quietshift-native/blocks.cjs');
const {decode,executable}=require('./manifest.cjs');

const ref=r=>r && ({hash:r.hash,version:r.version,payload:r.payload});
const hashPattern=/^[a-f0-9]{64}$/;
function validateRef(r) {
  must(r && typeof r.hash==='string' && hashPattern.test(r.hash) &&
    typeof r.payload==='string' && hashPattern.test(r.payload),'组件记录损坏。');
  wire.validateVersion(r.version);
}

function sync(folder) {
  if(process.platform==='win32') return; // individual files are flushed before rename
  const fd=fs.openSync(folder,'r');
  try {fs.fsyncSync(fd);} finally {fs.closeSync(fd);}
}

function checkedDir(dir) {
  const s=fs.lstatSync(dir);
  must(s.isDirectory() && !s.isSymbolicLink() && !path.relative(dir,fs.realpathSync.native(dir)),
    '禁止组件目录经过链接。');
  return dir;
}

function verify(folder,files) {
  checkedDir(folder);
  const expected=new Map(files.map(f=>[f.name,f]));
  const parents=new Set();
  for(const name of expected.keys()) {
    for(let p=path.posix.dirname(name);p!=='.';p=path.posix.dirname(p)) parents.add(p);
  }
  function walk(dir,prefix) {
    for(const row of fs.readdirSync(dir,{withFileTypes:true})) {
      const name=prefix+row.name,file=path.join(dir,row.name);
      if(row.isDirectory() && parents.delete(name)) {walk(checkedDir(file),name+'/');continue;}
      const f=expected.get(name);
      must(f && row.isFile() && plain(file,blocks.BUDGET).size===f.size,'组件目录存在未知或损坏的文件。');
      const stat=blocks.describe(file,f.size);
      must(stat.sha256===f.sha256,'组件文件摘要不一致。');
      if(f.exec && process.platform!=='win32') fs.accessSync(file,fs.constants.X_OK);
      expected.delete(name);
    }
  }
  walk(folder,'');
  must(!expected.size && !parents.size,'缺少组件文件。');
}

function files(record,scope) {
  const specs=new Map(record.image.entries);
  return record.components.filter(c=>(c.role==='migration'?'migration':c.scope)===scope)
    .flatMap(c=>c.files.map((name,i)=>({...specs.get(name),name,exec:i===0 && executable(c.role)})));
}
function create(folder,items,dirs) {
  const read=blocks.reader(dirs);
  for(const f of items) {
    const file=path.join(folder,f.name);
    fs.mkdirSync(path.dirname(file),{recursive:true,mode:0o700});
    const fd=fs.openSync(file,'wx',f.exec?0o700:0o600);
    try {
      blocks.assemble(f,read,bytes=>fs.writeFileSync(fd,bytes));
      fs.fsyncSync(fd);
    } finally {fs.closeSync(fd);}
    sync(path.dirname(file));
  }
  verify(folder,items);
  sync(folder);
}

function seedMachine(folder,record) {
  if(!record.system) return;
  const dest=directory(path.join(folder,'component-machine',record.system.digest));
  create(dest,files(record,'machine'),[path.join(folder,'component-base.blocks')]);
}

function slots(root,home,config,options) {
  const dir=directory(path.join(home,'sets')),base=path.join(root,'component-base');
  const dirs=[cachePath(home),base+'.blocks'];
  function location(row) {
    validateRef(row);
    return path.join(dir,row.hash);
  }
  function read(row) {
    const folder=checkedDir(location(row));
    const record=decode(data(path.join(folder,'receipt.qsu'),16777216),config);
    must(record.version===row.version && record.hash===row.hash && record.payload===row.payload,'安装记录与签名不一致。');
    return record;
  }
  function check(record) {
    const folder=path.join(checkedDir(location(record)),'app');
    verify(folder,files(record,'user'));
    return folder;
  }
  function build(record,repairSeed=false) {
    const final=location(record);
    if(fs.lstatSync(final,{throwIfNoEntry:false})) {
      try {check(read(record));return;}
      catch(error) {
        // Only the installation seed may be rebuilt on cold start. Never
        // overwrite a running slot or remove an unknown directory.
        if(!repairSeed) throw error;
        checkedDir(final);
        fs.renameSync(final,path.join(dir,'.damaged-'+randomUUID()));
      }
    }
    const temp=fs.mkdtempSync(path.join(dir,'.staging-'));
    try {
      create(directory(path.join(temp,'app')),files(record,'user'),dirs);
      fs.writeFileSync(path.join(temp,'receipt.qsu'),record.raw,{flag:'wx',flush:true,mode:0o600});
      sync(temp);
      fs.renameSync(temp,final);
      sync(dir);
    } finally {fs.rmSync(temp,{recursive:true,force:true,maxRetries:3});}
    check(read(record));
  }

  async function receive(record,source,retained,signal,migrationOnly=false) {
    const selected=new Set(files(record,'migration').map(f=>f.name));
    const entries=record.image.entries.filter(([name])=>selected.has(name)===migrationOnly);
    must(entries.length,'没有兼容的迁移安装包。');
    const entry=migrationOnly?entries[0][0]:record.image.entry;
    const image={...record.image,entries,entry};
    let stats;
    function report(e) {try {options.onError?.(e);} catch {}}
    const transfer=createTransfer({baseFile:base,report,onProgress:s=>{
      stats=s;
      return options.onProgress?.(s);
    }});
    await transfer(Buffer.from(JSON.stringify(image)),{
      cacheDir:home,version:record.version,source,offline:false,signal,timeoutMs:options.timeoutMs??15000,
      fetchBlock:require('./https.cjs').fetchBlock,begin:async()=>{},probe:async()=>signal.throwIfAborted(),
      retained:async()=>retained.filter(Boolean).map(r=>({body:r.imageBytes,version:r.version}))
    });
    return stats;
  }

  const stateFile=path.join(home,'sets.json');
  function load() {
    const empty={format:1,id:config.id,high:null,active:null,previous:null,trial:null,refused:null};
    if(!fs.lstatSync(stateFile,{throwIfNoEntry:false})) return empty;
    const s=JSON.parse(data(stateFile,4096));
    must(s?.format===1 && s.id===config.id && (s.refused===null || hashPattern.test(s.refused)),
      '本地组件记录无效。');
    must((s.migrated===undefined || typeof s.migrated==='string' && hashPattern.test(s.migrated)) &&
      (s.blocked==null || Number.isSafeInteger(s.blocked) && s.blocked>0 && s.blocked<=s.high?.version),
      '本地安装或恢复记录损坏。');
    for(const r of [s.high,s.active,s.previous,s.trial]) if(r!==null) {
      validateRef(r);
      must(r.version<=s.high.version,'组件记录顺序异常。');
    }
    must(!s.previous || s.active && s.previous.version<s.active.version,'备用组件版本无效。');
    must(!s.trial || s.high.hash===s.trial.hash && s.trial.version>(s.active?.version??0),'试用记录不完整。');
    return s;
  }

  function save(state) {
    // Once the rename is visible the decision is final. Never tell the live
    // host to roll back a decision already visible to the next process.
    const temp=path.join(home,'.sets-'+randomUUID());
    try {
      fs.writeFileSync(temp,JSON.stringify(state),{flag:'wx',mode:0o600,flush:true});
      fs.renameSync(temp,stateFile);
    } finally {fs.rmSync(temp,{force:true});}
    try {sync(home);} catch(error) {try {options.onError?.(error);} catch {}}
  }
  return {dirs,read,build,check,receive,load,save};
}

function view(record,user,machine) {
  const components=record.components.filter(c=>c.role!=='migration').map(c=>{
    const root=c.scope==='machine'?machine:user;
    const paths=c.files.map(f=>path.join(root,f));
    return Object.freeze({id:c.id,version:c.version,role:c.role,scope:c.scope,entry:paths[0],files:Object.freeze(paths)});
  });
  return Object.freeze({version:record.version,tag:record.tag,hash:record.hash,launch:record.launch,
    entry:components.find(c=>c.role==='app').entry,root:user,
    machineRoot:machine||null,receipt:path.join(path.dirname(user),'receipt.qsu'),components:Object.freeze(components)});
}

module.exports={slots,ref,checkedDir,files,create,verify,view,seedMachine};
