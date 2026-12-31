'use strict';
const {parseArgs} = require('node:util');
const {spawnSync} = require('node:child_process');
const {must,releaseTag,serial} = require('./common.cjs');
const {setup,release,bundle} = require('./publish.cjs');
const {openAuto,readBase} = require('./start.cjs');

// Infer the public feed from local Git metadata only. Never send credentials or query a remote.
function origin(root) {
  const remote = spawnSync('git',['remote','get-url','origin'],{
    cwd:root, encoding:'utf8', timeout:5000, windowsHide:true,
  });
  const match = remote.status===0 && /^(?:https:\/\/github\.com\/|git@github\.com:|ssh:\/\/git@github\.com\/)([a-z0-9-]+\/[a-z0-9._-]+?)\/?$/i.exec(remote.stdout.trim());
  must(match,'未识别 GitHub 公开仓库。请指定 node quietshift-auto init owner/repo 或 HTTPS 更新地址。');
  return match[1].replace(/\.git$/i,'');
}

async function cli(argv) {
  if(argv[0]==='gate' && argv.length===4) return require('./components/build.cjs').gate(process.cwd(),argv[1],argv[2],argv[3]);
  if(argv[0]==='pin-gate' && argv.length===2) return require('./components/build.cjs').pin(argv[1]);
  if(argv[0]==='doctor') return require('./doctor.cjs').doctor(process.cwd(),argv.slice(1));
  if (['logs','report','preview'].includes(argv[0])) {
    return require('./diagnostics/index.cjs').command(process.cwd(),argv);
  }
  if(argv[0]==='checks') return require('./bootstrap/policy.cjs').configure(process.cwd(),argv.slice(1));
  if(argv[0]==='tools') return require('./tools/index.cjs').command(process.cwd(),argv.slice(1));
  if(argv[0]==='sdk') {
    const {configure,configureInterval,status}=require('./bootstrap/install.cjs');
    if(argv[1]==='interval' && argv.length<=3) return configureInterval(process.cwd(),argv[2]);
    if(argv.length===1 || (argv[1]==='status' && argv.length===2)) return status(process.cwd());
    if(argv.length===2) return configure(process.cwd(),argv[1]);
    throw Error('用法 node quietshift-auto sdk compatible | patch | off | status | 1.0.2 | interval [30m | default]');
  }
  const {values:opts,positionals:[cmd,a,b,...extra]} = parseArgs({
    args:argv,allowPositionals:true,
    options:{tools:{type:'string'},sdk:{type:'string'},'sdk-interval':{type:'string'},interval:{type:'string'},'checks-ui':{type:'boolean'},kind:{type:'string'},entry:{type:'string'},id:{type:'string'},
      key:{type:'string'},file:{type:'string',multiple:true}},
  });
  const root=process.cwd();
  must(!extra.length,'参数过多。');
  if(cmd==='bridge' && a && !b && Object.keys(opts).every(k=>k==='sdk'||k==='sdk-interval'))
    return require('./bootstrap/install.cjs').bridge(root,a,opts.sdk,opts['sdk-interval']);
  if(cmd==='init' && !b) return setup(root,a || origin(root),{...opts,files:opts.file,checksUI:opts['checks-ui'],sdkInterval:opts['sdk-interval']});
  must(Object.keys(opts).every(k=>k==='key'),'请检查发布参数。');
  if(cmd==='release' && a && b) return release(root,a,b,opts.key);
  if(cmd==='bundle' && a && b) return bundle(root,a,b,opts.key);
  if(cmd==='github' && !a && !opts.key) return require('./github.cjs').github(root);
  throw Error('在项目根目录运行 node quietshift-auto init owner/repo，或 bundle v1.0.0 输出目录，或 release v1.0.1 更新目录。');
}

if (require.main===module) cli(process.argv.slice(2)).then(result=>{
  console.log(JSON.stringify(result,null,2));
},error=>{
  console.error(error.message);
  process.exitCode=1;
  if (['init','bundle','release'].includes(process.argv[2]) && !process.env.CI && !process.env.GITHUB_ACTIONS) {
    try {
      const {log}=require('./diagnostics/index.cjs').begin(process.cwd(),{});
      log.step(process.argv[2]);
      const entry=log.error(error,'command');
      if (entry?.file) console.error('QuietShift',entry.file);
    } catch { /* Keep the original CLI failure. */ }
  }
});
module.exports = {setup,release,bundle,readBase,openAuto,releaseTag,serial,...require('./components/index.cjs')};
