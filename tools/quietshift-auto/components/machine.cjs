'use strict';
const path=require('node:path'),net=require('node:net'),fs=require('node:fs');
const {randomBytes}=require('node:crypto');
const {spawn}=require('node:child_process');
const {once}=require('node:events');
const {data,sha,must,directory}=require('../common.cjs');
const {files,checkedDir,verify,create}=require('./slots.cjs');
const blocks=require('../sdk/quietshift-native/blocks.cjs');

function location(root,record) {
  if(!record.system) return null;
  return path.join(root,'component-machine',record.system.digest);
}

function ready(root,record) {
  const dir=location(root,record);
  if(!dir || !fs.lstatSync(dir,{throwIfNoEntry:false})) return false;
  verify(dir,record.system.files);
  return true;
}

function policy(root) {
  const file=path.join(root,'component-policy.json');
  if(!fs.existsSync(file)) return;
  const hash=require('../common.cjs').json(file).gateSha256;
  must(typeof hash==='string' && /^[0-9a-f]{64}$/.test(hash),'本机安装策略不完整。');
  return hash;
}

function gate(root,hash) {
  const bin=path.join(checkedDir(root),process.platform==='win32'?'qs-gate.exe':'qs-gate');
  must(typeof hash==='string' && sha(data(bin,32<<20))===hash,'授权程序与安装时固定的摘要不匹配。');
  return bin;
}

// The privileged receiver only receives signed public bytes. No user paths,
// destination paths or command strings cross the elevation boundary.
async function deliver(bin,record,dirs) {
  const {signature,message}=record.system;
  const token=randomBytes(32).toString('hex');
  const sockets=new Set();
  let sent=false,failed;
  const server=net.createServer(socket=>{
    sockets.add(socket);
    socket.on('error',()=>{});
    socket.once('close',()=>sockets.delete(socket));
    socket.setTimeout(10000,()=>socket.destroy());
    let head='';
    function handshake(chunk) {
      head+=chunk.toString('latin1');
      if(head.length<64) return;
      if(sent || head!==token) return socket.destroy();
      socket.removeListener('data',handshake);
      sent=true;
      socket.setTimeout(180000);
      pump(socket).catch(e=>{failed=e;socket.destroy();});
    }
    socket.on('data',handshake);
  });
  async function pump(socket) {
    const size=Buffer.alloc(4);
    size.writeUInt32BE(signature.length+message.length);
    socket.write(Buffer.concat([size,signature,message]));
    const read=blocks.reader(dirs);
    for(const file of files(record,'machine')) {
      for(const [n,hash] of file.blocks) {
        if(!socket.write(read(n,hash))) await once(socket,'drain');
      }
    }
    socket.end();
  }
  server.maxConnections=8;
  try {
    server.listen(0,'127.0.0.1');
    await once(server,'listening');
    const child=spawn(bin,['--authorize',String(server.address().port),token],{
      cwd:path.dirname(bin),stdio:'ignore',windowsHide:true,timeout:300000,
      env:Object.fromEntries(Object.entries(process.env).filter(([key])=>
        /^(SystemRoot|SystemDrive|WINDIR|TEMP|TMP|LANG|DISPLAY|XAUTHORITY|DBUS_SESSION_BUS_ADDRESS)$/i.test(key)))
    });
    const [code]=await once(child,'exit');
    if(code===2) return false;
    must(!failed && sent && code===0,'系统未能完成受保护组件安装。');
    return true;
  } finally {
    for(const socket of sockets) socket.destroy();
    server.close();
  }
}

async function install(root,record,dirs,options) {
  if(options.installMachine) {
    // For an application's preinstalled package service. Its side must
    // authenticate the same authorization independently, as qs-gate does.
    const packet=Object.freeze({digest:record.system.digest,signature:Buffer.from(record.system.signature),
      message:Buffer.from(record.system.message),files:files(record,'machine'),read:blocks.reader(dirs)});
    return (await options.installMachine(packet))===true;
  }
  return deliver(gate(root,options.gateSha256),record,dirs);
}

async function preflight(record,home,dirs,verifyMachine) {
  const folder=fs.mkdtempSync(path.join(home,'.verify-'));
  const list=files(record,'machine');
  try {
    create(folder,list,dirs);
    must(await verifyMachine(folder,record.tag,Object.freeze(list.map(f=>f.name)))===true,
      '管理员组件未通过应用发布者验证。');
    verify(folder,list);
  } finally {fs.rmSync(folder,{recursive:true,force:true,maxRetries:3});}
}

async function migrate(record,home,dirs,adapter,beforeRequest) {
  const items=files(record,'migration');
  must(items.length===1 && typeof adapter?.verify==='function' && typeof adapter?.install==='function',
    '本机缺少可信安装入口，需要应用提供迁移安装器。','MIGRATION_REQUIRED');
  const folder=fs.mkdtempSync(path.join(directory(home),'.setup-'));
  try {
    create(folder,items,dirs);
    const setup=Object.freeze({file:path.join(folder,items[0].name),sha256:items[0].sha256,tag:record.tag});
    must(await adapter.verify(setup)===true,'安装程序未通过应用发布者验证。');
    verify(folder,items);
    beforeRequest();
    return (await adapter.install(setup))===true;
  } finally {
    fs.rmSync(folder,{recursive:true,force:true,maxRetries:4});
  }
}
module.exports={location,ready,gate,install,migrate,policy,preflight};
