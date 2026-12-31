# AirPane 的 QuietShift 自动更新

AirPane 使用 **Go 原生托盘和 WebView2**，Windows x64 用户只需下载一个 EXE。QuietShift 配置中的 `tauri` 只标识原生镜像格式。[入口](../cmd/airpane/main.go)在同一份 PE 中分派托盘、窗口、会话、传输、管理员操作、待机服务和短时更新监督进程。保留原有单实例、授权、快捷键和桌面交接。使用 [QuietShift Auto 1.0.0](../tools/quietshift-auto/README.md)。[本次验证记录及待验证项](quietshift-validation.md)包含迁移结果和上游反馈。

## 交付给已有用户

| 原安装 | 正式发布后的路径 |
| --- | --- |
| 1.5.0、1.5.1 | 原更新器仍从 `latest.qsu` 取一份签名的 `AirPane.exe`。新版带齐新引导器和组件校验。首次切换由旧版监督，新进程仍需通过离线运行时探测。无需额外安装包。已分别实测 1.5.0 自动升级和 1.5.1 手动升级 |
| 已关闭 AirPane 自动检查 | 保留关闭选择。用户可在「软件设置 → 关于」手动检查一次。不会为了迁移强行启用应用更新。已授权的 SDK 通道独立继续 |
| 1.4.3 及更早 | 仍由原 GitHub 更新器或原发布页交付完整 EXE。结束远控和传输后按旧流程更新。旧程序没有本次交接机制 |
| 已启用完整控制 | 优先从正在运行的托盘内更新。受保护的主程序按原位置换版，保留原账户、登录任务和程序路径。未授权的用户不会被自动开启完整控制 |
| 已安装登录前待机服务 | 桌面健康后另行核验服务。早期安装可能需要在「设置 → 常规 → 更新待机服务」完成一次本机授权。未安装的用户不做任何服务操作 |

稳定版 SDK 可由现有 RC6 引导器独立取得。**新的 Go 监督代码、固定引导器、私有 Node 和 Windows 服务逻辑仍需一次 AirPane 版本交付**。应用开关关闭时不会只为服务联网。旧版只保存 `latest.qsu`，若机器上同时有旧服务，待下次允许的应用检查取得匹配的组件清单后再维护。

## 两条独立通道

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

[quietshift.components.json](../quietshift.components.json) 定义 6 个逻辑组件、9 条文件记录。签发使用官方 `quietshift/components/1`，客户端调用官方 [manifest.cjs](../tools/quietshift-auto/components/manifest.cjs) 的 `decode` 与 `compare`。Go 保留原生验证、分块传输和唯一的切换流程。没有启动第二个桌面监督器。

| 组件 | 交付物和版本约束 |
| --- | --- |
| `airpane` | 唯一需组装的 EXE，含启动、临时监督、界面与资源。要求 `bridge`、`host` 至少 1.5.2，实际要求与本次标签相同 |
| `bridge` | PE 内的 `qs-bridge.zip`，版本随 AirPane。要求 SDK 至少 1.0.0、Node 至少 24.22.3 |
| `sdk` | 内置 `package.json`、`start.cjs`、`bootstrap/trust.json` 的声明。其余引导器、SDK、诊断与组件模块由整个 ZIP 和逐文件 SHA-256 覆盖。独立的签名 SDK 缓存在运行时另行选择 |
| `node` | `runtime/node.exe` 24.22.3 x64 与 `runtime/LICENSE`，均固定摘要 |
| `host`、`standby` | 机器范围的管理员角色和可选待机服务。两项都使用与主程序逐字节相同的 PE，固定角色和参数。另有 `quietshift/protected/1` 授权签名。逻辑名不作为外部路径执行 |

AirPane 没有单独发布的 Launcher、Supervisor 或私有 DLL。系统 WebView2 和按需提供的 FFmpeg 由各自原渠道维护。服务只在登录前保持唤醒，不接收桌面的远控命令。管理员窗口操作由本版本的 AirPane 执行，不委派给旧待机服务。

### 下载、校验和切换

