'use strict';
const {spawn}=require('node:child_process');
const path=require('node:path');
const {directory,settings,must}=require('../common.cjs');
const {context}=require('../diagnostics/journal.cjs');
const {createClock}=require('../bootstrap/clock.cjs');
const {preferences}=require('../bootstrap/policy.cjs');
const {controls}=require('../bootstrap/controls.cjs');
const {nativeDesktop}=require('../bootstrap/loader.cjs');
const {taskBridge}=require('../sdk/quietshift-native/task-bridge.cjs');

// Use the existing snapshot, idle/IME, focus, observation, recovery and
// in-flight job implementation. The durable decision now covers the whole set.
function updater(manager,signal,retry,release,track) {
  return async ({prepare,dispose,fallback})=>{
    let current=fallback,candidate;
    track(current);
    async function rollback() {
      const {trial}=manager.status();
      try {if(candidate) await dispose(candidate);}
      finally {
        candidate=null;
        if(trial && !manager.status().fatal) await unwind(trial);
      }
      return Boolean(trial);
    }
    async function unwind(trial) {
      await manager.rollback(trial.hash);
      release('quarantined',trial.version);
    }
    return {
      status:()=>({trialVersion:manager.status().trial?.version??null,highestVersion:manager.status().high}),
      run:fn=>fn(candidate??current),
      async beforeRestore(version) {
        const {trial}=manager.status();
        must(trial && trial.version===version,'恢复组件与试用版本不符。');
        await unwind(trial);
      },
      async check() {
        const r=await manager.stage({signal,retryAuthorization:retry()});
        if(r.status!=='trial') return r.status;
        release('selected',r.set.version);
        try {
          // The launcher consumes the separately verified immutable slot, not
          // a freshly copied executable with DLL search paths in the cache.
          candidate=await prepare(null,r.set.version);
          return 'activated';
        } catch(e) {await rollback();throw e;}
      },
      async confirm(version) {
        const {trial}=manager.status();
        if(!trial || trial.version!==version || !candidate) return false;
        await manager.confirm(trial.hash,true);
        release('activated',trial.version);
        const old=current;
        current=candidate;
        track(current);
        candidate=null;
        // A failure retiring the previous host cannot undo a durable commit.
        await dispose(old).catch(()=>{});
        return true;
      },
      rollback,
      async close() {
        try {if(candidate) await rollback();}
        finally {await dispose(current);}
      }
    };
  };
}

function environment(meta) {
  const env={QS_NATIVE_BOOT:JSON.stringify(meta)};
  for(const [k,v] of Object.entries(process.env)) {
    if(/^(path|pathext|windir|systemroot|systemdrive|userprofile|localappdata|appdata|programdata|temp|tmp|home|lang|lc_[a-z_]+|display|xauthority|wayland_display|xdg_runtime_dir|dbus_session_bus_address)$/i.test(k)) env[k]=v;
  }
  return env;
}

