'use strict';
// Developer CLI only. Parse data, never require an installed or application module.
const fs=require('node:fs');
const path=require('node:path');
const {parseArgs}=require('node:util');
const {data,json,must,settings}=require('./common.cjs');
const {BUNDLED,policy,trust}=require('./bootstrap/format.cjs');
const {DEFAULT,sdkInterval}=require('./bootstrap/sdk-clock.cjs');
const app=require('./bootstrap/policy.cjs');

function describe(c) {
  const {setting,enabled}=policy(c.sdk);
  if(enabled) trust(require('./bootstrap/trust.json'),c.publicKey);
  const intervalMs=sdkInterval(c.sdkInterval);
  must(c.checksUI===undefined || typeof c.checksUI==='boolean','checksUI');
  return {
    sdk:{policy:setting,enabled,interval:c.sdkInterval??DEFAULT,intervalMs,
      source:c.sdkInterval===undefined?'default':'sdkInterval'},
    application:{intervalMs:app.duration(c.checkInterval===undefined?app.DEFAULT:c.checkInterval),
      checksUI:c.checksUI??false}
  };
}

// Explicitly supplied text only. Signals are review hints, never a runtime assertion.
const hints={
  SIX_HOUR_LITERAL:/\b(?:6\s*\*\s*(?:time\.Hour|3600|60\s*\*\s*60)|21_?600(?:_?000)?|6h)\b/,
  INTERVAL_TEXT:/SDK.{0,60}(?:小时|分钟|每隔|每\s*\d+|every\s+\d+)|(?:每|间隔|every\s+\d+).{0,40}SDK/i,
  INTERVAL_OVERRIDE:/\bsdkInterval\b|--sdk-interval/,
  NATIVE_PLAN:/--sdk-plan|\b(?:watch_sdk|WatchSDK)\s*\(/,
  CACHE_ONLY:/--cached-sdk|\b(?:inspect_cached|InspectCached)\s*\(/,
  SDK_REFRESH:/\b(?:RefreshSDK|refresh_sdk|refreshSDK)\s*\(/,
  BUNDLED_PIN:/\bbundled\b[^=\n]{0,40}=\s*["']\d+\.\d+\.\d+/i,
};
function inspectSource(root,name,index) {
  const file=path.resolve(root,name);
  const local=path.relative(root,file);
  must(local && !local.startsWith('..'+path.sep) && !path.isAbsolute(local) &&
    /\.(?:go|rs|[cm]?[jt]sx?|svelte|vue|py|html|ps1)$/i.test(local),'host');
  const lines=new TextDecoder('utf-8',{fatal:true}).decode(data(file,2*1024*1024)).split('\n');
  const signals=[];
  for(const [code,pattern] of Object.entries(hints)) {
    const line=lines.findIndex(s=>pattern.test(s));
    if(line>=0) signals.push({code,line:line+1});
  }
  return {argument:index+1,signals};
}

function checkInstall(dir,c,project,errors) {
  const dest=settings(dir);
  const info=describe(dest);
  const pkg=json(path.join(dir,'package.json'));
  const at=name=>path.join(dir,name);
  const same=name=>{
    try {return data(at(name)).equals(data(path.join(__dirname,name)));}
    catch {return false;}
  };
  if(pkg.name!=='quietshift-auto' || pkg.version!==BUNDLED) errors.push('TOOL_VERSION');
  if(['id','kind','target','mode','publicKey','url','repository'].some(k=>dest[k]!==c[k])) errors.push('IDENTITY');
  if(info.sdk.policy!==project.sdk.policy) errors.push('SDK_POLICY');
  if(info.sdk.intervalMs!==project.sdk.intervalMs) errors.push('SDK_INTERVAL');
  if(info.application.intervalMs!==project.application.intervalMs ||
    info.application.checksUI!==project.application.checksUI) errors.push('APP_CHECKS');
  if(!same('bootstrap/trust.json')) errors.push('SDK_TRUST');
  if(!['start.cjs','bootstrap/loader.cjs','bootstrap/install.cjs','bootstrap/sdk-clock.cjs',
      'bootstrap/policy.cjs','bootstrap/store.cjs','bootstrap/clock.cjs'].every(same)) errors.push('BOOTSTRAP');
  const hasBase=['base.qsu','base.qsapp','base.qsapp.blocks'].some(n=>fs.existsSync(at(n)));
  let layout='unknown';
  const grouped=fs.existsSync(at('component-base.qsu'));
  if(grouped || project.components) {
    const files=['manifest.cjs','slots.cjs','machine.cjs','index.cjs','desktop.cjs','windows.cjs','installer.ps1','bridge.cjs','https.cjs'];
    if(!files.every(f=>same('components/'+f))) errors.push('COMPONENTS');
    const machine=require('./components/machine.cjs');
    try {
      const pin=machine.policy(dir);
      if(pin) machine.gate(dir,pin);
      info.gatePinned=Boolean(pin);
    } catch {errors.push('GATE');}
  }
  if(grouped) {
    layout='components';
    try {
      must(!hasBase && project.components,'layout');
      const record=require('./components/manifest.cjs').decode(data(at('component-base.qsu'),16777216),dest);
      require('./sdk/quietshift-native/blocks.cjs').copy(record.image,[at('component-base.blocks')]);
      if(record.system) must(require('./components/machine.cjs').ready(dir,record),'machine');
      info.components={tag:record.tag,count:record.components.length,launch:record.launch,machine:Boolean(record.system)};
      if(record.system && !info.gatePinned) info.requiresMachineAdapter=true;
    } catch {errors.push('COMPONENT_BASE');}
  } else if(hasBase) {
    if(project.components) errors.push('LAYOUT');
    layout='bundle';
    try {require('./runtime.cjs').readBase(dir,dest);}
    catch {errors.push('APP_BASE');}
  } else if(dest.kind==='tauri') layout='bridge';
  else errors.push('APP_BASE');
  return {layout,versionMatches:pkg.version===BUNDLED,...info};
}

function doctor(root,args) {
  const report={format:'quietshift/doctor/1',toolVersion:BUNDLED,scope:'static',errors:[]};
  let step='ARGUMENTS';
  try {
    const {values}=parseArgs({args,options:{installed:{type:'string'},expect:{type:'string'},host:{type:'string',multiple:true}}});
    const sources=values.host??[];
    must(sources.length<=32 && values.installed!=='','arguments');
    if(values.expect!==undefined) must(values.installed && ['bundle','bridge','components'].includes(values.expect),'expect');
    root=fs.realpathSync.native(root);
    step='PROJECT_CONFIG';
    const config=settings(root);
    report.project={kind:config.kind,target:config.target,...describe(config)};
    if(fs.existsSync(path.join(root,'quietshift.components.json'))) {
      step='COMPONENT_CONFIG';
      report.project.components=require('./components/manifest.cjs').inspect(root,config);
    }
    if(values.installed!==undefined) {
      step='INSTALL_CONFIG';
      report.installed=checkInstall(path.resolve(root,values.installed),config,report.project,report.errors);
      if(values.expect && report.installed.layout!==values.expect) report.errors.push('LAYOUT');
    }
    step='HOST_INPUT';
    report.host=sources.map((name,i)=>inspectSource(root,name,i));
  } catch {
    // No paths, application source, secrets, URLs or raw errors in this report.
    report.errors.push(step);
  }
  if(report.errors.length) process.exitCode=1;
  return report;
}
module.exports={doctor};
