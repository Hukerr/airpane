'use strict';
// Inspect only the deterministic, non-ZIP64 archive produced by packbridge.
// Never execute anything from a Release attachment or the Git update branch.
const fs = require('node:fs');
const path = require('node:path');
const zlib = require('node:zlib');
const {isDeepStrictEqual:same} = require('node:util');
const {sha,must,settings} = require('./quietshift-auto/common.cjs');
const marker = Buffer.from('AirPane-QuietShift-Bridge-v1');
const spec = require('../quietshift.components.json');
const node = '86fc4785327db5f5c7558dc6156c543b433c313e813a222e088086222ab4afa6';
const license = '5888dbb9a1d2b18f2c3e6c5f6af1b39de658372b402a0577b002777f14c62ace';

function embedded(data) {
  const ends=[];
  for(let i=data.indexOf(marker,22); i>=22; i=data.indexOf(marker,i+1)) {
    if(data.readUInt32LE(i-22)===0x06054b50 && data.readUInt16LE(i-2)===marker.length) ends.push(i-22);
  }
  must(ends.length===1,'Expected one embedded bridge');
  const e=ends[0], size=data.readUInt32LE(e+12), pos=data.readUInt32LE(e+16);
  const start=e-size-pos, count=data.readUInt16LE(e+10);
  must(start>=0 && size>0 && pos>0 && count>0 && count<=256 && data.readUInt32LE(start)===0x04034b50,'Invalid bridge');
  return {zip:data.subarray(start,e+22+marker.length),pos,count};
}

function inspect(data, out, all=false) {
  const {zip,pos,count}=embedded(data);
  const expected=new Set(spec.components.slice(2,4).flatMap(c=>c.files));
  const files=new Map(),seen=new Set();
  let at=pos, total=0, version;
  for(let i=0;i<count;i++) {
    must(zip.readUInt32LE(at)===0x02014b50 && zip.readUInt16LE(at+10)===8,'Invalid bridge entry');
    const size=zip.readUInt32LE(at+24), len=zip.readUInt32LE(at+20);
    const nameLen=zip.readUInt16LE(at+28), extra=zip.readUInt16LE(at+30), comment=zip.readUInt16LE(at+32);
    const local=zip.readUInt32LE(at+42);
    const name=zip.toString('utf8',at+46,at+46+nameLen);
    at+=46+nameLen+extra+comment;
    const digest=zip.toString('ascii',at-comment,at);
    total+=size;
    must(total<=256*1024*1024 && comment===64 && !seen.has(name.toLowerCase()) &&
      name.split('/').every(k=>/^[A-Za-z0-9_-][A-Za-z0-9._-]*$/.test(k) && !k.endsWith('.')) &&
      zip.readUInt32LE(local)===0x04034b50 && zip.readUInt16LE(local+26)===nameLen &&
      zip.toString('utf8',local+30,local+30+nameLen)===name,'Invalid bridge path or size');
    seen.add(name.toLowerCase());
    const offset=local+30+nameLen+zip.readUInt16LE(local+28);
    must(offset+len<=pos,'Invalid compressed data');
    const raw=zlib.inflateRawSync(zip.subarray(offset,offset+len),{maxOutputLength:Math.max(size,1)});
    must(raw.length===size && sha(raw)===digest,'Bridge file digest mismatch');
    files.set(name,digest);
    if(name==='quietshift.auto.json') must(same(JSON.parse(raw),settings(process.cwd())),'Different app identity');
    else if(name==='package.json') {
      const pkg=JSON.parse(raw);
      must(pkg.name==='quietshift-auto' && pkg.private===true,'Unexpected SDK package');
      version=pkg.version;
    }
    if(all || expected.has(name)) {
      const target=path.join(out,name);
      fs.mkdirSync(path.dirname(target),{recursive:true});
      fs.writeFileSync(target,raw,{flag:'wx'});
      expected.delete(name);
    }
  }
  must(at===zip.length-marker.length-22 && !expected.size && files.has('quietshift.auto.json') &&
    files.get('runtime/node.exe')===node && files.get('runtime/LICENSE')===license &&
    files.get('bootstrap/trust.json')===sha(fs.readFileSync(path.join(__dirname,'quietshift-auto/bootstrap/trust.json'))) &&
    files.get('component-check.cjs')===sha(fs.readFileSync(path.join(__dirname,'component-check.cjs'))),'Incorrect embedded runtime');
  // Reject stale files, extra executable inputs and unverified templates even
  // when their individual ZIP comments have been recomputed.
  const {native,bridge}=require('./bridge-build.cjs').inputs(version);
  must(files.size===bridge.size+4 && [...bridge].every(([name,digest])=>files.get(name)===digest),
    'Embedded bridge differs from trusted tools');
  if(!all) fs.writeFileSync(path.join(out,'qs-bridge.zip'),zip,{flag:'wx'});
  return {files:count,bridge:sha(zip),node,exe:sha(data),sdk:version,native:sha(JSON.stringify([...native].sort()))};
}
if(require.main===module) {
  const [file,out]=process.argv.slice(2);
  fs.mkdirSync(out);
  console.log(JSON.stringify(inspect(fs.readFileSync(file),out,true),null,2));
}
module.exports={inspect};
