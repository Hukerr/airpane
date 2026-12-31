'use strict';
const path=require('node:path'),fs=require('node:fs');
const {data,directory,must,settings,wire,serial,releaseTag}=require('../common.cjs');
const {claim}=require('../sdk/quietshift/engine/owner.cjs');
const {context}=require('../diagnostics/journal.cjs');
const {FILE,decode,compare}=require('./manifest.cjs');
const {slots,view,ref}=require('./slots.cjs');
const machine=require('./machine.cjs');

async function openComponents(root,options={},engine) {
  root=path.resolve(root);
  const config=settings(root);
  must(!options.backup || typeof options.restore==='function','备份回调必须配套提供旧版恢复回调。');
  options={...options,gateSha256:options.gateSha256??machine.policy(root)};
  must(config.kind==='tauri' && ['win32','linux'].includes(process.platform),'需要 Windows 或 Linux 原生应用。');
  const source=options.source??new URL(FILE,config.url).href;
  must(wire.sourceKind(source)==='https' || path.isAbsolute(source),'组件源必须是 HTTPS 或绝对路径。');
  const home=directory(path.join(context(root,options.home).home,'components'));
  const unlock=await claim(home);
  const stop=new AbortController();
  let store,state,active,trial,base,flight,closing,legacy,fatal=false,last;
  const report=e=>{try {Promise.resolve(options.onError?.(e)).catch(()=>{});}catch{}};
  function update(patch) {
    const s={...state,...patch};
    store.save(s);
    state=s;
  }
  function status() {
    return Object.freeze({active:active?.set??legacy,trial:trial?.set??null,high:state.high?.version??null,
      refused:Boolean(state.refused),blocked:state.blocked??null,last,fatal});
  }
  function current() {return active?.set??legacy;}
  function run(fn) {
    if(closing || fatal) return Promise.reject(Error('组件管理器已关闭或需要恢复。'));
    if(flight) return Promise.reject(Error('组件事务正在进行。'));
    flight=Promise.resolve().then(fn).finally(()=>{flight=null;});
    return flight;
  }
  async function verifyRelease(record) {
    if(options.verifyRelease) must(await options.verifyRelease(Buffer.from(record.raw),record.tag)===true,
      '应用附加签名或信任策略校验失败。');
  }
  async function resolve(record) {
    await verifyRelease(record);
    const folder=store.check(record);
    must(!record.system || machine.ready(root,record),'缺少受保护组件。');
    const set=view(record,folder,machine.location(root,record));
    if(options.verifySet) must(await options.verifySet(set)===true,'组件原生签名或平台校验失败。');
    return {record,set};
  }
  const services=set=>Boolean(set?.components?.some(c=>c.role==='service'));
  function checkAdapter(next,old) {
    if(services(next)||services(old)) must(options.services && ['activate','restore','health'].every(
      method=>typeof options.services[method]==='function'),'后台服务需要可恢复的本地服务适配器。');
  }
  async function restore(next,why) {return restoreTo(current(),next,why);}
  async function restoreTo(old,next,why) {
    checkAdapter(next,old);
    if(services(next)||services(old)) must(await options.services.restore(old,next)===true,'后台服务恢复失败。');
    if(options.restore) must(await options.restore(old,next,why)===true,'旧版资源恢复失败。');
  }
  async function abortTrial(reason) {
    const row=trial;
    try {
      await restore(row.set,reason);
      update({trial:null,blocked:row.record.version});
      trial=null;
    } catch(error) {fatal=true;throw error;}
  }

  function summary(row) {
    // A missing candidate receipt must not make an intact prior installation
    // unbootable. Only metadata from verified receipts goes to recovery hooks.
    let components=[];
    try {components=store.read(row).components.map(({id,role,version})=>({id,role,version}));}
    catch(error) {report(error);}
    if(row.service && !components.some(c=>c.role==='service')) components.push({role:'service'});
    return {version:row.version,tag:releaseTag(row.version),components};
  }

  async function boot() {
    store=slots(root,home,config,options);
    const file=path.join(root,'component-base.qsu');
    if(fs.existsSync(file)) base=decode(data(file,16777216),config);
    if(options.legacyTag) {
      must(!base,'已有组件基线，请勿同时指定旧宿主版本。');
      const version=serial(options.legacyTag);
      legacy=Object.freeze({tag:releaseTag(version),version,legacy:true,components:[]});
    }
    must(base || legacy,'启动时必须提供安装包基线或已验证的旧版版本号。');
    state=store.load();
    if(base && state.high?.version===base.version) must(base.payload===state.high.payload,'相同版本的基线与本机记录不一致。');
    // Resolve the last committed set before any externally visible operation.
    // A damaged confirmed slot can be replaced only by an intact older set.
    for(const row of [state.active,state.previous]) {
      if(!row || row.version<(base?.version??legacy?.version??0)) continue;
      try {active=await resolve(store.read(row));break;} catch(error) {report(error);}
    }
    if(!active && base) {
      store.build(base,true);
      active=await resolve(base);
    }
    must(current(),'没有可启动的完整组件集合。');
    if(state.trial) {
      const interrupted=summary(state.trial);
      await restore(interrupted,'interrupted');
      update({trial:null,blocked:interrupted.version});
    }
    if(state.active && (state.active.version>current().version || !active && state.active.version===legacy?.version)) {
      await restore(summary(state.active),'damaged');
      update({active:ref(active?.record)??null,previous:null,blocked:state.active.version});
    }
    checkAdapter(current(),null);
    if(active && state.active?.hash!==active.record.hash) {
      const row=ref(active.record);
      update({active:row,previous:null,high:(state.high?.version??0)>row.version?state.high:row});
    }
  }

  async function failedBoot() {
    must(!trial && active,'试用中或尚未接入。');
    let prior;
    if(state.previous && state.previous.version>=(base?.version??legacy?.version??0)) {
      try {prior=await resolve(store.read(state.previous));} catch(e) {report(e);}
    }
    if(!prior && base && base.version<active.record.version) {
      store.build(base,true);
      prior=await resolve(base);
    }
    must(prior || legacy && legacy.version<=current().version,'无可恢复的已确认版本。');
    const failed=current();
    await restoreTo(prior?.set??legacy,failed,'startup');
    update({active:ref(prior?.record)??null,previous:null,blocked:failed.version});
    active=prior;
    return current();
  }

  function prepare(opts) {
    const stage=api=>stageWith(api,opts);
    return engine?stage(engine()):require('../bootstrap/loader.cjs').withComponents(root,options,stage);
  }
  async function stageWith(api,{retryAuthorization=false,signal}={}) {
    must(!trial,'必须先结束上一次试用。');
    signal=signal?AbortSignal.any([signal,stop.signal]):stop.signal;
    signal.throwIfAborted();
    const raw=await api.components.manifest(source,signal,options.timeoutMs??15000);
    const record=decode(raw,config);
    await verifyRelease(record);
    const {version,hash}=record;
    const high=state.high;
    if(high && version===high.version) must(hash===high.hash || (base?.version===version && base.payload===record.payload),
      '同一版本的组件清单不一致。');
    // A single-file bridge and its full package intentionally have the same
    // release tag. Only permit crossing formats once, never replacing a set.
    if(version<current().version || active && version===current().version || version<(high?.version??0))
      return {status:'unchanged'};
    if(version===state.blocked) return {status:'blocked'};
    const diff=active?compare(active.record,record):{changed:record.components.map(c=>c.id),removed:[],machine:!!record.system};
    const reviewed=await require('./review.cjs').review(api,config,record,active?.record,diff);
    const target=view(record,'','');
    const missing=record.system && !machine.ready(root,record);
    const migration=Boolean(options.migration && (!base && !active || missing && !options.installMachine && !options.gateSha256));
    if(!migration) checkAdapter(target,current());
    if(state.migrated && migration) return {status:'migrated'};
    if((missing || migration) && state.refused && !retryAuthorization) return {status:'declined'};
    if(migration) must(record.components.some(c=>c.role==='migration'),'此版本缺少迁移安装包。','MIGRATION_REQUIRED');
    if(missing && !migration && !options.installMachine) {
      must(options.gateSha256,'缺少可信安装入口，需要先迁移。','MIGRATION_REQUIRED');
      machine.gate(root,options.gateSha256);
    }
    if(!high || high.version<version) update({high:ref(record)});
    const retained=[active?.record];
    if(state.previous) {
      try {retained.push(store.read(state.previous));}catch(e){report(e);}
    }
    const stats=await store.receive(record,source,retained,signal,migration,api.components);
    last={...stats,sdk:reviewed.sdk,resources:reviewed.resources};
    signal.throwIfAborted();
    if(!migration) {
      store.build(record);
      if(missing && options.verifyMachine) {
        await machine.preflight(record,home,store.dirs,options.verifyMachine);
      }
    }
    if(options.waitForIdle && (missing || migration || options.backup || services(current()) || services(target))) {
      await options.waitForIdle(signal);
    }
    if(options.canSwitch && await options.canSwitch(current(),diff)!==true) return {status:'busy'};
    if(missing || migration) {
      signal.throwIfAborted();
      // Persist before invoking the OS so a crash or a dismissed prompt never
      // causes another background elevation attempt. Only explicit retry clears it.
      const beforeRequest=()=>{signal.throwIfAborted();update({refused:hash});};
      if(migration) {
        const ok=await machine.migrate(record,home,store.dirs,options.migration,beforeRequest);
        if(ok) update({migrated:hash,refused:null});
        return {status:ok?'migrated':'declined'};
      }
      beforeRequest();
      const ok=await machine.install(root,record,store.dirs,options);
      if(!ok) return {status:'declined'};
      must(machine.ready(root,record),'授权完成但机器组件尚未就绪。');
      update({refused:null});
    }
    const candidate=await resolve(record);
    signal.throwIfAborted();
    if(missing && options.waitForIdle) await options.waitForIdle(signal);
    if(options.canSwitch && missing && await options.canSwitch(current(),diff)!==true) return {status:'busy'};
    update({trial:{...ref(record),service:services(candidate.set)}});
    trial=candidate;
    try {
      if(options.backup) must(await options.backup(current(),candidate.set)===true,'备份未完成。');
      if(services(candidate.set)||services(current())) {
        must(await options.services.activate(candidate.set,current())===true,'新服务未就绪。');
      }
      signal.throwIfAborted();
      return {status:'trial',set:candidate.set,diff};
    } catch(error) {await abortTrial('prepare');throw error;}
  }

  async function confirm(hash,healthy) {
    must(trial && trial.set.hash===hash,'无效的试用确认。');
    stop.signal.throwIfAborted();
    must(healthy===true,'需要明确的健康确认。');
    const candidate=await resolve(trial.record);
    if(services(candidate.set)||services(current())) {
      must(await options.services.health(candidate.set,current())===true,'后台服务健康检查失败。');
    }
    if(options.health) must(await options.health(candidate.set,current())===true,'组件健康检查失败。');
    stop.signal.throwIfAborted();
    update({active:{...ref(candidate.record),service:services(candidate.set)},previous:state.active,trial:null,blocked:null});
    active=candidate;
    trial=null;
    return current();
  }
  async function change(activate,opts) {
    must(typeof activate==='function' && typeof options.restore==='function','自动交接需要激活和恢复回调。');
    const result=await prepare(opts);
    if(result.status!=='trial') return result;
    try {
      const healthy=await activate(trial.set,current(),result.diff);
      const set=await confirm(trial.set.hash,healthy);
      return {status:'activated',set,diff:result.diff};
    } catch(error) {await abortTrial('health');throw error;}
  }
  function close() {
    if(!closing) {
      stop.abort();
      closing=(async()=>{
        try {
          await flight?.catch(()=>{});
          if(trial && !fatal) await abortTrial('closed');
        } finally {await unlock();}
      })();
    }
    return closing;
  }
  try {await boot();} catch(error) {await unlock();throw error;}
  return Object.freeze({current,status,close,idle:()=>!trial&&!flight&&!fatal&&!closing,failedBoot:()=>run(failedBoot),
    stage:opts=>run(()=>prepare(opts)),
    confirm:(hash,healthy)=>run(()=>confirm(hash,healthy)),
    rollback:hash=>run(async()=>{
      must(trial && trial.set.hash===hash,'无效的试用回退。');
      await abortTrial('health');
      return current();
    }),
    update:(activate,opts)=>run(()=>change(activate,opts))
  });
}

module.exports={openComponents,windowsInstaller:require('./windows.cjs').windowsInstaller,
  openComponentDesktop:(...args)=>require('./desktop.cjs').openComponentDesktop(...args)};