1. [更新器](../internal/updater/quietshift.go) 只由正常托盘实例启动。会话、文件窗口、无界面和带 `--config` 或 `--port` 参数的独立实例不重复启动。开发构建和预发布版本不自动换到正式版。
2. [Go 验签](../internal/updater/manifest.go) 和 `native <当前标签> --stdin --cached-sdk` 对同一份 `latest.qsu` 核对身份、版本和字节。SDK 不可用时保留原生检查，结论冲突拒绝切换。新候选还必须经过 [Go 组件校验](../internal/updater/components.go) 和内置 [固定验证脚本](../tools/component-check.cjs)。组件验证不可用时保留原安装。双清单跨代、组件缺失、摘要混用、依赖不足、角色变化、降级或同版改写都会中止。CDN 暂时不同步时等待下一次检查。
3. 两份清单中的主程序和受保护角色必须有相同版本、文件摘要和块序列。按 [blocks.go](../internal/updater/blocks.go) 在当前 PE 查找相同内容，再利用已验证块缓存。只请求缺块，每次重读校验长度和 SHA-256。中断后在下一次允许的检查中按块续传。验整文件、PE 结构、平台、产品与版本，并核对 PE 内 ZIP 和组件条目。服务副本和内置运行时无需另行下载。
4. 允许工作中准备。远控、文件窗口和传输、编辑、输入法组字、敏感信息显示、授权或 SDK 试运行均会推迟交接。页面至少 30 秒无操作后申请交接。[工作屏障](../internal/hub/handoff.go) 再查会话和请求，暂停接收新工作。仅用继承管道传递页面、标签、设备 ID、滚动位置或托盘状态。未提交输入留在原窗口。PIN、剪贴板、令牌和草稿不落入交接文件。配置、设备、配对、密钥和接收目录不属于更新集合。
5. [监督进程](../internal/updater/supervisor.go) 来自已校验并刷盘的当前 EXE 备份。固定目标从自身位置推导，核对父进程、账号、登录会话、互斥锁、签名和试运行记录。原进程释放窗口、端口和锁后退出。监督进程等待原映像卸载，通过 [Windows 同卷替换](../internal/updater/replace.go) 切换。拒绝共享锁时保留原文件。普通更新需要本机固定盘和支持该操作的文件系统，建议 NTFS。
6. [试运行](../internal/updater/handoff.go) 核验组件回执、内置 Node 和 SDK 离线探针、托盘、IPC，以及打开时的真实 WebView2 页面心跳。等待就绪最长 30 秒，观察 10 秒后再探测，确认后才放开工作。失败时恢复备份并隔离该版本。换好文件后若双方中断，下次正常启动按[未提交记录](../internal/updater/recovery.go)恢复。冷恢复使用默认页面或原托盘启动方式。已确认版本后续的业务故障需发更高版本修复。

### 受保护组件

