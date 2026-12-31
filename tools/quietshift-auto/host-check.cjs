'use strict';
// Source hints are bounded, read-only and never proof of a live scheduler.
// Keep the original code/line signals for clients of quietshift/doctor/1.
const path=require('node:path');
const {data,must}=require('./common.cjs');
const six=/(?:\b6\s*\*\s*(?:time\.Hour|3600|60\s*\*\s*60)(?:\s*\*\s*1000)?|\b21_?600(?:_?000)?\b|\b6h\b|\b6\s*小时|\b(?:from_hours|hours)\(\s*6\s*\))/i;
const interval=/SDK.{0,60}(?:小时|分钟|每隔|每\s*\d+|every\s+\d+|检查周期|检测频率)|(?:每|间隔|every\s+\d+).{0,40}SDK/i;
const uiLeak=/sdk[_ .-]?(?:(?:update|check)[_ .-]?)?(?:state|history|status|logs?|events?|nextCheck|lastCheck|lastError|checkedAt|interval|更新记录|更新日志|更新状态|后台日志)|SDK.{0,25}(?:正在更新|检查时间|检查记录|上次更新|更新中|后台检测)/i;
const sdkCall=/\b(?:refresh_?sdk|watch_?sdk|check_?sdk|poll_?sdk|sdk[_ .]?(?:refresh|check|update|poll))\s*\(|\b(?:qsbridge|quietshift)\.Inspect\s*\(|["']sdk["']\s*,\s*["']check["']/i;
const refresh=/\b(?:refresh_?sdk|check_?sdk|poll_?sdk|sdk[_.]?(?:refresh|check))\s*\(|["']sdk["']\s*,\s*["']check["']/i;
const durationName=/sdk\w{0,25}(?:interval|period|seconds|delay|timeout|hours|ticker|timer|freq)|(?:interval|period|delay|timeout)\w{0,12}sdk/i;
const watch=/\b(?:WatchSDK|watch_sdk)\s*\(/;
const callback=/\b(?:refresh_?sdk|check_?sdk|poll_?sdk|sdk[_.]?(?:refresh|check))\s*(?:,|\.bind\(|\))/i;
const timer=/\b(?:NewTicker|NewTimer|setInterval|setTimeout|time\.After|set_timer|sleep|Timer|watch|schedule|interval)\s*\(/i;
const repeat=/\b(?:NewTicker|setInterval|Timer\.periodic|tokio::time::interval)\s*\(/i;
const appOption=/app[_ .]?(?:check|update)|update[_ .]?(?:check|frequency|interval|prefs|period|choice)|check(?:choices|intervals?|options|frequency)|自动更新|应用更新|软件更新/i;
const appGate=/\b(?:if|unless|while)\b.{0,80}(?:app[_ .]?(?:checks?|updates?)|updates?[_ .]?(?:enabled|disabled|interval|checks?)|auto[_ .]?(?:update|check)|checkInterval|checks?[_.]enabled|check_?(?:for_?)?updates?)/i;
const appFn=/(?:check_?(?:for_?)?(?:app_?)?updates?|check_?app|app_?(?:updates?|check)|poll_?updates?|update_?check)/i;
const declaration=/\b(?:func|function|fn|def)\s+(?:\([^)]{0,100}\)\s*)?([\w$]+)/;
const method=/\b(?:function|fn|def|func)\s+(?:\([^)]{0,100}\)\s*)?(?:refresh_?sdk|watch_?sdk|check_?sdk|poll_?sdk)\s*\(/i;
const simple={
  INTERVAL_OVERRIDE:/\bsdkInterval\b|--sdk-interval/,
  NATIVE_PLAN:/--sdk-plan|\b(?:watch_sdk|WatchSDK)\s*\(/,
  CACHE_ONLY:/--cached-sdk|\b(?:inspect_cached|InspectCached)\s*\(/,
  SDK_REFRESH:/\b(?:RefreshSDK|refresh_sdk|refreshSDK)\s*\(/,
  BUNDLED_PIN:/\bbundled\b[^=\n]{0,40}=\s*["']\d+\.\d+\.\d+/i,
};

// Preserve line positions and quoted text (including HTML strings and CLI flags).
function strip(text,hash) {
  let end='',quote='';
  return text.split(/\r?\n/).map(raw=>{
    let out='';
    for(let i=0;i<raw.length;i++){
      if(end){
        const j=raw.indexOf(end,i);
        if(j<0) break;
        i=j+end.length-1;end='';continue;
      }
      const c=raw[i];
      if(quote){
        out+=c;
        if(c==='\\')out+=raw[++i]??'';
        else if(c===quote)quote='';
      }else if(raw.startsWith('<!--',i)){end='-->';i+=3;}
      else if(raw.startsWith('/*',i)){end='*/';i++;}
      else if(raw.startsWith('//',i)||hash&&c==='#')break;
      else {if(c==='"'||c==="'"||c==='`')quote=c;out+=c;}
    }
    if(quote!=='`')quote='';
    return out;
  });
}
function inspectSource(root,name,index,add) {
  const file=path.resolve(root,name);
  const local=path.relative(root,file).split(path.sep).join('/');
  must(local && !local.startsWith('../') && !path.isAbsolute(local) &&
    /\.(?:go|rs|[cm]?[jt]sx?|svelte|vue|py|html|ps1)$/i.test(local),'host');
  const source=new TextDecoder('utf-8',{fatal:true}).decode(data(file,2*1024*1024));
  const arg=index+1,signals=[],seen=new Set(),timers=[];
  const report=(code,n,level='Info')=>{
    if(!seen.has(code)){signals.push({code,line:n+1});seen.add(code);add(code,level,'source',{argument:arg,line:n+1});}
  };
  if(/(?:^|\/)(?:tests?|__tests__|fixtures|spec)\/|(?:^|\/)test_|(?:[._-](?:test|spec))\./i.test(local)){
    report('TEST_SOURCE',0);
    return {argument:arg,signals};
  }
  const lines=strip(source,/\.(?:ps1|py)$/i.test(local));
  const front=/\.(?:svelte|vue|html|jsx|tsx)$|(?:^|\/)(?:assets|ui|frontend|renderer|views?|web|webview)\/|(?:app|settings|view|ui|renderer)\.[cm]?[jt]s$/i.test(local) ||
    /\.[cm]?[jt]s$/i.test(local)&&/\b(?:document\.|window\.(?:location|addEventListener))/.test(source);
  const production=lines.map(line=>line.slice(0,8192));
  let fn='',lastGate=-100,scope=0,test=false,exposed=false;
  for(let i=0;i<production.length;i++){
    const s=production[i];
    if(!s.trim())continue;
    const decl=s.match(declaration);
    if(decl){
      fn=decl[1];lastGate=-100;scope=i;
      test=/^(?:Test|Benchmark|Example|Fuzz|test_)/.test(fn)||/#\[test\]/.test(production[i-1]??'');
    }
    if(test)continue;
    // A small same-function window connects a variable or multi-line timer
    // with its consumer. Do not attribute the next function's work to this one.
    let context=s;
    const near=()=>{
      const next=production.slice(i+1,i+5);
      const stop=next.findIndex(l=>declaration.test(l));
      return [...production.slice(Math.max(scope,i-3),i),s,...next.slice(0,stop<0?next.length:stop)].join(' ');
    };
    const isDecl=method.test(s);
    for(const [code,pattern] of Object.entries(simple)){
      if(isDecl&&!(code==='NATIVE_PLAN'&&s.includes('--sdk-plan')))continue;
      if(pattern.test(s)) report(code,i,['NATIVE_PLAN','CACHE_ONLY'].includes(code)?'Passed':'Info');
    }
    if(interval.test(s)) report('INTERVAL_TEXT',i,front?'Warning':'Info');
    if(front&&!exposed&&(uiLeak.test(s)||simple.INTERVAL_OVERRIDE.test(s))){
      // Keep the legacy signal name on lines with an explicit override.
      if(simple.INTERVAL_OVERRIDE.test(s))add('SDK_UI_STATE','Warning','source',{argument:arg,line:i+1});
      else report('SDK_UI_STATE',i,'Warning');
      exposed=true;
    }
    if(six.test(s)||timer.test(s))context=near();
    // Callback names on the timer itself outweigh an unrelated adjacent line.
    const sdkTarget=line=>sdkCall.test(line)||callback.test(line)||durationName.test(line);
    const appOnly=line=>!sdkTarget(line)&&(appOption.test(line)||appFn.test(line));
    if(six.test(s)){
      const explicit=durationName.test(s)||sdkCall.test(s)||callback.test(s);
      const presentation=/<(?:option|select)\b|(?:choices|options|presets)|\[[^\]]{0,180}['"]6h['"]/i.test(s);
      const direct=timer.test(s)||explicit;
      if((explicit||!(presentation||appOnly(s)||front&&!timer.test(context)))&&
        (direct||refresh.test(context)||durationName.test(context))){
        const linked=explicit||sdkCall.test(context)||callback.test(context)||durationName.test(context)||/sdk/i.test(fn);
        report('SIX_HOUR_LITERAL',i,linked?'Warning':'Info');
      }
    }
    if(appGate.test(s)&&!durationName.test(s))lastGate=i;
    const calls=!isDecl&&(sdkCall.test(s)||timer.test(s)&&callback.test(s));
    if(calls&&i-lastGate<=8)report('SDK_GATED_BY_APP',i,'Warning');
    if(!isDecl&&(refresh.test(s)||timer.test(s)&&callback.test(s)||/\b(?:qsbridge|quietshift)\.Inspect\s*\(/.test(s))&&
        (appFn.test(fn)||appFn.test(s)||/\b(?:qsbridge|quietshift)\.Inspect\s*\(/.test(s)))
      report('SDK_PER_APP_CHECK',i,'Warning');
    if(!isDecl&&(watch.test(s)||repeat.test(s))){
      for(const statement of s.split(';')){
        if(appOnly(statement))continue;
        if(watch.test(statement)||repeat.test(statement)&&
          (sdkTarget(statement)||/sdk/i.test(fn)||!statement.includes(')')&&sdkTarget(context)||
            /\b(?:NewTicker|interval)\s*\(/.test(statement)&&refresh.test(context)))timers.push(i);
      }
    }
  }
  if(timers.length>1)report('DUPLICATE_SDK_TIMER',timers[1],'Warning');
  signals.sort((a,b)=>a.line-b.line);
  return {argument:arg,signals,...(timers.length?{timers:timers.map(i=>i+1)}:{})};
}
module.exports={inspectSource};
