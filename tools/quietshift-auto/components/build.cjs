'use strict';
const path=require('node:path'),fs=require('node:fs'),os=require('node:os');
const {spawnSync}=require('node:child_process');
const {fresh}=require('../sdk/support.cjs');
const {settings,sha,must,serial,wire}=require('../common.cjs');

function gate(root,minimum,output,targetDir) {
  const config=settings(root);
  must(config.kind==='tauri' && ['win32','linux'].includes(process.platform),'需要 Windows 或 Linux 原生构建机。');
  const [pub]=wire.publicKeys(config.publicKey);
  must(typeof targetDir==='string' && path.isAbsolute(targetDir) && path.resolve(targetDir)!==path.parse(targetDir).root &&
    (process.platform!=='win32'||/^[A-Za-z]:[\\/]/.test(targetDir)),
    '请指定安装器独占且管理员可写的本机绝对目录。');
  const pinned=Buffer.from(JSON.stringify({ID:config.id,Target:config.target,Minimum:serial(minimum),Dir:path.resolve(targetDir),
    Public:Buffer.from(pub.export({format:'jwk'}).x,'base64url').toString('base64')})).toString('base64');
  const file=fresh(path.join(output,process.platform==='win32'?'qs-gate.exe':'qs-gate'));
  const temp=fs.mkdtempSync(path.join(os.tmpdir(),'qs-gate-'));
  try {
    const out=path.join(temp,path.basename(file));
    const ext=process.platform==='win32'?'windows':'linux';
    const flags='-s -w -X main.pinned='+pinned+(ext==='windows'?' -H windowsgui':'');
    const {QUIETSHIFT_SIGNING_KEY:unused,...env}=process.env;
    const build=spawnSync('go',['build','-trimpath','-buildvcs=false','-ldflags',flags,'-o',out,
      'main.go','elevate_'+ext+'.go'],{cwd:path.join(__dirname,'gate'),windowsHide:true,
        env:{...env,CGO_ENABLED:'0',GO111MODULE:'off',GOWORK:'off'},stdio:'inherit'});
    must(build.status===0,'构建授权程序失败，请检查本机 Go 环境。');
    fs.copyFileSync(out,file,fs.constants.COPYFILE_EXCL);
    return {file,minimum,sha256:sha(fs.readFileSync(file))};
  } finally {fs.rmSync(temp,{recursive:true,force:true,maxRetries:3});}
}
function pin(folder) {
  const name=process.platform==='win32'?'qs-gate.exe':'qs-gate';
  const root=fs.realpathSync.native(folder);
  must(settings(root).kind==='tauri' && fs.existsSync(path.join(root,'components/index.cjs')),
    '请使用已构建的多组件安装包或原生桥目录。');
  const gateSha256=sha(require('../common.cjs').data(path.join(root,name),32<<20));
  require('../sdk/support.cjs').save(path.join(root,'component-policy.json'),{gateSha256});
  return {gateSha256};
}
module.exports={gate,pin};
