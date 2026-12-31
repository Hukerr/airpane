'use strict';
const fs=require('node:fs'),path=require('node:path'),os=require('node:os');
const {spawnSync}=require('node:child_process');
const {createHash}=require('node:crypto');
const {plain,must,sha,directory}=require('../common.cjs');
const {materialize}=require('../bootstrap/store.cjs');
const blocks=require('../sdk/quietshift-native/blocks.cjs');
const {need}=require('../bootstrap/format.cjs');

function clean(home=false) {
  const env={};
  for(const [name,v] of Object.entries(process.env)) {
    if(/^(SystemRoot|SystemDrive|windir|temp|tmp|tmpdir|lang)$/i.test(name) ||
      home && /^(HOME|USERPROFILE|LOCALAPPDATA)$/i.test(name)) env[name]=v;
  }
  // Windows may repopulate USERPROFILE when it is omitted. A worker
  // needs no home and must not discover the developer's signing directory.
  if(!home) Object.assign(env,{HOME:'',USERPROFILE:''});
  return env;
}

// Node permissions reduce accidental exposure. The security boundary is the
// fixed authority and the review of signed releases, not a JS sandbox.
function run(image,root,names,probe=false) {
  const parent=fs.realpathSync.native(os.tmpdir());
  const temp=fs.mkdtempSync(path.join(parent,'qs-tools-'));
  try {
    const dir=materialize(temp,image);
    const input=directory(path.join(temp,'input'));
    let budget=blocks.BUDGET;
    const rows=names.map(name=>{
      need(typeof name==='string' && path.relative(input,path.join(input,name)).split(path.sep).join('/')===name &&
        !name.split('/').includes('..'),'tool input');
      const out=path.join(input,name);
      directory(path.dirname(out));
      if(probe) fs.writeFileSync(out,'probe',{flag:'wx'});
      else {
        const file=path.join(root,name);
        budget-=plain(file,budget).size;
        fs.copyFileSync(file,out,fs.constants.COPYFILE_EXCL|fs.constants.COPYFILE_FICLONE);
      }
      return {name,size:plain(out,blocks.BUDGET).size};
    });
    need(!temp.includes('*') && !temp.includes(','),'ambiguous permission path');
    const args=['--permission','--allow-fs-read='+dir,'--allow-fs-read='+input];
    const opts={env:clean(),cwd:input,windowsHide:true,killSignal:'SIGKILL',timeout:probe?8000:180000,
      maxBuffer:16<<20,input:JSON.stringify(rows)};
    const r=spawnSync(process.execPath,[...args,path.join(dir,'tools/worker.cjs')],opts);
    need(r.status===0,'build worker failed');
    const reply=JSON.parse(r.stdout);
    need(reply.api===1 && reply.version===image.version && Array.isArray(reply.entries) &&
      reply.entries.length===rows.length && reply.entries.every((e,i)=>Array.isArray(e) &&
        e.length===2 && e[0]===rows[i].name && e[1]?.size===rows[i].size),'build plan');
    blocks.validate({entries:reply.entries});
    if(probe) {
      const spec=reply.entries[0][1],id=sha('probe');
      need(spec.size===5 && spec.sha256===id && spec.blocks.length===1 && spec.blocks[0][1]===id,'build probe');
      // Test the installed layout. Build-only modules must not accidentally
      // satisfy a require() which would fail on a user's device.
      for(const name of ['tools','native']) fs.rmSync(path.join(dir,name),{recursive:true});
      fs.copyFileSync(path.resolve(__dirname,'../bootstrap/trust.json'),path.join(dir,'bootstrap/trust.json'),
        fs.constants.COPYFILE_EXCL);
      const test=spawnSync(process.execPath,[...args,path.join(__dirname,'probe.cjs'),dir,image.version],opts);
      need(test.status===0 && test.stdout.toString()==='ready '+image.version,'bridge probe');
    }
    return new Map(reply.entries);
  } finally {fs.rmSync(temp,{recursive:true,force:true,maxRetries:5});}
}

function probe(image) {run(image,null,['probe.bin'],true);}

// Re-read the approved source tree. Only block lengths are left to the new
// algorithm. Never sign a worker-supplied path, digest, file or manifest.
function verifiedPlan(image,root,names) {
  const proposed=run(image,root,names);
  return (file,size,save)=>{
    const name=path.relative(root,file).split(path.sep).join('/');
    const spec=proposed.get(name);
    must(spec?.size===size && plain(file,blocks.BUDGET).size===size,'分块计划与已批准的输入不一致。');
    const hash=createHash('sha256'),parts=[];
    const fd=fs.openSync(file,'r');
    let tail;
    try {
      for(const [n,id] of spec.blocks) {
        const b=Buffer.allocUnsafe(n);
        let off=0;
        while(off<n) {
          const k=fs.readSync(fd,b,off,n-off);
          must(k>0,'构建期间资源发生变化。');
          off+=k;
        }
        tail=blocks.guard(b,tail);
        const digest=sha(b);
        must(digest===id,'构建计划中的资源块与原文件不一致。');
        save(digest,b);
        parts.push([n,digest]);
        hash.update(b);
      }
      const sha256=hash.digest('hex');
      must(sha256===spec.sha256 && fs.fstatSync(fd).size===size,'构建期间资源摘要发生变化。');
      return {size,sha256,blocks:parts};
    } finally {fs.closeSync(fd);}
  };
}
module.exports={clean,probe,verifiedPlan};
