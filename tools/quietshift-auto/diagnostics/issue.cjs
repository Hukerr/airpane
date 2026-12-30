'use strict';
const {execFile}=require('node:child_process');
const fs=require('node:fs');
const os=require('node:os');
const path=require('node:path');
const sdkVersion=v=>typeof v==='string' && /^\d{1,3}\.\d{1,4}\.\d{1,4}(?:-rc\.[1-9]\d{0,2})?$/.test(v) ? v:'未知';
const {stages,outcomes,reasons,codes,methods,types}=require('./reason.cjs');

// Independent of the release repository, downloaded metadata and local log.
// This is the only public destination. Preview and send use the same strings.
const REPO='Hukerr/QuietShift';
const ISSUES='https://github.com/'+REPO+'/issues';
const allowed=(value,values)=>values.includes(value)?value:'未知';
const tag=s=>typeof s==='string' && /^v\d{1,4}\.\d{1,6}\.\d{1,6}$/.test(s)?s:'未知';
function preview(row) {
  const pick=(map,k)=>typeof k==='string' && Object.hasOwn(map,k)?k:null;
  const reason=pick(reasons,row.reason)||'UNKNOWN';
  const stage=stages[pick(stages,row.where)]||'未知阶段';
  const outcome=outcomes[pick(outcomes,row.outcome)]||outcomes.unknown;
  const kind=allowed(row.framework,['electron','python','tauri']);
  const platform=allowed(row.platform,['linux','win32','darwin','freebsd','openbsd']);
  const arch=allowed(row.arch,['arm64','x64','ia32','arm','riscv64']);
  const node=typeof row.node==='string' && /^\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(row.node)?row.node:'未知';
  const details=[reason];
  if (types.has(row.type)) details.push(row.type);
  if (codes.has(row.system)) details.push(row.system);
  if (Number.isInteger(row.http)&&row.http>=100&&row.http<=599) details.push('HTTP '+row.http);
  if (typeof row.method==='string' && methods.test(row.method)) details.push(row.method);
  if (typeof row.exit==='string' && /^(-?\d{1,10}|SIGKILL|SIGTERM|SIGABRT|SIGSEGV)$/.test(row.exit))
    details.push('exit '+row.exit);
  return Object.freeze({
    title:'[QuietShift Auto] '+stage+' · '+reasons[reason][0],
    body:[
      '环境　Auto '+sdkVersion(row.sdk)+' / '+kind+' / '+platform+' '+arch+' / Node '+node,
      '版本　'+tag(row.from)+' → '+tag(row.to),
      '阶段　'+stage,
      '错误　'+details.join(' / '),
      '结果　'+outcome,
    ].join('\n\n'),
  });
}
const windows=process.platform==='win32';
function system32(file) { return path.join(process.env.SystemRoot||'C:\\Windows','System32',file); }
function find(cmd) {
  for (const dir of (process.env.PATH||'').split(path.delimiter)) {
    if (!path.isAbsolute(dir)) continue;
    const file=path.join(dir,windows?cmd+'.exe':cmd);
    try {
      fs.accessSync(file,fs.constants.X_OK);
      if (fs.statSync(file).isFile()) return fs.realpathSync.native(file);
    } catch { /* Not installed here. */ }
  }
}
function execute(file,args,input,timeout=20000) {
  // Use the signed-in desktop user's gh, never a CI token, app token or
  // arbitrary CLI extension. No shell, no interpolated code, no stderr logging.
  const env={GH_PROMPT_DISABLED:'1',GH_NO_UPDATE_NOTIFIER:'1',GH_NO_EXTENSION_UPDATE_NOTIFIER:'1',
    GH_HOST:'github.com',NO_COLOR:'1'};
  for(const [name,value] of Object.entries(process.env)) {
    if (/^(path|pathext|windir|systemroot|systemdrive|home|homedrive|homepath|userprofile|username|temp|tmp|tmpdir|appdata|localappdata|programfiles|programdata|xdg_config_home|xdg_runtime_dir|xdg_data_dirs|xdg_current_desktop|dbus_session_bus_address|display|xauthority|wayland_display|lang|lc_all)$/i.test(name)) env[name]=value;
  }
  return new Promise((resolve,reject)=>{
    const proc=execFile(file,args,{cwd:os.homedir(),env,windowsHide:true,timeout,encoding:'utf8',
      maxBuffer:65536},(error,stdout)=>{
      if(error) reject(Error('外部程序未成功完成。'));
      else resolve(stdout.trim());
    });
    proc.stdin?.on('error',()=>{});
    proc.stdin?.end(input);
  });
}
function webDraft(post) {
  return ISSUES+'/new?title='+encodeURIComponent(post.title)+'&body='+encodeURIComponent(post.body);
}
async function visit(url,run=execute) {
  if(windows) return run(system32('rundll32.exe'),['url.dll,FileProtocolHandler',url]);
  if(process.platform==='darwin') return run('/usr/bin/open',[url]);
  return run(find('xdg-open'),[url]);
}

// The helpers are only invoked after an explicit, matching choice. No queue
// replays a decision. An ambiguous POST result is not safe to retry.
async function ask(row,file,controls={}) {
  const {run=execute,dialog=require('./prompt.cjs').dialog,gh=find('gh')}=controls;
  const post=preview(row);
  const advice=reasons[Object.hasOwn(reasons,row.reason)?row.reason:'UNKNOWN'][1];
  const choice=await dialog({mode:'ask',repo:REPO,...post,file,advice,direct:Boolean(gh)});
  if (choice==='web') {
    try {await visit(webDraft(post),run);return {status:'draft'};}
    catch {
      await dialog({mode:'failed',repo:REPO,file,advice:'无法打开浏览器。请保留本地日志，稍后重试。'});
      return {status:'failed'};
    }
  }
  if (choice!=='send' || !gh) return {status:'local'};
  let url;
  try {
    url=await run(gh,['api','--hostname','github.com','--method','POST',
      'repos/'+REPO+'/issues','--input','-','--jq','.html_url'],JSON.stringify(post));
    if (!/^https:\/\/github\.com\/Hukerr\/QuietShift\/issues\/[1-9]\d*$/i.test(url))
      throw Error('Unexpected GitHub receipt');
  } catch {
    await dialog({mode:'failed',repo:REPO,file,advice:'未收到 GitHub 的创建确认。请先检查仓库，避免重复提交。确认 gh 已登录且有权限，或稍后通过网页提交。'});
    return {status:'failed'};
  }
  const after=await dialog({mode:'sent',repo:REPO,file,advice:url});
  if (after==='visit') await visit(url,run).catch(()=>{});
  return {status:'sent',url};
}

module.exports={REPO,ISSUES,preview,ask,find,execute,system32,webDraft};
