'use strict';
// Runtime API 1. No installer, OS or launch callbacks. The caller independently
// verifies all signed addresses, roles, files, privileges and transition IDs.
const {must}=require('../../common.cjs');
const {decode,compare,verifyPair}=require('./catalog.cjs');
const {createTransfer}=require('../quietshift-native/transfer.cjs');
const {manifest,fetchBlock}=require('./transport.cjs');

function footprint(image,previous) {
  const seen=new Set(),available=new Set();
  for(const [,spec] of previous?.entries??[]) for(const [,id] of spec.blocks) available.add(id);
  let bytes=0,distinctBytes=0,missingBytes=0;
  for(const [,spec] of image.entries) {
    bytes+=spec.size;
    for(const [size,id] of spec.blocks) {
      if(seen.has(id)) continue;
      seen.add(id);
      distinctBytes+=size;
      if(!available.has(id)) missingBytes+=size;
    }
  }
  return {bytes,distinctBytes,distinctBlocks:seen.size,missingBytes};
}

function review(raw,config,previous,legacy) {
  const record=legacy?verifyPair(raw,legacy,config):decode(raw,config);
  const prior=previous?decode(previous,config):null;
  const diff=prior?compare(prior,record):null;
  return {format:'quietshift/component-check/1',id:config.id,version:record.version,
    digest:record.hash,entry:record.image.entry,catalog:record.system?.digest??'',
    diff,resources:footprint(record.image,prior?.image)};
}

async function receive(bytes,ctx,options) {
  return createTransfer(options)(bytes,{...ctx,fetchBlock});
}

function check() {
  const image={entries:[['first',{size:8,blocks:[[3,'a'],[5,'b']]}],['copy',{size:3,blocks:[[3,'a']]}]]};
  const {bytes,distinctBytes,distinctBlocks,missingBytes}=footprint(image,{entries:[image.entries[1]]});
  must(bytes===11 && distinctBytes===8 && distinctBlocks===2 && missingBytes===5,'SDK resource plan');
  return true;
}
module.exports=Object.freeze({api:1,review,footprint,manifest,receive,check});
