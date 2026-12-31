# QuietShift Auto · 开发者接入

日常操作只有一个。像平时一样在 GitHub 发布正式的 **Release**。以下准备工作只在首次接入时完成。

**已经接入的项目**先读同目录的 [AGENTS.md](AGENTS.md)。在应用项目根目录运行 `node quietshift-auto doctor`，需要比对实际产物时加 `--installed 目录 --expect bundle` 或 `--installed 目录 --expect bridge`。保留原身份与签名配置，跳过初始化。

## 1　把应用接上

使用 Git 和 Node.js 24.5+。将本文件所在的整个 `quietshift-auto` 目录放入项目根目录，在根目录执行命令。工具内含 SDK，不需要 npm 安装或 Studio。

| 项目 | 初始化命令 |
| --- | --- |
| 已有 QuietShift 的 `quietshift.project.json` 或 `quietshift/config.json`，包括 Assist 生成项目 | `node quietshift-auto init` |
| Electron 单窗口应用 | `node quietshift-auto init` |
| 已适配 Python/Tk 入口 | `node quietshift-auto init --kind python --entry main.py` |
| 已适配 Tauri 程序，以 Windows 为例 | `node quietshift-auto init --kind tauri --entry app.exe` |

工具读取本地 `origin`，支持 GitHub 标准 HTTPS 和 SSH 地址。也可以显式指定 `node quietshift-auto init owner/repo`。默认使用一个公开仓库、一个应用、一个目标平台。平台按接入机器确定，Electron 的纯 JS 文件共用一个通道。可用 `--id com.example.app` 固定应用 ID。原生程序用重复的 `--file 文件名` 补充资源。已有项目以原清单为准。

先核对 `quietshift.project.json` 的资源。只允许具体的相对文件路径，最多 256 个，合计不超过 2 GiB。发布分支内容公开，请检查其中没有凭据、工作区资料或客户数据。编译型项目请先在本地构建入口，并在生成的工作流里把相同的受信构建步骤放在签名前。例子中的 `app.exe` 指应用本体。发布附件和安装器不会被自动解包。

### 窗口如何接手

- **Electron** 使用 CommonJS 入口，在 `package.json` 的 `files` 明列脚本、样式和唯一 HTML。主进程导出同步 `createWindow({show, preload})`，按参数创建单个隐藏的 BrowserWindow，启用 sandbox 和 contextIsolation，禁用 nodeIntegration，加载本地页面并返回窗口。避免在模块被导入时自行启动。生成的 `quietshift-hooks.source.js` 默认交接一个 textarea。按需修改 `capture`、`restore`、`isBusy`、`healthCheck`。将需要的业务依赖打包进文件清单。
- **Python/Tk** 入口调用 `quietshift_tk.run`，实现窗口快照、恢复、忙碌和健康检查。安装端内置适配器。已有 Assist 项目复用生成的连接代码。Windows 请传真实解释器路径，避免启动后转交其他进程的 venv 转发器。
- **Tauri 2** 使用 QuietShift Tauri 适配器构建，例如 `quietshift_tauri::builder(...)` 配合页面的 `window.quietshift.registerState(...)`。源码包提供晴笺示例和 0.7.1 适配器。默认工作流为 Windows x64、Linux x64、macOS arm64 选择对应构建机，实机界面测试限 Windows x64。

应用应提供可序列化的草稿、选区等状态，在写数据库、支付或处理独占操作时报告忙碌，并在恢复失败时拒绝接管。已提交的数据、数据库迁移和长任务归业务程序管理。只把运行时依赖放在安装端，勿把私钥交给客户端。

## 可选　应用与原生组件一起更新

从 RC7 起支持 Windows 和 Linux 的原生组件集合。已有 `tauri` 项目增加 `quietshift.components.json` 后，`bundle` 会生成 `component-base.qsu`，`release` 和 `github` 会发布 `components.qsu`。安装后执行 `node quietshift-auto doctor --installed ../my-app --expect components` 核对产物。没有组件清单的原有项目继续使用单宿主方式。

