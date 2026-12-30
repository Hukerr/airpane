'use strict';
const fs=require('node:fs');
const path=require('node:path');
const {execute,system32,find}=require('./issue.cjs');

function interactive() {
  if (process.env.QUIETSHIFT_NO_PROMPT==='1'||process.env.CI || process.env.NODE_TEST_CONTEXT) return false;
  if (process.platform==='win32') return process.env.SESSIONNAME?.toLowerCase()!=='services';
  return process.platform==='darwin'||Boolean(process.env.DISPLAY||process.env.WAYLAND_DISPLAY);
}

async function dialog(m) {
  if(process.platform==='win32') {
    const exe=system32('WindowsPowerShell/v1.0/powershell.exe');
    const script=fs.readFileSync(path.join(__dirname,'prompt.ps1'),'utf8');
    return execute(exe,['-NoLogo','-NoProfile','-NonInteractive','-STA','-Command',script],
      JSON.stringify(m),300000);
  }
  const ask=m.mode==='ask';
  const local=m.file?'已保存本地日志。':'日志目录不可写。';
  const title='QuietShift · 更新诊断';
  const text=ask?[
    '遇到问题，是否发送到 '+m.repo+'？',m.advice,'',m.title,m.body.replaceAll('\n\n','\n'),'',
    local+'只公开以上标题和报告，不附带本地日志。',
    m.direct?'直接发送会使用本机 gh 的 GitHub 账号创建公开 Issue。':'网页会预填内容，请在 GitHub 确认公开提交。',
  ].join('\n'):(m.mode==='sent'?'已创建 GitHub Issue':'未确认发送成功')+'\n'+m.advice;
  const cancel=ask?'不发送':'关闭', web='在网页填写',send='发送本次报告';
  const cmd=ask?(m.direct?'send':'web'):'local';
  if(process.platform==='darwin') {
    const choices=ask?[cancel,web,...(m.direct?[send]:[])]:[cancel];
    const script='on run argv\nset picked to button returned of (display dialog (item 1 of argv) with title "'+
      title+'" buttons {'+choices.map(s=>'"'+s+'"').join(',')+'} default button 1)\nreturn picked\nend run';
    const action=await execute('/usr/bin/osascript',['-e',script,text],undefined,300000);
    return action===web?'web':action===send && m.direct?'send':'local';
  }
  const exe=find('zenity');
  if (!exe) throw Error('当前桌面没有 zenity。');
  const args=['--title='+title,'--no-markup','--width=490','--text='+text];
  if (ask) {
    args.push('--question','--default-cancel','--cancel-label='+cancel,'--ok-label='+(m.direct?send:web));
    if (m.direct) args.push('--extra-button='+web);
  } else args.push('--info');
  try {
    const action=await execute(exe,args,undefined,300000);
    return action===web?'web':action===''?cmd:'local';
  } catch { return 'local'; }
}
module.exports={interactive,dialog};
