'use strict';
const path=require('node:path');
const crypto=require('node:crypto');
const {wire,serial,releaseTag,sha,must,json,settings}=require('../common.cjs');
const native=require('../sdk/quietshift-native/image.cjs');
const blocks=require('../sdk/quietshift-native/blocks.cjs');

const FILE='components.qsu', SPEC='quietshift.components.json', FORMAT='quietshift/components/1';
const roles=new Set(['app','launcher','bootstrap','supervisor','admin','service','library','sdk','runtime','resource','migration']);
const executable=role=>!['library','resource','sdk'].includes(role);
const object=x=>x && typeof x==='object' && !Array.isArray(x);
const keys=(o,names)=>object(o) && Object.keys(o).every(k=>names.includes(k));
const entryRoles=new Set(['app','launcher','bootstrap','supervisor']);
function launchRole(list,role='app') {
  must(entryRoles.has(role) && list.some(c=>c.role===role),'启动角色必须指向清单中唯一的普通用户程序。');
  return role;
}
const alias=s=>typeof s==='string' && /^[a-z][a-z0-9_-]{0,47}$/.test(s) && !['constructor','prototype'].includes(s);
const number=s=>{const n=serial(s);must(releaseTag(n)===s,'组件版本需要 vX.Y.Z。');return n;};

function validate(list,version) {
  must(Array.isArray(list) && list.length>0 && list.length<=64,'需要 1 到 64 个原生组件。');
  const ids=new Map(),names=[],single=new Set();
  for(const c of list) {
    must(keys(c,['id','role','version','scope','files','requires']) &&
      alias(c.id) && !ids.has(c.id) && roles.has(c.role) && ['user','machine'].includes(c.scope) &&
      Array.isArray(c.files) && c.files.length && object(c.requires),'无效或重复的组件、角色、文件或依赖。');
    if(['app','launcher','bootstrap','supervisor','migration'].includes(c.role)) {
      must(!single.has(c.role) && c.scope==='user','启动角色必须唯一且在用户范围。');
      single.add(c.role);
    }
    if(['admin','service'].includes(c.role)) must(c.scope==='machine','管理员和系统服务必须装入受保护目录。');
    if(c.role==='migration') must(c.files.length===1 && !Object.keys(c.requires).length,'迁移只允许一个完整安装程序。');
    if(c.scope==='machine') must(c.files.every(s=>typeof s==='string' && /^[A-Za-z0-9_./-]+$/.test(s)),
      '请为受保护文件使用可移植的 ASCII 路径。');
    if(executable(c.role) && process.platform==='win32') must(/\.exe$/i.test(c.files[0]),'可执行组件需要以 EXE 为入口。');
    const n=number(c.version);
    if(c.role==='app') must(n===version,'主程序版本必须等于发布版本。');
    if(c.role==='migration') must(n===version,'迁移安装包必须对应当次发布。');
    ids.set(c.id,c);
    names.push(...c.files);
  }
  const app=list.find(c=>c.role==='app');
  must(app,'缺少主程序。');
  native.names('tauri',app.files[0],names);
  for(const name of names) must(!/(?:^|\/)(?:device\.json|studio\.id|quietshift\.(?:auto|components|project)\.json)$|\.(?:qsbak|studio\.json|session\.json|qsrelease|db|sqlite3?|p8|jks|keystore)$/i.test(name),'禁止分发本机配置、备份、凭据和用户数据。');
  for(const c of list) for(const [id,min] of Object.entries(c.requires)) {
    const dep=ids.get(id);
    must(dep && dep!==c && dep.role!=='migration' && number(dep.version)>=number(min),
      '组件 '+c.id+' 缺少满足最低版本的依赖 '+id+'。','DEPENDENCY');
    must(c.scope!=='machine' || dep.scope==='machine','高权限组件不能依赖用户可写目录。');
  }
  return {entry:app.files[0],files:names};
}

