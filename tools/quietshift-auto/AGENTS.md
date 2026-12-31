# 已接入 QuietShift Auto 的项目维护手册

适用 **1.2.0**。给在应用仓库内工作的 AI 编程助手。Node.js 24.5+，无需 npm 安装。先读第 1 节，再按任务走第 2、3 节，最后做第 4 节验收。

**先确定工具来源。** 1.1.0 及以前的工具不识别 `tools`。首次引入新版时核对可信摘要与原有业务补丁，保留原应用身份和信任。构建策略与客户端 SDK 分开授权。后续兼容更新由已接入的命令自行选择，勿例行覆盖应用的工具目录。

## 1　先确认谁负责检查

**工作目录**为放置应用 `quietshift.auto.json` 的目录。以下用 `quietshift-auto` 表示本工具所在目录。实际可能是 `tools/quietshift-auto`、`vendor/quietshift-auto` 或独立解压的绝对路径。把命令里的工具路径替换为实际路径，目录含空格时加引号。

1. 根据任务选择已审核的版本。使用[已发布的工具包](https://github.com/Hukerr/QuietShift/releases)时先核对同版 SHA256SUMS，在独立目录解压。使用源码时核对提交和 `auto/quietshift-auto/package.json`。多组件功能要求 RC7 或更新版本，RC6 只能处理旧通道。Rust 接口在同版源码的 `auto/native/`。
2. 读取现有接入说明、`quietshift.auto.json`、`quietshift.project.json` 和工具的 `package.json`。找到打包脚本和启动入口。调查旧版时可从独立解压的新版 kit 执行 `doctor`，避免先覆盖旧目录。
3. 在应用根执行下面的只读命令。`rg` 缺失时用项目搜索。多个配置时，按打包脚本和目标架构分别核对。
4. 检查安装器真正放进去的文件和进程调用点。`kind` 是资源格式，`mode` 是适配方式，两个字段都不能证明谁运行定时器。

```sh
node quietshift-auto doctor
rg --files --hidden -g 'quietshift.auto.json' -g 'quietshift.project.json' -g '!**/.git/**'
rg -n -g '!**/quietshift-auto/**' -g '!**/node_modules/**' -g '!**/target/**' 'openAuto\(|start\.cjs|--sdk-plan|--cached-sdk|sdkInterval|--sdk-interval|[Ww]atch_?[Ss][Dd][Kk]|[Rr]efresh_?[Ss][Dd][Kk]|sdk_due|6\s*\*\s*(time\.Hour|3600)|21600|每\s*6\s*小时'
```

| 找到的实际行为 | 接下来做什么 |
| --- | --- |
| 同一 EXE 嵌入 Go / WebView2、服务或 SDK，原更新器只读 `latest.qsu` | 先读 3D。核实新程序是否还能在旧端独立运行，保留原程序内部的附加校验 |
| 已有 `quietshift.components.json`、`component-base.qsu`，或需处理固定入口、管理员程序和服务 | 先读 3C，确认旧客户端能接收的清单和一次性安装需求 |
| 安装目录含 `base.qsu`，应用经 `start.cjs` 或 `openAuto` 启动 | 标准 Auto，按 3A 更新引导器 |
| 宿主自行下载清单，调用 `native`、`sdk check` 或构建 `bridge` | 自管 Rust / Go 等原生更新器，按 3B 更新宿主和桥接包 |
| 只在 CI 调用 `release`、`github` 或签名工具 | 客户端还缺少 SDK 运行时。根据现有启动方式选择 3A 或 3B |
| 没有 Auto 配置，只有 Studio、组件 SDK 或其他旧项目 | 先确认实际产品与迁移范围。新接入按 [首次接入指南](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/getting-started.md) 操作 |

**已有 Auto 配置时跳过 `init`**。保留应用 ID、公钥、更新地址、目标平台、签名凭据、工作流、本地补丁与授权逻辑。对比旧工具目录后再合并新版。仅在可信构建环境使用签名凭据。不要读取、粘贴或提交私钥，不要覆盖其他未提交的改动。

## 2　根据需求只改一条通道

| 开发者的意思 | 应用根目录的操作 | 改动 |
| --- | --- | --- |
| 只读核对构建策略 | `node quietshift-auto tools status` | 构建机缓存与 `quietshift.tools.json`，不联网 |
| 授权构建机自动使用兼容工具 | `node quietshift-auto tools compatible` | 单独生成或更新 `quietshift.tools.json`，随项目提交 |
| 查询 SDK 自更新 | `node quietshift-auto sdk status` 和 `node quietshift-auto sdk interval` | 只读。前者包含本机缓存状态，后者是项目的开发者配置 |
| 开启兼容 SDK 正式版 | `node quietshift-auto sdk compatible` | `sdk`。授权当前用户运行 QuietShift 官方签名的兼容代码，默认 `off` |
| 只接收同主次版本的修订 | `node quietshift-auto sdk patch` | `sdk`。保留已有的精确锁定或范围，除非任务要求变更 |
| SDK 每 30 分钟检查 | `node quietshift-auto sdk interval 30m` | `sdkInterval`。此命令单独执行不会开启 SDK 自更新 |
| 恢复 SDK 一小时默认值 | `node quietshift-auto sdk interval default` | 删除 `sdkInterval` 覆盖，保留 `sdk` |
| 关闭 SDK 自更新 | `node quietshift-auto sdk off` | 改用内置 SDK。`off` 不能用作 SDK 间隔 |
| 查看或改软件自身的默认更新间隔 | `node quietshift-auto checks status` 或 `node quietshift-auto checks 5m` | 只管 `checkInterval`，默认 15 分钟。用户偏好优先 |

**要求“让 QuietShift 自动更新，默认一小时”**时，对已经允许兼容升级的项目，保留 `sdk: "compatible"` 并使用默认值即可。显式固定一小时可执行 `node quietshift-auto sdk interval 1h`。如果只要求修改间隔，保持原策略。若原来关闭或锁定且任务没有授权改变信任范围，说明影响，勿擅自扩大范围。

- SDK 时长用正整数和小写 `s`、`m`、`h`，范围 1 秒至 168 小时。测试可用 `1s`，交付前还原目标值。标准启动器按 `openAuto` 的受信 `sdkInterval` 参数、安装目录配置、默认 `1h` 依次取值。检查构建命令有无 `--sdk` 或 `--sdk-interval` 临时覆盖。
- 软件更新的 `checkInterval`、`checksUI`、`checks.json`、`app.checks`、`checks plan`、用户的“立即检查”均不控制 SDK。改 SDK 时保留这些设置和用户选择。SDK 的策略、周期和日志不进入用户设置页、前端 IPC、普通用户偏好或提示文案。保留必要的授权说明。
- 有权限读取安装文件的开发者可以检查配置。不要承诺用户无法读取本地文件。

### 自动接收构建工具更新

- 只改 SDK 周期时保持现有构建授权。任务涉及构建更新时，在可信项目目录检查 `tools status`，按需选择 `compatible`、`patch`、精确版本或 `off`。`tools check` 会检查和试用，不发布。生产端保留原签名与推送步骤。
- `bundle`、`bridge`、`release`、`github` 及 `deliverVerified` 按项目配置自动取用授权范围内的签名工具。`tools` 结果记录实际来源。构建权限不自动启用客户端 SDK，也不会重写项目代码、固定 CLI 或 Doctor。
- 原生项目编译前用 `node quietshift-auto tools prepare go 新目录` 或 `rust`、`go-acl`。编译生成的 `native/`，将 `bridge/` 交给安装流程。保留业务层、验签、权限和交接规则，避免重复生成桥。检查 `version` 和 `bridgeVersion`，客户端策略可限制模板。独立工具包附带离线原生基线。源码布局须保留同级 `auto/native/` 或按 `tools/files.json` 将原生文件置于本目录的 `native/`。详见[构建步骤](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/build-updates.md)。

## 3A　标准 Auto

1. 保留现有状态交接、忙碌和健康检查。复用原打包过程。示例 `node quietshift-auto bundle v1.2.3 ../new-install` 中用实际应用版本和新的输出目录。开发工具版本和应用版本分别管理。
2. 把完整产物、受信 Node 和原运行时交给安装器，保留原启动入口。标准 Auto 自己安排 SDK 检查。避免再加定时器。宿主可在真实网络变化时调用 `app.sdk?.setOnline(false)` 和 `app.sdk?.setOnline(true)`，`null` 恢复默认网卡检测。
3. 用 `node quietshift-auto doctor --installed ../new-install --expect bundle` 核对。安装目录可另执行 `node start.cjs sdk` 查看状态。对缓存有写入或请求网络的 `node start.cjs sdk check` 仅在停掉同配置实例后做受控验收。

## 3B　原生 Rust / Go 更新器

1. 沿用原打包命令生成新的桥接目录。等价示例为 `node quietshift-auto bridge ../new-bridge`。把受信 Node 与许可按项目要求放入安装包。对照版本常量、资源清单、内嵌 ZIP、哈希锁和构建脚本，根据已审核产物更新校验值，保留原有的验签和完整性检查。
2. 在测试构建目录执行 `node quietshift-auto doctor --installed ../new-bridge --expect bridge`。通过受信的 Node 执行 `node ../new-bridge/start.cjs native --sdk-plan`。开启兼容升级且默认一小时时预期如下。关闭或锁于内置版本时为 `enabled: false`、`intervalMs: 0`。

```json
{"format":"quietshift/sdk-plan/1","enabled":true,"intervalMs":3600000}
```

3. 仅保留一个 SDK 后台调度器。可用 Rust `watch_sdk`、Go `WatchSDK`，也可让原有调度线程读取 `native --sdk-plan`。选择后者时校验格式、布尔开关及毫秒范围（开启时 1000 到 604800000 的整数，关闭时为 0），关闭时不请求，启用时启动检查、上次完成后等待指定周期、离线暂停、重连补一次、重复事件合并、退出取消。保留系统权限和应用的总体网络授权。删除旧的六小时常量或重复循环。
4. 后台刷新调用 `start.cjs sdk check`。应用收到原始签名清单时用 `native v1.2.3 --stdin --cached-sdk`，传入实际当前应用版本与原始字节。两个动作串行，共用同一缓存锁，等待时不占锁。保留应用原生签名、版本、资源和平台校验。双方结论冲突时拒绝安装。SDK 下载失败继续使用可用版本，只在本机诊断。
5. 重新编译并随原安装器升级固定宿主。查找用户界面中旧周期文字、开关和 SDK 状态转发。保留软件自身检查的设置。参见[原生示例、WinDeck 和 AirPane 核对项](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/README.md)。

## 3C　多组件与旧用户迁移

1. 先读[信任边界](components/DESIGN.md)与[原生手册](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/components.md)。定位快捷方式、实际父进程、提权调用、旧签名清单解析、运行时、管理指令和服务。区分可替换的工作进程与固定的信任根。仅修改检查周期时不要引入组件迁移。
2. 旧端需要另一个桥接程序和安装包时，用 `legacyBridge` 与 `migration`。旧端能直接运行同一 EXE 时先看 3D。在隔离环境验证旧通道，再验证 `components.qsu`。保留项目签名、平台验签、防降级、业务授权、应用与 SDK 两个时钟、快照与数据库恢复。不得将缓存程序或渲染器传入的路径交给提权 API。
3. 使用 `node quietshift-auto doctor --installed ../new-install --expect components`。检查 `COMPONENT_CONFIG`、`COMPONENTS`、`COMPONENT_BASE`、`GATE` 和 `requiresMachineAdapter`。涉及机器权限时另查安装 ACL、授权入口固定路径、证书和服务恢复。新用户无需下载旧桥接包。
4. 验证主程序缺少必要助手时拒绝更新、忙碌时推迟、拒绝授权后重启不重弹、允许后可升级、试用崩溃恢复同一旧集合、离线重开和升级后的业务指令。区分模拟授权和真正的系统授权。缺少安装器时明确向项目方列出交付项。

## 3D　AirPane 类便携应用

先确认主程序、启动参数、旧清单读取代码、发布站和实际授权端。普通 Electron 和 Tk 项目不引入这一步。下述步骤需要[当前原生源码、Go 接口与迁移示例](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/portable.md)，独立工具包的 `native/` 或源码仓库的 `auto/native/` 提供 Go 基线。

1. 旧版支持的入口必须就是新版可独立运行的 EXE。保留 `quietshift.project.json` 里唯一的文件和旧地址。只在 `quietshift.components.json` 顶层增加 `"portable":{"legacy":true,"sameImage":["host","standby"]}`，使用实际同映像 ID，保留既有角色、顺序、路径、版本依赖和受保护范围。不要再加安装器，不要把远端清单中的相对路径当作提权入口。
2. 在临时工作区验原项目的构建、平台签名、扫描、私有 Node 和内嵌 ZIP，再使用官方 `release` 或 Git 签发函数。从一份已验收的 EXE 生成两份签名清单，共用分块。核对旧协议只有一条入口记录，重新验签并按原版本重建。已有的手工投影、重复分块或推送步骤只在新路径经过同等验证后移除。
3. Go 先复用 `NewTrust`、`VerifyPair`、`CompareComponents`、`Require`、`VerifyFile`。保留自有原生安全检查和平台证书锁。需要交叉复核时用 `set.CrossCheck` 向已重新构建的可信组件桥送原始字节。它没有后台检查副作用，不能把 `components.qsu` 送给旧的 `native vX.Y.Z --stdin`。
4. 已有稳定监督器优先保留。接入 `Portable` 时先固定安装基线、私有事务目录、必需角色和权限，再实现 `CanSwitch`、业务备份、启动、探测、停机、还原。同步保留远控、文件传输、输入、单实例、托盘和配对数据。不要创建第二个管理同一入口的监督器。多文件安装继续采用 3C。
5. 如有管理员助手或服务，复用 `MachineSlots` 或实现 `MachineAdapter`。授权只走固定入口。检查受保护目录和所有祖先的 ACL、平台签名、独立授权签名和角色。读取实际服务、进程和业务版本，更新前后及回退时分别验收。用户拒绝时保留旧版，等待用户明确重试。不得根据目标清单伪造健康回执。
6. 在同一 Git 提交上核对 `latest.qsu` 与 `components.qsu`。验证高低两个旧版本、重试、被拒推送、断线续传、故障隔离、重启恢复和新版本收到旧服务回执时拒绝提交。优先使用临时分支或本地裸仓库、测试密钥、独立用户数据。开发任务不触碰生产通道。

## 4　检查结果与交付

`doctor` 仅供开发机使用，输出 `quietshift/doctor/1` JSON。它只读取配置、指定的文本和可选的安装产物，不联网、不运行目标应用、不改配置。请在目标平台及架构上执行。指定 `--host` 可从源码中获得待复核行号，例如下面两条命令，替换成应用实际路径。

```sh
node quietshift-auto doctor --host src-tauri/src/quietshift/qs_bridge.rs --host src-tauri/src/quietshift/supervisor.rs
node quietshift-auto doctor --host internal/updater/quietshift.go --host internal/updater/sdk.go --host internal/hub/assets/app.js
```

- `project.tools` 是受信构建策略。核对签名模板时需要本机已确认的相应工具归档。`installed.signedTools` 为归档版本，`SDK_FILES` 表示字节不匹配。
- `project.sdk.enabled` 是按当前工具解释的项目许可。`intervalMs` 是配置周期，即使关闭也会显示。`project.application` 是应用默认值。`installed` 仅在指定目录时出现。对照 `sdk.policy`、`sdk.intervalMs`、`application` 以及 `layout`，确认是本次打包结果。
- 退出码 1 时查 `errors`。`PROJECT_CONFIG` / `INSTALL_CONFIG` 先查工作目录、架构及 JSON。`IDENTITY` / `SDK_TRUST` 先查身份或信任差异。`SDK_POLICY` / `SDK_INTERVAL` / `APP_CHECKS` 检查打包覆盖。`TOOL_VERSION` / `BOOTSTRAP` 检查旧版本或自定义补丁。`LAYOUT` / `APP_BASE` 检查目录类型、首包签名和资源。`ARGUMENTS` / `HOST_INPUT` 检查参数与文件。勿自动换钥或跳过校验。
- `host[].argument` 是第几个 `--host`，行号从 1 开始。仅传项目内的普通文件，每个最多 2 MiB，最多 32 个。`SIX_HOUR_LITERAL` 根据上下文关联 SDK 调度，保留用户应用检查的 `6h` 和「6 小时」选项。另查 `SDK_GATED_BY_APP`、`DUPLICATE_SDK_TIMER`、`SDK_PER_APP_CHECK`、`SDK_UI_STATE`。`NATIVE_PLAN` 只能说明找到了计划相关代码。
- 对同映像便携版运行 `node quietshift-auto doctor --manifest ../feed/components.qsu --latest ../feed/latest.qsu`。可加 `--adapter ./adapter.json --probe ../lab/probe.json` 检查声明和观测。不同映像的独立迁移宿主只传 `--manifest`。区分 `static`、`source`、`declaration`、`runtime-probe` 和 `system`。`native.osVerified` 保持 false。`OBSERVATIONS_MATCH` 仅表明输入匹配。另验真实授权、ACL、服务和恢复。参见[分级与排错表](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/doctor.md)。
- 从 `findings` 与 `summary` 读取 Error、Warning、Info、Passed。Error 时退出码为 1。Warning 要人工跟踪，仓库里有声明或只有 Passed 仍不能推断系统已经通过。
- **退出码 0 只说明本次静态核对通过**。工具比较关键引导文件和信任配置，不替代安装器的完整哈希锁。即使 `errors` 为空，也要复核源码命中与实测。标准安装器的启动参数、自定义定时器和设置页无法仅从 JSON 推断。
- 在隔离配置下验证启动一次、断开再恢复只补一次、关闭应用检查后 SDK 仍独立运行、SDK 失败无弹窗且应用可用、普通用户看不到 SDK 周期。恢复真实配置后重新构建，核对最终安装包。预发布不会推送到兼容正式版通道，当前版本没有变化可以是正常结果。
- 项目原有的 `docs/quietshift.md` 或根 `AGENTS.md` 里留下一条定位说明，包含实际工具目录、配置文件、打包命令、宿主入口和测试方法。向开发者报告 **原值与目标值、变更文件、实测命令与结果、未验证项、交付方式**。

**只修改仓库配置或发普通业务更新，旧安装器里的引导器不会改变。** 首次升级固定启动器需要随应用通过可信渠道交付一次。之后兼容 SDK 正式版可独立更新。除非开发者明确要求，不代替应用发版、上传日志或更改生产密钥。
