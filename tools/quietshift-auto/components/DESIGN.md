# 原生多组件升级的信任边界

固定入口只负责验签、恢复和选择版本。应用日常使用的 launcher、supervisor、bootstrap、应用、SDK 适配层与运行时可以一起换代。真正决定初始信任的最小入口、机器安装授权程序和系统注册仍由安装器交付。不要尝试从下载缓存覆盖运行中的入口。

[完整原生接入与 WinDeck 迁移](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/components.md) · [本机验证](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/VALIDATION.md)

1.2.0 起，原生组件可以使用已确认的签名 SDK 复核清单、计算去重块和执行下载。每次事务锁定所选引擎。安装端独立验签并比较身份、摘要、目标和变更内容。两端冲突时停止，SDK 无法授予系统权限。新入口需要随应用先交付一次。

## 最小示例

已有的 Windows 原生项目中，假设 `quietshift.project.json` 的 `entry` 为 `app.exe`。将以下内容保存为项目根下的 `quietshift.components.json`，并准备同一路径的两个真实文件。Linux 将程序名改为目标平台的入口。若要以启动器作为桌面宿主，将 `launch` 改为 `launcher`，另加唯一的 `launcher` 角色并让它实现桌面交接协议。

```json
{
  "format": "quietshift/components/1",
  "launch": "app",
  "components": [
    { "id": "main", "role": "app", "version": "release", "files": ["app.exe"], "requires": { "data": "v1.0.0" } },
    { "id": "data", "role": "resource", "version": "v1.0.0", "files": ["data.txt"] }
  ]
}
```

```sh
node quietshift-auto bundle v1.0.0 ../install
node quietshift-auto doctor --installed ../install --expect components
node quietshift-auto release v1.0.0 ../feed
```

`bundle` 生成完整安装产物。先通过可信渠道交付，附带可信 Node，原快捷方式经它运行 `start.cjs`。后续只更新文件中有变化的组件版本，主程序的 `release` 跟随正式标签。修改资源要同时提高它的组件版本。发布到已配置的 HTTPS 源或原 GitHub 工作流后，标准启动器按应用检查计划自动获取 `components.qsu`。不把 `../feed` 当成生产网络地址。

## 发布与选择

开发者在已有 Auto 项目增加 `quietshift.components.json`。发布端用原应用 ID、Ed25519 密钥、平台和版本序号签发独立的 `components.qsu`，分块仍按 SHA-256 共用。独立迁移方案的 `latest.qsu` 保留兼容宿主。选择 `portable` 时每版从签名集合中的入口记录生成同版单宿主签名，共用长度、SHA-256 和有序块，不扩展旧协议字段。每个发布都是完整的目标文件集合，不能把旧版的某个组件补进新版。签名覆盖组件角色、版本、最低依赖、文件归属和顺序。机器文件另有独立域的签名目录。普通应用更新签名不能当成机器安装请求。

1. 固定入口先在本地锁下恢复上次确认的版本，检查全部签名和文件。应用时钟负责新清单。SDK 的策略、信任和时钟保持独立。
2. 先检查身份、依赖和防倒退记录，复用旧分块，下载缺的块。在单独目录组装并逐文件复验，活动目录始终不改写。
3. 需要机器权限时先保存请求记录。仅允许从安装时指定的受保护路径请求系统授权。安装程序自行验证签名、文件集合和每个字节，只能创建固定目录下的新版本。不得从清单接收命令、绝对目标路径、服务名或提权参数。
4. 旧版本和机器目录保留。任何外部切换前持久记录试用状态。使用真实的宿主交接、健康检查和项目的独占资源协调接口。确认成功后一次替换活动记录。失败恢复同一套旧组件。未完成试用在下次启动先撤销，已拒绝的授权只能由显式操作重试。
5. 所有打开文件、启动助手和调用服务的请求都绑定到一个已核验的版本。正在执行的工作沿用原版本。服务的系统注册、跨用户停机和数据迁移需要安装方提供可恢复操作。不能满足条件时停止切换。

便携项目可在配置顶层指定 `"portable":{"legacy":true,"sameImage":["worker"]}`。同映像角色仍有独立的路径、权限和依赖，不能从用户缓存直接提权。发布端用一次 Git 快进提交写入两份指针。客户端同时验两份签名，缓存错版时推迟。Go 监督器可以使用 `Portable` 将普通 EXE 和受保护目录纳入同一试用记录，在启动前与提交前核对实测回执。见 [Go 与便携迁移](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/portable.md)。

旧启动器只能识别单宿主时，先走一次旧通道交付迁移版本。是否还需要一次可信安装取决于旧入口能否委派新入口、启动时的校验规则和安装权限。WinDeck v0.2.10 的旧父进程不支持此委派。仅更新子进程无法改变原快捷方式和提权路径。
