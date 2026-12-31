'use strict';
const {must}=require('../common.cjs');
const {openComponents}=require('./index.cjs');

// Local supervisor IPC, never expose the stream or a commit command to a
// renderer. The lifetime of the claim and trial is the lifetime of this pipe.
async function bridge(root,argv) {
  must(argv.length<=1,'用法 start.cjs components [旧版标签]');
  const manager=await openComponents(root,{legacyTag:argv[0]});
  function reply(message) {
    process.stdout.write(JSON.stringify(message)+'\n');
  }
  async function request(s) {
    const {op,hash}=JSON.parse(s);
    switch(op) {
      case 'stage':case 'retry-authorization':
        return manager.stage({retryAuthorization:op==='retry-authorization'});
      case 'confirm':return manager.confirm(hash,true);
      case 'rollback':return manager.rollback(hash);
      case 'failed-boot':return manager.failedBoot();
      case 'current':return manager.current();
      default:throw Error('Unknown operation');
    }
  }
  try {
    reply({format:'quietshift/component-bridge/1',current:manager.current()});
    let line='';
    for await(const chunk of process.stdin) {
      const lines=(line+chunk.toString('latin1')).split('\n');
      line=lines.pop();
      must(line.length<=512,'请求过长。');
      for(const s of lines) {
        must(s.length<=512,'请求过长。');
        try {reply({ok:true,value:await request(s)});}
        catch(e) {
          const safe=e.public || ['EPERM','EACCES','EBUSY','ENOSPC','ENOENT','ETIMEDOUT'].includes(e.code);
          reply({ok:false,code:safe?e.code:'UPDATE_REJECTED'});
        }
      }
    }
  } finally {await manager.close();}
}
module.exports={bridge};
