'use strict';
const fs=require('node:fs');
const path=require('node:path');
const {data,directory,must,settings,CONFIG,wire}=require('../common.cjs');
const {context}=require('../diagnostics/journal.cjs');

const DEFAULT='15m';
const PRESETS=Object.freeze(['1m','5m','15m','30m','1h','6h','24h','off']);
const units={s:1000,m:60000,h:3600000};
const MAX=2147483647;

// Public settings always include a unit. Only the original launcher option
// accepts numeric milliseconds (including sub-second local demo intervals).
function duration(value,legacy=false) {
  if(legacy && Number.isInteger(value) && value>=100 && value<=MAX) return value;
  if(value==='off') return 0;
  const m=typeof value==='string' && /^([1-9][0-9]{0,5})([smh])$/.exec(value);
  const ms=m && Number(m[1])*units[m[2]];
  must(m && m[0]===value && ms<=168*units.h,
    '检查间隔须为 1 秒至 168 小时的整数时长，例如 30s、5m、1h，或 off。');
  return ms;
}

function preference(value) {
  if(value!=='default') duration(value);
  return value;
}

// The same function drives the Auto clock and the one-shot native bridge.
// A retry never polls faster than the preference. Spread wakeups later only.
function delayFor(ms,failures,event='normal',jitter=0.1,random=Math.random) {
  must(Number.isSafeInteger(failures) && failures>=0 &&
    ['normal','startup','online'].includes(event),'无效的检查事件或失败次数。');
  must(Number.isFinite(jitter) && jitter>=0 && jitter<=0.5,'随机偏移比例须在 0 到 0.5 之间。');
  if(!ms) return null;
  const limit=Math.max(ms,24*units.h);
  const regular=event==='normal';
  const base=regular?Math.min(limit,ms*2**Math.min(failures,17)):0;
  const spread=Math.min(regular?60000:2000,(base||ms)*jitter);
  return Math.min(MAX,base+Math.floor(random()*(Math.floor(spread)+1)));
}

function preferences(root,options={}) {
  const config=settings(root);
  const value=options.checkInterval!==undefined ? options.checkInterval :
    config.checkInterval===undefined ? DEFAULT : config.checkInterval;
  const initial=duration(value,options.checkInterval!==undefined);
  const home=context(root,options.home).home;
  const file=path.join(home,'checks.json');
  function read() {
    try {
      const saved=JSON.parse(data(file,512));
      must(saved?.format===1,'检查设置格式无效。');
      return preference(saved.interval);
    } catch(error) {
      if(error.code==='ENOENT') return 'default';
      throw Error('无法读取用户检查设置。自动检查已暂停，请重新选择间隔。',{cause:error});
    }
  }
  function resolve(choice) {
    const intervalMs=choice==='default'?initial:duration(choice);
    return {choice,defaultInterval:value,intervalMs,enabled:intervalMs>0};
  }
  async function save(choice) {
    preference(choice);
    directory(home);
    // The preference has no URLs, access tokens, file paths or SDK permissions.
    await wire.commit(file,Buffer.from(JSON.stringify({format:1,interval:choice})+'\n'));
  }
  function watch(changed) {
    const fn=()=>changed();
    fs.watchFile(file,{persistent:false,interval:500},fn);
    return ()=>fs.unwatchFile(file,fn);
  }
  return {read,resolve,save,watch};
}

async function configure(root,args) {
  const config=settings(root);
  must(args.length<=1,'用法 node quietshift-auto checks [status | 5m | off | default]');
  const [setting='status']=args;
  if(setting!=='status') {
    if(setting==='default') delete config.checkInterval;
    else {duration(setting);config.checkInterval=setting;}
    await wire.commit(path.join(root,CONFIG),Buffer.from(JSON.stringify(config,null,2)+'\n'));
  }
  const value=config.checkInterval===undefined ? DEFAULT : config.checkInterval;
  return {defaultInterval:value,intervalMs:duration(value)};
}

async function command(root,args) {
  const store=preferences(root);
  const [action='status',count,event='normal']=args;
  if(action==='plan') {
    must(args.length<=3 && typeof count==='string' && /^(0|[1-9]\d{0,8})$/.test(count),'用法 checks plan 失败次数 [normal | startup | online]');
    const info=store.resolve(store.read());
    return {...info,delayMs:delayFor(info.intervalMs,Number(count),event)};
  }
  must(args.length<=1,'用法 checks [status | 5m | off | default]');
  if(action!=='status') await store.save(action);
  return store.resolve(store.read());
}
module.exports={duration,preference,preferences,delayFor,configure,command,DEFAULT,PRESETS};
