'use strict';
// A release must already be public, point at this commit and contain the
// two identical, independently checked artifacts built by the Windows job.
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const {execFileSync} = require('node:child_process');
const {deliverVerified,parseEvent} = require('./quietshift-auto/github.cjs');
const {settings,must,serial,sha,wire,verified} = require('./quietshift-auto/common.cjs');
const {decode} = require('./quietshift-auto/components/manifest.cjs');
const {loadKey} = require('./quietshift-auto/publish.cjs');
const {inspect} = require('./inspect-quietshift.cjs');

// Older AirPane builds can install the entire new stack from one native/1
// entry. Sign that very same entry for them, without a second Git push.
function addPortable(build) {
  const {config,folder,record}=build;
  must(!build.legacy && record.launch==='app' && record.system?.files.length===2 &&
    record.image.entry==='AirPane.exe' && record.image.entries[0][0]==='AirPane.exe','Expected the portable component set');
  const image={...record.image,entries:[record.image.entries[0]]};
  const raw=wire.encode(config.id,record.version,Buffer.from(JSON.stringify(image)),loadKey(process.cwd(),config));
  build.legacy={config,raw,image,record:verified(raw,config,path.join(folder,'blocks'))};
}

function readBack(dir,git,env,tag,config,prepared) {
  const ref='refs/heads/quietshift-updates';
  const head=git('ls-remote','origin',ref).split('\t')[0];
  must(/^[a-f0-9]{40}$/.test(head),'Missing update branch');
  git('fetch','--no-tags','--quiet','--depth=1','--no-write-fetch-head','--refmap=','origin',ref);
  const blob=name=>execFileSync('git',['cat-file','blob',head+':'+name],{env,maxBuffer:16*1024*1024});
  const group=decode(blob('components.qsu'),config);
  const single=verified(blob('latest.qsu'),config);
  must(single.tag===tag && group.tag===tag && single.hash===prepared.legacy.record.hash &&
    group.hash===prepared.record.hash,'Remote update heads do not match this release');
  for(const [name,item] of group.image.entries) {
    const bytes=fs.readFileSync(path.join(dir,name));
    must(bytes.length===item.size && sha(bytes)===item.sha256,'Published component differs from payload');
  }
  return head;
}

function validate(config, env, head, release, digest, size) {
  const repo = env.GITHUB_REPOSITORY;
  const tag = env.GITHUB_REF_NAME;
  must(['release','push'].includes(env.GITHUB_EVENT_NAME) && repo === config.repository &&
    env.GITHUB_REF === 'refs/tags/' + tag && head === env.GITHUB_SHA && /^[a-f0-9]{40}$/.test(head),
    'Expected the configured release commit');
  if (release.draft || release.prerelease || tag.includes('-')) return false;
  serial(tag);
  must(release.tag_name === tag && release.published_at && release.draft === false &&
    release.prerelease === false, 'Expected a published stable release');
  for (const name of ['AirPane.exe','AirPane-'+tag+'.exe']) {
    const assets = release.assets.filter(a => a.name === name);
    must(assets.length === 1 && assets[0].state === 'uploaded' && assets[0].size === size &&
      assets[0].digest === 'sha256:'+digest, 'Published asset differs from the build: '+name);
  }
  return true;
}

function run() {
  const root = process.cwd(), config = settings(root);
  const {QUIETSHIFT_SIGNING_KEY, ...env} = process.env;
  must(env.GITHUB_ACTIONS === 'true' && QUIETSHIFT_SIGNING_KEY, 'Missing CI signing credentials');
  const git = (...args) => execFileSync('git',args,{env,encoding:'utf8'}).trim();
  const head = git('rev-parse','HEAD');
  const tag = env.GITHUB_REF_NAME;
  if (env.GITHUB_EVENT_NAME === 'release') {
    const event = JSON.parse(fs.readFileSync(env.GITHUB_EVENT_PATH,'utf8'));
    must(parseEvent(event,config.repository) === tag, 'Wrong release event');
  }
  const release = JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
  const exe = path.resolve('dist','AirPane.exe');
  const data = fs.readFileSync(exe);
  if (!validate(config,env,head,release,sha(data),data.length)) return {status:'skipped'};
  must(data.equals(fs.readFileSync(path.resolve('dist','AirPane-'+tag+'.exe'))), 'Mismatched binaries');
  const ref = 'refs/tags/'+tag;
  const remote = git('ls-remote','origin',ref,ref+'^{}').split('\n').map(x=>x.split('\t'));
  const refs = new Map(remote.map(([hash,name])=>[name,hash]));
  must((refs.get(ref+'^{}') || refs.get(ref)) === head, 'Release tag has moved');
  const dir = fs.mkdtempSync(path.join(fs.realpathSync.native(os.tmpdir()),'airpane-qs-'));
  try {
    for (const name of ['quietshift.auto.json','quietshift.project.json','quietshift.components.json'])
      fs.copyFileSync(path.join(root,name),path.join(dir,name));
    fs.writeFileSync(path.join(dir,'AirPane.exe'),data,{flag:'wx'});
    inspect(data,dir);
    // The two optional protected roles have the same PE with fixed arguments.
    // The content-addressed transport stores identical bytes only once.
    fs.mkdirSync(path.join(dir,'protected'));
    for(const name of ['AirPane.exe','AirPaneStandby.exe'])
      fs.writeFileSync(path.join(dir,'protected',name),data,{flag:'wx'});
    let prepared;
    const result=deliverVerified(root,tag,dir,root,build=>{
      addPortable(build);
      prepared=build;
    });
    if(result.status!=='older') result.feed=readBack(dir,git,env,tag,config,prepared);
    return result;
  } finally { fs.rmSync(dir,{recursive:true,force:true,maxRetries:4}); }
}
if (require.main === module) console.log(run());
module.exports = {validate,addPortable};
