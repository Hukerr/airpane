'use strict';
// This fixed adapter belongs to the embedded bridge. No paths or commands
// arrive from the UI, a downloaded runtime or either signed manifest.
const {settings,sha,must} = require('./common.cjs');
const manifest = require('./components/manifest.cjs');
const install = require('./bootstrap/install.cjs');
const config = settings(__dirname);
const version = require('./package.json').version;
const limit = 16*1024*1024;

async function main() {
  const [mode] = process.argv.slice(2);
  if (mode==='probe') {
    const plan=install.nativePlan(__dirname);
    const status=require('./bootstrap/format.cjs');
    must(plan.enabled && plan.intervalMs>=1000 && config.sdk==='compatible' &&
      status.BUNDLED===version && typeof manifest.decode==='function','invalid bootstrap');
    must(await require('./bootstrap/probe.cjs').load(__dirname,version).health()===true,'unhealthy');
    return {format:'airpane/bridge/1',version,node:process.versions.node,id:config.id};
  }
  must(mode==='verify','unknown request');
  const input=[];
  let length=0;
  for await (const chunk of process.stdin) {
    length+=chunk.length;
    must(length<=2*limit+4,'oversize');
    input.push(chunk);
  }
  const raw=Buffer.concat(input,length);
  const n=raw.readUInt32LE(0);
  must(n>64 && n<=limit && length>=n+4 && length-n-4<=limit,'invalid length');
  const now=manifest.decode(raw.subarray(4,4+n),config);
  const prior=raw.subarray(4+n);
  if(prior.length) {
    const before=manifest.decode(prior,config);
    must(before.version<now.version || before.hash===now.hash,'replay');
    manifest.compare(before,now);
  }
  must(now.launch==='app' && now.system?.files.length===2 &&
    now.components.length===6 && now.components.slice(0,4).every(c=>c.scope==='user') &&
    now.system.files.every((f,i)=>f.name===['protected/AirPane.exe','protected/AirPaneStandby.exe'][i] &&
      f.exec && f.sha256===now.image.entries[0][1].sha256),'invalid protected set');
  return {format:'airpane/components/1',version:now.version,digest:now.hash,previous:sha(prior)};
}
main().then(result=>process.stdout.write(JSON.stringify(result)),()=>{ process.exitCode=1; });
