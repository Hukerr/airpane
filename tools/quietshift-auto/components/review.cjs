'use strict';
const {isDeepStrictEqual:same}=require('node:util');
const {must}=require('../common.cjs');

// Always use the installed decoder before evaluating the signed SDK. A
// disagreement is a release rejection, never a reason to retry with fewer checks.
async function review(api,config,record,active,diff) {
  const policy={id:config.id,kind:config.kind,target:config.target,publicKey:config.publicKey};
  const reply=await api.components.review(Buffer.from(record.raw),policy,
    active?Buffer.from(active.raw):undefined);
  const expected={format:'quietshift/component-check/1',id:config.id,version:record.version,
    digest:record.hash,entry:record.image.entry,catalog:record.system?.digest??''};
  must(reply && Object.keys(expected).every(k=>reply[k]===expected[k]) &&
    same(reply.diff,active?diff:null),'SDK 与安装端的组件判断不一致。','SDK_CONFLICT');
  const {bytes,distinctBytes,distinctBlocks,missingBytes}=reply.resources??{};
  must([bytes,distinctBytes,distinctBlocks,missingBytes].every(x=>Number.isSafeInteger(x)&&x>=0) &&
    missingBytes<=distinctBytes && distinctBytes<=bytes && bytes<=2**31,
    'SDK 资源统计无效。','SDK_CONFLICT');
  return {...expected,sdk:api.version,resources:{bytes,distinctBytes,distinctBlocks,missingBytes}};
}

module.exports={review};
