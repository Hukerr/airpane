'use strict';
const path=require('node:path');
const fs=require('node:fs');
const {spawnSync}=require('node:child_process');
const {must,plain,data,exists,json,save,fresh,appId,sha,target}=require('./support.cjs');
const {fileName}=require('./engine/studio/common.cjs');
const {readRelease}=require('./reader.js');
const CONFIG='quietshift.project.json';
function resources(root,p) {
  const {id,kind,entry,page,hooks,files,mode}=p;
  appId(id);
  must(p.format==='quietshift/project/1' && ['python','tauri','electron'].includes(kind) &&
    (mode==='standard'||kind==='python' && mode==='assist'),'请检查 quietshift.project.json 的平台、格式和接入方式。');
  must(Array.isArray(files) && files.length<=256 && files.includes(entry),'请列出启动入口和全部资源，最多 256 个文件。');
  let size=0;
  const seen=new Set();
  const list=files.map(name=>{
    try {fileName(name);}catch {must(false,'资源路径非法或包含保密文件，请检查清单。','PATH');}
    must(!seen.has(name.toUpperCase()) && !/(?:^|\/)(?:quietshift\.project\.json|device\.json|studio\.id)$|\.(?:session\.json|qsrelease|db|sqlite3|p8|jks|keystore)$/i.test(name),
      '文件重复或包含本机配置，请检查清单。','PATH');
    seen.add(name.toUpperCase());
    const file=path.join(root,name);
    const n=plain(file,2**31).size;
    size+=n;
    must(size<=2**31 && (entry!==name||n>0),'入口为空或资源合计超过 2 GiB。');
    return {name,file,size:n};
  });
  if(kind==='electron'){
    must(files.includes(page) && files.includes(hooks) && new Set([entry,page,hooks]).size===3 &&
      /\.js$/.test(hooks),'请分别指定 Electron 主进程、HTML 页面与交接脚本。');
    try {
      require('./quietshift-electron/image.cjs').validateApp({root,version:1,transfer:'blocks',main:entry,page,hooks,
        files:files.filter(n=>n!==hooks)});
    } catch {must(false,'Electron 文件清单不兼容，请检查 CommonJS、页面结束标签和交接脚本。');}
  } else {
    try {require('./quietshift-native/image.cjs').names(kind,entry,files);}
    catch {must(false,'请使用适配后的 Python 或 Tauri 入口并核对资源清单。');}
    if(mode==='assist') must(entry==='image/adapter.py' && files.includes('image/quietshift_assist/runtime.py'),
      'Assist 缺少生成的 adapter.py 或运行支持模块。');
  }
  return list;
}
function assist(python,args) {
  const r=spawnSync(python||'python',['-I','-B','-X','utf8',path.join(__dirname,'assist.py'),...args],{
    windowsHide:true,encoding:'utf8',timeout:90000,maxBuffer:4*1024*1024,
    env:{...process.env,PATH:path.dirname(process.execPath)+path.delimiter+process.env.PATH}});
  if(args[0]==='scan' && (r.status===0||r.status===2) && r.stdout){
    let result;
    try {result=JSON.parse(r.stdout);}catch {}
    if(result?.format==='quietshift/assist/1' && result.ready===(r.status===0) &&
       Array.isArray(result.findings))return result;
  }
  must(args[0]!=='scan' && r.status===0,
    args[0]==='scan'?'无法完成扫描，请检查源码目录、访问权限和 Python 3.11+ 路径。':
    'Assist 未能生成项目，请用 qs scan 复核兼容性，并检查 Python 3.11+、Tk 和输出路径。','ASSIST');
  return r.stdout;
}
function init(folder,{id,kind,entry,files=[],out,python}={}) {
  let root=fs.realpathSync.native(folder);
  if(out){
    must(kind==='assist','--out 用于从原始 Python 包目录生成 Assist 项目。');
    appId(id);
    assist(python,['init',root,'--id',id,'--out',path.resolve(out)]);
    root=fs.realpathSync.native(out);
  }
  const dest=fresh(path.join(root,CONFIG));
  const old=path.join(root,'quietshift/config.json');
  let image;
  if(exists(old)){
    const c=json(old);
    id??=c.runtime.appId;
    const a=c.image;
    if(a.main) image={kind:'electron',entry:a.main,page:a.page,hooks:a.hooks,files:[...a.files,a.hooks]};
    else image={kind:a.framework,entry:a.entry,files:a.files};
    if(exists(path.join(root,'assist.json'))){
      must(json(path.join(root,'assist.json')).id===id && c.runtime.appId===id,'请保持 Assist 的原始应用 ID。');
      image.mode='assist';
    }
    must(!kind||kind===(image.mode||image.kind),'接入方式与已有项目不一致。');
  } else if(kind==='electron'||(!kind&&exists(path.join(root,'package.json')))){
    const pkg=json(path.join(root,'package.json'));
    const main=String(pkg.main||'index.js').replace(/^\.\//,'');
    const pages=pkg.files?.filter?.(n=>n.endsWith('.html'));
    must(pages?.length===1 && !(pkg.type==='module' && main.endsWith('.js')),
      '请在 package.json 的 files 列出具体资源、一个 HTML，并使用 CommonJS 入口。');
    const hooks='quietshift-hooks.source.js';
    const f=path.join(root,hooks);
    const names=pkg.files.includes(main)?pkg.files:[main,...pkg.files];
    image={kind:'electron',entry:main,page:pages[0],hooks,files:[...names,hooks]};
    appId(id);
    if(!exists(f))save(f,data(require.resolve('./quietshift-electron/templates/hooks.js')).toString('utf8'));
  } else {
    must(['tauri','python'].includes(kind)&&entry,'请指定 --kind tauri 或 python 以及 --entry，或导入已有 SDK 项目。');
    image={kind,entry,files:[entry,...files]};
  }
  const project={format:'quietshift/project/1',id:appId(id),mode:'standard',...image};
  resources(root,project);
  save(dest,project);
  return {id:project.id,kind:project.kind,mode:project.mode,project:dest,files:project.files.length,
    review:project.mode==='assist'?'请复核 assessment.json 和 image/adapter.py。':
      project.kind==='electron'?'请复核 createWindow 和窗口状态钩子。':'请确认入口已接入 Native SDK。'};
}
function project(folder) {
  const root=fs.realpathSync.native(folder);
  const doc=json(path.join(root,CONFIG));
  return {root,doc,files:resources(root,doc)};
}
function copy(out,{file,name,size}) {
  const fd=fs.openSync(file,'r');
  const hashes=[];
  let carry=Buffer.alloc(0);
  try {
    for(let off=0;off<size;off+=4194304){
      const buffer=Buffer.alloc(Math.min(4194304,size-off));
      let n=0;
      while(n<buffer.length){
        const got=fs.readSync(fd,buffer,n,buffer.length-n);
        must(got>0,'构建期间资源大小发生变化。','CHANGED');
        n+=got;
      }
      const part=Buffer.concat([carry,buffer]);
      must(!/-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|\/v1\/[a-z0-9._-]{1,80}\/[a-f0-9]{64}\//.test(part.toString('latin1')),
        '资源包含私钥或 Studio 接入凭据，已停止构建。','SECRET');
      carry=part.subarray(-256);
      hashes.push(sha(buffer));
      fs.writeFileSync(out,buffer);
    }
    must(fs.fstatSync(fd).size===size,'构建期间文件发生变化，请重试。','CHANGED');
    return {name,size,hashes};
  } finally {fs.closeSync(fd);}
}
async function bundle(file) {
  plain(file,2**31+1048576+72);
  return readRelease(await fs.openAsBlob(file));
}
async function build(folder,out) {
  const {doc,files}=project(folder);
  const {id,kind,mode,entry,page,hooks}=doc;
  must(out?.endsWith('.qsrelease'),'请指定 --out 路径.qsrelease。');
  const dest=fresh(out);
  const tmp=fs.mkdtempSync(path.join(path.dirname(dest),'.qs-package-'));
  const file=path.join(tmp,'image');
  try {
    const fd=fs.openSync(file,'wx',0o600);
    try {
      const index=Buffer.from(JSON.stringify({format:'quietshift/upload/1',id,kind,mode,entry,page,hooks,
        target:kind==='electron'?'electron':target,files:files.map(row=>copy(fd,row))}));
      const trailer=Buffer.alloc(72);
      trailer.write(sha(index));trailer.writeUInt32LE(index.length,64);trailer.write('QSR1',68);
      fs.writeFileSync(fd,index);fs.writeFileSync(fd,trailer);fs.fsyncSync(fd);
    } finally {fs.closeSync(fd);}
    const result=await bundle(file);
    fs.linkSync(file,dest);
    return {id,kind,mode,output:dest,files:files.length,bytes:result.bytes,indexSha256:result.checksum};
  } finally {fs.rmSync(tmp,{recursive:true,force:true,maxRetries:4});}
}
module.exports={init,project,build,bundle,scan:(folder,python)=>assist(python,['scan',path.resolve(folder),'--json'])};
