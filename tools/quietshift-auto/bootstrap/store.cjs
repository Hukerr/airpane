'use strict';
const fs=require('node:fs'),path=require('node:path');
const {claim}=require('../sdk/quietshift/engine/owner.cjs');
const wire=require('../sdk/quietshift/engine/wire.cjs');
const {data,exists}=require('../sdk/support.cjs');
const {directory}=require('../common.cjs');
const {need,policy,version,trust,unpack,BUNDLED}=require('./format.cjs');
const {sdkInterval}=require('./sdk-clock.cjs');

function options(config,home,overrides={}) {
  const rule=policy(overrides.sdk??config.sdk);
  if (!rule.enabled) return {rule};
  const authority=trust(require('./trust.json'),config.publicKey);
  const interval=overrides.sdkInterval===undefined?sdkInterval(config.sdkInterval):sdkInterval(overrides.sdkInterval,true);
  const folder=path.resolve(home,'runtime-v1',authority.identity);
  return {rule,authority,interval,folder};
}

function ref(image) {return {hash:image.hash,version:image.version};}
function valid(row) {
  return row && /^[a-f0-9]{64}$/.test(row.hash) && typeof row.hash==='string' &&
    version(row.version).n>0;
}

async function open(opts) {
  const {folder,authority,rule}=opts;
  directory(folder);
  const unlock=await claim(folder);
  const index=path.join(folder,'state.json');
  const archive=id=>path.join(folder,id+'.qsu');
  const sessions=new Set();
  let state={format:1,current:null,previous:null,pending:null,trial:null,high:null,blocked:null};
  async function write(delta) {
    const next={...state,...delta};
    await wire.commit(index,Buffer.from(JSON.stringify(next)));
    state=next;
  }
  function gc() {
    const keep=new Set(Object.values(state).filter(v=>v?.hash).map(v=>v.hash));
    for(const item of fs.readdirSync(folder,{withFileTypes:true})) {
      const name=path.join(folder,item.name);
      if(item.isFile() && /^[a-f0-9]{64}\.qsu$/.test(item.name) && !keep.has(item.name.slice(0,64)))
        fs.unlinkSync(name);
      if (item.isDirectory() && /^\.boot-[a-zA-Z0-9]{6}$/.test(item.name) && !sessions.has(name))
        fs.rmSync(name,{recursive:true,force:true,maxRetries:3});
    }
  }
  try {
    if (exists(index)) {
      const saved=JSON.parse(data(index,4096));
      need(saved.format===1,'state');
      for(const k of ['current','previous','pending','trial','high','blocked']) {
        need(saved[k]===null || valid(saved[k]),'state reference');
        state[k]=saved[k];
      }
      for(const row of [state.current,state.previous,state.pending,state.trial,state.blocked]) {
        if (row) need(state.high && version(row.version).n<=version(state.high.version).n,'state order');
      }
    }
    // A trial is written before any code is loaded. If the process disappeared
    // in that window its version must never run again.
    const interrupted=state.trial;
    if(interrupted) await reject();
    try { gc(); } catch { /* cleanup is retried at next launch */ }
    return {interrupted,stage,begin,accept,reject,read,extract,discard,close,
      defer:()=>write({trial:null}),
      info:()=>structuredClone(state)};
  } catch(e) {await unlock();throw e;}

  function read(row) {
    need(valid(row),'reference');
    return readArchive(opts,row);
  }

  async function stage(raw) {
    const image=(opts.unpack??unpack)(raw,authority);
    if(image.version===BUNDLED) {
      // Cache a verified seed solely for conditional GET. Never load it over
      // the built-in runtime or lower an existing watermark.
      if(state.high?.version===image.version) need(state.high.hash===image.hash,'same version, different bytes');
      if(!state.high) {
        await wire.commit(archive(image.hash),raw);
        await write({high:ref(image)});
      }
      return {type:'unchanged',version:BUNDLED};
    }
    if(!rule.accepts(image.version)) return {type:'incompatible',version:image.version};
    if(state.high) {
      const high=version(state.high.version).n;
      if(image.n<high) return {type:'older',version:image.version};
      if(image.n===high) {
        need(image.hash===state.high.hash,'same version, different bytes');
        return {type:state.blocked?.hash===image.hash?'quarantined':'unchanged',version:image.version};
      }
    }
    need(!state.trial,'trial in progress');
    await wire.commit(archive(image.hash),raw);
    const pending=ref(image);
    read(pending);
    await write({pending,high:pending});
    try { gc(); } catch { /* only collect unreferenced releases */ }
    return {type:'staged',version:image.version};
  }

  async function begin(row) {
    need(!state.trial && (state.pending?.hash===row.hash || state.current?.hash===row.hash ||
      state.previous?.hash===row.hash) && rule.accepts(row.version),'candidate');
    await write({trial:row});
  }
  async function reject() {
    const row=state.trial;
    const delta={blocked:row,trial:null};
    if(state.pending?.hash===row.hash) delta.pending=null;
    if(state.current?.hash===row.hash) {
      delta.current=state.previous;delta.previous=null;
    } else if(state.previous?.hash===row.hash) delta.previous=null;
    await write(delta);
  }
  async function accept() {
    const row=state.trial;
    if(state.pending?.hash===row.hash) {
      await write({current:row,previous:state.current,pending:null,trial:null});
    } else await write({trial:null});
  }
  function extract(image) {
    const work=materialize(folder,image);
    sessions.add(work);
    return work;
  }
  function discard(work) {
    if (!sessions.delete(work)) return;
    try {fs.rmSync(work,{recursive:true,force:true,maxRetries:3});}catch { /* stale generation */ }
  }
  async function close() {
    for(const work of sessions) discard(work);
    await unlock();
  }
}

