'use strict';

// The host, network and filesystem can put arbitrary text into an Error. Translate
// recognized patterns into our own vocabulary. Never serialize the Error itself.
const reasons = {
  SDK: ['未采用新版 QuietShift','继续使用已验证的版本。检查 SDK 更新源、兼容范围、签名和运行环境。'],
  SIGNING: ['无法签发更新','检查签名私钥是否存在，并确认它与首包公钥配对。不要发送密钥。'],
  PROJECT: ['接入配置或资源清单不符合要求','核对入口、文件清单、更新地址和目标平台，修改后重试。'],
  VERSION: ['版本号无效或重复签发','使用最新的正式版本号，例如 v1.2.3。相同版本不能替换为不同内容。'],
  SIGNATURE: ['更新签名校验失败','核对安装包公钥与签发密钥，检查 latest.qsu 是否完整。不要跳过验签。'],
  IDENTITY: ['包与当前应用不匹配','核对应用 ID、签名通道和清单格式。'],
  RELEASE: ['版本号或已签发的内容冲突','同一版本只能签发一份内容。使用更高的正式版本重新发布。'],
  BASE: ['首版程序与签名清单不一致','从可信安装包恢复完整的 base.qsu、程序和资源。'],
  HTTP_MANIFEST: ['更新清单响应异常','检查 latest.qsu、更新分支、访问权限和代理。正式版首次发布前可能返回 404。'],
  HTTP_BLOCK: ['资源下载响应异常','检查 blocks 目录、Range 支持、Content-Length 和缓存，先发布资源再替换清单。'],
  INTEGRITY: ['资源不完整或摘要不匹配','核对发布资源，检查 CDN 缓存、传输中断和磁盘空间。'],
  IMAGE: ['应用镜像不符合安装要求','核对平台、架构、框架和发布清单。'],
  NETWORK: ['无法连接更新源','检查网络、DNS、代理和服务可用性，程序运行期间会重试。'],
  TLS: ['无法验证更新源证书','核对证书链、主机名和系统时间。'],
  TIMEOUT: ['更新请求超时','检查网络、代理和源站响应时间。'],
  LOCK: ['更新目录正在使用','检查是否已有同一软件的启动器运行，不要直接删除锁文件。'],
  DISK: ['磁盘空间不足','释放更新目录所在磁盘的空间后重试。'],
  ACCESS: ['无法读写更新文件','检查目录权限、安全软件和文件占用。'],
  MISSING: ['找不到所需文件','核对安装文件、程序入口和运行时路径。'],
  CONFIG: ['启动配置无效','检查 quietshift.auto.json、目标平台、签名公钥和运行时设置。'],
  PROTOCOL: ['窗口交接协议异常','核对适配器版本、进程 PID 和消息格式，标准输出只用于协议。'],
  HOST_LOST: ['应用进程退出或通信中断','检查应用启动依赖、崩溃记录和交接时的资源占用。'],
  HOST_SLOW: ['应用未及时响应','检查对应的窗口回调是否阻塞、等待对话框或持有数据库锁。'],
  REJECTED: ['应用拒绝了交接请求','检查窗口恢复、焦点和健康检查回调的返回值。'],
  HEALTH: ['试运行健康检查失败','检查新版启动依赖和健康检查回调，修复后用更高版本发布。'],
  SNAPSHOT: ['窗口状态无法交接','检查快照的 state、bounds、大小以及新旧版兼容性。'],
  UNKNOWN: ['更新过程发生异常','对照本地日志中的操作顺序和代码位置，检查对应回调或应用自己的日志。'],
};
const stages = {
  sdk:'更新 QuietShift SDK',
  init:'初始化接入',bundle:'生成安装包',release:'签发版本',
  configuration:'读取配置', base:'验证首包', runtime:'定位运行时', startup:'启动应用',
  check:'检查更新', verify:'验证清单', download:'下载资源', prepare:'预热新版',
  switch:'交接窗口', health:'试运行', recover:'恢复旧版', running:'运行中', close:'关闭',
};
const outcomes = {
  unfinished:'命令未完成', stopped:'启动未完成', rejected:'未采用新版', kept:'保留原版本，已隔离候选版本',
  restored:'已恢复原版本，已隔离候选版本', failed:'窗口不可用', unknown:'结果待确认',
};
const codes = new Map();
for (const [reason,names] of Object.entries({
  CONFIG:'CONFIG JSON PATH ERR_INVALID_URL ERR_INVALID_ARG_TYPE',
  DISK:'ENOSPC EDQUOT', ACCESS:'EACCES EPERM EBUSY EROFS', MISSING:'ENOENT ENOTDIR',
  NETWORK:'ENOTFOUND ECONNREFUSED ENETUNREACH EHOSTUNREACH ECONNRESET EAI_AGAIN ENETDOWN UND_ERR_SOCKET',
  TIMEOUT:'ETIMEDOUT UND_ERR_CONNECT_TIMEOUT UND_ERR_HEADERS_TIMEOUT UND_ERR_BODY_TIMEOUT',
  TLS:'CERT_HAS_EXPIRED CERT_NOT_YET_VALID DEPTH_ZERO_SELF_SIGNED_CERT ERR_TLS_CERT_ALTNAME_INVALID UNABLE_TO_VERIFY_LEAF_SIGNATURE UNABLE_TO_GET_ISSUER_CERT_LOCALLY SELF_SIGNED_CERT_IN_CHAIN',
})) for (const name of names.split(' ')) codes.set(name,reason);

