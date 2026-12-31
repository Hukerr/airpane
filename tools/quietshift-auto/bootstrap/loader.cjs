'use strict';
const path=require('node:path');
const {execFile}=require('node:child_process');
const {promisify}=require('node:util');
const {settings,data}=require('../common.cjs');
const {context,journal}=require('../diagnostics/journal.cjs');
const {readValidator,saveValidator}=require('../sdk/quietshift/engine/wire.cjs');
const store=require('./store.cjs');
const {need,BUNDLED}=require('./format.cjs');
const {load}=require('./probe.cjs');
const {switchboard}=require('./switch.cjs');
const {preferences,delayFor}=require('./policy.cjs');
const {controls}=require('./controls.cjs');
const {createSDKClock}=require('./sdk-clock.cjs');
const installed=path.join(__dirname,'..');
const base=()=>load(installed,BUNDLED);

async function probe(dir,version,signal) {
  const env={};
  for(const [name,value] of Object.entries(process.env)) {
    if(/^(systemroot|windir|systemdrive|temp|tmp|tmpdir|lang)$/i.test(name)) env[name]=value;
  }
  const result=await promisify(execFile)(process.execPath,[path.join(__dirname,'probe.cjs'),dir,version],
    {env,cwd:dir,signal,timeout:8000,killSignal:'SIGKILL',windowsHide:true,encoding:'utf8',maxBuffer:4096});
  need(result.stdout==='ready '+version,'probe');
}

async function fetchSDK(opts,cache,signal) {
  const {source}=opts.authority;
  const max=4194304;
  if(path.isAbsolute(source)) return data(source,max);
  const file=path.join(opts.folder,'source.etag');
  const high=cache.info().high;
  let etag;
  if(high) {
    try {etag=await readValidator(file,source,cache.read(high).raw);} catch { /* unconditional fetch */ }
  }
  const headers={'Accept-Encoding':'identity'};
  if(etag) headers['If-None-Match']=etag;
  const res=await fetch(source,{signal:AbortSignal.any([signal,AbortSignal.timeout(12000)]),
    headers,redirect:'error',cache:'no-store',credentials:'omit'});
  if(res.status===304 && etag) return null;
  const size=res.headers.get('content-length');
  if(res.status!==200 || !res.body || res.headers.has('content-range') ||
      (res.headers.get('content-encoding')||'identity').toLowerCase()!=='identity' ||
      size!==null && (!/^[0-9]+$/.test(size) || Number(size)>max)) {
    await res.body?.cancel();
    throw Error('SDK HTTP '+res.status);
  }
  const bytes=Buffer.allocUnsafe(size===null?max:Number(size));
  let n=0;
  for await(const chunk of res.body) {
    need(n+chunk.length<=bytes.length,'size');
    bytes.set(chunk,n);
    n+=chunk.length;
  }
  need(size===null || n===Number(size),'truncated');
  const raw=bytes.subarray(0,n);
  const tag=res.headers.get('etag');
  if(tag && /^(?:W\/)?"[!#-~]{0,512}"$/.test(tag)) {
    // Only bind a validator after signature verification and durable staging.
    return {raw,save:()=>saveValidator(file,source,raw,tag)};
  }
  return raw;
}

function scheduling(root,options,cfg) {
  const store=preferences(root,options);
  const ui=options.checksUI??cfg.checksUI??false;
  const jitter=options.checkJitter===undefined?0.1:options.checkJitter;
  need(typeof ui==='boolean','checksUI');
  delayFor(1,0,'normal',jitter);
  return {store,ui,jitter,source:options.source??cfg.url,onChange:options.onCheckSchedule};
}

// The installed clock owns the timer even while the signed runtime changes.
// Underlying runtimes only see the original numeric ABI and run in manual mode.
async function openWindow(root,options,api,board,schedule) {
  const tasks=schedule.ui?controls(board,options.tasks):options.tasks;
  const checkInterval=schedule.store.resolve('default').intervalMs || 900000;
  return api.openAuto(root,{...options,tasks,checkInterval,openAppChannel:board.open});
}

async function standalone(root,options,schedule) {
  const api=base();
  const board=switchboard(api,async()=>{},schedule);
  try {
    const app=await openWindow(root,options,api,board,schedule);
    if(Object.isFrozen(app)) return Object.freeze({...app,checks:board.checks});
    Object.defineProperty(app,'checks',{value:board.checks,enumerable:true});
    return app;
  } catch(error) {await board.close();throw error;}
}

