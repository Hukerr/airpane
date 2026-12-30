'use strict';
const fs=require('node:fs');
const path=require('node:path');
const os=require('node:os');
const {randomUUID}=require('node:crypto');
const {releaseTag,sha,directory,data,settings}=require('../common.cjs');
const {reasons,stages,outcomes,locations,diagnose}=require('./reason.cjs');

const SDK=require('../package.json').version, MAX=60, DAY=86400000;
const filePattern=/^\d{13}-[a-f0-9]{12}\.json$/;
const homeRoot=()=>path.join(process.env.LOCALAPPDATA||path.join(os.homedir(),'.local','share'),'QuietShift','Auto');
function context(root,home) {
  let config;
  try { config=settings(root); } catch { /* Invalid config gets an isolated startup log. */ }
  const name=config?'app-'+config.id+'-'+sha(config.publicKey+config.target).slice(0,12):
    'setup-'+sha(path.resolve(root)).slice(0,12);
  const folder=path.resolve(home||path.join(homeRoot(),name));
  return {home:folder,folder:path.join(folder,'diagnostics'),framework:config?.kind??'unknown'};
}

function list(folder) {
  if (!fs.existsSync(folder)) return [];
  directory(folder);
  return fs.readdirSync(folder).filter(f=>filePattern.test(f)).sort().reverse();
}
function read(folder,file) {
  if (!filePattern.test(file)) throw Error('诊断编号无效。');
  const row=JSON.parse(data(path.join(folder,file),32768));
  if (row?.format!==1 || row.id+'.json'!==file) throw Error('日志不完整。');
  return row;
}
function latest(folder,id) {
  if (id!==undefined) return read(folder,id+'.json');
  for(const file of list(folder)) {
    try {return read(folder,file);} catch { /* Skip truncated or linked records. */ }
  }
  throw Error('尚无失败日志。');
}
function save(folder,row,allowPrompt) {
  directory(folder);
  const files=list(folder);
  let lastPrompt=0;
  if (allowPrompt) {
    for (const file of files.slice(0,MAX)) {
      if (Number(file.slice(0,13)) < Date.now()-DAY) break;
      try {
        const old=read(folder,file);
        if (old.key===row.key && Number.isSafeInteger(old.lastPrompt) && old.lastPrompt<=Date.now()) {
          lastPrompt=Math.max(lastPrompt,old.lastPrompt);
          if (Date.now()-lastPrompt<DAY) break;
        }
      } catch { /* Never follow or interpret an invalid file. */ }
    }
  }
  row.prompted=allowPrompt && Date.now()-lastPrompt>=DAY;
  row.lastPrompt=row.prompted?Date.now():lastPrompt;
  const file=path.join(folder,row.id+'.json');
  fs.writeFileSync(file,JSON.stringify(row,null,2)+'\n',{flag:'wx',mode:0o600,flush:true});
  for (const name of files.slice(MAX-1)) {
    try {
      const old=path.join(folder,name);
      if(fs.lstatSync(old).isFile()) fs.unlinkSync(old);
    } catch { /* Retention must never interrupt an upgrade. */ }
  }
  return file;
}
const tag=n=>Number.isSafeInteger(n) && n>0?releaseTag(n):null;
const phaseNames={preparing:'prepare',waiting:'prepare',switching:'switch',observing:'health',recovering:'recover'};