// Keep the protected file identity stable across app-only releases, but bind
// authorization to the release counter, app key and OS. No update commands.
function protectedSet(config,version,components,image) {
  const specs=new Map(image.entries);
  const files=[];
  for(const c of components) if(c.scope==='machine') {
    for(const [i,name] of c.files.entries()) {
      const {size,sha256}=specs.get(name);
      files.push({name,size,sha256,exec:i===0 && executable(c.role)});
    }
  }
  if(!files.length) return null;
  const body=JSON.stringify(files);
  const message=Buffer.from(['quietshift/protected/1',config.id,config.target,version,body].join('\n'));
  must(message.length<=131072,'机器文件清单过大。');
  return {files,digest:sha(body),message};
}

function decode(raw,config) {
  const trust=wire.publicKeys(config.publicKey);
  const {body,version}=wire.decode(raw,config.id,trust);
  const doc=JSON.parse(new TextDecoder('utf8',{fatal:true}).decode(body));
  must(config.kind==='tauri' && config.target===process.platform+'-'+process.arch &&
    keys(doc,['format','components','image','authorization','launch']) && doc.format===FORMAT,
    '组件清单格式、平台或架构不符。');
  const {components,authorization}=doc;
  const {entry,files}=validate(components,version);
  const launch=launchRole(components,doc.launch);
  must(keys(doc.image,['format','version','origin','framework','entry','os','arch','entries']),'未知的组件镜像属性。');
  const imageBytes=Buffer.from(JSON.stringify(doc.image));
  const image=native.parseImage(imageBytes,version);
  must(image.framework==='tauri' && image.origin===version && image.entry===entry &&
    files.length===image.entries.length && image.entries.every(([name,spec],i)=>
      name===files[i] && keys(spec,['size','sha256','blocks'])),
    '组件文件归属与签名镜像不一致。');
  const specs=new Map(image.entries);
  for (const c of components) if(executable(c.role)) must(specs.get(c.files[0]).size,'可执行组件为空。');
  const system=protectedSet(config,version,components,image);
  if(system) {
    must(typeof authorization==='string' && /^[A-Za-z0-9+/]{86}==$/.test(authorization) &&
      crypto.verify(null,system.message,trust[0],Buffer.from(authorization,'base64')),'机器文件缺少有效授权签名。');
    system.signature=Buffer.from(authorization,'base64');
  } else must(authorization===null,'多余的权限声明。');
  // An installer cannot contain itself. Its seed omits just the transport-only
  // setup. Compare the exact signed application, including every other entry.
  const setup=components.find(c=>c.role==='migration');
  const payload=sha(JSON.stringify({launch,components:components.filter(c=>c!==setup),
    image:{...image,entries:image.entries.filter(([name])=>name!==setup?.files[0])},authorization}));
  return {version,tag:releaseTag(version),hash:sha(raw),payload,raw,image,imageBytes,components,system,launch};
}

function layoutFor(root,config,version) {
  const spec=json(path.join(root,SPEC));
  must(config.kind==='tauri' && keys(spec,['format','components','launch','legacyBridge']) && spec.format===FORMAT &&
    Array.isArray(spec.components),'原生应用需要 quietshift/components/1 配置。');
  const components=spec.components.map(c=>({scope:'user',requires:{},...c,
    version:c?.version==='release'?releaseTag(version):c?.version}));
  const layout=validate(components,version);
  const launch=launchRole(components,spec.launch);
  const previous=json(path.join(root,'quietshift.project.json'));
  must(previous.id===config.id && previous.kind===config.kind && previous.mode===config.mode && previous.entry===layout.entry,
    '多组件发布必须沿用原项目身份和平台。');
  const legacy=spec.legacyBridge;
  if(legacy!==undefined) {
    must(keys(legacy,['tag','file']) && number(legacy.tag)>0 && typeof legacy.file==='string' &&
      previous.files?.length===1 && previous.files[0]===layout.entry &&
      components.some(c=>c.role==='migration'),'迁移发布需要指定版本、独立的单文件宿主和迁移安装包。');
    native.names('tauri',legacy.file,[legacy.file]);
    must(!layout.files.some(f=>f.toUpperCase()===legacy.file.toUpperCase()),
      '旧版迁移宿主需要单独构建，不能指向新版组件或安装包。');
  }
  return {components,layout,launch,legacy};
}

