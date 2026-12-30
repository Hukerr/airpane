'use strict';
const {need}=require('./format.cjs');
const {createClock}=require('./clock.cjs');

// One long-lived desktop, one polling clock. Only an idle channel may hand
// over. Both generations see a non-owning view of the very same target.
function switchboard(initial,onClosed,options) {
  let live,opening,desktop,params,checking,switching,closing;
  const clock=options && createClock({...options,run,report:error=>params.onError?.(error)});
  let stopped=false;
  async function attach(api) {
    const channel=await api.channel({...params,intervalMs:0},async controlled=>{
      if (!desktop) desktop=await opening(controlled);
      return Object.freeze({...desktop,close:async()=>{}});
    });
    try {
      need(channel && ['check','close','status'].every(k=>typeof channel[k]==='function') &&
        !channel.status().closed && desktop && !desktop.status().failed,'channel handshake');
      return channel;
    } catch(e) {await channel?.close?.();throw e;}
  }
  function idle() {
    if(stopped || !live || checking || switching) return false;
    const c=live.status(),s=desktop.status();
    return !c.checking && !c.closed && !c.queuedVersion && !c.attemptingVersion &&
      !s.failed && !s.closed && s.phase==='idle' && !s.updater.trialVersion;
  }
  function run() {
    if(stopped) return Promise.reject(Error('Release channel closed'));
    if(switching) return switching.catch(()=>{}).then(run);
    if(!checking) {
      checking=Promise.resolve().then(()=>live.check()).finally(()=>{checking=null;});
    }
    return checking;
  }
  function swap(api,confirm) {
    if(!idle()) return false;
    switching=(async()=>{
      const next=await attach(api);
      try {
        need(!stopped,'session ended');
        await confirm();
      } catch(e) {await next.close();throw e;}
      const old=live;
      live=next;
      await old.close().catch(params.onError);
      return true;
    })().finally(()=>{switching=null;});
    return switching;
  }
  async function close() {
    if(!closing) {
      stopped=true;
      const pending=clock?.close();
      closing=(async()=>{
        await switching?.catch(()=>{});
        try {await live?.close();}
        finally {
          try {await desktop?.close();}
          finally {await pending;await onClosed();}
        }
      })();
    }
    return closing;
  }
  async function open(opts,openTarget) {
    need(!params,'duplicate channel');
    params=opts;opening=openTarget;
    try {
      live=await attach(initial);
      clock?.start();
      return Object.freeze({target:desktop,check:clock?.check??run,close,status:()=>live.status()});
    } catch(e) {await close();throw e;}
  }
  return {open,swap,idle,close,checks:clock?.controls,
    manual:()=>{clock.check().catch(params.onError);},
    ready:()=>Boolean(!stopped && live && desktop && !live.status().closed)};
}
module.exports={switchboard};