- [受保护托盘](../internal/winapi/login.go) 的安装根为 `%ProgramFiles%\AirPane Host-<SID>`。只有用户预先启用的完整控制模式沿用其高权限托盘。临时提权的便携程序不进行高权限自替换。核对安装位置和受保护目录 ACL。窗口、Node、编码器和用户文件访问继续使用普通令牌。获取普通令牌失败时不以管理员身份启动 SDK。
- [待机服务维护](../internal/updater/machine.go) 只处理已安装、可识别且版本落后的 `AirPaneStandby`。桌面提交后单独排队，复用工作屏障。仅凭本地双签名记录可离线继续。维护失败保留旧服务和已健康的桌面。需 UAC 时先记录本地待办，拒绝、失败或结果不明不自动重弹。用户可在本机明确重试。
- 旧路径 `%ProgramFiles%\AirPane\AirPaneStandby.exe` 没有新版授权入口。普通托盘下仅允许本机点击更新，复查当前 EXE 身份、签名和固定路径并在授权过程中锁住文件和父目录。下载目录、应用缓存、临时目录、联接或网络盘不作为旧服务更新的提权入口。已有受保护安装使用经验证的固定本机入口。前端不能提供路径、命令或最低版本。
- [服务适配器](../internal/winapi/standby_update.go) 限制账户为 LocalService，固定服务名、独立进程和参数。重新验签和核对复制后摘要，按内容摘要在 `%ProgramFiles%\AirPane Standby\` 建受保护子目录。全机锁下切换 SCM 路径，保留启动类型与此前运行状态。运行中的服务复核 PID 和镜像路径，失败尝试切回旧路径。已停止服务维持停止，只验注册和文件，需下次启动验证真实运行。旧目录保留作恢复用途。
- 桌面与待机服务是两个独立的恢复单元。后者无桌面协议依赖，拒绝授权时可暂时保留旧服务。若以后新增必须同步的服务、独立管理员 worker 或 DLL，先设计受保护端协议探测、版本绑定和恢复事务。不能把依赖服务按当前待机服务处理。

## 开发者维护指南

先读本仓库的 [QuietShift 维护手册](../tools/quietshift-auto/AGENTS.md)、上游 [原生接入](https://github.com/Hukerr/QuietShift/blob/v1.0.0/auto/native/README.md)、[多组件与迁移](https://github.com/Hukerr/QuietShift/blob/v1.0.0/auto/native/components.md)、[SDK 更新](https://github.com/Hukerr/QuietShift/blob/v1.0.0/docs/sdk-updates.md)和[应用周期](https://github.com/Hukerr/QuietShift/blob/v1.0.0/docs/checks.md)。在仓库根目录操作。已有项目跳过 `init`，原样保留 [自动更新配置](../quietshift.auto.json)、[项目配置](../quietshift.project.json)、原密钥、公钥、地址、目标平台及业务授权。

| 目的 | 在项目根执行 | 对已有用户的影响 |
| --- | --- | --- |
| 查看 SDK 策略、周期 | `node tools/quietshift-auto sdk status` 和 `node tools/quietshift-auto sdk interval` | 只读。本机缓存状态与项目配置分别显示 |
| 接收兼容正式版 | `node tools/quietshift-auto sdk compatible` | 本项目已启用，Go 端也要求此策略。切换策略需先审核授权范围、配置验证与测试 |
| 调整 SDK 周期 | `node tools/quietshift-auto sdk interval 30m` | 示例，仅改项目的 `sdkInterval`。接受正整数和小写 `s`、`m`、`h`，1 秒至 168 小时 |
| 恢复 SDK 默认周期 | `node tools/quietshift-auto sdk interval default` | 删除覆盖项，1.0.0 默认为一小时。本次交付保持默认 |
| 查看或改 AirPane 默认周期 | `node tools/quietshift-auto checks status` 或 `node tools/quietshift-auto checks 5m` | 只影响跟随默认的用户。当前 `checkInterval` 为 `15m`。保留用户的 `checks.json` |

[托盘更新器](../internal/updater/quietshift.go) 只启动一次 [SDK 检查](../internal/updater/sdk.go)。[Go 调度器](../internal/qsbridge/sdk.go) 按 1.0.0 原生示例读取 `start.cjs native --sdk-plan`，校验 `quietshift/sdk-plan/1`、开关与毫秒数。有效期为 1000 至 604800000 毫秒，关闭时为 0。联网启动时检查，每次完成后再等待一个周期。等待期间不保留 Node 进程。退出时取消检查。

[网络状态](../internal/updater/sdk_network.go) 优先使用 Windows 的联网通知。断网期间暂停，重连时补查一次。重复通知合并，进行中的成功检查可覆盖同时发生的重连。系统不支持通知时每 10 秒查看本地网卡地址，此时上游断网但地址未变的情况要等下一轮定时检查。应用验签只调用 `native <当前标签> --stdin --cached-sdk`，与独立的 `sdk check` 串行。SDK 配置、频率和日志不发给 WebView2。不要再添加固定周期、单独的前端定时器或用户开关。

修改配置后重新构建。同步调整 [安装测试](../internal/qsbridge/installed_test.go)、[最终产物检查](../tests/quietshift/installed.cjs) 的预期。维护版本时核对 [Go 资源清单](../internal/qsbridge/install.go)、[版本规则](../internal/qsbridge/bridge.go)、[组件版本与依赖](../quietshift.components.json)、[打包脚本](../tools/build-bridge.ps1)、[归档格式](../tools/packbridge/main.go)、[发布检查](../tools/inspect-quietshift.cjs) 及 [验收脚本](../tests/quietshift/acceptance.cjs) 固定的上游提交。Node 版本或压缩包标记改变时同步更新客户端与发布端。维持 `tools/.gitattributes` 的逐字节归档要求。若改变角色、布局、文件名或依赖图，需要支持在先版本读取的过渡方案。

## 构建与发布

1. 更新 `internal/protocol/protocol.go`、窗口显示版本、`winres/winres.json` 和对应的 `cmd/airpane/rsrc_windows_amd64.syso`。在干净的 Windows x64 检出目录用 Go 1.26.11、PowerShell 7 和 Node.js 24.22.3 运行 `.\build.ps1`。避免直接覆盖用户正在运行的 EXE。
2. 脚本获取并核对固定 Node.js 和许可，调用 `node tools/quietshift-auto bridge`。加入本项目验证脚本，运行安装检查，把带逐文件 SHA-256 的 ZIP 通过 `-tags quietshift` 内嵌到同一程序。普通用户只下载 `AirPane.exe`。不交付测试密钥、源目录、独立安装脚本或测试基线。
3. 完成下方验收后，按原流程发布版本匹配的正式 GitHub 标签或 Release。[Windows 工作流](../.github/workflows/ci.yml) 先验证构建，再创建或补传附件。内置 GitHub 令牌产生的发布事件不会再次触发工作流，签发仍在原任务末尾执行。普通分支、草稿和预发布不签发。
4. [签发脚本](../tools/publish-quietshift.cjs) 核对目标仓库、SHA、标签和两个同内容附件的大小与摘要，从实际发布 PE 中提取内部组件。使用原 Actions 密钥 `QUIETSHIFT_SIGNING_KEY` 签发完整组件记录及同一 PE 的旧协议记录。只对真实 CI 开放签名凭据。勿将私钥放进项目。
5. 保留 [github.cjs](../tools/quietshift-auto/github.cjs) 的 `deliverVerified(..., afterPrepare)` 适配和 `runtime-node.LICENSE`。每版在一次 Git 快进提交中同步 `components.qsu`、`latest.qsu` 与共用的内容块。旧版始终可以读取完整 EXE，无需独立的 `legacyBridge` 安装器。签发后回读两个远端签名，核对标签、摘要和发布输入。相同内容重复执行可返回 `unchanged`，同版不同字节需升级版本号。**请勿以原版通用发布命令替换项目入口**，否则无法持续更新两个指针。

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
node tools/quietshift-auto doctor --host internal/updater/quietshift.go --host internal/updater/sdk.go --host internal/qsbridge/sdk.go --host internal/qsbridge/bridge.go --host internal/qsbridge/install.go --host internal/hub/assets/app.js --host internal/hub/assets/index.html
node tests/quietshift/installed.cjs --run
node --test tests/connections.test.cjs tests/quietshift/publish.test.cjs
go test -tags quietshift -count=1 -run '^TestQuietShift' ./internal/qsbridge ./internal/updater ./internal/host ./internal/hub ./internal/winapi
go vet -tags quietshift -unsafeptr=false ./...
$env:AIRPANE_TEST_SDK_ONLINE = 'yes'
go test -tags quietshift -count=1 -run '^TestInstalledBridge$' -v ./internal/qsbridge
Remove-Item Env:AIRPANE_TEST_SDK_ONLINE
```