机器文件只由安装器预置的授权程序或受信服务写入，普通 GUI 保持标准用户权限。旧客户端需要先确认能否委派启动，必要时通过一次签名迁移安装引入新入口。不要把下载缓存里的程序直接交给 UAC。请先读[设计与权限要求](components/DESIGN.md)和[完整接入示例](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/components.md)。

**一个 EXE 同时服务两代更新器。** 从 1.1.0 起可在组件配置增加 `"portable":{"legacy":true,"sameImage":["worker","service"]}`。只列实际同映像的 ID，逻辑安装路径仍分别声明。签发时只需一个主程序输入，即可同时生成 `latest.qsu` 和 `components.qsu`，不再准备独立迁移程序。Git 分支通过一次提交交付。使用安装器的 `legacyBridge` 继续独立维护，两种模式互斥。从 v1.0.0 升级的项目要先更新开发工具。

```sh
node quietshift-auto doctor --manifest ../feed/components.qsu --latest ../feed/latest.qsu
```

只在同映像的双清单模式传 `--latest`。已有服务时可指定 `--adapter` 和 `--probe`，实际系统授权、ACL 和回退仍需实测。[Go 与便携版迁移](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/portable.md) · [Doctor 排错](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/doctor.md)

## 可选　设置应用检查间隔

RC5 起，新项目给 `init` 加 `--interval 15m --checks-ui`。前者设置默认间隔，后者允许活动窗口读写用户偏好。设置页面由应用自己提供。老项目替换工具目录，保留原密钥与配置，用 `node quietshift-auto checks 5m` 指定应用默认值。需要窗口接口时在 `quietshift.auto.json` 中加 `"checksUI": true`。随可信安装包分发一次新启动器。

用户在**安装目录**运行 `node start.cjs checks 1m` 即可立即改成 1 分钟。也可选 `30s`、`6h`、`off` 或 `default`。标准 Auto 运行中会读取修改，无需重启。关闭应用检查后仍能手动检查，已启用的 SDK 仍按自己的计划检查。

[完整示例与恢复策略](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/checks.md) · [Rust / Go 接口](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/README.md)

## 可选　让 QuietShift 独立更新

RC4 起支持。新项目给 `init` 加 `--sdk compatible`。老项目保留原应用配置和密钥，替换工具目录，运行以下命令，再按步骤 3 用实际应用版本重打安装包并分发一次。以后用户可在应用不发版时接收兼容的 SDK 正式版。

```sh
node quietshift-auto sdk compatible
node quietshift-auto sdk status
```

策略可换成 `patch`、精确版本（如 `1.1.1`）或 `off`，默认关闭。内置 1.0.x 的 `patch` 不接收 1.1.0。启用后，标准启动器在启动时检查一次，以后默认每小时检查。检测到断网时暂停，恢复后补查。连续的联网通知会合并。检查失败保留可用版本并写入本地日志，后台不弹窗。

SDK 检查频率只由开发者设置。新项目可以在 `init` 命令上追加 `--sdk compatible --sdk-interval 30m`。已有项目在打包前执行 `node quietshift-auto sdk interval 30m`，用 `node quietshift-auto sdk interval default` 恢复一小时。`quietshift.auto.json` 中的 `sdkInterval` 可以省略，支持 1 秒至 168 小时的正整数时长，例如 `30s`、`30m`、`2h`。修改间隔不会开启 SDK 更新。`--checks-ui` 和用户的 `checks` 设置只影响应用。旧安装请通过可信安装渠道更新一次引导器。