function session(root,options) {
  const config=settings(root);
  const ctx=context(root,options.home);
  const opts=store.options(config,ctx.home,options);
  const {rule}=opts;
  const controller=new AbortController();
  const {signal}=controller;
  const log=journal(ctx,{onDiagnostic:options.onDiagnostic});
  let cache,board,clock,closing,active=base(),host=active.version,hotDir;

  function emit(type,version) {
    try {
      Promise.resolve(options.onSDK?.(Object.freeze({type,version}))).catch(()=>{});
    } catch { /* SDK observers must not control application availability. */ }
  }
  function report(error) {
    if(!signal.aborted) {
      log.step('sdk');
      log.error(error,'sdk');
      emit('error',active.version);
    }
  }
  function status() {
    const info=cache?.info();
    return Object.freeze({enabled:Boolean(cache),policy:rule.setting,bundled:BUNDLED,
      active:active.version,host,pending:info?.pending?.version??null,previous:info?.previous?.version??null,
      blocked:info?.blocked?.version??null,checking:clock?.checking()??false,closed:signal.aborted});
  }
  async function prepare() {
    if(!rule.enabled) return;
    try {
      cache=await store.open(opts);
      if(cache.interrupted) emit('recovered',cache.interrupted.version);
    } catch(error) {
      // A second supervisor must not race the SDK or application writer.
      if(error.message==='Cache directory already in use') throw error;
      report(error);
    }
  }
  async function get() {
    const result=await fetchSDK(opts,cache,signal);
    if(!result) return null;
    signal.throwIfAborted();
    const event=await cache.stage(result.raw??result);
    if(['staged','unchanged'].includes(event.type)) await result.save?.().catch(()=>{});
    emit(event.type,event.version);
    return event;
  }
  async function candidate(row,attempt,hot=false) {
    try {await cache.begin(row);}
    catch(error) {
      // If crash protection cannot be persisted, do not attempt the new code.
      report(error);
      return false;
    }
    let dir;
    try {
      dir=cache.extract(cache.read(row));
      await probe(dir,row.version,signal);
      signal.throwIfAborted();
      const api=load(dir,row.version);
      const value=await attempt(api);
      if(!value) {
        await cache.defer();
        cache.discard(dir);
        return false;
      }
      active=api;
      if(hot) {
        if(hotDir) cache.discard(hotDir);
        hotDir=dir;
      }
      emit('activated',row.version);
      return value;
    } catch(error) {
      if(dir) cache.discard(dir);
      try {
        if(signal.aborted) await cache.defer();
        else {
          await cache.reject();
          emit('rollback',row.version);
        }
      } catch(io) {
        // The durable trial marker stays set until recovery can commit it.
        // No further candidate runs in this session without a fresh begin().
        report(io);
      }
      report(error);
      return false;
    }
  }

  async function boot(run) {
    const info=cache?.info();
    for(const row of [info?.pending,info?.current,info?.previous]) {
      if(!row || !rule.accepts(row.version)) continue;
      const result=await candidate(row,async api=>{
        const app=await run(api);
        try {await cache.accept();}
        catch(error) {await app.close?.();throw error;}
        return app;
      });
      if(result) {host=active.version;return result;}
    }
    return run(active);
  }

  function pending() {
    const row=cache.info().pending;
    return Boolean(row && rule.accepts(row.version));
  }
  async function update() {
    if(!pending()) await get();
    if(pending() && board.idle())
      await candidate(cache.info().pending,api=>board.swap(api,cache.accept),true);
  }
  function finish() {
    if(!closing) {
      controller.abort();
      closing=(async()=>{
        await clock?.close();
        await cache?.close();
      })();
    }
    return closing;
  }
  async function start(schedule) {
    await prepare();
    if(!cache) return standalone(root,options,schedule);
    let attached=false;
    const app=await boot(async api=>{
      board=switchboard(api,async()=>{ if(attached) await finish(); },schedule);
      let target;
      try {
        // A downloaded runtime may fail while opening its first window. Do
        // not ask the user to diagnose an app outage before trying fallback.
        const launching=api===active?options:{...options,inSDKTrial:()=>!attached};
        target=await openWindow(root,launching,api,board,schedule);
        need(board.ready() && ['check','job','checkpoint','status','close'].every(name=>typeof target?.[name]==='function') &&
          target.status()?.phase==='idle' && !target.status().closed,'desktop health');
        return target;
      } catch(e) {
        // The runtime may throw after opening the real desktop but before
        // returning a handle. Its channel and window still belong to this board.
        try {await target?.close?.();} finally {await board.close();}
        throw e;
      }
    });
    attached=true;
    clock=createSDKClock({source:opts.authority.source,interval:opts.interval,run:update,pending,report});
    if(app.status().closed) await finish();
    else clock.start();
    const sdk=Object.freeze({status,check:()=>clock.check().then(status),setOnline:clock.setOnline});
    return Object.freeze({check:app.check.bind(app),job:app.job.bind(app),
      checkpoint:app.checkpoint.bind(app),status:app.status.bind(app),
      close:async()=>{try {await app.close();} finally {await finish();}},sdk,checks:board.checks});
  }

  async function inspect(current) {
    await prepare();
    // Network failures, a forged app release and an invalid app version
    // must never quarantine a working SDK. Verify the app independently.
    const raw=options.manifest??(await require('../common.cjs').wire.readSource(config.url,null,12000)).raw;
    const expected=await base().inspect(root,current,raw);
    if(cache && !options.cachedSDK) {
      try {await get();} catch(error) {report(error);}
    }
    const offer=await boot(async api=>{
      const value=await api.inspect(root,current,raw);
      need(Object.entries(expected).every(([k,v])=>value[k]===v),'native offer mismatch');
      return value;
    });
    return {...offer,sdk:active.version};
  }
  async function refresh() {
    await prepare();
    if(rule.enabled && !cache) throw Error('SDK cache unavailable');
    if(cache) {
      try {await get();} catch(error) {report(error);throw error;}
      await boot(async api=>api);
      const {blocked,high}=cache.info();
      if(blocked && blocked.hash===high?.hash && rule.accepts(blocked.version)) throw Error('SDK quarantined');
    }
    return status();
  }
  // Keep the live desktop and its jobs. Subsequent component transactions can
  // use a new review and transfer engine once the old transaction is complete.
  async function desktop(run,idle) {
    await prepare();
    if(!cache) return {app:await run(base().openDesktop),finish};
    const app=await boot(api=>run(api.openDesktop??base().openDesktop,()=>active));
    function ready() {
      const state=app.status();
      return idle() && !state.closed && !state.failed && state.phase==='idle';
    }
    async function hot() {
      if(!pending()) await get();
      if(pending() && ready()) await candidate(cache.info().pending,async api=>{
        need(api.components,'missing component engine');
        if(!ready()) return false;
        await cache.accept();
        return true;
      },true);
    }
    clock=createSDKClock({source:opts.authority.source,interval:opts.interval,run:hot,pending,report});
    clock.start();
    return {app,finish,sdk:Object.freeze({status,setOnline:clock.setOnline,check:()=>clock.check().then(status)})};
  }
  return {start,inspect,refresh,finish,desktop};
}