- `installed.cjs` 检查实际 PE、配套 ZIP 和所有文件，调用官方 `doctor --installed <目录> --expect bridge`。加 `--run` 在临时配置下运行最终原版程序的 `--verify-update-bundle`，核对实际解出目录、内置 Node、`native --sdk-plan` 和组件探针。不启动正常托盘、网络监听或系统设置。CI 可在高权限构建机省去 `--run` 做静态检查。
- 脚本还在独立测试信任域调用 `bundle` 和 `doctor --installed <目录> --expect components`。这是协议核验样本。生产包使用 Go 自管桥接。预期 `errors` 为空，`requiresMachineAdapter: true` 由本项目原生代码负责。静态工具无法验证 Windows ACL、SCM 或 UAC。检查 `doctor` 的所有信号，`SIX_HOUR_LITERAL` 指向本项目的 AirPane 应用选项时要保留。
- 下列命令需要能从本仓库读取 v1.5.0 提交 `3301ec58dd73790be5a0a1b6eb2f00b732c60bfa` 和 v1.5.1 提交 `72f034e114c245959947df86988223ff88dcb41d`。脚本核验上游提交，测试应用使用本地文件源和独立的本地 Git 仓库，不向正式分支推送。

```powershell
$qs = Join-Path $env:TEMP ("QuietShift-" + [guid]::NewGuid())
git clone --branch v1.0.0 --depth 1 https://github.com/Hukerr/QuietShift.git $qs
node tests/quietshift/acceptance.cjs $qs --migrate=1.5.0
node tests/quietshift/acceptance.cjs $qs --migrate=1.5.1
node tests/quietshift/acceptance.cjs $qs
```

把正式发布的 [1.5.0](https://github.com/Hukerr/airpane/releases/download/v1.5.0/AirPane-v1.5.0.exe) 和 [1.5.1](https://github.com/Hukerr/airpane/releases/download/v1.5.1/AirPane-v1.5.1.exe) 按原文件名放在 `dist`，使用 `node tests/quietshift/legacy_blocks.cjs <新候选文件路径>` 复测真实 EXE 的差分重建。脚本先核对两份旧程序的固定 SHA-256，使用内存中的临时密钥及临时文件源。分别编译两个历史提交，按原协议验签、组装和核对新包，不启动被测 EXE。使用的临时签名和记录不会进入生产通道。

另可用 Python 3.10+ 对[已发布的 v1.5.1](https://github.com/Hukerr/airpane/releases/download/v1.5.1/AirPane-v1.5.1.exe) 运行 `python tests/quietshift/legacy_sdk.py <文件路径>`。只接受该版官方 SHA-256，核验并提取旧引导器，在临时用户目录关闭应用检查，直接连接 QuietShift 官方源并检查 SDK 更新。无需启动旧版托盘。实际覆盖面、限制和上游建议见[验收报告](quietshift-validation.md)。
