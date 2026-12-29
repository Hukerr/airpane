'use strict';
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const sha = b => crypto.createHash('sha256').update(b).digest('hex');
const target = process.platform + '-' + process.arch;
function must(value, message, code = 'CONFIG') {
  if (!value) throw Object.assign(new Error(message), {code, public:true});
}
function exists(file) {
  return Boolean(fs.lstatSync(file,{throwIfNoEntry:false}));
}
function plain(file, max = 1024 * 1024) {
  file = path.resolve(file);
  const stat = fs.lstatSync(file);
  must(stat.isFile() && stat.nlink===1 && stat.size<=max &&
    !path.relative(file,fs.realpathSync.native(file)), '需要未链接的普通文件，请检查大小和路径。','PATH');
  return stat;
}
function data(file, max) {
  plain(file, max);
  return fs.readFileSync(file);
}
function json(file) {
  const raw=data(file);
  try {return JSON.parse(new TextDecoder('utf8',{fatal:true}).decode(raw));}
  catch {must(false,'配置文件必须是 UTF-8 JSON。','JSON');}
}
function appId(id) {
  must(typeof id==='string' && /^[a-z0-9][a-z0-9._-]{0,79}$/.test(id) && !id.endsWith('.'),
    '应用 ID 需以小写字母或数字开头，最长 80 位，可包含点、短横线和下划线。');
  return id;
}
function fresh(file) {
  file=path.resolve(file);
  must(!exists(file),'输出已存在，请选择新路径。','EXISTS');
  const parent=path.dirname(file);
  fs.mkdirSync(parent,{recursive:true,mode:0o700});
  must(!path.relative(parent,fs.realpathSync.native(parent)),'输出目录不能经过链接。','PATH');
  return file;
}
function save(file, body) {
  fs.writeFileSync(fresh(file),typeof body==='string'?body:JSON.stringify(body,null,2)+'\n',{flag:'wx',mode:0o600});
}
function redact(e) {
  if (e.public) return {code:e.code,message:e.message};
  const code=e.cause?.code || e.code;
  const message=({ENOENT:'找不到指定文件或运行时，请检查路径。',EPERM:'无法访问文件，请检查权限或占用。',EACCES:'当前用户无权访问该文件。',EEXIST:'目标已存在，请使用新路径。',EADDRINUSE:'端口已使用，请指定空闲端口。',ECONNREFUSED:'服务无法连接，请确认 Studio 已启动。',ENOTFOUND:'更新源域名不可达。',DEPTH_ZERO_SELF_SIGNED_CERT:'本地证书不匹配，请从可信 Studio 重新核对配置。',ENOSPC:'磁盘空间不足。'})[code];
  return {code:typeof code==='string'&&/^[A-Z_0-9]{2,60}$/.test(code)?code:'FAILED',
    message:message||'操作未完成，请核对项目、SDK 依赖、签名和本机运行环境。'};
}
module.exports={sha,target,must,exists,plain,data,json,appId,fresh,save,redact};
