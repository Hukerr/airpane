'use strict';
// A release must already be public, point at this commit and contain the
// two identical, independently checked artifacts built by the Windows job.
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const {execFileSync} = require('node:child_process');
const {deliverVerified,parseEvent} = require('./quietshift-auto/github.cjs');
const {settings,must,serial,sha} = require('./quietshift-auto/common.cjs');
const {verifyPair} = require('./quietshift-auto/components/manifest.cjs');
const {components} = require('./bridge-build.cjs');
const {inspect} = require('./inspect-quietshift.cjs');

// The project is constructed only from the trusted source configuration and
// a verified SDK version. No tool policy or executable comes from a feed.
function stageProject(root,project,payload,sdk) {
  fs.mkdirSync(project);
  for(const name of ['quietshift.auto.json','quietshift.project.json','quietshift.tools.json'])
    fs.copyFileSync(path.join(root,name),path.join(project,name),fs.constants.COPYFILE_EXCL);
  const spec=components(sdk);
  must(spec.portable?.legacy===true && spec.portable.sameImage.join(',')==='host,standby' &&
    spec.components.map(c=>c.id).join(',')==='airpane,bridge,sdk,node,host,standby','Invalid portable layout');
  fs.writeFileSync(path.join(project,'quietshift.components.json'),JSON.stringify(spec),{flag:'wx'});
  for(const name of ['quietshift.auto.json','quietshift.project.json','quietshift.components.json'])
    fs.copyFileSync(path.join(project,name),path.join(payload,name),fs.constants.COPYFILE_EXCL);
}

function readBack(dir,git,env,tag,config,result) {
  const ref='refs/heads/quietshift-updates';
  const head=git('ls-remote','origin',ref).split('\t')[0];
  must(/^[a-f0-9]{40}$/.test(head) && head===result.commit,'Unexpected update branch head');
  git('fetch','--no-tags','--quiet','--depth=1','--no-write-fetch-head','--refmap=','origin',ref);
  const blob=name=>execFileSync('git',['cat-file','blob',head+':'+name],{env,maxBuffer:16*1024*1024});
  const raw=blob('components.qsu'), single=blob('latest.qsu');
  const group=verifyPair(raw,single,config);
  must(group.tag===tag && sha(single)===result.legacySha256 && group.hash===result.sha256 &&
    group.image.entry==='AirPane.exe' && group.components.length===6 &&
    group.system?.files.length===2 && group.image.entries.length===9,
    'Remote update heads do not match this release');
  const mirrors=new Set(['protected/AirPane.exe','protected/AirPaneStandby.exe']);
  const blocks=new Set(git('ls-tree','-r','--name-only',head,'--','blocks').split('\n'));
  for(const [name,item] of group.image.entries) {
    const bytes=fs.readFileSync(path.join(dir,mirrors.has(name)?'AirPane.exe':name));
    must(bytes.length===item.size && sha(bytes)===item.sha256,'Published component differs from payload');
    let offset=0;
    for(const [n,hash] of item.blocks) {
      must(blocks.has('blocks/'+hash+'.qsb') && sha(bytes.subarray(offset,offset+n))===hash,'Missing or mismatched block');
      offset+=n;
    }
    must(offset===item.size,'Incomplete blocks');
    if(mirrors.has(name)) must(require('node:util').isDeepStrictEqual(item,group.image.entries[0][1]),'Role differs from entry');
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
    const project=path.join(dir,'project'), payload=path.join(dir,'payload');
    fs.mkdirSync(payload);
    const {sdk}=inspect(data,payload);
    stageProject(root,project,payload,sdk);
    fs.writeFileSync(path.join(payload,'AirPane.exe'),data,{flag:'wx'});
    // One call signs both projections, including both machine roles.
    const result=deliverVerified(root,tag,payload,project);
    if(result.status!=='older') result.feed=readBack(payload,git,env,tag,config,result);
    return result;
  } finally { fs.rmSync(dir,{recursive:true,force:true,maxRetries:4}); }
}
if (require.main === module) console.log(run());
module.exports = {validate};
