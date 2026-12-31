'use strict';
// Windows. Uses a disposable source copy, signing identities and local Git
// remote. The two compilations below have byte-identical project inputs.
const fs=require('node:fs'),os=require('node:os'),path=require('node:path');
const crypto=require('node:crypto'),assert=require('node:assert/strict');
const {execFileSync,spawnSync}=require('node:child_process');
const source=path.resolve(__dirname,'../..');
const upstream=path.resolve(process.argv[2]);
const tmp=fs.mkdtempSync(path.join(fs.realpathSync.native(os.tmpdir()),'AirPane-tools-'));
const root=path.join(tmp,'src'),build=path.join(tmp,'builder'),publisher=path.join(tmp,'publisher');
const cli='tools/quietshift-auto',policy='quietshift.tools.json',config='quietshift.auto.json';
const runtime=path.join(tmp,'auto-v1.qsu'), archive=path.join(tmp,'tools-v1.qsu');
const read=f=>fs.readFileSync(f),text=f=>read(f).toString(),json=f=>JSON.parse(text(f));
const write=(f,data)=>fs.writeFileSync(f,data),save=(f,obj)=>write(f,JSON.stringify(obj));
const sha=b=>crypto.createHash('sha256').update(b).digest('hex');
const pair=()=>crypto.generateKeyPairSync('ed25519');
const app=pair(),authority=pair(),publicPEM=p=>p.publicKey.export({type:'spki',format:'pem'});
const p=f=>path.join(root,f);
const inputs=['cmd','internal','winres','tools','go.mod','go.sum','build.ps1','bridge_dev.go',
  'bridge_release.go','quietshift.go','quietshift.components.json','quietshift.project.json',
  'tests/quietshift/installed.cjs',config,policy,'.github/workflows/ci.yml'];
const env={...process.env,CGO_ENABLED:'0',GIT_CONFIG_GLOBAL:'NUL',GIT_CONFIG_NOSYSTEM:'1',
  GIT_ALLOW_PROTOCOL:'file',GIT_TERMINAL_PROMPT:'0',CI:'true'};
for(const key of Object.keys(env)) if(/TOKEN|QUIETSHIFT|^GITHUB_|^GIT_(INDEX|DIR|WORK_TREE)/i.test(key)) delete env[key];
const run=(cwd,file,args,environment=env,input)=>execFileSync(file,args,{cwd,env:environment,
  encoding:'utf8',windowsHide:true,timeout:360000,maxBuffer:8<<20,input}).trim();