function journal({folder,framework}, {ask,onDiagnostic,inSDKTrial}={}) {
  const history=[], seen=new WeakSet(), repeats=new Map();
  let stage='configuration', current=null, transfer, trial, busy=false;
  function event(name,version) {
    history.push({at:new Date().toISOString(),event:name,version:tag(version)});
    if (history.length>14) history.shift();
  }
  function step(value) {
    stage=value;
    event(value);
  }
  function progress(v) {
    transfer=v;
    if (v.phase!=='receiving') event(v.phase,v.version);
  }
  function phase(s) {
    event(s.phase,s.version);
    if (s.phase==='idle') {
      current=s.version;
      stage='check';
    }
    if (s.phase==='failed') stage=trial?.recovering?'recover':'running';
    if (s.phase==='closed') stage='close';
    if (trial && phaseNames[s.phase]) {
      // The desktop goes back to idle before the channel reports a failed
      // trial. Preserve its failing stage and previous confirmed version.
      if (s.phase==='recovering') trial.recovering=true;
      else trial.stage=phaseNames[s.phase];
    }
  }
  function release(e) {
    event(e.type,e.version);
    if (e.type==='selected') trial={version:e.version,from:current,stage:'prepare'};
    if (e.type==='quarantined' && trial?.version===e.version) trial.rejected=true;
    if (e.type==='activated' || e.type==='superseded') {
      if (trial?.version===e.version) trial=null;
    }
    if (transfer?.version===e.version && ['queued','superseded'].includes(e.type)) transfer=null;
  }
  function failed(error,source) {
    if (stage==='close' || error?.name==='AbortError') return;
    if (error && typeof error==='object') {
      if (seen.has(error)) return;
      seen.add(error);
    }
    const attempt=trial?.rejected?trial:null;
    if (attempt) trial=null;
    const interrupted=transfer?.phase==='interrupted'?transfer:null;
    if (interrupted) transfer=null;
    let where=attempt?.stage??(interrupted?'download':source==='check'?'check':stage);
    const reason=diagnose(error,where);
    if (where==='check') {
      if (['SIGNATURE','IDENTITY','RELEASE','IMAGE'].includes(reason.reason)) where='verify';
      else if (['HTTP_BLOCK','INTEGRITY'].includes(reason.reason)) where='download';
    }
    const outcome=source==='sdk'?'rejected':source==='command'?'unfinished':stage==='running'||stage==='recover'?'failed':
      attempt && current===attempt.from ? (attempt.recovering?'restored':'kept') :
      source==='startup' ? 'stopped':current && !attempt?'rejected':'unknown';
    const from=tag(attempt?.from??current);
    const to=tag(attempt?.version??interrupted?.version);
    const key=sha(JSON.stringify([where,from,to,outcome,reason])).slice(0,24);
    const now=Date.now();
    if (now-(repeats.get(key)??0)<60000) return;
    if (repeats.size>128) repeats.clear();
    repeats.set(key,now);
    const row={format:1,sdk:SDK,id:now+'-'+randomUUID().replaceAll('-','').slice(0,12),at:new Date(now).toISOString(),key,
      framework,platform:process.platform,arch:process.arch,node:process.versions.node,
      from,to,where,stage:stages[where],outcome,result:outcomes[outcome],...reason,
      summary:reasons[reason.reason][0],advice:reasons[reason.reason][1],frames:locations(error),
      history:[...history]};
    if (interrupted) {
      const {totalBytes,verifiedBytes,downloadedBytes,reusedBytes,requests}=interrupted;
      row.transfer={totalBytes,verifiedBytes,downloadedBytes,reusedBytes,requests};
    }
    let file=null;
    const canAsk=Boolean(ask)&&!busy && where!=='sdk' && !inSDKTrial?.();
    try { file=save(folder,row,canAsk); }
    catch { row.prompted=canAsk; }
    if (row.prompted) {
      busy=true;
      // No awaits in the release/rollback path. A dismissed prompt, a missing
      // GUI, a full disk or an unavailable GitHub must not break the updater.
      Promise.resolve().then(()=>ask(structuredClone(row),file)).catch(()=>{}).finally(()=>{busy=false;});
    }
    if (onDiagnostic) {
      try { Promise.resolve(onDiagnostic({file,record:structuredClone(row)})).catch(()=>{}); }
      catch { /* optional observer */ }
    }
    return {file,record:row};
  }
  return {step,progress,phase,release,
    error(error,source) {
      try { return failed(error,source); } catch { /* A third-party Error can even throw from getters. */ }
    }};
}
module.exports={journal,context,latest,list,MAX,SDK};