function inspect(root,config) {
  // A dry inspection cannot predict the tag the maintainer will release.
  const app=json(path.join(root,SPEC)).components.find(c=>c.role==='app');
  const v=app.version==='release'?Number.MAX_SAFE_INTEGER:number(app.version);
  const {components,launch,legacy}=layoutFor(root,config,v);
  return {count:components.length,launch,legacyBridge:legacy?.tag,machine:components.some(c=>c.scope==='machine'),
    migration:components.some(c=>c.role==='migration')};
}

function prepare(root,tag,folder,keyFile,seed=false) {
  root=require('node:fs').realpathSync.native(root);
  const version=serial(tag),config=settings(root);
  const spec=layoutFor(root,config,version);
  const {launch}=spec;
  const components=seed?spec.components.filter(c=>c.role!=='migration'):spec.components;
  const layout=seed?validate(components,version):spec.layout;
  const blockDir=path.join(folder,'blocks');
  const image=JSON.parse(native.packApp({root,framework:'tauri',version,blockDir,...layout}));
  const key=require('../publish.cjs').loadKey(root,config,keyFile);
  const system=protectedSet(config,version,components,image);
  const authorization=system ? crypto.sign(null,system.message,key).toString('base64') : null;
  const raw=wire.encode(config.id,version,Buffer.from(JSON.stringify({format:FORMAT,components,image,authorization,launch})),key);
  const record=decode(raw,config);
  blocks.copy(image,[blockDir]);
  const build={config,raw,record,folder,name:FILE};
  if(!seed && spec.legacy?.tag===record.tag) {
    // Address the *standalone* migration host under the original file name.
    // Only this tag may advance the old pointer. No installer in native/1.
    const file=spec.legacy.file;
    const one=JSON.parse(native.packApp({root,framework:'tauri',entry:file,files:[file],version,blockDir}));
    one.entry=one.entries[0][0]=layout.entry;
    const bytes=wire.encode(config.id,version,Buffer.from(JSON.stringify(one)),key);
    const old=require('../common.cjs').verified(bytes,config,blockDir);
    build.legacy={config,raw:bytes,record:old,image:one};
  }
  return build;
}

function compare(old,next) {
  const components=record=>{
    const entries=new Map(record.image.entries);
    return new Map(record.components.map(c=>[c.id,{...c,digests:c.files.map(n=>entries.get(n).sha256)}]));
  };
  const a=components(old),b=components(next),changed=[];
  for(const [id,c] of b) {
    const prev=a.get(id);
    if(prev) {
      must(prev.scope===c.scope && prev.role===c.role,'组件身份的角色或权限范围发生变化。');
      must(number(c.version)>=number(prev.version),'拒绝组件降级 '+id+'。');
      if(c.version===prev.version) {
        must(require('node:util').isDeepStrictEqual(c,prev),'同一组件版本的内容已改变 '+id+'。');
        continue;
      }
    }
    changed.push(id);
  }
  return {changed,removed:[...a.keys()].filter(id=>!b.has(id)),
    machine:Boolean(next.system && old.system?.digest!==next.system.digest)};
}

function next(old,build) {
  if(!old) return 'published';
  const prior=decode(old,build.config);
  if(prior.version>build.record.version) return 'older';
  if(prior.version===build.record.version) {
    must(old.equals(build.raw),'不能复用版本签发不同的组件集合。');
    return 'unchanged';
  }
  compare(prior,build.record);
  return 'published';
}

module.exports={FILE,SPEC,FORMAT,executable,prepare,decode,compare,next,inspect};
