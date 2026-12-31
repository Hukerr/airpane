# AirPane 的 QuietShift 自动更新

AirPane 使用 **Go 原生托盘和 WebView2**，Windows x64 只分发一个 EXE。配置中的 `tauri` 仅表示原生镜像格式。[入口](../cmd/airpane/main.go)在同一份 PE 中分派托盘、窗口、会话、传输、管理员操作、待机服务和短时更新监督进程。

项目保留 [QuietShift Auto 1.2.0](../tools/quietshift-auto/README.md) 作为离线基线。已安装客户端和构建机分别授权兼容更新。**常规发版直接运行原构建与发布流程，无需先手工替换 SDK。** 见[验收记录](quietshift-1.2-validation.md)和[此前的 1.0.0 记录](quietshift-validation.md)。

## 交付给已有用户

| 原安装 | 正式发布后的路径 |
| --- | --- |
| 1.5.0、1.5.1 | 原更新器仍从 `latest.qsu` 取一份签名的 `AirPane.exe`。新版带齐新引导器和组件校验。首次切换由旧版监督，新进程仍需通过离线运行时探测。无需额外安装包。已分别实测 1.5.0 自动升级和 1.5.1 手动升级 |
| 1.5.2 | 沿用 `latest.qsu` 和 `components.qsu`。同一次应用更新交付新版 Go 适配层、桥接程序和启动模板，继续复用原有资源块与授权。无需迁移安装包 |
| 已关闭 AirPane 自动检查 | 保留关闭选择。用户可在「软件设置 → 关于」手动检查一次。不会为了迁移强行启用应用更新。已授权的 SDK 通道独立继续 |
| 1.4.3 及更早 | 仍由原 GitHub 更新器或原发布页交付完整 EXE。结束远控和传输后按旧流程更新。旧程序没有本次交接机制 |
| 已启用完整控制 | 优先从正在运行的托盘内更新。受保护的主程序按原位置换版，保留原账户、登录任务和程序路径。未授权的用户不会被自动开启完整控制 |
| 已安装登录前待机服务 | 桌面健康后另行核验服务。早期安装可能需要在「设置 → 常规 → 更新待机服务」完成一次本机授权。未安装的用户不做任何服务操作 |

旧引导器可独立取得兼容的 SDK 运行时。**Go 原生代码、固定引导器、私有 Node 和 Windows 服务逻辑随 AirPane 构建交付**。应用检查关闭时不会只为服务联网。1.5.0、1.5.1 只保存 `latest.qsu`，若同时安装了旧服务，待下次允许的应用检查取得匹配的组件清单后再维护。

## 客户端的两条独立通道