function readArchive(opts,row) {
  need(valid(row),'reference');
  const image=(opts.unpack??unpack)(data(path.join(opts.folder,row.hash+'.qsu'),4194304),opts.authority);
  need(image.version===row.version && image.hash===row.hash,'cache');
  return image;
}

function materialize(parent,image) {
  const work=fs.mkdtempSync(path.join(parent,'.boot-'));
  try {
    for(const [name,bytes] of image.files) {
      const file=path.join(work,name);
      fs.mkdirSync(path.dirname(file),{recursive:true,mode:0o700});
      fs.writeFileSync(file,bytes,{flag:'wx',mode:0o600});
    }
    return work;
  } catch(error) {
    fs.rmSync(work,{recursive:true,force:true,maxRetries:3});
    throw error;
  }
}

// A native process can hold the SDK writer lock for hours. A read-only
// consumer snapshots one committed, reverified archive. Never take pending
// or trial bytes and never run a previously extracted cache directory.
function confirmed(opts) {
  if(!opts.rule.enabled) return;
  const file=path.join(opts.folder,'state.json');
  if(!exists(file)) return;
  const s=JSON.parse(data(file,4096));
  need(s.format===1,'confirmed');
  for(const row of [s.current,s.previous]) {
    if(!row || !opts.rule.accepts(row.version) || row.hash===s.blocked?.hash || row.hash===s.trial?.hash) continue;
    need(valid(s.high) && valid(row) && (s.high.hash===row.hash && row.version===s.high.version ||
      version(s.high.version).n>version(row.version).n),'confirmed');
    try {return readArchive(opts,row);} catch { /* Try the previous committed archive. */ }
  }
}

function inspect(opts) {
  if(!opts.rule.enabled) return {policy:opts.rule.setting,bundled:BUNDLED,enabled:false};
  const file=path.join(opts.folder,'state.json');
  const info=exists(file)?JSON.parse(data(file,4096)):{};
  const fields={};
  for(const k of ['current','previous','pending','trial','high','blocked']) {
    fields[k]=info[k]&&valid(info[k])?info[k].version:null;
  }
  return {policy:opts.rule.setting,bundled:BUNDLED,enabled:true,...fields};
}

// Static tools can also audit an installation built from the preceding
// confirmed archive. Never trust filenames or an unpacked build directory.
function forAudit(opts,expected) {
  if(!opts.rule.enabled || !opts.rule.accepts(expected)) return;
  const state=JSON.parse(data(path.join(opts.folder,'state.json'),4096));
  const row=[state.current,state.previous].find(r=>r?.version===expected);
  if(!row || row.hash===state.blocked?.hash || row.hash===state.trial?.hash) return;
  return readArchive(opts,row);
}
module.exports={options,open,inspect,confirmed,forAudit,materialize};
