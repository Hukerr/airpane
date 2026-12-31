'use strict';
const fs=require('node:fs');
const store=require('../bootstrap/store.cjs');
const {fetchSDK}=require('../bootstrap/loader.cjs');
const {options}=require('./format.cjs');
const {probe}=require('./execute.cjs');

// Only this fixed resolver accesses the network and updates the per-authority
// cache. One serialized archive is returned so a later build cannot change it.
async function resolve(opts) {
  let cache;
  try {cache=await store.open(opts);}
  catch(e) {
    if(e.message!=='Cache directory already in use') throw e;
    for(let i=0;i<40 && !cache;i++) {
      await require('node:timers/promises').setTimeout(75+Math.floor(Math.random()*75));
      try {cache=await store.open(opts);}
      catch(err) {if(err.message!=='Cache directory already in use') throw err;}
    }
    if(!cache) return {state:'busy',image:store.confirmed(opts)};
  }
  try {
    let state='offline';
    try {
      const result=await fetchSDK(opts,cache,new AbortController().signal);
      state='unchanged';
      if(result) {
        state='rejected';
        state=(await cache.stage(result.raw??result)).type;
        if(['staged','unchanged'].includes(state)) await result.save?.().catch(()=>{});
      }
    } catch { /* Keep a working, previously verified version. */ }
    const {pending,current,previous}=cache.info();
    for(const row of [pending,current,previous]) {
      if(!row || !opts.rule.accepts(row.version)) continue;
      await cache.begin(row);
      let image;
      try {image=cache.read(row);probe(image);}
      catch {
        await cache.reject();
        state='quarantined';
        continue;
      }
      await cache.accept();
      return {image,state};
    }
    return {state};
  } finally {await cache.close();}
}
if(require.main===module) {
  const {setting,appKey}=JSON.parse(fs.readFileSync(0,'utf8'));
  resolve(options(setting,appKey)).then(({image,state})=>{
    process.stdout.write(state+'\n');
    if(image) process.stdout.write(image.raw);
  }).catch(()=>{process.exitCode=1;});
}
module.exports={resolve};