const methods = /^(?:hello|restore|hide|show|engage|snapshot|freeze|health|job)$/;
const types = new Set(['TypeError','SyntaxError','RangeError','TimeoutError','Error','AbortError','AggregateError']);
function diagnose(error,stage) {
  const msg = typeof error?.message === 'string' ? error.message : '';
  const type = types.has(error?.name) ? error.name : 'Error';
  const details = {type};
  for (let cause=error, i=0; cause && i<4; cause=cause.cause,i++) {
    if (codes.has(cause.code)) { details.system=cause.code; break; }
  }
  const http = /^Invalid (update|resource) response, HTTP ([1-5]\d\d)$/.exec(msg);
  const host = /^Host (rejected |timeout: )(\w+)$/.exec(msg);
  const exit = /^Host \d+ exited \((-?\d{1,10}|SIGKILL|SIGTERM|SIGABRT|SIGSEGV)\)$/.exec(msg);
  if (exit) details.exit=exit[1];
  if (host && methods.test(host[2])) details.method=host[2];
  if (http) details.http=Number(http[2]);
  let reason = codes.get(details.system);
  if (/签名密钥|签名私钥|签名公钥|仓库外的同一密钥/.test(msg) || /^ERR_(?:OSSL|CRYPTO)_/.test(error?.code||'')) reason='SIGNING';
  else if (/版本标签|版本号超出范围|同一个标签/.test(msg)) reason='VERSION';
  else if (http) reason=http[1]==='resource'?'HTTP_BLOCK':'HTTP_MANIFEST';
  else if (msg==='Invalid bundle signature') reason='SIGNATURE';
  else if (msg==='Wrong component or format') reason='IDENTITY';
  else if (/Invalid release (header|number)|reserved release|Feed changed/.test(msg)) reason='RELEASE';
  else if (msg==='初始程序校验失败。') reason='BASE';
  else if (!reason && /block|digest|cached release|Truncated update response/i.test(msg) && !/timed out/.test(msg)) reason='INTEGRITY';
  else if (!reason && /image|architecture|Framework not enabled|platform mismatch|Wrong native format/i.test(msg)) reason='IMAGE';
  else if (msg==='Cache directory already in use') reason='LOCK';
  else if (exit || /^Host \d+ closed the channel$/.test(msg) || error?.code==='EPIPE') reason='HOST_LOST';
  else if (host) reason=host[1]==='timeout: '?'HOST_SLOW':host[2]==='health'?'HEALTH':'REJECTED';
  else if (/host snapshot|State rejected|Request too large/i.test(msg)) reason='SNAPSHOT';
  else if (/host protocol|host message|host event|Invalid response|Protocol mismatch/i.test(msg)) reason='PROTOCOL';
  else if (type==='TimeoutError'||msg==='Block request timed out') reason='TIMEOUT';
  else if (!reason && msg==='fetch failed') reason='NETWORK';
  else if (!reason && stage==='configuration') reason='CONFIG';
  else if (!reason && stage==='health') reason='HEALTH';
  if (['init','bundle','release'].includes(stage) && (!reason || reason==='CONFIG')) reason='PROJECT';
  if(stage==='sdk' && (!reason || reason==='UNKNOWN')) reason='SDK';
  return {reason:reason||'UNKNOWN',...details};
}

// Local-only locations. Keep SDK filenames and line numbers, never arbitrary
// directories, function names, source lines, error text or application stacks.
function locations(error) {
  if (typeof error?.stack!=='string') return [];
  const frames=[];
  for (const line of error.stack.slice(0,8192).split('\n').slice(1)) {
    const m=/^\s+at .*[/\\](start|common|publish|peer|index|channel|transfer|wire|owner|image|blocks|host|support|project|runtime|native|loader|store|switch|probe|format)\.cjs:(\d{1,6}):(\d{1,6})\)?$/.exec(line);
    if (m) frames.push(m[1]+'.cjs:'+m[2]+':'+m[3]);
    if (frames.length===5) break;
  }
  return frames;
}
module.exports={reasons,stages,outcomes,diagnose,locations,codes,methods,types};
