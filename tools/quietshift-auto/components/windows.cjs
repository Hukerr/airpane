'use strict';
// Opt-in for a self-contained installer with a Windows-trusted, pinned
// Authenticode certificate. No paths, arguments or publisher pins from a URL.
const fs=require('node:fs'),path=require('node:path');
const {must,plain}=require('../common.cjs');
const {system32,execute}=require('../diagnostics/issue.cjs');

function windowsInstaller(certificateSHA256,afterInstall) {
  must(process.platform==='win32' && typeof certificateSHA256==='string' &&
    /^[a-f0-9]{64}$/.test(certificateSHA256) && typeof afterInstall==='function',
  '需要受信 Windows 发布者证书的 SHA-256 和安装验收回调。');
  const script=fs.readFileSync(path.join(__dirname,'installer.ps1'),'utf8');
  async function run(setup,launch) {
    const {file,sha256}=setup;
    must(/^[A-Za-z]:[\\]/.test(file) && /\.exe$/i.test(file) && /^[a-f0-9]{64}$/.test(sha256),
      '需要本机安装程序。');
    plain(file,2**31);
    const input=Buffer.from(JSON.stringify({file,sha256,certificateSHA256,launch})).toString('base64');
    const answer=await execute(system32('WindowsPowerShell/v1.0/powershell.exe'),
      ['-NoProfile','-NonInteractive','-NoLogo','-Command',script],input,launch?1800000:60000);
    return answer===(launch?'installed':'verified');
  }
  return Object.freeze({
    verify:setup=>run(setup,false),
    install:async setup=>await run(setup,true) && await afterInstall(setup.tag)===true
  });
}

module.exports={windowsInstaller};
