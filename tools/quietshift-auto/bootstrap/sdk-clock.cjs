'use strict';
const {must}=require('../common.cjs');
const {monitor}=require('./clock.cjs');
const {duration}=require('./policy.cjs');

const DEFAULT='1h';

// Only the developer's installation and the trusted launcher supply this value.
// The SDK never reads the application's per-user preferences.
function sdkInterval(value=DEFAULT,legacy=false) {
  let ms;
  try {ms=duration(value,legacy);}
  catch {throw Error('SDK 检查间隔须为 1 秒至 168 小时的整数时长，例如 30s、5m 或 1h。');}
  must(ms>0,'SDK 检查间隔必须为正。要关闭 SDK 更新请将 sdk 设为 off。');
  return ms;
}

function createSDKClock({source,interval,run,pending,report},test={}) {
  const {set=setTimeout,clear=clearTimeout,watch=monitor}=test;
  let timer,stopWatch,flight,started=false,closed=false;
  let detected=true,override=null,restored=false,failed=false;
  const online=()=>override??detected;
  function cancel() {
    clear(timer);
    timer=undefined;
  }
  function schedule(immediate=false) {
    cancel();
    if(!started || closed || flight) return;
    // A verified candidate can still take over offline. Waiting for an idle
    // application must not issue another GET or wait a full network interval.
    const local=pending();
    if(!local && !online()) return;
    timer=set(()=>check().catch(error=>{if(!closed)report(error);}),
      local?500:immediate?0:interval);
    timer.unref?.();
  }
  function check() {
    if(closed || !started) return Promise.reject(Error('SDK closed'));
    if(!flight) {
      cancel();
      restored=false;
      flight=Promise.resolve().then(run).then(()=>{
        failed=false;
      },error=>{
        failed=true;
        throw error;
      }).finally(()=>{
        flight=null;
        schedule(restored && failed);
      });
    }
    return flight;
  }
  function connection(value,host,changed=false) {
    const was=online();
    if(host) override=value;
    else detected=value;
    if(closed || !started) return;
    if(was===online() && !(changed && failed && override===null)) return;
    if(flight && online()) restored=true;
    schedule(true);
  }
  function start() {
    must(!started && !closed,'SDK clock already started');
    stopWatch=watch(source,(value,changed)=>connection(value,false,changed));
    started=true;
    schedule(true);
  }
  function setOnline(value) {
    must(!closed && (typeof value==='boolean'||value===null),'请传入 true、false 或 null。');
    connection(value,true);
  }
  function close() {
    if(!closed) {
      closed=true;
      cancel();
      stopWatch?.();
    }
    return flight?.catch(()=>{});
  }
  return {start,check,setOnline,close,checking:()=>Boolean(flight)};
}

module.exports={DEFAULT,sdkInterval,createSDKClock};