const git=(...args)=>run(root,'git',args);
const go=name=>run(source,'go',['env',name]);
function profile(home) {
  fs.mkdirSync(home);
  return {...env,HOME:home,USERPROFILE:home,LOCALAPPDATA:home,APPDATA:home};
}
const bytes=(f,dir=root)=>read(path.join(dir,f));
function fingerprint() {
  const h=crypto.createHash('sha256');
  function visit(name) {
    const dir=p(name);
    if(fs.statSync(dir).isDirectory()) {
      for(const next of fs.readdirSync(dir).sort()) visit(path.join(name,next));
    } else h.update(name).update(sha(read(dir)));
  }
  inputs.forEach(visit);
  return h.digest('hex');
}
const marker='AirPane-Future-Native-Signed-Build-Fixture-746c9bbf';
const toolVersion='1.3.0';
function emit(pack,version,broken=false) {
  const sdk=path.join(tmp,'kit-'+version),native=path.join(tmp,'native-'+version);
  fs.cpSync(p(cli),sdk,{recursive:true});
  fs.cpSync(p(cli+'/native'),native,{recursive:true});
  const meta=path.join(sdk,'package.json');
  save(meta,{...json(meta),version});
  const codec=path.join(sdk,'sdk/quietshift-native/shared/blocks.cjs');
  // Force an observable, v1-compatible plan as in QuietShift's own fixture.
  const diff=text(codec).replace('if (end > MIN) {','if (end > MIN) { end = MIN; } else if (false) {');
  assert.notEqual(diff,text(codec));
  write(codec,diff);
  const adapter=path.join(native,'components.go');
  assert.match(text(adapter),/invalid QuietShift component manifest/);
  write(adapter,text(adapter).replace('invalid QuietShift component manifest',marker));
  fs.appendFileSync(path.join(sdk,'start.cjs'),'\n// Signed template '+version+'\n');
  fs.appendFileSync(path.join(sdk,'tools/worker.cjs'),'\nif (process.env.QUIETSHIFT_SIGNING_KEY || process.env.GH_TOKEN || process.env.GITHUB_TOKEN) process.exit(7);\n');
  if(broken) fs.appendFileSync(path.join(sdk,'runtime.cjs'),'\nthrow Error("unhealthy fixture");\n');
  const client=pack.sign(sdk,authority.privateKey);
  const tools=pack.sign(sdk,authority.privateKey,pack.tools,native);
  pack.verifyPair(client,tools,authority.publicKey,sdk,native);
  write(runtime,client);
  write(archive,tools);
  return {tools,client};
}
function compile(environment,version) {
  const res=run(root,'pwsh',['-NoProfile','-File','build.ps1'],environment);
  assert.ok(res.includes('Build succeeded'));
  const proof=json(p('dist/quietshift-proof.json'));
  assert.equal(proof.tools.version,version);
  const image=bytes('dist/AirPane.exe');
  const actual=JSON.parse(run(root,process.execPath,['tests/quietshift/installed.cjs','--run'],environment));
  assert.equal(actual.exe,sha(image));
  assert.equal(actual.sdk,version);
  assert.equal(actual.probe.version,version);
  assert.equal(image.includes(Buffer.from(marker)),version===toolVersion);
  assert.deepEqual(actual.runningDoctor.errors,[]);
  console.log('build.ps1',version,proof.tools.source,proof.tools.state,actual.version,sha(image),
    'native',actual.native,'bridge',actual.bridge,'Doctor',actual.runningDoctor.errors);
  return {proof,actual};
}
function deliver(environment,built) {
  const tag='v'+built.actual.version,repository=json(p(config)).repository;
  const origin=path.join(tmp,'updates.git');
  const names=['AirPane.exe','AirPane-'+tag+'.exe'];
  const proof='dist/quietshift-proof.json';
  const workflow=text(p('.github/workflows/ci.yml'));
  for(const word of ['.\\build.ps1',proof,'node tools/publish-quietshift.cjs']) assert.ok(workflow.includes(word));
  git('init','-q'); git('init','-q','--bare',origin); git('remote','add','origin',origin);
  git('add','--',config,policy);
  const id=['-c','user.name=Compatibility','-c','user.email=ci@example.invalid'];
  git(...id,'commit','-qm',tag);git(...id,'tag','-a',tag,'-m',tag);
  git('push','--quiet','origin','refs/tags/'+tag);
  const release={tag_name:tag,draft:false,prerelease:false,published_at:new Date().toISOString(),
    assets:names.map(name=>({name,state:'uploaded',size:bytes('dist/'+name).length,digest:'sha256:'+built.actual.exe}))};
  const meta=path.join(tmp,'metadata.json'),event=path.join(tmp,'event.json');
  save(meta,release);save(event,{action:'published',repository:{full_name:repository,private:false},release});
  const pub={...environment,GITHUB_REPOSITORY:repository,GITHUB_REF:'refs/tags/'+tag,GITHUB_REF_NAME:tag,
    GITHUB_SHA:git('rev-parse','HEAD'),GITHUB_EVENT_PATH:event,GITHUB_ACTIONS:'true',
    QUIETSHIFT_SIGNING_KEY:app.privateKey.export({type:'pkcs8',format:'pem'})};
  // Like the release job, use a fresh home and only the uploaded artifacts.
  const out=p('dist');
  fs.renameSync(out,path.join(tmp,'generated'));
  fs.mkdirSync(out);
  for(const file of [...names,'quietshift-proof.json'])
    fs.copyFileSync(path.join(tmp,'generated',file),path.join(out,file));
  const args=['tools/publish-quietshift.cjs',meta];
  const push={...pub,GITHUB_EVENT_NAME:'push'};
  const saved=json(p(proof)), forged=Buffer.from(saved.signed,'base64');
  forged[0]^=1;
  save(p(proof),{...saved,signed:forged.toString('base64')});
  const failure=spawnSync(process.execPath,args,{cwd:root,env:push,encoding:'utf8',windowsHide:true,timeout:60000});
  assert.equal(failure.status,1);
  assert.equal(git('ls-remote','origin','refs/heads/quietshift-updates'),'');
  save(p(proof),saved);
  const first=run(root,process.execPath,args,push);
  assert.match(first,/status: 'published'/);
  assert.match(first,/source: 'signed'/);
  assert.ok(first.includes(saved.tools.sha256));
  const head=()=>git('ls-remote','origin','refs/heads/quietshift-updates').split('\t')[0];
  const revision=head();
  assert.match(revision,/^[a-f0-9]{40}$/);
  const again=run(root,process.execPath,args,{...pub,GITHUB_EVENT_NAME:'release'});
  assert.match(again,/status: 'unchanged'/);
  assert.equal(head(),revision);
  const blob=f=>execFileSync('git',['cat-file','blob',revision+':'+f],{cwd:root,env,windowsHide:true});
  const group=blob('components.qsu'),legacy=blob('latest.qsu');
  const {verifyPair}=require(p(cli+'/components/manifest.cjs'));
  const record=verifyPair(group,legacy,json(p(config)));
  assert.equal(record.components.length,6);
  assert.equal(record.components[2].version,'v'+toolVersion);
  assert.equal(record.components[1].requires.sdk,record.components[2].version);
  const entry=record.image.entries[0][1];
  assert.equal(entry.sha256,built.actual.exe);
  assert.equal(entry.blocks.length,Math.ceil(entry.size/131072));
  assert.ok(entry.blocks.slice(0,-1).every(([len])=>len===131072));
  assert.ok(record.system.files.every(f=>f.sha256===entry.sha256));
  console.log('Isolated Actions push + published, one Git commit',revision,
    'signed worker',saved.tools.version,'fixed 128 KiB blocks',entry.blocks.length,'forged proof rejected');
  return group;
}
function verifyCached(built,home,group,pack) {
  const dir=path.join(tmp,'installed');
  fs.mkdirSync(dir);
  const cwd=process.cwd();
  try {
    process.chdir(root);
    require(p('tools/inspect-quietshift.cjs')).inspect(bytes('dist/AirPane.exe'),dir,true);
  } finally { process.chdir(cwd); }
  const invoke=(args,payload,code=0)=>{
    const r=spawnSync(path.join(dir,'runtime/node.exe'),['start.cjs',...args],
      {env:home,windowsHide:true,cwd:dir,input:payload,encoding:'utf8',timeout:15000});
    assert.equal(r.status,code,r.stderr);
    return code===0?JSON.parse(r.stdout):undefined;
  };
  const review=(raw=group,code=0)=>invoke(['components','verify','--stdin'],raw,code);
  assert.equal(review().sdk,built.actual.sdk);
  function update(v,veto) {
    const kit=path.join(tmp,'runtime-'+v);
    fs.cpSync(p(cli),kit,{recursive:true});
    save(path.join(kit,'package.json'),{...json(p(cli+'/package.json')),version:v});
    if(veto) fs.appendFileSync(path.join(kit,'runtime.cjs'),
      '\nmodule.exports.components={...module.exports.components,review(){throw Error("test veto")}};\n');
    const raw=pack.sign(kit,authority.privateKey);
    write(runtime,raw);
    assert.equal(invoke(['sdk','check']).active,v);
    fs.unlinkSync(runtime);
    return sha(raw);
  }
  update('1.3.1',false);
  const result=review();
  assert.equal(result.sdk,'1.3.1');
  assert.equal(result.digest,sha(group));
  const damaged=Buffer.from(group);damaged[1]^=1;review(damaged,1);
  const id=update('1.3.2',true);
  review(group,1);
  const archive=fs.readdirSync(home.LOCALAPPDATA,{recursive:true}).find(f=>f.endsWith(id+'.qsu'));
  assert.ok(archive);
  write(path.join(home.LOCALAPPDATA,archive),'broken');
  assert.equal(review().sdk,'1.3.1');
  console.log('Offline components verify --stdin saw confirmed 1.3.1, refused corrupt signature and SDK veto, recovered corrupt 1.3.2 cache');
}

