'use strict';
// Offline regression for exactly the shipping PE bytes. Does not run the
// desktop, push a Git branch or invoke the production signing identity.
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const crypto = require('node:crypto');
const {execFileSync} = require('node:child_process');
const assert = require('node:assert/strict');
const {inspect} = require('../../tools/inspect-quietshift.cjs');
const {addPortable} = require('../../tools/publish-quietshift.cjs');
const {prepare} = require('../../tools/quietshift-auto/components/manifest.cjs');
const {sha} = require('../../tools/quietshift-auto/common.cjs');
const repo = path.resolve(__dirname,'../..');
assert.equal(process.platform,'win32');
assert.equal(repo,process.cwd());
const old = [
  ['1.5.0','3301ec58dd73790be5a0a1b6eb2f00b732c60bfa','32deb265fc10e0703a24839456ab3ce102e009ad842277a973ed79824ac325f7'],
  ['1.5.1','72f034e114c245959947df86988223ff88dcb41d','db83dd561ad40428f1e8e7434cb71c9601583313ff6bb782cbc78a21cba2cd1d']
];
const version=fs.readFileSync('internal/protocol/protocol.go','utf8').match(/Version\s*=\s*"(\d+\.\d+\.\d+)"/)[1];
const image=fs.readFileSync(process.argv[2] || 'dist/AirPane-v'+version+'.exe');
const dir=fs.mkdtempSync(path.join(fs.realpathSync.native(os.tmpdir()),'AirPane-legacy-blocks-'));
const payload=path.join(dir,'payload'), feed=path.join(dir,'feed');
const {publicKey,privateKey}=crypto.generateKeyPairSync('ed25519');
delete process.env.QUIETSHIFT_SIGNING_KEY;
const env={...process.env,CGO_ENABLED:'0',GIT_TERMINAL_PROMPT:'0',QS_FEED:feed};
for(const k of ['GH_TOKEN','GITHUB_TOKEN','GIT_INDEX_FILE','GIT_WORK_TREE','GIT_DIR']) delete env[k];
const run=(cwd,executable,...args)=>execFileSync(executable,args,{cwd,env,encoding:'utf8',windowsHide:true,timeout:120000});
try {
  fs.mkdirSync(feed);
  fs.mkdirSync(payload);
  inspect(image,payload);
  fs.mkdirSync(path.join(payload,'protected'));
  for(const name of ['AirPane.exe','protected/AirPane.exe','protected/AirPaneStandby.exe'])
    fs.writeFileSync(path.join(payload,name),image);
  for(const name of ['quietshift.project.json','quietshift.components.json'])
    fs.copyFileSync(name,path.join(payload,name));
  const config={...require('../../quietshift.auto.json'),publicKey:publicKey.export({type:'spki',format:'pem'})};
  fs.writeFileSync(path.join(payload,'quietshift.auto.json'),JSON.stringify(config));
  let build;
  try {
    process.env.QUIETSHIFT_SIGNING_KEY=privateKey.export({type:'pkcs8',format:'pem'});
    build=prepare(payload,'v'+version,feed);
    addPortable(build);
  } finally {
    delete process.env.QUIETSHIFT_SIGNING_KEY;
  }
  assert.equal(build.record.image.entries[0][1].sha256,sha(image));
  fs.writeFileSync(path.join(feed,'latest.qsu'),build.legacy.raw);
  fs.writeFileSync(path.join(feed,'public.pem'),config.publicKey);
  console.log('Candidate',version,image.length,sha(image),'blocks',build.record.image.entries[0][1].blocks.length);
  for(const [from,commit,hash] of old) {
    const prior=path.join(dir,from);
    fs.mkdirSync(prior);
    env.QS_PREVIOUS=path.resolve('dist','AirPane-v'+from+'.exe');
    assert.equal(sha(fs.readFileSync(env.QS_PREVIOUS)),hash);
    run(repo,'git','archive','-o',path.join(dir,'old.tar'),commit);
    run(prior,'tar','-xf','../old.tar');
    // Adapt only the reader signature, leaving the historical verifier,
    // chunk finder and Windows image validation exactly as shipped.
    const sig=from==='1.5.0'?'bound int':'buf []byte';
    const max=from==='1.5.0'?'bound':'len(buf)';
    const test=fs.readFileSync(path.join(__dirname,'legacy_blocks.go.in'),'utf8')
      .replace('LIMIT_ARG',sig).replace('LIMIT_BYTES',max);
    fs.writeFileSync(path.join(prior,'internal/updater/legacy_bytes_test.go'),test);
    const log=run(prior,'go','test','-count=1','-v','-run','^TestShippingBytes$','./internal/updater');
    assert.match(log,/--- PASS: TestShippingBytes/);
    console.log(from,log.match(/reused=\d+ fetched=\d+ blocks=\d+ sha256=[a-f0-9]{64}/)[0]);
    assert.ok(log.includes('sha256='+sha(image)));
    assert.equal(sha(fs.readFileSync(env.QS_PREVIOUS)),hash);
  }
  console.log('PASS');
} finally {
  fs.rmSync(dir,{recursive:true,force:true,maxRetries:5,retryDelay:250});
}