async function openComponentDesktop(root,options={}) {
  const config=settings(root);
  const home=context(root,options.home).home;
  const stop=new AbortController();
  let runtime,closing,retry=false,stopRequested=false;
  const report=e=>{try {Promise.resolve(options.onError?.(e)).catch(()=>{});} catch {}};
  const clock=createClock({store:preferences(root,options),source:options.source??config.url,
    jitter:options.checkJitter,onChange:options.onCheckSchedule,report,run:()=>runtime.app.check({signal:stop.signal})});
  const board={checks:clock.controls,manual:()=>clock.check().catch(report)};
  const bridge=taskBridge((options.checksUI??config.checksUI)?controls(board,options.tasks):options.tasks);
  const release=(type,version)=>{
    try {Promise.resolve(options.onRelease?.({type,version})).catch(report);} catch(e) {report(e);}
  };
  let host,engine;
  const manager=await require('./index.cjs').openComponents(root,{...options,
    async waitForIdle(signal) {
      const delay=require('node:timers/promises').setTimeout;
      for(;;) {
        signal.throwIfAborted();
        const snapshot=await host.peer.request('snapshot');
        if(snapshot?.busy!==true && !host.jobs.size) {
          must(snapshot && Object.hasOwn(snapshot,'state') && Object.hasOwn(snapshot,'bounds'),'无效的宿主快照。');
          return;
        }
        await delay(options.idlePollMs??90,undefined,{signal});
      }
    }
  },()=>engine?.()??require('../runtime.cjs'));
  function close() {
    if(!closing) {
      stop.abort();
      closing=(async()=>{
        await clock.close();
        try {await runtime?.app.close();}
        finally {try {await runtime?.finish();} finally {await manager.close();}}
      })();
    }
    return closing;
  }
  function requestClose() {
    stopRequested=true;
    if(runtime) setImmediate(()=>close().catch(report));
  }
  async function run(openDesktop,active) {
    engine=active;
    const first=manager.current();
    must(!first.legacy,'旧入口请先调用 openComponents 完成迁移。');
    if(first.components.some(c=>c.role==='service'))
      must(await options.services.health(first,null)===true,'已安装的后台服务健康检查失败。');
    if(options.coldHealth) must(await options.coldHealth(first)===true,'已安装的组件健康检查失败。');
    return openDesktop({baseVersion:first.version,baseFile:first.entry,intervalMs:0,
      cacheDir:directory(path.join(home,'components','windows')),
      initial:options.initial,timeoutMs:options.timeoutMs,jobTimeoutMs:options.jobTimeoutMs,
      observeMs:options.observeMs,idlePollMs:options.idlePollMs??90,
      openUpdater:updater(manager,stop.signal,()=>retry,release,slot=>{host=slot;}),
      onError:report,onPhase(s) {
        if(s.failed) requestClose();
        return options.onPhase?.(s);
      },
      onEvent(name,data,version) {
        if(name==='quit') requestClose();
        if(name==='task') bridge?.receive(data,version);
        return options.onEvent?.(name,data,version);
      },
      launch({version,folder}) {
        const info=manager.status();
        const set=info.trial??info.active;
        must(set?.version===version,'窗口与组件版本不符。');
        const meta={version,origin:version,idleTime:options.idleTime??1100,tasks:Boolean(bridge)};
        const env=environment(meta);
        // Only hints for an unprivileged process. The protected worker must
        // be resolved independently by the installed parent.
        env.QS_COMPONENT_RECEIPT=set.receipt;
        env.QS_COMPONENT_ROOT=set.root;
        const role=options.entryRole??set.launch;
        must(['app','launcher','supervisor','bootstrap'].includes(role),'不允许以宿主身份运行此组件。');
        const entry=set.components.find(c=>c.role===role)?.entry;
        must(entry,'安装策略要求的启动组件不存在。');
        const child=options.launch?options.launch({entry,set,folder,env}):
          spawn(entry,[],{cwd:folder,env,stdio:['pipe','pipe','inherit']});
        bridge?.attach(child,version);
        try {options.onHost?.({set,pid:child.pid});} catch(e) {report(e);}
        return child;
      }
    });
  }
  try {
    const idle=()=>manager.idle();
    try {runtime=await nativeDesktop(root,options,run,idle);}
    catch(e) {
      try {await manager.failedBoot();} catch {throw e;}
      report(e);
      runtime=await nativeDesktop(root,options,run,idle);
    }
    clock.start();
    if(stopRequested) requestClose();
    return Object.freeze({checks:clock.controls,sdk:runtime.sdk,close,check:clock.check,
      job:runtime.app.job,checkpoint:runtime.app.checkpoint,
      status:()=>({...runtime.app.status(),components:manager.status()}),
      async retryAuthorization() {
        must(!clock.controls.status().checking,'请等待当前检查完成。');
        retry=true;
        try {return await clock.check();}
        finally {retry=false;}
      }
    });
  } catch(error) {await close();throw error;}
}

module.exports={openComponentDesktop};