SDK 从独立的 GitHub 端点下载，使用内置的 QuietShift 官方公钥验签。这意味着允许运行官方签署的代码。空闲时接手更新检查，完整宿主在下次启动加载。启动或接管验证失败会尝试回退。跨主版本、引导器和 Node 仍需安装包更新。[详细范围](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/sdk-updates.md) · [Rust / Go 原生更新器](https://github.com/Hukerr/QuietShift/blob/v1.2.0/auto/native/README.md)

## 可选　让构建机自动使用兼容更新

1.2.0 起，新项目在 `init` 后加 `--tools compatible`。已有项目运行一次 `node quietshift-auto tools compatible` 并提交 `quietshift.tools.json`。此项单独授权，默认关闭。`tools status` 只读，`tools check` 检查签名工具。可用 `patch`、精确版本或 `off` 限制范围。应用用户不需要设置它。

后续 `release`、`github`、`bundle` 和 `bridge` 自动选择签名工具。分块程序在受限子进程里处理输入，应用密钥、复核、签发和推送保留在本地。生成新安装目录时，客户端的 SDK 策略也必须允许所选模板。离线优先沿用已确认的兼容版本，其次用随附基线，指定的精确新版不可用则停止。

原生工程将 `node quietshift-auto tools prepare go ../qs-build` 加到编译之前。Rust 用 `rust`，Windows ACL 适配用 `go-acl`。每次输出到新目录，编译其中的 `native/`，用同次生成的 `bridge/` 打包。独立工具包附带原生基线。直接从源码复制时还应按 `tools/files.json` 将原生文件放在 `quietshift-auto/native/`。不覆盖本地补丁和固定签发逻辑。详见[构建、复核与迁移](https://github.com/Hukerr/QuietShift/blob/v1.2.0/docs/build-updates.md)。

## 2　配置一次签名

`init` 只写本地文件。它会输出 `keyFile` 的路径，默认在用户主目录的 `.quietshift/auto-signing/<应用ID>.pem`。备份这个 Ed25519 私钥，妥善限制访问。可用 `--key` 指定仓库外的同一密钥文件。`quietshift.auto.json` 里只有公钥和分发配置。

在仓库 Settings → Secrets and variables → Actions 添加仓库密钥 `QUIETSHIFT_SIGNING_KEY`，内容为 `keyFile` 中完整的多行 PEM。提交以下文件并合并到默认分支，确保以后发布所用标签内有它们。

- `quietshift-auto/`、`quietshift.auto.json`、`quietshift.project.json`
- 配置了构建策略时提交 `quietshift.tools.json`，不要放进应用资源
- `.github/workflows/quietshift.yml`、窗口状态代码和应用构建所需的文件

保护主分支、正式标签、工作流及发布权限。签名步骤会运行标签中的代码，仅向经过审查的发布任务提供密钥。需要允许 Actions 创建并写入 `quietshift-updates` 分支，保留该分支给自动更新使用。签名密钥和仓库身份在首包中固定，移库或换钥前需安排新的信任配置。

## 3　把首版交给用户

```sh
node quietshift-auto bundle v1.0.0 ../my-app
```

把生成的目录和受信的 Node 运行时放入你原有的安装包，修改原有的启动入口来运行 `node <安装目录>/start.cjs`。用户继续使用自己的软件图标。Tauri 无需额外命令参数。Python 或 Electron 随包附带对应的受信运行时，分别放在 `python/python.exe` 或 `electron/electron.exe`，也可以在 `start.cjs` 后传可执行程序的绝对路径。安装器的系统代码签名仍由开发者负责。发布第一个正式 Release 后，更新地址才开始提供内容。

## 日常发布

在 GitHub Releases 发布稳定标签，如 `v1.0.1`。工作流选择该标签对应的源码，构建清单和资源、签名并更新独立分支。客户端从 `https://raw.githubusercontent.com/owner/repo/quietshift-updates/latest.qsu` 检查版本，复用本地内容，验签和校验数据，在用户空闲时交接。默认在启动后检查，此后间隔 15 分钟加少量随机延迟。失败后逐步延长间隔，检测到网络恢复后补查。试运行期崩溃会恢复旧窗口和最后收到的状态，隔离该失败版本。需要回退整个发布时，把修复内容用更高版本发布。

- 正式标签为三段十进制数字，可选前缀 `v`，禁止前导零。版本序号为 `1 + major × 10¹² + minor × 10⁶ + patch`，主版本最多四位，其余各六位，结果须为 JS 安全整数。重复发布相同内容可重跑。相同版本不同内容会报错。旧版本不会覆盖新版。
- 工作流监听 `release.published`，忽略草稿和预发布。只推 Git 标签、编辑已有 Release 或替换附件都不会更新。用仓库默认 `GITHUB_TOKEN` 触发的发布通常不会触发另一个工作流。此类流水线应将签发并入原任务，或使用有权触发事件的 GitHub App 令牌。详见 [GitHub 事件规则](https://docs.github.com/actions/using-workflows/triggering-a-workflow)。
- 更新分支保留历史资源块。GitHub Raw 有缓存和用量限制。大型程序、频繁发版或多目标分发建议使用自己的 HTTPS 服务。

## 报错时，自己决定是否公开

从 RC3 开始，Auto 会把失败阶段、错误码、版本、回退结果和排查建议写入应用私有目录的 `diagnostics/`，最多保留 60 条。诊断器不会记录或发送原始异常、截图、连接地址、用户输入或密钥。需要继续定位业务崩溃时，请查看宿主自己的日志。

- **只在本机**。直接关闭窗口或选「仅保留本地」。相同故障在当前保留记录中 24 小时内只自动提醒一次。设置 `QUIETSHIFT_NO_PROMPT=1` 关闭弹窗。
- **愿意反馈**。先看预览。按钮「发送本次报告」使用本机已登录的 `gh` 在 [Hukerr/QuietShift](https://github.com/Hukerr/QuietShift/issues) 创建一条公开 Issue。点网页选项会把摘要放入 GitHub 预填地址，由你最终提交。无需共享令牌。发送失败不会自动重试。
- **现在试试**。运行 `node quietshift-auto preview`。这是纯演示，不写日志、不联网。Windows 也可双击同目录的「报错弹窗演示.cmd」。
- **之后再看**。在项目根目录执行 `node quietshift-auto logs` 查看路径、编号和最近错误，执行 `node quietshift-auto report` 重新确认。已安装软件可在安装目录执行 `node start.cjs logs` 或 `node start.cjs report`。命令末尾可指定一条日志编号。
- **老项目**。保留原公钥、签名私钥和配置，替换整个工具目录，重新打包一次并走可信安装渠道升级启动器。仅发应用更新不会更换旧启动器。

Windows 需要系统 PowerShell 和 WPF，Linux 图形环境需要 zenity，macOS 使用系统对话框。CI 或无可用窗口时仅查看本地记录。自管 Node 启动器可通过 `openAuto` 的 `prompt: false` 和 `onDiagnostic({file, record})` 控制弹窗和接收记录。

## 现有发布流水线或其他托管平台

首次就使用自己的地址，替换步骤 1 的仓库参数。例如 `node quietshift-auto init https://updates.example.org/editor/latest.qsu --kind python --entry main.py`。不生成 GitHub 工作流。把下列命令加入原有发布任务，版本来自该任务，签名私钥从 CI 的受保护环境变量 `QUIETSHIFT_SIGNING_KEY` 读取。

```sh
node quietshift-auto release v1.0.1 ../feed
```

便携双清单使用持久的私有准备目录，验证通过后原子切换完整版本目录。故障时保留 `.quietshift-pair` 以便同输入重试，不对外提供恢复日志。普通单宿主沿用受控、持久的 `feed` 目录，串行部署。先同步 `blocks/`，最后原子替换 `latest.qsu`，只分发这两项。保留仍在使用的历史块。服务器需提供直接 HTTPS 下载，不使用重定向，支持原样响应。客户端不携带 GitHub 或 Studio 密钥。

本工具采用 [MIT](LICENSE)。首包必须通过可信渠道安装，更新签名保护后续版本。