async function openAuto(root,options={}) {
  // Retain the installed diagnostic path for malformed application settings.
  let cfg;
  try {cfg=settings(root);} catch {return base().openAuto(root,options);}
  const schedule=scheduling(root,options,cfg);
  if((options.sdk??cfg.sdk??'off')==='off') return standalone(root,options,schedule);
  let app;
  try {app=session(root,options);}
  catch(error) {
    // Broken SDK preferences must fail closed for downloads, while leaving
    // the trusted local installation and the independent app feed usable.
    const log=journal(context(root,options.home),{onDiagnostic:options.onDiagnostic});
    log.step('sdk');log.error(error,'sdk');
    return standalone(root,options,schedule);
  }
  try {return await app.start(schedule);}
  catch(error) {await app.finish();throw error;}
}
async function inspect(root,current,options={}) {
  const app=session(root,options);
  try {return await app.inspect(current);}
  finally {await app.finish();}
}
async function refreshSDK(root,options={}) {
  const app=session(root,options);
  try {return await app.refresh();}
  finally {await app.finish();}
}
async function nativeDesktop(root,options,run,idle=()=>true) {
  let app;
  try {app=session(root,options);}
  catch {return {app:await run(base().openDesktop),finish:async()=>{}};}
  try {return await app.desktop(run,idle);}
  catch(error) {await app.finish();throw error;}
}
// Self-managed native clients use their own SDK clock and never fetch here.
// Fall back on failure to *load*, not on a policy veto or a failed operation.
async function withComponents(root,options,fn) {
  let sdk=base(),dir;
  try {
    const opts=store.options(settings(root),context(root,options.home).home,options);
    const image=store.confirmed(opts);
    if(image) {
      const parent=require('node:fs').realpathSync.native(require('node:os').tmpdir());
      dir=store.materialize(parent,image);
      await probe(dir,image.version);
      const api=load(dir,image.version);
      if(api.components) sdk=api;
    }
  } catch {
    try {options.onSDK?.(Object.freeze({type:'fallback',version:sdk.version}));} catch {}
  }
  try {return await fn(sdk);}
  finally {if(dir) require('node:fs').rmSync(dir,{recursive:true,force:true,maxRetries:3});}
}
module.exports={openAuto,inspect,refreshSDK,nativeDesktop,withComponents,fetchSDK};
