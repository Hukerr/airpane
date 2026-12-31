'use strict';
// This worker receives only a list of approved inputs in a private copy.
// No release keys, Git, project configuration, signing or publication APIs.
const fs=require('node:fs'),path=require('node:path');
const {describe}=require('../sdk/quietshift-native/blocks.cjs');

function plan(input) {
  return input.map(({name,size})=>[name,describe(path.join(process.cwd(),name),size)]);
}
if(require.main===module) {
  const input=JSON.parse(fs.readFileSync(0,'utf8'));
  const entries=plan(input);
  process.stdout.write(JSON.stringify({api:1,version:require('../package.json').version,entries}));
}
module.exports={plan};
