'use strict';
const path=require('node:path');
const {latest,context,list,journal,SDK}=require('./journal.cjs');
const {ask,preview}=require('./issue.cjs');
const {interactive,dialog}=require('./prompt.cjs');

// Wrap the existing public observer API, leaving the pinned engine and
// release format untouched. No consent, credentials or raw events persist.
function begin(root,options) {
  const ctx=context(root,options.home);
  const log=journal(ctx,{ask:options.prompt!==false && interactive()?ask:null,
    inSDKTrial:options.inSDKTrial,onDiagnostic:options.onDiagnostic});
  function observer(name,record) {
    const fn=options[name];
    if (fn!==undefined && typeof fn!=='function') throw TypeError('Invalid '+name);
    return value=>{
      record(value);
      return fn?.(value);
    };
  }
  function callbacks() {
    return {onError:observer('onError',log.error),onProgress:observer('onProgress',log.progress),
      onPhase:observer('onPhase',log.phase),onRelease:observer('onRelease',log.release)};
  }
  function attach(app) {
    // A manual check rejects directly, bypassing the automatic poller's
    // onError. Preserve the rejection and avoid double-counting shared checks.
    const original=app.check.bind(app);
    const check=async (...args)=>{
      try { return await original(...args); }
      catch (e) {log.error(e,'check');throw e;}
    };
    if (Object.isFrozen(app)) return Object.freeze({...app,check});
    Object.defineProperty(app,'check',{configurable:true,writable:true,value:check});
    return app;
  }
  return {home:ctx.home,log,callbacks,attach};
}

async function command(root,[action,id,...extra],home) {
  if (extra.length || (action==='preview' && id)) throw Error('请检查诊断参数。');
  if (action==='preview') {
    // Try the UI without the ability to post a test report or open a URL.
    const row={sdk:SDK,platform:process.platform,arch:process.arch,framework:'tauri',
      node:process.versions.node,reason:'HOST_LOST',where:'health',type:'Error',exit:'17',
      from:'v1.2.0',to:'v1.2.1',outcome:'restored'};
    if (!interactive()) return {demo:true,...preview(row)};
    const choice=await dialog({mode:'ask',direct:true,repo:'Hukerr/QuietShift',demo:true,
      advice:'弹窗演示 · 本次只模拟选择，不联网、不写日志、不创建 Issue。',...preview(row)});
    return {demo:true,choice};
  }
  const {folder}=context(root,home);
  if (action==='logs') {
    const files=list(folder);
    return {folder,ids:files.map(f=>f.slice(0,-5)),record:files.length||id?latest(folder,id):null};
  }
  if (action!=='report') throw Error('请使用 logs、report 或 preview。');
  const row=latest(folder,id);
  if (!interactive()) return {status:'local',...preview(row)};
  return ask(row,path.join(folder,row.id+'.json'));
}
module.exports={begin,command};
