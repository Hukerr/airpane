'use strict';
// A static origin may close a connection while the block consumer is fsyncing.
// Use the native HTTP parser for this stream, including HTTP/1.0 EOF. Never
// follow a redirect, send cookies, inherit URL credentials or relax TLS.
const https=require('node:https');
const {wire,must}=require('../../common.cjs');

function get(url,headers,signal) {
  must(wire.sourceKind(url.href)==='https','需要 HTTPS 组件源。');
  return new Promise((resolve,reject)=>{
    const req=https.get(url,{headers,signal,rejectUnauthorized:true},res=>{
      res.on('error',()=>{}); // async iteration also checks the stream error
      resolve(res);
    });
    req.once('error',reject);
  });
}

async function fetchBlock(url,{headers,signal}) {
  const res=await get(url,headers,signal);
  // Preserve duplicate headers so the strict Range and length checks reject
  // ambiguous responses. The SDK still owns timeouts, limits and SHA-256.
  return {status:res.statusCode,headers:{get:name=>res.headersDistinct[name]?.join(', ')??null},
    stream:res,body:{cancel:()=>res.destroy()}};
}

async function manifest(source,signal,timeoutMs) {
  if(wire.sourceKind(source)==='file') return wire.readLocal(source);
  const max=16<<20;
  const res=await get(new URL(source),{'Accept-Encoding':'identity','Cache-Control':'no-cache'},
    AbortSignal.any([signal,AbortSignal.timeout(timeoutMs)]));
  try {
    const h=name=>res.headersDistinct[name]?.join(', ');
    const length=h('content-length'),encoding=h('content-encoding'),transfer=h('transfer-encoding');
    if(res.statusCode!==200 || h('content-range')!==undefined ||
        (encoding!==undefined && encoding.toLowerCase()!=='identity') ||
        (transfer!==undefined && (transfer.toLowerCase()!=='chunked'||length!==undefined)) ||
        (length!==undefined && (!/^[1-9][0-9]*$/.test(length)||Number(length)>max)))
      throw Error('Invalid update response, HTTP '+res.statusCode);
    const parts=[];
    let size=0;
    for await(const chunk of res) {
      size+=chunk.length;
      if(size>max) throw Error('Bundle too large');
      parts.push(chunk);
    }
    must(res.complete && (length===undefined||size===Number(length)),'组件清单未传输完成。');
    return Buffer.concat(parts,size);
  } finally {res.destroy();}
}

module.exports={fetchBlock,manifest};
