'use strict';
// The browser and the command line parse the same file, with bounded reads.
// The integrity trailer detects damage. Trust comes from Studio's Ed25519 release.
async function readRelease(blob) {
  const fail = message => {throw Object.assign(Error(message),{public:true,code:'BUNDLE'});};
  const verify = (value,message='发布包损坏，请重新构建。') => {if(!value) fail(message);};
  const read = async file => new Uint8Array(await file.arrayBuffer());
  async function digest(bytes) {
    const hash = await globalThis.crypto.subtle.digest('SHA-256',bytes);
    return Array.from(new Uint8Array(hash),b=>b.toString(16).padStart(2,'0')).join('');
  }
  const decode = bytes=>new TextDecoder('utf-8',{fatal:true}).decode(bytes);
  try {
    verify(blob.size>=72 && blob.size<=2**31+1048576+72);
    const end=await read(blob.slice(-72));
    verify(decode(end.subarray(68))==='QSR1','请选择 qs build 生成的 .qsrelease 文件。');
    const length=new DataView(end.buffer,end.byteOffset).getUint32(64,true);
    verify(length>0 && length<=1048576 && length+72<=blob.size);
    const last=blob.size-length-72;
    const raw=await read(blob.slice(last,last+length));
    verify(await digest(raw)===decode(end.subarray(0,64)));
    const doc=JSON.parse(decode(raw));
    const {id,kind,mode,entry,page,hooks,files,target}=doc;
    verify(doc.format==='quietshift/upload/1' && typeof id==='string' && /^[a-z0-9][a-z0-9._-]{0,79}$/.test(id) &&
      ['electron','tauri','python'].includes(kind) && (mode==='standard'||mode==='assist'&&kind==='python') &&
      (kind==='electron'?target==='electron':typeof target==='string'&&/^[a-z0-9]+-[a-z0-9]+$/.test(target)));
    verify(Array.isArray(files) && files.length>=1 && files.length<=256 && last<=2**31);
    let offset=0;
    const names=new Set(), parts=[];
    for(const {name,size,hashes} of files) {
      verify(typeof name==='string' && name.length<=180 && name===name.normalize('NFC') &&
        name.split('/').every(x=>/^[\p{L}\p{N}_-][\p{L}\p{N}_. -]*$/u.test(x) && !/[ .]$/.test(x) && !/^node_modules$/i.test(x)) &&
        !/\.(?:pem|p12|pfx|key|env|crt|db|sqlite3?|qsbak|qsrelease|studio\.json|session\.json|qsu|qsapp|qsb)$/i.test(name) &&
        !names.has(name.toUpperCase()) && Number.isSafeInteger(size) && size>=0 && offset+size<=last);
      names.add(name.toUpperCase());
      verify(Array.isArray(hashes) && hashes.length===Math.ceil(size/4194304));
      const file=blob.slice(offset,offset+size);
      for (const [index,hash] of hashes.entries()) {
        const pos=index*4194304;
        verify(await digest(await read(file.slice(pos,pos+4194304)))===hash,'发现内容损坏，未上传任何文件。');
      }
      offset+=size;
      parts.push({name,file,active:true});
    }
    verify(offset===last && parts.some(f=>f.name===entry && f.file.size));
    if(kind==='electron') verify([page,hooks].every(n=>parts.some(f=>f.name===n)) && new Set([entry,hooks,page]).size===3);
    if(mode==='assist') verify(entry==='image/adapter.py' && parts.some(f=>f.name==='image/quietshift_assist/runtime.py'));
    return {id,kind,mode,target,entry,page,hooks,parts,bytes:last,checksum:decode(end.subarray(0,64))};
  } catch(e) {
    if (e.public) throw e;
    fail('无法解析发布包，请重新构建。');
  }
}
if (typeof module!=='undefined') module.exports={readRelease};
