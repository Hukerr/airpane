'use strict';
const path=require('node:path');
const {need}=require('./format.cjs');
const fs=require('node:fs');
const wire=require('../sdk/quietshift/engine/wire.cjs');

function load(root,expected) {
  const api=require(path.join(root,'runtime.cjs'));
  need(api.api===1 && api.version===expected &&
    ['openAuto','openDesktop','readBase','channel','inspect','health'].every(k=>typeof api[k]==='function'),'runtime contract');
  // This loader ships with the component engine. A newer runtime must retain
  // all its entry points, including during cold start and a manual SDK refresh.
  const engine=api.components;
  need(engine?.api===1 && ['check','review','manifest','receive'].every(k=>typeof engine[k]==='function'),
    'component contract');
  return api;
}

async function start() {
  const [root,expected]=process.argv.slice(2);
  const api=load(root,expected);
  need(await api.health()===true,'health');
  need(await api.components.check()===true,'component health');
  // Test one real poll against a synthetic signed manifest. No desktop,
  // customer data, contact with a release server or user-provided code.
  const {privateKey,publicKey}=require('node:crypto').generateKeyPairSync('ed25519');
  const id='org.quietshift.test';
  const cacheDir=fs.mkdtempSync(path.join(root,'.probe-'));
  const source=path.join(cacheDir,'test.qsu');
  fs.writeFileSync(source,wire.encode(id,2,Buffer.from('example'),privateKey));
  const channel=await api.channel({id,cacheDir,source,quietMs:60000,intervalMs:0,
    publicKey:publicKey.export({format:'pem',type:'spki'})},async()=>({
    status:()=>({updater:{highestVersion:1}}),close:async()=>{},
  }));
  try {
    need(await channel.check()===2 && channel.status().queuedVersion===2,'poll');
  } finally {
    await channel.close();
    fs.rmSync(cacheDir,{recursive:true,force:true});
  }
  process.stdout.write('ready '+expected);
}
if(require.main===module) start().catch(()=>{process.exitCode=1;});
module.exports={load};
