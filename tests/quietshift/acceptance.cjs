'use strict';
// Windows. Supply a clean copy of github.com/Hukerr/QuietShift v1.0.0-rc.6.
// Never run the developer's build, access a real account or change a repository.
const fs = require('node:fs'), path = require('node:path'), os = require('node:os');
const assert = require('node:assert/strict'), crypto = require('node:crypto');
const {spawn,execFileSync} = require('node:child_process');
const {setTimeout:pause} = require('node:timers/promises');
const repo = path.resolve(__dirname, '../..');
const quiet = path.resolve(process.argv[2]);
const env = {...process.env, CGO_ENABLED:'0', GIT_CONFIG_NOSYSTEM:'1', GIT_CONFIG_GLOBAL:'NUL', GIT_TERMINAL_PROMPT:'0'};
for (const k of ['QUIETSHIFT_SIGNING_KEY','GH_TOKEN','GITHUB_TOKEN','GIT_INDEX_FILE','GIT_DIR','GIT_WORK_TREE']) delete env[k];
delete process.env.QUIETSHIFT_SIGNING_KEY;
const run = (cwd,file,...args) => execFileSync(file,args,{cwd,env,windowsHide:true,encoding:'utf8',timeout:150000}).trim();
assert.equal(process.platform,'win32');
assert.equal(run(quiet,'git','rev-parse','HEAD'),'42f4256f4888c010766d363f4434f0eb3e46a445');
assert.equal(run(quiet,'git','status','--porcelain','--','auto'),'');
const pack = require(path.join(quiet,'auto/maintainer/pack.cjs'));
const tmp = fs.mkdtempSync(path.join(fs.realpathSync.native(os.tmpdir()),'AirPane-QS-test-'));
const source = path.join(tmp,'src'), local = path.join(tmp,'local'), feed = path.join(tmp,'feed');
const client = path.join(tmp,'client'), exe = path.join(client,'AirPane.exe');
const cache = exe+'.quietshift', sdkSource = path.join(tmp,'auto-v1.qsu');
const read = f=>fs.readFileSync(f,'utf8'), write = (f,b)=>fs.writeFileSync(f,b);
const json = f=>JSON.parse(read(f)), save = (f,b)=>write(f,JSON.stringify(b,null,2));
const hash = f=>crypto.createHash('sha256').update(fs.readFileSync(f)).digest('hex');
const key = ()=>crypto.generateKeyPairSync('ed25519');
const sdk = key(), developer = key();
const spki = k=>k.publicKey.export({type:'spki',format:'pem'});
const origin = path.join(tmp,'upstream.git');
const git = (...args)=>run(source,'git',...args);
const trace = path.join(tmp,'events.ndjson');
let child;
function prepare() {
  for (const folder of [source,client,local]) fs.mkdirSync(folder);
  write(trace,'');
  for (const name of ['cmd','internal','tools','winres','go.mod','go.sum','bridge_dev.go','bridge_release.go','quietshift.go','quietshift.auto.json','quietshift.project.json']) {
    fs.cpSync(path.join(repo,name),path.join(source,name),{recursive:true,filter:file=>!file.endsWith('_test.go')});
  }
  const file = n=>path.join(source,n);
  const config = file('quietshift.auto.json');
  save(config,{...json(config),publicKey:spki(developer)});
  // Only the disposable client uses this short developer interval.
  const cfg=JSON.parse(run(source,process.execPath,'tools/quietshift-auto','sdk','interval','3s'));
  assert.equal(cfg.intervalMs,3000);
  const authority = file('tools/quietshift-auto/bootstrap/trust.json');
  save(authority,{...json(authority),source:sdkSource,publicKey:spki(sdk)});
  const entry = file('cmd/airpane/main.go');
  const original = read(entry);
  assert.equal(original.split('func main() {').length,2);
  write(entry, original.replace('func main() {','func main() { hub.Acceptance() }\nfunc unusedOriginalMain() {'));
  for (const [from,to] of [
    ['desktop.go.in','internal/hub/acceptance.go'],['feed.go.in','internal/updater/acceptance.go'],
    ['driver.js','internal/hub/assets/accept.js']
  ]) fs.copyFileSync(path.join(__dirname,from),file(to));
  for (const name of ['lan.js','theme.css']) fs.copyFileSync(file('internal/ui/'+name),file('internal/hub/assets/accept-'+name));
  // Never contend with the user's singleton or any updater in a separate test.
  const handoff = file('internal/updater/handoff.go');
  write(handoff,read(handoff).replace('AirPaneQuietShiftInstall','Test-'+path.basename(tmp)));
  fs.mkdirSync(file('dist'));
  run(source,'pwsh','-NoProfile','-File','tools/build-bridge.ps1');
  git('init','-q');
  git('init','-q','--bare',origin);
  git('remote','add','origin',origin);
  const winres = path.join(run(source,'go','env','GOMODCACHE'),'github.com','tc-hib','go-winres@v0.3.3');
  if (!fs.existsSync(winres)) run(source,'go','mod','download','github.com/tc-hib/go-winres@v0.3.3');
  run(winres,'go','build','-mod=readonly','-o',path.join(tmp,'winres.exe'),'.');
}
function build(version) {
  const proto=path.join(source,'internal/protocol/protocol.go');
  write(proto,read(proto).replace(/(Version\s*=\s*)"[^"]+"/,'$1"'+version+'"'));
  fs.copyFileSync(proto,path.join(tmp,version+'.go'));
  const res=path.join(source,'winres/winres.json');
  write(res,read(res).replace(/("(?:version|file_version|product_version)":\s*)"[^"]+"/g,'$1"'+version+'.0"')
    .replace(/("(?:FileVersion|ProductVersion)":\s*)"[^"]+"/g,'$1"'+version+'"'));
  run(source,path.join(tmp,'winres.exe'),'make','--arch','amd64','--out','cmd/airpane/rsrc');
  const target=path.join(tmp,version+'.exe');
  run(source,'go','build','-buildvcs=false','-tags','quietshift','-trimpath','-ldflags=-H=windowsgui -X airpane/internal/updater.releaseBuild='+version,'-o',target,'./cmd/airpane');
  console.log('Built',version,fs.statSync(target).size,hash(target));
  return target;
}
function publish(version,bin) {
  // Exercise the same publishing entry point as CI, including Git's peeled
  // tag, both Windows assets, Release metadata, signature and idempotence.
  const tag='v'+version;
  const owner=['-c','user.name=AirPane Test','-c','user.email=test@example.invalid'];
  fs.copyFileSync(path.join(tmp,version+'.go'),path.join(source,'internal/protocol/protocol.go'));
  git('add','--','internal/protocol/protocol.go','quietshift.auto.json');
  git(...owner,'commit','-qm',tag);
  git(...owner,'tag','-a',tag,'-m',tag);
  const ref='refs/tags/'+tag;
  git('push','--quiet','origin',ref);
  const meta=path.join(tmp,'release.json'), event=path.join(tmp,'published.json');
  const repo=json(path.join(source,'quietshift.auto.json')).repository;
  const assets=['AirPane.exe','AirPane-'+tag+'.exe'].map(name=>{
    fs.copyFileSync(bin,path.join(source,'dist',name));
    return {name,state:'uploaded',size:fs.statSync(bin).size,digest:'sha256:'+hash(bin)};
  });
  const release={published_at:new Date().toISOString(),tag_name:tag,prerelease:false,draft:false,assets};
  save(meta,release);
  save(event,{action:'published',repository:{full_name:repo,private:false},release});
  function deliver(type) {
    const variables={...env,GITHUB_ACTIONS:'true',GITHUB_REPOSITORY:repo,GITHUB_EVENT_NAME:type,
      GITHUB_SHA:git('rev-parse','HEAD'),GITHUB_REF_NAME:tag,GITHUB_REF:ref,GITHUB_EVENT_PATH:event,
      QUIETSHIFT_SIGNING_KEY:developer.privateKey.export({type:'pkcs8',format:'pem'})};
    return execFileSync(process.execPath,['tools/publish-quietshift.cjs',meta],
      {cwd:source,env:variables,encoding:'utf8',timeout:90000,windowsHide:true});
  }
  assert.match(deliver('push'),/status: 'published'/);
  assert.match(deliver('release'),/status: 'unchanged'/);
  console.log('Verified both release routes on isolated Git',tag,assets[0].digest);
  const next=path.join(tmp,'next-'+version);
  git('clone','-q','--single-branch','-b','quietshift-updates',origin,next);
  fs.renameSync(next,feed);
}
function sendSDK(version,mode='good') {
  const dir=path.join(tmp,'sdk');
  fs.cpSync(path.join(repo,'tools/quietshift-auto'),dir,{recursive:true});
  const meta=path.join(dir,'package.json');
  save(meta,{...json(meta),version});
  if(mode==='badProbe') fs.appendFileSync(path.join(dir,'runtime.cjs'),'\nthrow Error("deliberate startup failure");\n');
  const raw=pack.sign(dir,sdk.privateKey);
  pack.verify(raw,sdk.publicKey,dir);
  if(mode==='tampered') raw[3]^=1;
  write(sdkSource+'.tmp',raw);
  fs.renameSync(sdkSource+'.tmp',sdkSource);
}
function events() {
  return read(trace).trim().split('\n').filter(Boolean).flatMap(s=>{try{return [JSON.parse(s)]}catch{return []}});
}
async function until(kind,match=()=>true,after=0,limit=25000) {
  const end=Date.now()+limit;
  while(Date.now()<end) {
    const all=events();
    const bad=all.find(e=>e.event==='fatal'||e.value?.error && e.event==='ui');
    if(bad) throw Error(JSON.stringify(bad));
    const result=all.slice(after).find(e=>e.event===kind && match(e.value,e));
    if(result) return result;
    if (child?.exitCode && child.exitCode!==0) throw Error('fixture exited '+child.exitCode);
    await pause(80);
  }
  throw Error('timeout '+kind);
}
function launch() {
  child=spawn(exe,[],{cwd:client,windowsHide:true,stdio:['ignore','ignore','inherit'],env:{...env,LOCALAPPDATA:local,
    APPDATA:local,AIRPANE_ACCEPTANCE:tmp,WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS:'--disable-background-networking --disable-background-timer-throttling --disable-renderer-backgrounding'}});
}
async function network(signal) {
  const from=events().length;
  write(path.join(tmp,'connectivity'),signal);
  await until('link',v=>v===signal,from);
}
async function checkSDK(v,mode,expected,failed=false,reconnect=false) {
  sendSDK(v,mode);
  const from=events().length, ready=Date.now();
  if (reconnect) await network('111111');
  const seen=await until('sdk',s=>s.start>=ready && s.active===expected && s.failed===failed,from);
  if(reconnect) {
    assert.ok(seen.value.start-ready<2000, 'no prompt catch-up');
    await network('111');
    await pause(750);
    assert.equal(events().slice(from).filter(e=>e.event==='sdk-start').length,1);
    console.log('One catch-up on network recovery with app checks off, latency ms',seen.value.start-ready);
  }
  assert.equal(seen.pid,child.pid);
  assert.equal(seen.version,'4.7.1');
  const base=path.join(local,'Programs','AirPane','QuietShift');
  const entries=fs.readdirSync(base).filter(name=>/^[0-9a-f]{64}$/.test(name));
  assert.equal(entries.length,1);
  const dir=path.join(base,entries[0],'qs-bridge');
  const info=JSON.parse(execFileSync(path.join(dir,'runtime','node.exe'),['start.cjs','sdk'],{
    cwd:dir,encoding:'utf8',windowsHide:true,timeout:10000,env:{...env,LOCALAPPDATA:local,APPDATA:local}
  }));
  assert.equal(info.current,expected);
  assert.equal(info.policy,'compatible');
  if(mode==='badProbe') assert.equal(info.blocked,v);
  if(v==='1.2.1') assert.equal(info.previous,'1.1.0');
  console.log('SDK',v,mode,'active',info.current,'blocked',info.blocked,'PID',seen.pid);
  return seen.value;
}
const mark=f=>write(path.join(tmp,f),'1');
const clear=f=>fs.rmSync(path.join(tmp,f),{force:true});
function verifyUI(v,version) {
  assert.equal(v.version,version);
  assert.deepEqual([v.value.view,v.value.tab,v.value.scroll,v.value.selected,v.value.frozen],
    ['settings','security',76,'lab',false]);
  console.log('WebView2 restored in',v.pid,version,v.value);
}
async function selectInterval(choice) {
  const index=events().length;
  write(path.join(tmp,'interval'),choice);
  const ui=await until('ui',v=>v.interval===choice,index);
  assert.equal(ui.pid,child.pid);
  const snapshot=await until('schedule',s=>s.choice===choice && (choice==='off' || s.next_check_at || s.checking || s.last_success_at),index);
  assert.equal(snapshot.pid,child.pid);
  console.log('WebView2',choice,'PID',ui.pid,'next',snapshot.value.next_check_at||'off');
  return snapshot.value;
}

async function exercise() {
  prepare();
  const old=build('4.7.1'), next=build('4.7.2'), bad=build('4.7.3'), interrupted=build('4.7.4');
  fs.copyFileSync(old,exe);
  mark('draft'); mark('busy');
  launch();
  await until('offline');
  const started=await until('sdk',v=>v.failed);
  console.log('Initial SDK check failed with no source, keeping the bundled runtime',started.pid);
  await until('ui',v=>v.draft>0 && v.interval==='default');
  const initial=await until('schedule',s=>s.last_checked_at && s.next_check_at);
  assert.equal(initial.value.interval_ms,900000);
  const disabled=await selectInterval('off');
  assert.ok(!disabled.next_check_at && !disabled.enabled);
  const before=events().filter(e=>e.event==='request').length;
  await network('000');
  const down=events().length;
  await pause(3300);
  assert.ok(!events().slice(down).some(e=>e.event==='sdk-start'));
  console.log('Offline across a full SDK interval: no request');
  const first=await checkSDK('1.0.0','good','1.0.0',false,true);
  await checkSDK('1.1.0','good','1.1.0');
  // Building the next signed fixture can take longer than a tick. Measure
  // the next actual check even if the feed still contained the old version.
  const ticks=events().filter(e=>e.event==='sdk-start' && e.pid===child.pid).map(e=>e.value);
  const firstIndex=ticks.indexOf(first.start);
  assert.ok(firstIndex>=0 && firstIndex+1<ticks.length, 'missing consecutive SDK checks');
  const sdkDelay=ticks[firstIndex+1]-first.end;
  assert.ok(sdkDelay>=2998 && sdkDelay<5000, 'unexpected SDK delay after completion: '+sdkDelay+' ms');
  console.log('Installed native plan respected, delay after completion ms',sdkDelay);
  await checkSDK('1.2.0-rc.1','good','1.1.0');
  assert.throws(()=>sendSDK('2.0.0'),/SDK compatibility/);
  console.log('Upstream packer refused a different SDK major version');
  await checkSDK('1.2.0','tampered','1.1.0',true);
  await checkSDK('1.2.0','badProbe','1.1.0',true);
  await checkSDK('1.2.0','badProbe','1.1.0',true);
  await checkSDK('1.2.1','good','1.2.1');
  assert.equal(hash(exe),hash(old));
  assert.equal(events().filter(e=>e.event==='window').length,1);
  const last=events().filter(e=>e.event==='ui').at(-1);
  assert.ok(events().filter(e=>e.event==='ui').every(e=>e.value.sdkVisible===false));
  assert.equal(last.pid,child.pid);
  assert.ok(last.value.draft);
  console.log('Unchanged client, one HWND and live draft',last.value);
  assert.equal(events().filter(e=>e.event==='request').length,before);
  console.log('SDK continued with application checks disabled');
  await network('0');
  const sdkStarts=()=>events().filter(e=>e.event==='sdk-start').length;
  const idleSDK=sdkStarts();
  publish('4.7.1',old);
  let from=events().length;
  write(path.join(tmp,'interval'),'manual');
  const manual=await until('schedule',s=>s.last_success_at && !s.checking,from);
  assert.equal(manual.value.choice,'off');
  assert.ok(!manual.value.next_check_at);
  assert.equal(events().filter(e=>e.event==='request').length,before+1);
  assert.equal(sdkStarts(),idleSDK,'manual application check refreshed the SDK');
  console.log('Manual check while disabled completed without rearming');
  await selectInterval('24h');
  const regular=await until('schedule',s=>s.choice==='24h' && s.last_success_at> manual.value.last_success_at && s.next_check_at,from);
  assert.equal(regular.value.interval_ms,86400000);
  from=events().length;
  const short=await selectInterval('1m');
  const delay=short.next_check_at-regular.value.last_success_at;
  assert.ok(delay>=60000 && delay<=66001, 'expected a 60-66s deadline, got '+delay);
  const request=await until('request',()=>true,from,76000);
  const elapsed=request.value-regular.value.last_success_at;
  assert.equal(request.pid,child.pid);
  assert.ok(elapsed>=59998 && elapsed<=72000,'unexpected elapsed time '+elapsed);
  await until('schedule',s=>s.last_success_at>=request.value && s.next_check_at,from);
  console.log('Real minute elapsed',elapsed,'ms vs schedule',delay,'ms, same process',child.pid);
  assert.equal(sdkStarts(),idleSDK,'minute app setting triggered SDK checks');
  await selectInterval('off');
  fs.renameSync(feed,path.join(tmp,'same-version'));
  publish('4.7.2',next);
  const file=path.join(feed,'latest.qsu'), manifest=fs.readFileSync(file);
  const corrupt=Buffer.from(manifest);corrupt[20]^=1;
  write(file,corrupt);
  mark('check');
  await until('progress',p=>p.stage==='error'&&p.error.includes('签名'));
  assert.equal(hash(exe),hash(old));
  const foreign=Buffer.from(manifest.subarray(64).toString().replace('app.hukerr.airpane','app.hukerr.someapp'));
  assert.notDeepEqual(foreign,manifest.subarray(64));
  write(file,Buffer.concat([crypto.sign(null,foreign,developer.privateKey),foreign]));
  mark('check');
  await until('progress',p=>p.stage==='error'&&p.error.includes('平台'));
  assert.equal(hash(exe),hash(old));
  write(file,manifest);
  // Damage all available blocks, including the first one the client needs.
  const blocks=path.join(feed,'blocks');
  const cached=path.join(cache,'blocks');
  const aside=path.join(tmp,'blocks-ok');
  fs.renameSync(blocks,aside);
  fs.mkdirSync(blocks);
  for (const name of fs.readdirSync(aside)) {
    const bytes=fs.readFileSync(path.join(aside,name));bytes[0]^=1;
    write(path.join(blocks,name),bytes);
  }
  mark('check');
  await until('progress',p=>p.stage==='error'&&p.error.includes('文件校验'));
  assert.equal(hash(exe),hash(old));
  assert.equal(fs.readdirSync(cached).length,0);
  fs.renameSync(blocks,path.join(tmp,'blocks-bad'));
  fs.renameSync(aside,blocks);
  console.log('Rejected bad signature, signed wrong app ID and corrupt blocks');
  clear('auto-v1.qsu');
  mark('check');
  await until('ui',v=>v.waiting&&v.draft);
  assert.equal(hash(exe),hash(old));
  await pause(1500);
  assert.equal(events().filter(e=>e.event==='switch').length,0);
  clear('draft');
  await until('switch',v=>!v.ok);
  assert.equal(hash(exe),hash(old));
  clear('busy');
  await until('committed');
  console.log('Supervisor PE after rename',events().find(e=>e.event==='mapped-version')?.value);
  verifyUI(await until('finished'),'4.7.2');
  await until('supervised');
  assert.equal(hash(exe),hash(next));
  assert.equal(hash(path.join(cache,'previous.exe')),hash(old));
  assert.equal(events().filter(e=>e.event==='switch'&&e.value.ok).length,1);
  await pause(600);
  fs.renameSync(feed,path.join(tmp,'old-feed'));
  publish('4.7.3',bad);
  let at=events().length;
  launch();
  const persisted=await until('ui',v=>v.interval==='off',at);
  assert.equal(persisted.pid,child.pid);
  assert.ok(!events().slice(at).some(e=>e.event==='request'));
  console.log('New process respected off; re-enabling through WebView2');
  await selectInterval('default');
  await until('start',(_,e)=>e.version==='4.7.3',at);
  verifyUI(await until('finished',()=>true,at),'4.7.2');
  assert.equal(hash(exe),hash(next));
  assert.equal(fs.existsSync(path.join(cache,'trial.json')),false);
  assert.ok(fs.existsSync(path.join(cache,'rejected-4.7.3.json')));
  await until('supervised',()=>true,at);
  console.log('Failed trial quarantined, rolled back byte-for-byte with SDK feed offline');
  await pause(600);
  fs.renameSync(feed,path.join(tmp,'bad-feed'));
  publish('4.7.4',interrupted);
  at=events().length;
  mark('interrupt');
  launch();
  await until('interrupted',()=>true,at);
  if(child.exitCode===null) await new Promise(resolve=>child.once('exit',resolve));
  clear('interrupt');
  assert.equal(hash(exe),hash(interrupted));
  assert.ok(fs.existsSync(path.join(cache,'trial.json')));
  at=events().length;
  launch();
  const recovery=await until('finished',()=>true,at);
  assert.equal(recovery.version,'4.7.2');
  assert.equal(recovery.value.view,'device');
  assert.equal(recovery.value.frozen,false);
  assert.equal(hash(exe),hash(next));
  assert.ok(fs.existsSync(path.join(cache,'rejected-4.7.4.json')));
  assert.equal(fs.existsSync(path.join(cache,'trial.json')),false);
  console.log('Unconfirmed EXE recovered on next startup',recovery.pid,recovery.version);
  console.log('PASS');
}
exercise().catch(err=>{
  console.error(err,events().filter(e=>e.event!=='sdk').slice(-12));process.exitCode=1;
}).finally(async()=>{
  if(child && child.exitCode===null) {
    await Promise.race([new Promise(done=>child.once('exit',done)),pause(1500)]);
    if(child.exitCode===null)child.kill();
  }
  await pause(1200);
  fs.rmSync(tmp,{recursive:true,force:true,maxRetries:8,retryDelay:500});
});
