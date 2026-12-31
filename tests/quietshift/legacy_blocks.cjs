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
const {components} = require('../../tools/bridge-build.cjs');
const {verifyPair} = require('../../tools/quietshift-auto/components/manifest.cjs');
const {sha} = require('../../tools/quietshift-auto/common.cjs');
const repo = path.resolve(__dirname,'../..');
assert.equal(process.platform,'win32');
assert.equal(repo,process.cwd());
const old = [
  ['1.5.0','3301ec58dd73790be5a0a1b6eb2f00b732c60bfa','32deb265fc10e0703a24839456ab3ce102e009ad842277a973ed79824ac325f7'],
  ['1.5.1','72f034e114c245959947df86988223ff88dcb41d','db83dd561ad40428f1e8e7434cb71c9601583313ff6bb782cbc78a21cba2cd1d'],
  ['1.5.2','de744bd7aacc0b38584a53ffda846bd153f161f7','a50fb47c040e2305552686da251dd885879903800b142d7371bfc8c2c023c437']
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
  const {sdk}=inspect(image,payload);
  fs.writeFileSync(path.join(payload,'AirPane.exe'),image);
  fs.writeFileSync(path.join(payload,'quietshift.components.json'),JSON.stringify(components(sdk)));
  for(const name of ['quietshift.project.json','quietshift.tools.json'])
    fs.copyFileSync(name,path.join(payload,name));
  const config={...require('../../quietshift.auto.json'),publicKey:publicKey.export({type:'spki',format:'pem'})};
  fs.writeFileSync(path.join(payload,'quietshift.auto.json'),JSON.stringify(config));
  const cli=path.join(repo,'tools/quietshift-auto');
  const signing={...env,QUIETSHIFT_SIGNING_KEY:privateKey.export({type:'pkcs8',format:'pem'})};
  const result=JSON.parse(execFileSync(process.execPath,[cli,'release','v'+version,feed],
    {cwd:payload,env:signing,encoding:'utf8',timeout:150000,windowsHide:true}));
  const group=path.join(feed,'components.qsu'), latest=path.join(feed,'latest.qsu');
  const record=verifyPair(fs.readFileSync(group),fs.readFileSync(latest),config);
  assert.equal(record.image.entries[0][1].sha256,sha(image));
  const audit=JSON.parse(run(payload,process.execPath,cli,'doctor','--manifest',group,'--latest',latest,
    '--adapter',path.join(repo,'tools/quietshift-adapter.json')));
  assert.ok(audit.findings.some(r=>r.code==='SIGNED_PAIR'));
  console.log('Signed pair',result.sha256,result.legacySha256,result.tools.version);
  fs.writeFileSync(path.join(feed,'public.pem'),config.publicKey);
  console.log('Candidate',version,image.length,sha(image),'blocks',record.image.entries[0][1].blocks.length);
  for(const [from,commit,hash] of old) {
    const prior=path.join(dir,from);
    fs.mkdirSync(prior);
    env.QS_PREVIOUS=path.resolve('dist','AirPane-v'+from+'.exe');
    assert.equal(sha(fs.readFileSync(env.QS_PREVIOUS)),hash);
    run(repo,'git','archive','-o',path.join(dir,'old.tar'),commit);
    run(prior,'tar','-xf','../old.tar');
    if(from==='1.5.2') {
      // A comparison against the original tag, only under this disposable
      // signing identity. The live publisher has no compatibility callback.
      const stage=path.join(dir,'physical'), out=path.join(dir,'historical');
      fs.cpSync(payload,stage,{recursive:true});
      fs.mkdirSync(out);
      const spec=components(sdk);
      delete spec.portable;
      fs.writeFileSync(path.join(stage,'quietshift.components.json'),JSON.stringify(spec));
      fs.mkdirSync(path.join(stage,'protected'));
      for(const name of ['AirPane.exe','AirPaneStandby.exe'])
        fs.copyFileSync(path.join(stage,'AirPane.exe'),path.join(stage,'protected',name));
      const compare=`
        const [prior,tag,out]=process.argv.slice(1);
        const build=require(prior+'/tools/quietshift-auto/components/manifest.cjs').prepare(process.cwd(),tag,out);
        require(prior+'/tools/publish-quietshift.cjs').addPortable(build);
        for(const [file,bytes] of [['latest.qsu',build.legacy.raw],['components.qsu',build.raw]])
          require('node:fs').writeFileSync(out+'/'+file,bytes);
      `;
      execFileSync(process.execPath,['-e',compare,prior,'v'+version,out],
        {cwd:stage,env:signing,windowsHide:true,timeout:90000});
      const a=fs.readFileSync(path.join(out,'components.qsu')),b=fs.readFileSync(path.join(out,'latest.qsu'));
      const priorRecord=verifyPair(a,b,config);
      const files=r=>r.image.entries.map(([name,f])=>[name,f.size,f.sha256]);
      assert.deepEqual(files(priorRecord),files(record));
      assert.deepEqual(priorRecord.system.signature,record.system.signature);
      // Future partitioners may legitimately choose different block boundaries.
      if(result.tools.source==='bundled' && result.tools.version==='1.2.0') {
        assert.ok(a.equals(fs.readFileSync(group)) && b.equals(fs.readFileSync(latest)));
        assert.deepEqual(fs.readdirSync(path.join(out,'blocks')).sort(),fs.readdirSync(path.join(feed,'blocks')).sort());
        console.log('1.5.2 compatibility projection and official portable manifests byte-identical, same block set');
      }
      console.log('Machine authorization and all 9 entry digests identical');
    }
    // Adapt only the reader signature, leaving the historical verifier,
    // chunk finder and Windows image validation exactly as shipped.
    const sig=from==='1.5.0'?'bound int':'buf []byte';
    const max=from==='1.5.0'?'bound':'len(buf)';
    const test=fs.readFileSync(path.join(__dirname,'legacy_blocks.go.in'),'utf8')
      .replace('LIMIT_ARG',sig).replace('LIMIT_BYTES',max)
      .replace('// VERIFY_GROUP',from==='1.5.2'?`
    rawSet, err := os.ReadFile(filepath.Join(feed, "components.qsu"))
    if err != nil { t.Fatal(err) }
    set, err := c.decodeSet(rawSet, img)
    if err!=nil { t.Fatal(err) }
    if err=set.checkEmbedded(out);err!=nil{t.Fatal(err)}
`:'');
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
