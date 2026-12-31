# AirPane 维护说明

## QuietShift

升级、构建或修改发布流程前，先阅读 [AirPane 接入指南](docs/quietshift.md)、[官方工具手册](tools/quietshift-auto/AGENTS.md) 和 [隔离验收记录](docs/quietshift-1.2-validation.md)。

- 这是 Windows x64 的 Go、WebView2 单文件应用。`kind: "tauri"` 是镜像格式。保留现有应用 ID、公钥、签名密钥、信任根、更新分支、发布地址和单实例监督流程。已接入项目不执行 `init`。
- 常规发布直接在独立构建目录运行 `pwsh -NoProfile -File build.ps1`。兼容更新由两项独立策略控制，平时无需手工替换工具目录。`quietshift.auto.json` 管已安装客户端，`quietshift.tools.json` 管开发机和 CI。应用检查偏好与 SDK 调度分离，SDK 信息不进入用户界面。
- `tools/build-bridge.ps1` 在全新目录只运行一次 `tools prepare go-acl`。正式构建必须同时选用这次的 Go、ACL 和桥接输出。保留 `internal/qsnative` 的开发与正式构建边界。勿提交生成的 `dist/qsbuild`，勿编辑它或将 `quietshift.tools.json` 装进用户程序。
- 日常排查使用 `node tools/quietshift-auto tools status`。需要联网检查签名工具时使用 `tools check`。保留 `dist/quietshift-proof.json` 与同次构建的两个 EXE 供发布任务核验。签发脚本使用官方四参数 `deliverVerified`。旧客户端依赖 `latest.qsu`，新版还依赖同一提交中的 `components.qsu`。两个机器角色只能指向同一个已签名主程序。
- 修改接入层后，在普通用户的独立构建目录执行 `node tests/quietshift/installed.cjs --run`。用 `tests/quietshift/future.cjs` 验证签名的更高版本确实进入 PE 和模板，用 `acceptance.cjs` 复测旧版交接、断网与回退。参数、历史提交要求和定向测试见[真实升级验收](docs/quietshift.md#真实升级验收)。
- 开发验收只用临时签名身份、用户配置和本地 Git 仓库。避免覆盖正在使用的 `dist/AirPane.exe`。用户机器上的全量测试可能触发防火墙、占用端口或短暂遮屏，优先在隔离环境运行。真实 UAC、SCM 和远控验证与静态 Doctor 结果分别记录。
- 固定 CLI、Doctor、信任根、Node、权限边界、跨主版本或不兼容协议变更需要单独审核。若重新核对基线，保留 `runtime-node.LICENSE` 及目录外的业务适配。未获发版指令时不要向生产渠道发布。
