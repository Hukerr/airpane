'use strict';
const os=require('node:os');
const {must}=require('../common.cjs');
const {delayFor,preference,PRESETS}=require('./policy.cjs');

function notify(fn,value) {
  try {Promise.resolve(fn?.(value)).catch(()=>{});} catch { /* optional observer */ }
}

// Do not probe a third-party service for reachability. Adapter events are hints,
// never proof of connectivity. A failed request will retry even behind a VPN.
function links() {
  return Object.values(os.networkInterfaces()).flat().filter(row=>row && !row.internal)
    .map(row=>row.address).sort().join(',');
}

function monitor(source,changed,read=links) {
  if(!source?.startsWith('https://') ||
     ['localhost','[::1]','127.0.0.1'].includes(new URL(source).hostname)) return ()=>{};
  let last;
  function sample() {
    try {
      const current=read();
      if(current!==last) {
        const previous=last;
        last=current;
        changed(Boolean(current),Boolean(previous && current));
      }
    } catch { /* No interface info available. Keep the existing retry. */ }
  }
  sample();
  const timer=setInterval(sample,10000);
  timer.unref();
  return ()=>clearInterval(timer);
}

function createClock({store,run,report,onChange,jitter=0.1,source},test={}) {
  const {now=Date.now,set=setTimeout,clear=clearTimeout,random=Math.random,watch=monitor}=test;
  delayFor(1,0,'normal',jitter);
  let policy=store.resolve('default'),invalid=false;
  let started=false,closed=false,flight,timer,nextCheckAt=null,stopWatch,stopNetwork;
  let failures=0,lastCheckedAt=null,lastSuccessAt=null,network=null,override=null,reconnected=false;
  let writes=Promise.resolve();
  const online=()=>override??network??true;
  const allowed=()=>started && !closed && policy.enabled && online();
  function status() {
    // The new window can ask for its selection during the initial engage,
    // before its release channel (and the preference watcher) is ready.
    if(!started && !closed) reload();
    return Object.freeze({...policy,presets:PRESETS,invalid,online:online(),failures,
      lastCheckedAt,lastSuccessAt,nextCheckAt,checking:Boolean(flight),closed});
  }
  function emit() {notify(onChange,status());}
  function cancel() {
    clear(timer);
    timer=undefined;
    nextCheckAt=null;
  }
  function schedule(event='normal') {
    cancel();
    if(allowed() && !flight) {
      const delay=delayFor(policy.intervalMs,failures,event,jitter,random);
      const time=now();
      const anchor=event==='normal' && lastCheckedAt!==null && lastCheckedAt<=time ? lastCheckedAt : time;
      nextCheckAt=Math.max(time,anchor+delay);
      timer=set(()=>{
        if(allowed()) check().catch(error=>{if(!closed)notify(report,error);});
      },nextCheckAt-time);
      timer.unref?.();
    }
    emit();
  }
  // Merge automatic checks, manual clicks and online notifications into one
  // attempt. The newest policy determines the deadline after completion.
  function check() {
    if(closed || !started) return Promise.reject(Error('Release channel closed'));
    if(!flight) {
      cancel();
      reconnected=false;
      flight=Promise.resolve().then(run).then(value=>{
        failures=0;
        lastSuccessAt=now();
        return value;
      },error=>{
        ++failures;
        throw error;
      }).finally(()=>{
        lastCheckedAt=now();
        flight=null;
        if(!closed) schedule(reconnected && failures?'online':'normal');
      });
      emit();
    }
    return flight;
  }
  function connection(value,host,changed=false) {
    const was=online();
    if(host) override=value;
    else network=value;
    if(!started || closed) return;
    if(online()===was && !(changed && failures && override===null)) return;
    if(flight && online()) reconnected=true;
    schedule('online');
  }
  function setOnline(value) {
    must(!closed && (typeof value==='boolean'||value===null),'请传入 true、false 或 null。');
    connection(value,true);
    return status();
  }
  function reload(initial=false) {
    if(closed) return;
    let value,failed=false;
    try {value=store.read();}
    catch(error) {
      if(!invalid && started) notify(report,error);
      value='off';
      failed=true;
    }
    if(invalid===failed && value===policy.choice) return;
    invalid=failed;
    const previous=policy;
    policy=store.resolve(value);
    if(started && !initial) {
      if(policy.intervalMs!==previous.intervalMs)
        schedule(previous.enabled && lastCheckedAt!==null?'normal':'startup');
      else emit();
    }
  }
  async function choose(value) {
    must(!closed,'应用已关闭。');
    preference(value);
    const action=writes.then(async()=>{
      await store.save(value);
      reload();
      return status();
    });
    writes=action.catch(()=>{});
    return action;
  }
  function start() {
    must(!closed && !started,'重复启动自动检查。');
    try {stopWatch=store.watch(reload);} catch(error) {notify(report,error);}
    invalid=false;
    stopNetwork=watch(source,(value,changed)=>connection(value,false,changed));
    started=true;
    reload(true);
    schedule('startup');
  }
  function close() {
    if(!closed) {
      closed=true;
      cancel();
      stopNetwork?.();
      stopWatch?.();
    }
    return writes;
  }
  const controls=Object.freeze({status,set:choose,reset:()=>choose('default'),setOnline});
  return {controls,start,check,close};
}

module.exports={createClock,monitor};
