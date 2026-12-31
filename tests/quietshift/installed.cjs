'use strict';
// Inspect only a freshly built, trusted AirPane.exe. The optional --run mode
// exercises its actual offline installation path under a disposable profile.
// No production signing key, named pipe server, scheduled task or SCM access.
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {execFileSync} = require('node:child_process');
const {inspect} = require('../../tools/inspect-quietshift.cjs');
const {sha} = require('../../tools/quietshift-auto/common.cjs');
const repo = path.resolve(__dirname, '../..');
const exe = path.join(repo,'dist','AirPane.exe');
const kit = path.join(repo,'tools','quietshift-auto');
assert.equal(process.platform,'win32');
assert.equal(process.cwd(),repo);
const run = process.argv[2]==='--run';
assert.ok(process.argv.length===2 || (run && process.argv.length===3));
const tmp = fs.mkdtempSync(path.join(fs.realpathSync.native(os.tmpdir()),'AirPane-install-'));
const local = path.join(tmp,'profile');
const env = {SystemRoot:process.env.SystemRoot, SystemDrive:process.env.SystemDrive, LANG:'en_US.UTF-8',
  HOME:local,USERPROFILE:local,LOCALAPPDATA:local,APPDATA:local,TEMP:tmp,TMP:tmp};
const call = (cwd,file,args,vars=env)=>execFileSync(file,args,
  {cwd,windowsHide:true,timeout:100000,encoding:'utf8',env:vars}).trim();
const cli = (cwd,args,vars)=>JSON.parse(call(cwd,process.execPath,[kit,...args],vars));
const doctor = (cwd,dir,layout)=>{
  // Doctor needs the build user's confirmed archive for signed templates.
  // Child application probes below still use only the disposable profile.
  const audit={...env,HOME:process.env.HOME||os.homedir(),USERPROFILE:os.homedir()};
  const report=cli(cwd,['doctor','--installed',dir,'--expect',layout,
    '--adapter',path.join(repo,'tools','quietshift-adapter.json')],audit);
  assert.equal(report.project.components.portable,true);
  assert.deepEqual(report.project.components.sameImage,['host','standby']);
  assert.deepEqual(report.errors,[]);
  assert.equal(report.project.components.count,6);
  assert.equal(report.project.components.machine,true);
  assert.deepEqual(report.installed.sdk, report.project.sdk);
  assert.deepEqual(report.installed.application, report.project.application);
  assert.equal(report.installed.sdk.policy,'compatible');
  assert.equal(report.installed.sdk.intervalMs,3600000);
  assert.equal(report.installed.application.intervalMs,900000);
  return report;
};
try {
  fs.mkdirSync(local);
  const data=fs.readFileSync(exe);
  const version=fs.readFileSync('internal/protocol/protocol.go','utf8').match(/Version\s*=\s*"([^"]+)"/)[1];
  assert.ok(fs.readFileSync('dist/AirPane-v'+version+'.exe').equals(data));
  const payload=path.join(tmp,'payload');
  fs.mkdirSync(payload);
  const report=inspect(data,payload);
  assert.equal(report.bridge,sha(fs.readFileSync('dist/qs-bridge.zip')));
  const bundle=path.join(tmp,'bridge');
  fs.mkdirSync(bundle);
  inspect(data,bundle,true);
  const result={version,...report,bridgeDoctor:doctor(repo,bundle,'bridge')};
  const proof=JSON.parse(fs.readFileSync('dist/quietshift-proof.json'));
  assert.equal(report.native,proof.native);
  assert.equal(report.sdk,proof.tools.version);
  assert.equal(result.bridgeDoctor.project.tools.policy,'compatible');
  assert.equal(report.sdk,result.bridgeDoctor.installed.signedTools||result.bridgeDoctor.toolVersion);
  if(run) {
    call(tmp,exe,['--verify-update-bundle']);
    const base=path.join(local,'Programs','AirPane','QuietShift');
    const versions=fs.readdirSync(base);
    assert.equal(versions.length,1);
    const dir=path.join(base,versions[0],'qs-bridge');
    result.runningDoctor=doctor(repo,dir,'bridge');
    const files=folder=>fs.readdirSync(folder,{recursive:true,withFileTypes:true})
      .filter(f=>!f.isDirectory()).map(f=>path.relative(folder,path.join(f.parentPath,f.name))).sort();
    assert.deepEqual(files(dir),files(bundle));
    for(const name of files(bundle)) {
      assert.equal(sha(fs.readFileSync(path.join(dir,name))),sha(fs.readFileSync(path.join(bundle,name))),name);
    }
    const node=path.join(dir,'runtime','node.exe');
    result.plan=JSON.parse(call(dir,node,['start.cjs','native','--sdk-plan']));
    assert.deepEqual(result.plan,{format:'quietshift/sdk-plan/1',enabled:true,intervalMs:3600000});
    result.probe=JSON.parse(call(dir,node,['component-check.cjs','probe']));
    assert.equal(result.probe.id,'app.hukerr.airpane');
    assert.equal(result.probe.version,report.sdk);
    assert.equal(sha(fs.readFileSync(exe)),report.exe);
  }
  // Separate official components layout for conformance checking only.
  // Native AirPane ships the bridge in its PE, never this test seed or key.
  if(/^\d+\.\d+\.\d+$/.test(version)) {
    const {publicKey,privateKey}=crypto.generateKeyPairSync('ed25519');
    const config={...require('../../quietshift.auto.json'),publicKey:publicKey.export({format:'pem',type:'spki'})};
    fs.writeFileSync(path.join(payload,'quietshift.auto.json'),JSON.stringify(config));
    fs.copyFileSync('quietshift.project.json',path.join(payload,'quietshift.project.json'));
    const spec=require('../../tools/bridge-build.cjs').components(report.sdk);
    fs.writeFileSync(path.join(payload,'quietshift.components.json'),JSON.stringify(spec));
    fs.writeFileSync(path.join(payload,'AirPane.exe'),data,{flag:'wx'});
    const seed=path.join(tmp,'seed');
    cli(payload,['bundle','v'+version,seed],{...env,QUIETSHIFT_SIGNING_KEY:privateKey.export({type:'pkcs8',format:'pem'})});
    result.isolatedComponentDoctor=doctor(payload,seed,'components');
    const details=result.isolatedComponentDoctor.installed;
    assert.equal(details.components.count,6);
    assert.equal(details.components.tag,'v'+version);
    assert.equal(details.requiresMachineAdapter,true);
    assert.equal(details.gatePinned,false);
  }
  console.log(JSON.stringify(result,null,2));
} finally {
  fs.rmSync(tmp,{force:true,recursive:true,maxRetries:8,retryDelay:350});
}
