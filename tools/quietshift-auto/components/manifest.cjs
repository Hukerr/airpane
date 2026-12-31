'use strict';
const path=require('node:path');
const fs=require('node:fs');
const crypto=require('node:crypto');
const {wire,serial,releaseTag,must,json,settings}=require('../common.cjs');
const native=require('../sdk/quietshift-native/image.cjs');
const blocks=require('../sdk/quietshift-native/blocks.cjs');

const FILE='components.qsu', SPEC='quietshift.components.json';
const {FORMAT,executable,number,keys,validate,launchRole,protectedSet,decode,verifyPair,compare}=
  require('../sdk/auto/catalog.cjs');

function layoutFor(root,config,version) {
  const spec=json(path.join(root,SPEC));
  must(config.kind==='tauri' && keys(spec,['format','components','launch','legacyBridge','portable']) && spec.format===FORMAT &&
    Array.isArray(spec.components),'原生应用需要 quietshift/components/1 配置。');
  const components=spec.components.map(c=>({scope:'user',requires:{},...c,
    version:c?.version==='release'?releaseTag(version):c?.version}));
  const layout=validate(components,version);
  const launch=launchRole(components,spec.launch);
  const previous=json(path.join(root,'quietshift.project.json'));
  must(previous.id===config.id && previous.kind===config.kind && previous.mode===config.mode && previous.entry===layout.entry,
    '多组件发布必须沿用原项目身份和平台。');
  const legacy=spec.legacyBridge,portable=spec.portable;
  // These are build instructions only. Both signed formats and every logical
  // path stay unchanged, including the protected catalog read by old hosts.
  const mirrors=new Set();
  if(portable!==undefined) {
    must(keys(portable,['legacy','sameImage']) && portable.legacy===true && !legacy &&
      launch==='app' && previous.files?.length===1 && previous.files[0]===layout.entry &&
      components.every(c=>c.role!=='migration' && (c.role!=='app'||c.files.length===1)),
      '便携版要求单程序入口、legacy: true，不能同时使用安装器或独立桥接宿主。');
    const ids=portable.sameImage===undefined?[]:portable.sameImage;
    must(Array.isArray(ids) && ids.length<=63,'sameImage 需要组件 ID 列表。');
    for(const id of ids) {
      const c=components.find(row=>row.id===id);
      must(c && ['admin','service','launcher','bootstrap','supervisor'].includes(c.role) &&
        c.files.length===1 && c.version===releaseTag(version) && !mirrors.has(c.files[0]),
        '复用主程序的角色必须唯一、仅含一个映像并与主程序同版。');
      mirrors.add(c.files[0]);
    }
  }
  if(legacy!==undefined) {
    must(keys(legacy,['tag','file']) && number(legacy.tag)>0 && typeof legacy.file==='string' &&
      previous.files?.length===1 && previous.files[0]===layout.entry &&
      components.some(c=>c.role==='migration'),'迁移发布需要指定版本、独立的单文件宿主和迁移安装包。');
    native.names('tauri',legacy.file,[legacy.file]);
    must(!layout.files.some(f=>f.toUpperCase()===legacy.file.toUpperCase()),
      '旧版迁移宿主需要单独构建，不能指向新版组件或安装包。');
  }
  return {components,layout,launch,legacy,portable,mirrors};
}

function inspect(root,config) {
  // A dry inspection cannot predict the tag the maintainer will release.
  const app=json(path.join(root,SPEC)).components.find(c=>c.role==='app');
  const v=app.version==='release'?Number.MAX_SAFE_INTEGER:number(app.version);
  const {components,launch,legacy,portable}=layoutFor(root,config,v);
  return {count:components.length,launch,legacyBridge:legacy?.tag,machine:components.some(c=>c.scope==='machine'),
    migration:components.some(c=>c.role==='migration'),services:components.some(c=>c.role==='service'),...(portable?{portable:true,sameImage:portable.sameImage??[]}:{})};
}

function pack(root,version,blockDir,layout,mirrors,selected) {
  const files=layout.files.filter(n=>!mirrors.has(n));
  const image=JSON.parse(native.packApp({root,framework:'tauri',version,blockDir,entry:layout.entry,files,
    describe:selected?.describe(root,files)}));
  if(mirrors.size) {
    const specs=new Map(image.entries),app=specs.get(layout.entry);
    for(const name of mirrors) {
      // Support existing staging pipelines that already make physical copies.
      // Never silently replace an independently supplied, different binary.
      const filename=path.join(root,name);
      if(fs.lstatSync(filename,{throwIfNoEntry:false})) {
        const stat=require('../common.cjs').plain(filename,blocks.BUDGET);
        must(stat.size===app.size && blocks.describe(filename,stat.size).sha256===app.sha256,
          '复用角色的已有文件与主程序不同。');
      }
      specs.set(name,app);
    }
    image.entries=layout.files.map(n=>[n,specs.get(n)]);
    native.parseImage(Buffer.from(JSON.stringify(image)),version);
  }
  return image;
}

function prepare(root,tag,folder,keyFile,seed=false,selected) {
  root=require('node:fs').realpathSync.native(root);
  const version=serial(tag),config=settings(root);
  const spec=layoutFor(root,config,version);
  const {launch}=spec;
  const components=seed?spec.components.filter(c=>c.role!=='migration'):spec.components;
  const layout=seed?validate(components,version):spec.layout;
  const blockDir=path.join(folder,'blocks');
  const image=pack(root,version,blockDir,layout,spec.mirrors,selected);
  let bridge;
  if(!seed && spec.legacy?.tag===releaseTag(version)) {
    const file=spec.legacy.file;
    bridge=JSON.parse(native.packApp({root,framework:'tauri',entry:file,files:[file],version,blockDir,
      describe:selected?.describe(root,[file])}));
  }
  const key=require('../publish.cjs').loadKey(root,config,keyFile);
  const system=protectedSet(config,version,components,image);
  const authorization=system ? crypto.sign(null,system.message,key).toString('base64') : null;
  const raw=wire.encode(config.id,version,Buffer.from(JSON.stringify({format:FORMAT,components,image,authorization,launch})),key);
  const record=decode(raw,config);
  blocks.copy(image,[blockDir]);
  const build={config,raw,record,folder,name:FILE};
  if(!seed && spec.portable) {
    const one={...image,entries:image.entries.filter(([name])=>name===layout.entry)};
    const bytes=wire.encode(config.id,version,Buffer.from(JSON.stringify(one)),key);
    verifyPair(raw,bytes,config);
    build.portable=true;
    build.legacy={config,raw:bytes,record:require('../common.cjs').verified(bytes,config),image:one};
  } else if(bridge) {
    // Address the *standalone* migration host under the original file name.
    // Only this tag may advance the old pointer. No installer in native/1.
    const one=bridge;
    one.entry=one.entries[0][0]=layout.entry;
    const bytes=wire.encode(config.id,version,Buffer.from(JSON.stringify(one)),key);
    const old=require('../common.cjs').verified(bytes,config,blockDir);
    build.legacy={config,raw:bytes,record:old,image:one};
  }
  return build;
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

module.exports={FILE,SPEC,FORMAT,executable,prepare,decode,compare,next,inspect,verifyPair};
