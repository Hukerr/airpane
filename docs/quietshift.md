# AirPane 的 QuietShift 自动更新

AirPane 使用 [QuietShift Auto v1.0.0-rc.6](../tools/quietshift-auto/README.md) 的原生接口。Go 负责调度与换版，WebView2 负责界面。用户下载一个 Windows x64 EXE。配置中的 `tauri` 表示 QuietShift 的原生单文件格式。

## 用户会看到什么

需要通过原来的更新器或正式发布页取得带新版引导器的程序。仅更新 SDK 无法替换已安装的旧版调度器。

进入 **软件设置 → 关于 → 自动检查更新**，选择 1、5、15、30 分钟，1、6、24 小时，关闭自动检测，或恢复默认。新用户默认每 15 分钟检查。选项保存成功后立即生效，界面显示预计检查或重试时间。关闭只停止新的 AirPane 自动检查，仍可手动检查，已启动的下载、验签、排队切换和试运行照常继续。

| 通道 | 触发与生效 | 信任与限制 |
| --- | --- | --- |
| [AirPane](https://raw.githubusercontent.com/Hukerr/airpane/quietshift-updates/latest.qsu) | 启动或恢复联网时检查，之后按用户设置排程。手动和自动检查使用同一队列 | 应用独立 Ed25519 公钥，固定 `app.hukerr.airpane`、`win32-x64`、`AirPane.exe` 和正式版本序号 |
| [QuietShift SDK](https://raw.githubusercontent.com/Hukerr/QuietShift/quietshift-sdk/auto-v1.qsu) | 联网启动时检查一次，之后默认每小时检查，离线暂停，重连补查一次。应用检查只调用本机已验签的 SDK | 引导器的 [固定公钥与地址](../tools/quietshift-auto/bootstrap/trust.json)，`compatible` 只接收同主版本且引导协议与 Node.js 兼容的更高正式版 |

SDK 更新意味着允许 QuietShift 维护者交付能以当前用户身份运行的代码。独立检查不依赖 AirPane 有新包，应用通道离线时也能执行。没有可用网络时保留本地版本。检查使用 GitHub 托管服务，托管方可看到普通连接信息。客户端不携带发布令牌或签名私钥，也不会自动提交故障报告。

## AirPane 检查间隔如何生效

- [后台更新器](../internal/updater/checks.go) 先读取当前用户的选择。首次没有 QuietShift 偏好时，兼容导入 AirPane 的 `ui_prefs.json` 中已有的 `auto_check_updates`、`update_check_interval_seconds` 或 `update_check_interval_hours`。关闭优先，秒数优先于小时数。保留 2 小时等非预设值，不会在每次启动时重新导入。原来固定每 15 分钟且未保存选择的安装继续使用默认值。
- 由 [原生桥接程序](../internal/qsbridge/checks.go) 保存选择并计算计划。Go 只维护一个应用检查定时器，修改后取消旧计划，从最近一次完成时间重新计算，到期立即检查。在途请求结束后按新设置安排下一次。恢复默认会跟随项目的 `checkInterval`。面板刷新只读取快照。
- 启动、重新启用和恢复联网时随机延后 0 至 2 秒。常规检查增加 0 至 10% 的随机延迟，最多 60 秒，因此 1 分钟档通常为 60 到 66 秒。连续失败后按 2、4、8 倍退避，基础等待上限取 24 小时和用户间隔中较长者。检查成功或验证缓存的 HTTP 304 响应后重置退避。
- 每 10 秒读取一次本地网卡地址，无需第三方联网探测。地址消失时暂停，恢复时补查。网卡保持连接但上游中断时按失败退避处理。每 500 毫秒检查偏好文件是否变化，支持恢复备份。文件损坏时暂停自动检查，重新选择即可修复。保存失败时保留原选项。
- AirPane 使用已有的本机授权接口接收设置页选择，未开启通用的 Node 窗口任务入口。设置、计划、应用核验和 SDK 刷新共用串行桥接调用。SDK 缓存核对使用 `InspectCached`，不会随分钟级检查重复请求 SDK 源。

## 开发者维护指南

先读本仓库的 [QuietShift 维护手册](../tools/quietshift-auto/AGENTS.md) 和 [RC6 原生接入说明](https://github.com/Hukerr/QuietShift/blob/v1.0.0-rc.6/auto/native/README.md)。本项目使用原生 Go 更新器，工具在 `tools/quietshift-auto`。在同时包含 [quietshift.auto.json](../quietshift.auto.json) 与 [quietshift.project.json](../quietshift.project.json) 的仓库根目录执行命令。已有项目跳过 `init`。请勿读取或替换私钥，保留两份配置中的身份、公钥、地址、平台、发布凭据与 CI 入口。

| 目的 | 在项目根执行 | 对已有用户的影响 |
| --- | --- | --- |
| 查看 SDK 策略、周期 | `node tools/quietshift-auto sdk status` 和 `node tools/quietshift-auto sdk interval` | 只读。本机缓存状态与项目配置分别显示 |
| 接收兼容正式版 | `node tools/quietshift-auto sdk compatible` | 本项目已启用，Go 端也要求此策略。切换策略需先审核授权范围、配置验证与测试 |
| 调整 SDK 周期 | `node tools/quietshift-auto sdk interval 30m` | 示例，仅改项目的 `sdkInterval`。接受正整数和小写 `s`、`m`、`h`，1 秒至 168 小时 |
| 恢复 SDK 默认周期 | `node tools/quietshift-auto sdk interval default` | 删除覆盖项，RC6 默认为一小时。本次交付保持默认 |
| 查看或改 AirPane 默认周期 | `node tools/quietshift-auto checks status` 或 `node tools/quietshift-auto checks 5m` | 只影响跟随默认的用户。当前 `checkInterval` 为 `15m`。保留用户的 `checks.json` |

[托盘更新器](../internal/updater/quietshift.go) 只启动一次 [SDK 检查](../internal/updater/sdk.go)。[Go 调度器](../internal/qsbridge/sdk.go) 按 RC6 原生示例读取 `start.cjs native --sdk-plan`，校验 `quietshift/sdk-plan/1`、开关与毫秒数。有效期为 1000 至 604800000 毫秒，关闭时为 0。联网启动时检查，每次完成后再等待一个周期。等待期间不保留 Node 进程。退出时取消检查。

[网络状态](../internal/updater/sdk_network.go) 优先使用 Windows 的联网通知。断网期间暂停，重连时补查一次。重复通知合并，进行中的成功检查可覆盖同时发生的重连。系统不支持通知时每 10 秒查看本地网卡地址，此时上游断网但地址未变的情况要等下一轮定时检查。应用验签只调用 `native <当前标签> --stdin --cached-sdk`，与独立的 `sdk check` 串行。SDK 配置、频率和日志不发给 WebView2。不要再添加固定周期、单独的前端定时器或用户开关。

修改配置后执行 `.\build.ps1`，重新构建内置桥接包和 EXE，再按下文验收。调整默认值时同步更新 [安装测试](../internal/qsbridge/installed_test.go) 中的预期。升级工具时核验官方标签、保留本地发布适配，核对 [引导器版本与文件清单](../internal/qsbridge/install.go)、[版本校验](../internal/qsbridge/bridge.go) 及 [验收脚本](../tests/quietshift/acceptance.cjs) 固定的上游提交。归档工具按文件写入 SHA-256，内容变化会生成新的安装目录。勿绕过校验或把测试周期写进交付配置。现有安装需要通过可信软件包接收一次新的固定引导器。

```powershell
node tools/quietshift-auto doctor --host internal/updater/quietshift.go --host internal/updater/sdk.go --host internal/qsbridge/sdk.go --host internal/qsbridge/bridge.go --host internal/qsbridge/install.go --host internal/hub/assets/app.js --host internal/hub/assets/index.html
$bridge = Join-Path $env:TEMP ("AirPane-bridge-" + [guid]::NewGuid())
Expand-Archive -LiteralPath dist/qs-bridge.zip -DestinationPath $bridge
node tools/quietshift-auto doctor --installed $bridge --expect bridge
& "$bridge\runtime\node.exe" "$bridge\start.cjs" native --sdk-plan
```

核对 `errors` 为空、布局为 `bridge`、项目与安装包版本和策略一致。当前计划应为 `enabled: true`、`intervalMs: 3600000`。应用默认是 900000 毫秒。AirPane 通过自己的设置页调用原生接口，`checksUI: false` 表示未开启 SDK 提供的通用界面。人工核对 `doctor` 提示的代码行，`app.js` 和 `index.html` 中的 `6h` 是 AirPane 的用户选项，需保留。静态检查通过后仍要执行下方的安装及升级测试。

## 构建与发布

1. 按原流程维护版本号和 Windows 资源，执行 `./build.ps1`。脚本复用匹配的官方 Node.js 24.22.3 x64，缺少时下载并核对 SHA-256。它调用 `node tools/quietshift-auto bridge <新目录>`，通过 `doctor --installed <新目录> --expect bridge` 校验后，归档引导器、SDK、诊断模块、运行时及许可，再用 `-tags quietshift` 编入程序。无需额外分发 ZIP。普通 `go build` 和预发布版不会自动切换到正式版。
2. 如常推送与应用版本匹配的正式标签。原 [Windows 工作流](../.github/workflows/ci.yml) 先构建并验证，再创建 GitHub Release 或补传缺少的程序。由 GitHub Actions 的内置令牌创建的 Release 不会触发第二次发布事件，签发步骤直接在原任务末尾运行。独立的正式 Release 发布事件也有相同入口。
3. [签发脚本](../tools/publish-quietshift.cjs) 核对仓库、标签指向的提交、公开发布状态、两个已上传文件的长度和 SHA-256，确认与构建内容一致后，使用现有 Actions 密钥 `QUIETSHIFT_SIGNING_KEY` 签发。签名清单和内容块提交到独立的 `quietshift-updates` 分支。普通分支提交、草稿和预发布不签发。相同版本且内容不变可重试，发布不同内容需提高版本号。发布前不依赖该分支已存在。
4. 保留项目根目录两份 QuietShift 配置和现有密钥。升级工具时不要重新执行 `init`。保留 `github.cjs` 中的 `deliverVerified` 适配和 `runtime-node.LICENSE`。更新 SDK 不会替换 Go 程序、内置引导器、固定信任配置、Node.js 或仓库发布脚本。

普通桌面与托盘共用一个后台更新器。独立文件窗口、会话子进程、无界面模式和带有 `--config` 或 `--port` 参数的独立实例不会重复启动更新器。临时以管理员身份运行的便携程序不执行高权限自替换。完整控制模式只允许在核验过权限的专用安装位置换版。

## 工作保护与异常恢复

- 应用清单先由 Go 验签，再由引导器核对**同一份原始字节**。核对应用 ID、摘要、版本、标签、可用性、资源数、入口、大小和文件摘要。结论冲突时拒绝切换。桥接程序不可用时保留 Go 全部校验。复用和下载的块都要校验，生成的程序还须通过文件摘要、Windows PE 结构、架构、产品名和版本检查。
- 检查和准备可以在工作时后台进行。正在被控、主动远控、传输、打开文件窗口、安装组件、修改权限或编辑表单时延后换版。页面至少 30 秒没有交互后才会申请交接。托盘没有主窗口时，后台自行检查。程序在替换前再次检查会话、请求与文件窗口，并暂停接收新工作。应用不强制断开现有会话。
- 参考 [WinDeck 的接入经验](https://github.com/Hukerr/windeck/blob/85e56cedf000815f29e476ee55e64a627bbe183a/docs/quietshift.md)，只通过本次进程管道传递页面、设置标签、已保存设备的 ID、滚动位置和托盘状态。PIN、输入内容、剪贴板和令牌不写入交接记录。未提交编辑留在旧窗口，完成或取消后才切换。
- 原进程保留旧文件，等待新程序就绪最多 30 秒，再观察 10 秒并要求二次响应。主窗口打开时需要真实页面心跳。观察期间界面短暂停止操作，新连接需等待。失败时恢复旧文件并隔离失败版本。若文件已换好但双方同时意外退出，下次普通启动时检查未提交记录并恢复。检测范围限于试运行期，无法判断日后出现的所有业务错误。
- SDK 独立使用官方签名缓存、试运行探测和隔离机制。定时检查与清单核对串行，桥接调用限时 30 秒。SDK 试运行期间推迟应用换版。运行时只以普通用户身份短时启动。管理员托盘不能取得普通令牌时不执行 SDK。

## 文件与排错

| 位置 | 用途 |
| --- | --- |
| `%LOCALAPPDATA%\Programs\AirPane\QuietShift\<内容摘要>\qs-bridge` | 持久化引导器与 Node.js。调用前核验全部文件，损坏时重新从程序解出 |
| `%LOCALAPPDATA%\QuietShift\Auto\app-app.hukerr.airpane-*` | `checks.json` 保存间隔，按系统账号、应用 ID、公钥与目标平台隔离。此目录也存放 SDK 缓存和诊断日志 |
| `%LOCALAPPDATA%\AirPane\QuietShift\diagnostics` | 本地应用更新结果，最多 60 条，不记录交接内容或密钥 |
| `<当前 EXE 路径>.quietshift` | 已验证块、版本记录、试运行日志、上一个程序和隔离标记 |

便携版无需注册系统服务。彻底移除时，在所有 AirPane 窗口和托盘退出后，可连同 EXE 删除对应更新目录和上表中的 AirPane 专属缓存。保留独立的设备配置、配对记录及接收文件。不要删除其他应用的 QuietShift 缓存。诊断时可在安装目录内运行 `.\runtime\node.exe .\start.cjs sdk` 只读查看状态，应用运行时让后台独占写入。

## 真实升级验收

使用普通 Windows 桌面账户、WebView2、Go 1.26.11、PowerShell 7 和 Node.js 24.22.3，在项目根目录运行。最后一项使用官方 RC6 签发器签发隔离用的 SDK 样本。临时密钥只在测试环境使用。

```powershell
.\build.ps1
node --test tests/connections.test.cjs tests/quietshift/publish.test.cjs
go test -tags quietshift -count=1 -run '^TestQuietShift' ./internal/qsbridge ./internal/updater ./internal/host ./internal/hub
$env:AIRPANE_TEST_SDK_ONLINE = 'yes'
go test -tags quietshift -count=1 -run '^TestInstalledBridge$' -v ./internal/qsbridge
Remove-Item Env:AIRPANE_TEST_SDK_ONLINE
$rc6 = Join-Path $env:TEMP ("QuietShift-" + [guid]::NewGuid())
git clone --branch v1.0.0-rc.6 --depth 1 https://github.com/Hukerr/QuietShift.git $rc6
node tests/quietshift/acceptance.cjs $rc6
```

[验收程序](../tests/quietshift/acceptance.cjs) 使用四个独立编译的 Windows EXE、真实 WebView2 窗口、内置 Node.js、两个临时 Ed25519 密钥对和本地 Git 发布分支。它调用原项目的签发、校验、分块、交换及监护代码。测试入口在临时源码中替换真实网络传输与桌面启动环境，在临时项目中用 `sdk interval 3s` 加速 SDK 周期，注入网络状态通知并缩短空闲等待，真实等待应用的 1 分钟检查间隔，用测试状态表示正在使用的文件窗口。不会在当前局域网开端口、接管正在运行的程序或向 GitHub 发布。

下表的应用和 SDK 测试版本仅用于隔离验收。

| 场景 | 结果 |
| --- | --- |
| 真实官方 SDK 源 | `compatible` 已启用，当前及内置均为 `1.0.0-rc.6`。损坏 `start.cjs` 和 `bootstrap/sdk-clock.cjs` 后自动修复，恢复前后和关闭应用检查后读取的 SDK 计划均为 3600000 毫秒 |
| SDK 调度 | 验证安装后的默认计划和 Windows 初始联网回调。虚拟时钟覆盖完整一小时等待。隔离运行时实测每次完成后按 3 秒配置等待，离线跨过一个完整周期无请求，重复通知恢复联网后只补查一次 |
| 修改检查间隔 | 同一 WebView2 窗口由 24 小时改为 1 分钟，实测在上次检查完成 60 至 66 秒后再次请求，进程未变。关闭后手动检查成功，不重启定时器，SDK 仍能独立更新 |
| 应用源离线，独立 SDK 升级 | `1.0.0 → 1.1.0 → 1.2.1`。应用 `4.7.1` 的 EXE 哈希、进程、窗口和 29 字符输入均保留 |
| SDK 的异常版本 | 跳过 `1.2.0-rc.1`，拒绝损坏签名。探测失败的 `1.2.0` 被隔离，重复检查不激活。安装 `1.2.1` 后上一个版本为 `1.1.0`。官方签发工具直接拒绝跨主版本样本 |
| 两个发布入口 | 正式标签签发与 Release 重试均通过，重复签发结果为 unchanged |
| 应用异常清单 | 错误签名、已签名但应用 ID 不符、损坏资源块均未执行 |
| SDK 源离线，应用升级 | 输入未结束或文件窗口处于占用状态时不切换。解除后 `4.7.1 → 4.7.2`，恢复设置页、安全标签、设备和滚动位置 |
| 应用异常 | `4.7.3` 启动即退出，自动恢复到 `4.7.2`，文件哈希一致。`4.7.4` 替换后在确认前中断，下一次启动仍恢复到 `4.7.2` |

验收不向 GitHub Release 发布内容，未使用两台物理电脑或真实管理员托盘换版。参见上游的[检查间隔说明](https://github.com/Hukerr/QuietShift/blob/v1.0.0-rc.6/docs/checks.md)、[原生接口指南](https://github.com/Hukerr/QuietShift/blob/v1.0.0-rc.6/auto/native/README.md)和 [SDK 更新说明](https://github.com/Hukerr/QuietShift/blob/v1.0.0-rc.6/docs/sdk-updates.md)。
