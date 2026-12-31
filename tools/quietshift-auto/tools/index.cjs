'use strict';
const fs=require('node:fs'),path=require('node:path');
const {spawnSync}=require('node:child_process');
const {BUNDLED,need,policy}=require('../bootstrap/format.cjs');
const {settings,must,json,data,wire,directory,sha}=require('../common.cjs');
const {fresh,exists}=require('../sdk/support.cjs');
const {options,CONFIG,exact,mayInstall}=require('./format.cjs');
const {clean,verifiedPlan}=require('./execute.cjs');
const FORMAT='quietshift/tools-policy/1';

function setting(root) {
  const name=path.join(root,CONFIG);
  if(!exists(name)) return 'off';
  const doc=json(name);
  must(doc?.format===FORMAT && typeof doc.tools==='string' && Object.keys(doc).length===2,
    '请核对 quietshift.tools.json 的格式与更新范围。');
  return policy(doc.tools).setting;
}
function configuration(tools) {return {format:FORMAT,tools:policy(tools).setting};}
function status(root) {
  const opts=options(setting(root),settings(root).publicKey);
  return require('../bootstrap/store.cjs').inspect(opts);
}

// Keep existing synchronous bundle/bridge and deliverVerified APIs. Resolve
// once per invocation, before opening an application key or a Git transaction.
function select(root) {
  const range=setting(root);
  if(!policy(range).enabled) return;
  const appKey=settings(root).publicKey;
  const opts=options(range,appKey);
  const result=spawnSync(process.execPath,[path.join(__dirname,'resolve.cjs')],{
    cwd:__dirname,env:clean(true),input:JSON.stringify({setting:range,appKey}),
    maxBuffer:4194304+256,windowsHide:true,timeout:75000,killSignal:'SIGKILL'});
  must(result.status===0,'无法安全读取构建工具缓存，请检查目录或签名设置。');
  const cut=result.stdout.indexOf(10);
  need(cut>0 && cut<32,'tool selection');
  const state=result.stdout.subarray(0,cut).toString();
  const raw=result.stdout.subarray(cut+1);
  const image=raw.length?opts.unpack(raw,opts.authority):null;
  if(image) need(opts.rule.accepts(image.version),'tool policy');
  else must(!exact(range),'指定的构建工具不可用，已停止本次构建。');
  const info=Object.freeze({policy:range,version:image?.version??BUNDLED,state,
    source:image?'signed':'bundled',sha256:image?.hash});
  return {info,image,describe:(base,names)=>image?verifiedPlan(image,base,names):undefined};
}
function result(tools,output) {
  return tools?{...output,tools:tools.info}:output;
}

// Nothing in the downloaded toolkit supplies the trust anchor. Keep explicit
// client opt-out, patch series and version pins across application releases.
function install(tools,tmp,config,grouped) {
  const image=tools?.image;
  if(!mayInstall(config,image?.version)) return false;
  for(const [name,bytes] of image.files) {
    if(/^(?:tools|native)\//.test(name) || (!grouped && name.startsWith('components/'))) continue;
    const file=path.join(tmp,name);
    directory(path.dirname(file));
    fs.writeFileSync(file,bytes,{flag:'wx',mode:0o600});
  }
  fs.copyFileSync(path.resolve(__dirname,'../bootstrap/trust.json'),path.join(tmp,'bootstrap/trust.json'),
    fs.constants.COPYFILE_EXCL);
  return true;
}

function native(root,lang,output,selection) {
  must(['go','go-acl','rust'].includes(lang),'请选择 go、go-acl 或 rust。');
  const target=fresh(output);
  const tools=selection?selection.tools:select(root);
  const tmp=fs.mkdtempSync(path.join(path.dirname(target),'.native-'));
  try {
    const bundled=path.resolve(__dirname,'../native');
    const from=exists(bundled)?bundled:path.resolve(__dirname,'../../native');
    const names=tools?.image?[...tools.image.files.keys()].filter(n=>n.startsWith('native/')).map(n=>n.slice(7)):
      require('./files.json').native;
    const chosen=names.filter(n=>lang==='rust'?n.endsWith('.rs'):n.endsWith('.go') &&
      (lang==='go-acl'||!n.startsWith('acl/')));
    for(const name of chosen) {
      const file=path.join(tmp,name);
      directory(path.dirname(file));
      const bytes=tools?.image?tools.image.files.get('native/'+name):data(path.join(from,name));
      if(!tools?.image) must(sha(bytes)===require('./files.json').nativeSha256[name],
        '缺少可信的原生基线，请使用完整工具包或已签名的兼容工具。');
      fs.writeFileSync(file,bytes,{flag:'wx',mode:0o600});
    }
    fs.renameSync(tmp,target);
    return result(tools,{output:target,files:chosen.length,version:tools?.info.version??BUNDLED});
  } finally {fs.rmSync(tmp,{recursive:true,force:true,maxRetries:4});}
}
// Pin one selection for the sources compiled by the host and its installed
// bridge, even if a new upstream tag appears while the compiler is running.
function prepare(root,lang,output) {
  const target=fresh(output);
  const selection={tools:select(root)};
  const tmp=fs.mkdtempSync(path.join(path.dirname(target),'.prepare-'));
  try {
    const src=native(root,lang,path.join(tmp,'native'),selection);
    const dir=path.join(tmp,'bridge');
    require('../bootstrap/install.cjs').bridge(root,dir,undefined,undefined,selection);
    const bridgeVersion=json(path.join(dir,'package.json')).version;
    fs.renameSync(tmp,target);
    return result(selection.tools,{output:target,files:src.files,version:src.version,bridgeVersion});
  } finally {fs.rmSync(tmp,{recursive:true,force:true,maxRetries:4});}
}
async function command(root,args) {
  const [op,lang,out]=args;
  if(!args.length || op==='status' && args.length===1) return status(root);
  if(op==='prepare' && args.length===3) return prepare(root,lang,out);
  if(op==='native' && args.length===3) return native(root,lang,out);
  if(op==='check' && args.length===1) return select(root)?.info??status(root);
  must(args.length===1,'用法 tools compatible | patch | off | 1.2.1 | status | check | prepare 或 native go|go-acl|rust 输出目录');
  const doc=configuration(op);
  options(op,settings(root).publicKey);
  const file=path.join(root,CONFIG);
  if(exists(file)) setting(root);
  await wire.commit(file,Buffer.from(JSON.stringify(doc,null,2)+'\n'));
  return status(root);
}
module.exports={configuration,setting,command,select,status,install,result,native,prepare};