| 通道 | 触发与生效 | 信任与限制 |
| --- | --- | --- |
| [AirPane](https://raw.githubusercontent.com/Hukerr/airpane/quietshift-updates/latest.qsu) | 启动、网络恢复、用户计划或手动检查。默认 15 分钟，原有偏好优先 | 原项目 Ed25519 公钥、`app.hukerr.airpane`、`win32-x64`、`AirPane.exe`。新客户端还要求同目录 `components.qsu` |
| [QuietShift SDK](https://raw.githubusercontent.com/Hukerr/QuietShift/quietshift-sdk/auto-v1.qsu) | 联网启动检查一次，上一次完成后默认等待一小时，离线暂停，恢复补查一次 | [官方地址和独立公钥](../tools/quietshift-auto/bootstrap/trust.json)。`compatible` 只接收同主版本、引导协议和 Node.js 兼容的更高正式版 |

在「软件设置 → 关于 → 自动检查更新」可选 1、5、15、30 分钟，1、6、24 小时，关闭或恢复默认。保存后立即重排。手动检查不会重启已关闭的定时器。已有下载、验签、排队和试运行继续。SDK 状态、日志和周期不进入用户偏好、界面、通知或 IPC 快照。

SDK 更新授权 QuietShift 官方交付可用当前用户身份运行的代码。官方引导器验证签名、文件摘要、协议、版本及试运行探针，失败时保留可用运行时并隔离失败版本。SDK 更新不能改变 Go 程序、固定授权入口、官方信任配置、内置 Node 或发布脚本。GitHub 托管方可见正常请求信息。程序不携带发布令牌或签名私钥，不自动提交故障报告。

## AirPane 检查间隔如何生效

- [后台更新器](../internal/updater/checks.go) 先读取当前用户的选择。首次没有 QuietShift 偏好时，兼容导入 AirPane 的 `ui_prefs.json` 中已有的 `auto_check_updates`、`update_check_interval_seconds` 或 `update_check_interval_hours`。关闭优先，秒数优先于小时数。保留 2 小时等非预设值，不会在每次启动时重新导入。原来固定每 15 分钟且未保存选择的安装继续使用默认值。
- 由 [原生桥接程序](../internal/qsbridge/checks.go) 保存选择并计算计划。Go 只维护一个应用检查定时器，修改后取消旧计划，从最近一次完成时间重新计算，到期立即检查。在途请求结束后按新设置安排下一次。恢复默认会跟随项目的 `checkInterval`。面板刷新只读取快照。
- 启动、重新启用和恢复联网时随机延后 0 至 2 秒。常规检查增加 0 至 10% 的随机延迟，最多 60 秒，因此 1 分钟档通常为 60 到 66 秒。连续失败后按 2、4、8 倍退避，基础等待上限取 24 小时和用户间隔中较长者。检查成功或验证缓存的 HTTP 304 响应后重置退避。
- 每 10 秒读取一次本地网卡地址，无需第三方联网探测。地址消失时暂停，恢复时补查。网卡保持连接但上游中断时按失败退避处理。每 500 毫秒检查偏好文件是否变化，支持恢复备份。文件损坏时暂停自动检查，重新选择即可修复。保存失败时保留原选项。
- AirPane 使用已有的本机授权接口接收设置页选择，未开启通用的 Node 窗口任务入口。设置、计划、应用核验和 SDK 刷新共用串行桥接调用。SDK 缓存核对使用 `InspectCached`，不会随分钟级检查重复请求 SDK 源。

## 便携版与组件清单

[quietshift.components.json](../quietshift.components.json) 定义 6 个逻辑组件、9 条文件记录。`portable.legacy=true` 为旧客户端持续提供单入口 `latest.qsu`，`portable.sameImage=["host","standby"]` 将两项受保护角色绑定到主 EXE。官方发布器生成 `components.qsu`、旧协议投影和共享块。AirPane 的 Go 代码继续负责下载、验签、权限和唯一的切换流程。

| 组件 | 交付物和版本约束 |
| --- | --- |
| `airpane` | 唯一需组装的 EXE，含启动、临时监督、界面与资源。要求 `bridge`、`host` 至少 1.5.2，实际要求与本次标签相同 |
| `bridge` | PE 内的 `qs-bridge.zip`，版本随 AirPane。源码配置以工具包基线为 SDK 下限，签发时将 `requires.sdk` 和 `sdk.version` 同步设为实际受信模板版本。Node 下限为 24.22.3 |
| `sdk` | 内置 `package.json`、`start.cjs`、`bootstrap/trust.json` 的声明。其余引导器、SDK、诊断与组件模块由整个 ZIP 和逐文件 SHA-256 覆盖。独立的签名 SDK 缓存在运行时另行选择 |
| `node` | `runtime/node.exe` 24.22.3 x64 与 `runtime/LICENSE`，均固定摘要 |
| `host`、`standby` | 机器范围的管理员角色和可选待机服务。两项都使用与主程序逐字节相同的 PE，固定角色和参数。另有 `quietshift/protected/1` 授权签名。逻辑名不作为外部路径执行 |

AirPane 没有单独发布的 Launcher、Supervisor 或私有 DLL。系统 WebView2 和按需提供的 FFmpeg 由各自原渠道维护。服务只在登录前保持唤醒，不接收桌面的远控命令。管理员窗口操作由本版本的 AirPane 执行，不委派给旧待机服务。

### 下载、校验和切换

1. [更新器](../internal/updater/quietshift.go) 只由正常托盘实例启动。会话、文件窗口、无界面和带 `--config` 或 `--port` 参数的独立实例不重复启动。开发构建和预发布版本不自动换到正式版。
2. [Go 验签](../internal/updater/manifest.go) 和 `native <当前标签> --stdin --cached-sdk` 核对同一份 `latest.qsu`。对 `components.qsu`，[原生验证](../internal/updater/components.go)独立核对身份、角色、版本、授权和块序列。生成的 Go 适配器再执行 `NewTrust`、`VerifyPair`、`Require` 和有历史清单时的 `CompareComponents`。普通用户令牌下的 [组件复核](../internal/qsbridge/components.go)把原始签名字节交给 `components verify --stdin`，使用内置验证器与已确认 SDK 离线复核，核对应用身份、入口、版本、清单摘要及组件目录摘要。保留 [项目固定检查](../tools/component-check.cjs) 对上代记录和机器角色的核对。复核失败、结论冲突、清单跨代或同版本改写都会停止更新。CDN 同步后可重试。
3. 两份清单中的主程序和受保护角色必须有相同版本、文件摘要和块序列。按 [blocks.go](../internal/updater/blocks.go) 在当前 PE 查找相同内容，再利用已验证块缓存。只请求缺块，每次重读校验长度和 SHA-256。中断后在下一次允许的检查中按块续传。验整文件、PE 结构、平台、产品与版本，并核对 PE 内 ZIP 和组件条目。服务副本和内置运行时无需另行下载。
4. 允许工作中准备。远控、文件窗口和传输、编辑、输入法组字、敏感信息显示、授权或 SDK 试运行均会推迟交接。页面至少 30 秒无操作后申请交接。[工作屏障](../internal/hub/handoff.go) 再查会话和请求，暂停接收新工作。仅用继承管道传递页面、标签、设备 ID、滚动位置或托盘状态。未提交输入留在原窗口。PIN、剪贴板、令牌和草稿不落入交接文件。配置、设备、配对、密钥和接收目录不属于更新集合。
5. [监督进程](../internal/updater/supervisor.go) 来自已校验并刷盘的当前 EXE 备份。固定目标从自身位置推导，核对父进程、账号、登录会话、互斥锁、签名和试运行记录。原进程释放窗口、端口和锁后退出。监督进程等待原映像卸载，通过 [Windows 同卷替换](../internal/updater/replace.go) 切换。拒绝共享锁时保留原文件。普通更新需要本机固定盘和支持该操作的文件系统，建议 NTFS。
6. [试运行](../internal/updater/handoff.go) 核验组件回执、内置 Node 和 SDK 离线探针、托盘、IPC，以及打开时的真实 WebView2 页面心跳。等待就绪最长 30 秒，观察 10 秒后再探测，确认后才放开工作。失败时恢复备份并隔离该版本。换好文件后若双方中断，下次正常启动按[未提交记录](../internal/updater/recovery.go)恢复。冷恢复使用默认页面或原托盘启动方式。已确认版本后续的业务故障需发更高版本修复。

### 受保护组件

- [受保护托盘](../internal/winapi/login.go) 的安装根为 `%ProgramFiles%\AirPane Host-<SID>`。只有用户预先启用的完整控制模式沿用其高权限托盘。临时提权的便携程序不进行高权限自替换。核对安装位置和受保护目录 ACL。窗口、Node、编码器和用户文件访问继续使用普通令牌。获取普通令牌失败时不以管理员身份启动 SDK。
- [待机服务维护](../internal/updater/machine.go) 只处理已安装、可识别且版本落后的 `AirPaneStandby`。桌面提交后单独排队，复用工作屏障。仅凭本地双签名记录可离线继续。维护失败保留旧服务和已健康的桌面。需 UAC 时先记录本地待办，拒绝、失败或结果不明不自动重弹。用户可在本机明确重试。
- 旧路径 `%ProgramFiles%\AirPane\AirPaneStandby.exe` 没有新版授权入口。普通托盘下仅允许本机点击更新，复查当前 EXE 身份、签名和固定路径并在授权过程中锁住文件和父目录。下载目录、应用缓存、临时目录、联接或网络盘不作为旧服务更新的提权入口。已有受保护安装使用经验证的固定本机入口。前端不能提供路径、命令或最低版本。
- [服务适配器](../internal/winapi/standby_update.go) 限制账户为 LocalService，固定服务名、独立进程和参数。重新验签和核对复制后摘要，按内容摘要在 `%ProgramFiles%\AirPane Standby\` 建受保护子目录。全机锁下切换 SCM 路径，保留启动类型与此前运行状态。运行中的服务复核 PID 和镜像路径，失败尝试切回旧路径。已停止服务维持停止，只验注册和文件，需下次启动验证真实运行。旧目录保留作恢复用途。编译进 EXE 的官方 ACL 适配器额外检查受保护路径和运行中的新服务，原有路径、目录权限、启动命令与进程检查继续有效。
- 桌面与待机服务是两个独立的恢复单元。后者无桌面协议依赖，拒绝授权时可暂时保留旧服务。若以后新增必须同步的服务、独立管理员 worker 或 DLL，先设计受保护端协议探测、版本绑定和恢复事务。不能把依赖服务按当前待机服务处理。

## 开发者维护指南

先读[项目维护说明](../AGENTS.md)、[官方维护手册](../tools/quietshift-auto/AGENTS.md)、[工具更新](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/build-updates.md)、[原生便携版](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/portable.md)和[运行时更新](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/sdk-updates.md)。在仓库根目录操作。已有项目禁止重跑 `init` 或重建密钥，保留 [客户端配置](../quietshift.auto.json)、[应用身份与入口](../quietshift.project.json)、原签名凭据、公钥、信任根、更新地址及业务授权。

| 自动维护对象 | 生效时间与边界 |
| --- | --- |
| 客户端 SDK | `quietshift.auto.json` 中的 `sdk: "compatible"` 控制运行时。应用版本不变也能升级，关闭 AirPane 自动检查不影响它 |
| 构建工具 | [quietshift.tools.json](../quietshift.tools.json) 中的 `tools: "compatible"` 独立授权签名构建工具。`build.ps1` 和 CI 每次构建选择一次，正式签发再按受信项目策略选择分块工具。此文件仅纳入源码，不随客户端分发 |
| Go 适配、ACL 和启动模板 | 同一次 `tools prepare go-acl` 产生的源码和桥接包随下一次正常 AirPane 编译、交付而生效。用户态 SDK 不会重写 EXE、启动器、服务或受保护目录 |
| 人工维护范围 | 固定 CLI 与 Doctor、上游信任变更、跨主版本或协议变更、私有 Node、Windows 权限、业务规则和迁移接口。新增 DLL、组件角色或签名布局前先测试旧客户端兼容性 |

| 目的 | 在项目根执行 | 对已有用户的影响 |
| --- | --- | --- |
| 核对构建授权 | `node tools/quietshift-auto tools status` | 仅读取策略及本机工具缓存。与客户端的 SDK 缓存分开 |
| 检查构建源 | `node tools/quietshift-auto tools check` | 联网验签和试用，不发布。与内置版相同时可返回 `bundled / unchanged`，正式构建无需预先执行 |
| 初次授权构建机 | `node tools/quietshift-auto tools compatible` | 已执行，保留策略文件。项目要求两个策略均为 `compatible`，不要每次构建改写配置 |
| 查看 SDK 策略、周期 | `node tools/quietshift-auto sdk status` 和 `node tools/quietshift-auto sdk interval` | 只读。本机缓存状态与项目配置分别显示 |
| 接收兼容正式版 | `node tools/quietshift-auto sdk compatible` | 本项目已启用，Go 端也要求此策略。切换策略需先审核授权范围、配置验证与测试 |
| 调整 SDK 周期 | `node tools/quietshift-auto sdk interval 30m` | 示例，仅改项目的 `sdkInterval`。接受正整数和小写 `s`、`m`、`h`，1 秒至 168 小时 |
| 恢复 SDK 默认周期 | `node tools/quietshift-auto sdk interval default` | 删除覆盖项，默认为一小时。本次交付保持默认 |
| 查看或改 AirPane 默认周期 | `node tools/quietshift-auto checks status` 或 `node tools/quietshift-auto checks 5m` | 只影响跟随默认的用户。当前 `checkInterval` 为 `15m`。保留用户的 `checks.json` |

[托盘更新器](../internal/updater/quietshift.go) 只启动一次 [SDK 检查](../internal/updater/sdk.go)。[Go 调度器](../internal/qsbridge/sdk.go) 按官方原生接口读取 `start.cjs native --sdk-plan`，校验 `quietshift/sdk-plan/1`、开关与毫秒数。有效期为 1000 至 604800000 毫秒，关闭时为 0。联网启动时检查，每次完成后再等待一个周期。等待期间不保留 Node 进程。退出时取消检查。

[网络状态](../internal/updater/sdk_network.go) 优先使用 Windows 的联网通知。断网期间暂停，重连时补查一次。重复通知合并，进行中的成功检查可覆盖同时发生的重连。系统不支持通知时每 10 秒查看本地网卡地址，此时上游断网但地址未变的情况要等下一轮定时检查。应用验签只调用 `native <当前标签> --stdin --cached-sdk`，与独立的 `sdk check` 串行。SDK 配置、频率和日志不发给 WebView2。不要再添加固定周期、单独的前端定时器或用户开关。

构建授权只允许经官方固定公钥验证的兼容正式版。构建缓存按身份存放于 `~/.quietshift/tools-v1/`。离线优先使用已确认的兼容归档，必要时回到仓库基线。检查 `tools.version`、`source`、`state` 和外部归档的 `sha256`。坏签名、错误通道、失败探针和不可信模板不能成为输入。保留隔离和最高版本记录。已发布的 SDK 高于当前构建可取得的版本时，应恢复可信工具后重新构建，不能绕过组件防降级。

工具目录与官方 kit 保持字节一致，额外保留 `runtime-node.LICENSE`。业务逻辑在目录外。仅在调整信任边界、基线或不兼容接口时手工核对[资源清单](../internal/qsbridge/install.go)、[组件配置](../quietshift.components.json)、[准备脚本](../tools/bridge-build.cjs)、[归档格式](../tools/packbridge/main.go)、[发布校验](../tools/inspect-quietshift.cjs)、[项目测试](../tests/quietshift/)及 `tools/.gitattributes`。改变应用或 SDK 的默认周期还需同步修改相应测试。

## 构建与发布

1. 更新 `internal/protocol/protocol.go`、窗口显示版本、`winres/winres.json` 和对应的 `cmd/airpane/rsrc_windows_amd64.syso`。在干净的 Windows x64 检出目录用 Go 1.26.11、PowerShell 7 和 Node.js 24.22.3 运行 `.\build.ps1`。避免直接覆盖用户正在运行的 EXE。
2. [构建脚本](../tools/build-bridge.ps1)核对 Node 和许可，在全新目录运行一次 `node tools/quietshift-auto tools prepare go-acl <新目录>`。要求 `version`、`bridgeVersion`、`tools.version` 相等。基线按工具包清单核算，外部归档按固定公钥、工具身份、版本和策略复核。校验所有文件后才生成 `dist/qsbuild/airpane_version.go`。同一次准备产生的 `bridge/` 加入项目检查和 Node，通过 Doctor 后压成 `dist/qs-bridge.zip`。
3. [build.ps1](../build.ps1) 用 `go list` 检查实际依赖，经 [internal/qsnative](../internal/qsnative/) 和 `-tags quietshift` 编译 `dist/qsbuild`、`dist/qsbuild/acl`，同时嵌入 ZIP。普通开发构建只引用本地基线。生成目录和 ZIP 均为一次构建的输出，禁止混用或手改。应用 ID、内置 SDK 版本及实际启动探针必须相符。
4. [Windows 工作流](../.github/workflows/ci.yml) 的构建任务无应用签名密钥，不保留检出凭据。将两份同内容 EXE 和 `dist/quietshift-proof.json` 交给独立发布任务。证明文件包含版本、文件集合摘要和选用外部包时的官方签名归档，只用作核验材料。它不提供信任根或可执行命令，不作为用户附件。若需复现，保留该次受信输入、构建证明和发布日志。空白构建机未必拥有旧缓存。
5. 按原流程发布正式标签或正式 Release。[签发入口](../tools/publish-quietshift.cjs) 核对仓库、事件、提交、远端标签、两个附件的长度和 SHA-256。只从已核验 PE 提取资源。发布任务按可信源码重新验证工具归档和嵌入文件，构造临时项目配置，保留 `quietshift.tools.json`，仅根据实际内置 SDK 调整两处依赖字段。仅正式签名步骤使用原 `QUIETSHIFT_SIGNING_KEY`，普通分支、草稿和预发布不签发。
6. 调用官方四参数 `deliverVerified(transport, tag, payload, project)`。发布器独立选择经批准的分块工具，固定签发端复核每块。不要恢复第五个回调、手工投影或重复签发。两份清单、受保护角色授权及共享块通过同一个 Git 提交进入 `quietshift-updates`。回读分支头、双签名、组件文件摘要和块引用。上传和签发在同一工作流内完成，不依赖 GitHub 令牌触发第二次发布事件。
7. 相同输入重试应返回 `unchanged`。如果不同时间选中的原生模板或分块算法不同，先对照记录，不要改写同一发布标签。无法复现原签名输入时用更高应用版本交付。网络或推送失败时保留已验证产物并核对更新分支后再处理。

## 文件与排错

| 位置 | 用途 |
| --- | --- |
| `%LOCALAPPDATA%\Programs\AirPane\QuietShift\<内容摘要>\qs-bridge` | 持久化引导器与 Node.js。调用前核验全部文件，损坏时重新从程序解出 |
| `%LOCALAPPDATA%\QuietShift\Auto\app-app.hukerr.airpane-*` | `checks.json` 保存间隔，按系统账号、应用 ID、公钥与目标平台隔离。此目录也存放 SDK 缓存和诊断日志 |
| `%LOCALAPPDATA%\AirPane\QuietShift\diagnostics` | 本地应用更新结果，最多 60 条，不记录交接内容或密钥 |
| `<当前 EXE 路径>.quietshift` | 已验证块、两份签名清单、试运行记录、上一个程序、拒绝授权和失败版本标记 |

便携版无需注册系统服务。彻底移除时，在所有 AirPane 窗口和托盘退出后，可连同 EXE 删除对应更新目录和上表中的 AirPane 专属缓存。保留独立的设备配置、配对记录及接收文件。不要删除其他应用的 QuietShift 缓存。诊断时可在安装目录内运行 `.\runtime\node.exe .\start.cjs sdk` 只读查看状态，应用运行时让后台独占写入。

## 真实升级验收

以下命令在普通用户 Windows x64 环境的干净工作目录运行。使用已安装的 WebView2。验收中的临时密钥仅限模拟发布源，与项目密钥及官方信任完全隔离。

```powershell
.\build.ps1
node tools/quietshift-auto doctor --adapter tools/quietshift-adapter.json --host internal/updater/quietshift.go --host internal/updater/sdk.go --host internal/qsbridge/sdk.go --host internal/qsbridge/bridge.go --host internal/qsbridge/install.go --host internal/hub/assets/app.js --host internal/hub/assets/index.html
node tests/quietshift/installed.cjs --run
node --test tests/connections.test.cjs tests/quietshift/publish.test.cjs
go test -tags quietshift -count=1 -run '^TestQuietShift' ./internal/qsbridge ./internal/updater ./internal/host ./internal/hub ./internal/winapi
go vet -tags quietshift -unsafeptr=false ./...
$env:AIRPANE_TEST_SDK_ONLINE = 'yes'
go test -tags quietshift -count=1 -run '^TestInstalledBridge$' -v ./internal/qsbridge
Remove-Item Env:AIRPANE_TEST_SDK_ONLINE
```

- `installed.cjs` 检查实际 PE、配套 ZIP 和所有文件，调用官方 `doctor --installed <目录> --expect bridge`。加 `--run` 在临时配置下运行最终原版程序的 `--verify-update-bundle`，核对实际解出目录、内置 Node、`native --sdk-plan` 和组件探针。不启动正常托盘、网络监听或系统设置。CI 可在高权限构建机省去 `--run` 做静态检查。
- 还会在临时密钥下检查官方 `bundle` 生成的组件样本，生产包只使用 Go 自管桥接。检查 `errors`、`findings` 和 `installed.signedTools`。使用外部签名模板时应在有已确认归档的构建用户下运行 Doctor。`OS_VALIDATION_REQUIRED` 和 `NO_LIVE_RECEIPTS` 提醒另做系统验收。`requiresMachineAdapter` 由本项目原生授权与服务逻辑承担。
- 跨版验收需要本地 Git 可读取 v1.5.0、v1.5.1 和 v1.5.2 的历史提交。测试脚本核对上游提交，使用临时密钥、独立配置和本地文件源，不向正式仓库推送。

```powershell
$qs = Join-Path $env:TEMP ("QuietShift-" + [guid]::NewGuid())
git clone --branch v1.2.0 --depth 1 https://github.com/Hukerr/QuietShift.git $qs
node tests/quietshift/future.cjs $qs
node tests/quietshift/acceptance.cjs $qs --migrate=1.5.0
node tests/quietshift/acceptance.cjs $qs --migrate=1.5.1
node tests/quietshift/acceptance.cjs $qs --migrate=1.5.2
node tests/quietshift/acceptance.cjs $qs --tray
node tests/quietshift/acceptance.cjs $qs
```

`future.cjs` 在隔离信任域内以相同项目输入运行两次正式构建，验证临时签名的更高工具、原生标记、模板、签发分块、双清单、断网缓存和故障隔离。`acceptance.cjs` 使用真实 Windows 进程和 WebView2，分别覆盖历史迁移、仅托盘切换和故障恢复。具体模拟边界见[验收记录](quietshift-1.2-validation.md)。

将正式发布的 [1.5.0](https://github.com/Hukerr/airpane/releases/download/v1.5.0/AirPane-v1.5.0.exe)、[1.5.1](https://github.com/Hukerr/airpane/releases/download/v1.5.1/AirPane-v1.5.1.exe)、[1.5.2](https://github.com/Hukerr/airpane/releases/download/v1.5.2/AirPane-v1.5.2.exe) 按原文件名放在 `dist`。运行 `node tests/quietshift/legacy_blocks.cjs`，使用三版历史读取器重建本次正式格式的候选 EXE，使用本次构建对应的 `dist/quietshift-proof.json`。测试在独立目录内比较旧投影与官方便携清单，生产脚本不依赖旧补丁。

可选联网测试用 Python 3.10+ 执行 `python tests/quietshift/legacy_sdk.py dist/AirPane-v1.5.2.exe`，也接受 v1.5.1 的正式文件。先验官方 EXE 摘要，再用提取的引导器和独立用户目录关闭应用检查，从官方源获取 SDK。不会启动旧版托盘。
