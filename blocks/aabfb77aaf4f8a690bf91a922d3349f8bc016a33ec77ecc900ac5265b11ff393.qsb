'use strict';
// Stable, installed entry. Neither feed can replace this file or its trust root.
const diagnostics=require('./diagnostics/index.cjs');
const {openAuto:single,inspect,refreshSDK}=require('./bootstrap/loader.cjs');
async function openAuto(root,options={}) {
  const file=require('node:path').join(root,'component-base.qsu');
  if(require('node:fs').existsSync(file)) {
    const session=diagnostics.begin(root,options);
    session.log.step('startup');
    try {
      const app=await require('./components/index.cjs').openComponentDesktop(root,{...options,...session.callbacks()});
      return session.attach(app);
    } catch(error) {session.log.error(error,'startup');throw error;}
  }
  return single(root,options);
}
const {status:sdkStatus}=require('./bootstrap/install.cjs');
const {readBase}=require('./runtime.cjs');

if (require.main===module) {
  const args=process.argv.slice(2);
  if(args[0]==='components') {
    require('./components/bridge.cjs').bridge(__dirname,args.slice(1)).catch(()=>{process.exitCode=1;});
  } else if (args[0]==='checks') {
    require('./bootstrap/policy.cjs').command(__dirname,args.slice(1)).then(
      result=>console.log(JSON.stringify(result)),e=>{console.error(e.message);process.exitCode=1;});
  } else if (args[0]==='native' || args[0]==='sdk') {
    Promise.resolve().then(()=>{
      if(args[0]==='native' && args.length===2) {
        if(args[1]==='--sdk-plan') return require('./bootstrap/install.cjs').nativePlan(__dirname);
        return inspect(__dirname,args[1]);
      }
      if(args[0]==='native' && args[2]==='--stdin' &&
        (args.length===3 || (args.length===4 && args[3]==='--cached-sdk'))) return (async()=>{
        const parts=[];
        let n=0;
        for await(const chunk of process.stdin) {
          n+=chunk.length;
          if(n>16777216) throw Error('Application manifest too large');
          parts.push(chunk);
        }
        return inspect(__dirname,args[1],{manifest:Buffer.concat(parts,n),cachedSDK:args.length===4});
      })();
      if(args[0]==='sdk' && args.length===1) return sdkStatus(__dirname);
      if(args[0]==='sdk' && args.length===2 && args[1]==='check') return refreshSDK(__dirname);
      throw Error('Use sdk [check] or native v1.2.3 [--stdin [--cached-sdk]]');
    }).then(result=>console.log(JSON.stringify(result)),error=>{
      console.error(error.message);
      process.exitCode=1;
    });
  } else if (['logs','report','preview'].includes(args[0])) {
    diagnostics.command(__dirname,args).then(result=>console.log(JSON.stringify(result,null,2)),
      e=>{console.error(e.message);process.exitCode=1;});
  } else {
    openAuto(__dirname,{runtime:args[0],onDiagnostic:({record,file})=>{
      if(record.where!=='sdk') console.error('QuietShift',record.stage,record.summary,file||'无法保存诊断日志');
    }}).catch(()=>{process.exitCode=1;});
  }
}
module.exports = {openAuto,readBase,inspect,sdkStatus,refreshSDK};