try {
  assert.equal(process.platform,'win32');
  assert.equal(run(upstream,'git',['rev-parse','HEAD']),'0534e9680991aa3e6c658234552dcf698995ee8f');
  assert.equal(run(upstream,'git',['status','--porcelain','--','auto']),'');
  const pack=require(path.join(upstream,'auto/maintainer/pack.cjs'));
  for(const item of ['GOPATH','GOCACHE','GOMODCACHE']) env[item]=go(item);
  for(const name of inputs) fs.cpSync(path.join(source,name),p(name),{recursive:true});
  save(p(config),{...json(p(config)),publicKey:publicPEM(app)});
  const trust=p(cli+'/bootstrap/trust.json');
  save(trust,{...json(trust),source:runtime,publicKey:publicPEM(authority)});
  const before=fingerprint();
  const local=profile(build);
  const action=op=>JSON.parse(run(root,process.execPath,[cli,'tools',op],local));
  const base=compile(local,'1.2.0');
  assert.equal(base.proof.tools.source,'bundled');
  assert.equal(fingerprint(),before);
  const candidate=emit(pack,toolVersion);
  const damaged=Buffer.from(candidate.tools);damaged[5]^=1;
  for(const bytes of [damaged,candidate.client]) {
    write(archive,bytes);
    assert.equal(action('check').source,'bundled');
    assert.equal(action('status').high,null);
  }
  write(archive,candidate.tools);
  const next=compile(local,toolVersion);
  assert.equal(next.proof.tools.source,'signed');
  assert.equal(next.proof.tools.sha256,sha(candidate.tools));
  assert.equal(next.actual.version,base.actual.version);
  assert.notEqual(next.actual.native,base.actual.native);
  assert.notEqual(next.actual.bridge,base.actual.bridge);
  assert.equal(fingerprint(),before);
  console.log('Same source and tool baseline',before,'bad signature and wrong channel rejected');
  const group=deliver(profile(publisher),next);
  verifyCached(next,profile(path.join(tmp,'client')),group,pack);
  fs.unlinkSync(archive);
  const offline=action('check');
  assert.equal(offline.state,'offline');
  assert.equal(offline.version,toolVersion);
  emit(pack,'1.4.0',true);
  const failed=action('check');
  assert.equal(failed.state,'quarantined');
  assert.equal(failed.version,toolVersion);
  assert.equal(action('status').blocked,'1.4.0');
  fs.unlinkSync(archive);
  const cache=fs.readdirSync(build,{recursive:true}).find(f=>f.endsWith(offline.sha256+'.qsu'));
  assert.ok(cache);
  write(path.join(build,cache),'corrupt');
  assert.equal(action('check').source,'bundled');
  assert.equal(action('status').high,'1.4.0');
  assert.equal(fingerprint(),before);
  console.log('Offline confirmed tools selected, failed template quarantined, corrupt cache fell back to baseline without resetting high');
  console.log('PASS');
} finally {
  fs.rmSync(tmp,{recursive:true,force:true,maxRetries:8,retryDelay:400});
}
