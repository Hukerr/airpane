'use strict';
// The feed lives on a separate, append-only line of Git history.
// Never check out scripts from the update branch or touch the source index.
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {spawnSync} = require('node:child_process');
const {BRANCH,RELEASE,json,must,settings,sha,serial} = require('./common.cjs');
const {plan,decisions} = require('./publish.cjs');
const {FILE}=require('./components/manifest.cjs');
const ref = 'refs/heads/'+BRANCH;
const oid = /^[a-f0-9]{40}(?:[a-f0-9]{24})?$/;

function parseEvent(event,repository) {
  const release = event.release;
  must(event.action === 'published' && typeof event.repository?.full_name === 'string' &&
    event.repository.full_name.toLowerCase() === repository.toLowerCase() &&
    event.repository.private === false && release, '只处理已配置公开仓库的正式发布。');
  if (release.draft || release.prerelease) return null;
  must(release.draft === false && release.prerelease === false,'缺少正式发布状态。');
  serial(release.tag_name);
  return release.tag_name;
}

function deliver(root, event) {
  const config = settings(root);
  must(config.repository, '未设置公开仓库。');
  const tag = parseEvent(event,config.repository);
  if (!tag) return {status:'skipped'};
  return deliverVerified(root,tag,root);
}

// Applications may use their own signing, scanning and release approval gates.
// The caller verifies the release event and the digest of every input first.
// Never use a source file in place of a missing approved build artifact.
// The Git transport can be disposable. In that case the producer supplies
// its trusted source tree separately, never inferring policy from the payload.
function deliverVerified(transport,tag,payload,project=transport) {
  serial(tag);
  const config=settings(project);
  must(config.repository,'未设置公开仓库。');
  const same=require('node:util').isDeepStrictEqual;
  const mode=plan(project);
  must(mode.name===plan(payload).name && same(config,settings(payload)) &&
    ['quietshift.project.json',...(mode.name===FILE?['quietshift.components.json']:[])].every(
      file=>same(json(path.join(project,file)),json(path.join(payload,file)))),
    '已验收产物与发布仓库的应用身份或清单不一致。');
  const tools=require('./tools/index.cjs');
  const selected=tools.select(project);
  // TEMP can contain a Windows 8.3 alias. Use the physical parent for our
  // own staging area. All application and resource path checks still apply.
  const tmp = fs.mkdtempSync(path.join(fs.realpathSync.native(os.tmpdir()),'qs-publish-'));
  try {
    const {QUIETSHIFT_SIGNING_KEY:unused,...clean} = process.env;
    const env = {...clean,GIT_INDEX_FILE:path.join(tmp,'index'),GIT_TERMINAL_PROMPT:'0',
      GIT_AUTHOR_NAME:'QuietShift',GIT_AUTHOR_EMAIL:'quietshift@users.noreply.github.com',
      GIT_COMMITTER_NAME:'QuietShift',GIT_COMMITTER_EMAIL:'quietshift@users.noreply.github.com'};
    function git(args, input, bytes=false) {
      const r = spawnSync('git',args,{cwd:transport,input,env,windowsHide:true,timeout:120000,maxBuffer:32*1024*1024});
      must(r.status===0,'Git '+args[0]+' 未完成，请检查权限、分支保护或网络。');
      return bytes ? r.stdout : r.stdout.toString('utf8').trim();
    }
    const build = mode.prepare(payload,tag,tmp,undefined,false,selected);
    function remote() {
      const line = git(['ls-remote','--heads','origin',ref]);
      if (!line) return null;
      const [head,where] = line.split('\t');
      must(oid.test(head) && where === ref, '更新分支引用异常。');
      return head;
    }
    function blob(raw) {
      const hash = git(['hash-object','-w','--stdin'],raw);
      must(oid.test(hash),'无法生成资源对象。');
      return hash;
    }
    for (let i=0;i<5;i++) {
      const prior = remote();
      const tree = new Map();
      if (prior) {
        try {
          git(['fetch','--quiet','--no-tags','--no-write-fetch-head','--refmap=','--depth=1','origin',ref]);
        } catch (error) {
          if (i===4) throw error;
          // Two local builds can also contend on Git's shallow lock.
          Atomics.wait(new Int32Array(new SharedArrayBuffer(4)),0,0,80*(i+1));
          continue;
        }
        if (remote()!==prior) continue;
        for (const row of git(['ls-tree','-r','-z',prior]).split('\0').filter(Boolean)) {
          const [header,name] = row.split('\t');
          const [mode,kind,id] = header.split(' ');
          must(mode==='100644' && kind==='blob' && oid.test(id) &&
            (name===RELEASE || name===FILE || /^blocks\/[0-9a-f]{64}\.qsb$/.test(name)) && !tree.has(name),
          '保留分支包含无关资源，拒绝修改。');
          tree.set(name,id);
        }
        must(tree.has(RELEASE) || tree.has(FILE),'保留分支缺少已签名的更新清单。');
      }
      const {status,list}=decisions(mode,build,name=>tree.has(name)?
        git(['cat-file','blob',tree.get(name)],undefined,true):null);
      const result=tools.result(selected,{status,tag,sha256:build.record.hash,legacySha256:build.legacy?.record.hash});
      if(status==='older' || status==='unchanged' && !build.portable) return tools.result(selected,{status,tag});
      for (const name of fs.readdirSync(path.join(tmp,'blocks'))) {
        const key = 'blocks/'+name;
        const raw = fs.readFileSync(path.join(tmp,key));
        must(sha(raw)+'.qsb'===name, '资源已改变。');
        const id = blob(raw);
        must(!tree.has(key) || tree.get(key)===id, '已发布资源与内容摘要不符。');
        if(status==='unchanged') must(tree.has(key),'已发布的便携版本缺少资源。');
        tree.set(key,id);
      }
      if(status==='unchanged') return {...result,commit:prior};
      for(const item of list) tree.set(item.name,blob(item.raw));
      git(['read-tree','--empty']);
      git(['update-index','--index-info'],[...tree].map(([name,hash])=>'100644 '+hash+'\t'+name+'\n').join(''));
      const id = git(['write-tree']);
      const commit = git(['commit-tree',id,...(prior ? ['-p',prior] : []),'-m','QuietShift '+tag]);
      must(oid.test(commit),'更新提交异常。');
      try {
        git(['push','--quiet','origin',commit+':'+ref]);
        return {...result,commit};
      } catch (e) {
        // A normal non-fast-forward push can only lose to a competing release.
        if (remote()===prior) throw e;
      }
    }
    throw Error('更新分支持续变化，请重试。');
  } finally { fs.rmSync(tmp,{recursive:true,force:true,maxRetries:5}); }
}

function github(root) {
  const {GITHUB_EVENT_NAME:name,GITHUB_EVENT_PATH:file,GITHUB_REPOSITORY:repo,
    GITHUB_REF:refName,GITHUB_SHA:commit} = process.env;
  const config = settings(root);
  must(name==='release' && file && repo && config.repository?.toLowerCase()===repo.toLowerCase() &&
    process.env.QUIETSHIFT_SIGNING_KEY, '仅允许已配置签名密钥的 GitHub Release 任务。');
  const event = json(file);
  const tag = parseEvent(event,repo);
  if (!tag) return {status:'skipped'};
  const {QUIETSHIFT_SIGNING_KEY:unused,...env} = process.env;
  const head = spawnSync('git',['rev-parse','HEAD'],{cwd:root,env,encoding:'utf8'});
  must(refName==='refs/tags/'+tag && oid.test(commit) && head.status===0 &&
    head.stdout.trim()===commit,'工作目录与发布事件不匹配。');
  return deliver(root,event);
}
module.exports = {parseEvent,deliver,deliverVerified,github};
