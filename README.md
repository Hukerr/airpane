# AirPane

<p align="center">
  <strong>Windows 多屏远程桌面 · 局域网优先 · 支持异地连接和双栏文件传输</strong>
</p>

<p align="center">
  <img alt="Status" src="https://img.shields.io/badge/status-v0.5.13--beta-0A84FF?style=flat-square" />
  <img alt="Platform" src="https://img.shields.io/badge/platform-Windows%2010%2F11%20x64-0078D4?style=flat-square" />
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26%20(Pure%20Go%20%2F%20CGO__ENABLED%3D0)-00ADD8?style=flat-square" />
  <img alt="License" src="https://img.shields.io/badge/license-MIT-30D158?style=flat-square" />
</p>

> **v0.5.13-beta** 在每台电脑上使用同一个 `AirPane.exe`。需要共享桌面的电脑还要准备 `ffmpeg.exe`。同一局域网会自动发现设备，异地连接可使用内置组网、已有 VPN 或可达的 IPv6 地址。

---

## 核心设计理念与亮点

1. **单一融合应用 `AirPane.exe`（控/被控合一，零付费墙）**
   - 每台 Windows 电脑只需运行同一个 **`AirPane.exe`**，既是**控制端**也是**被控端**。
   - **极致轻量化 24/7 常驻**：关闭主窗口后自动销毁 WebView2 界面子进程，100% 归还浏览器内存，仅留纯 Go 系统托盘常驻（待机仅数 MB），随时可被远控或秒开主界面。
   - 支持应用内 **一键安装到本机**（复制到 `%LOCALAPPDATA%\AirPane` 并自动创建桌面与开始菜单快捷方式，免 UAC）以及 **应用内一键检查更新与自动更新**（直连 GitHub Releases + SHA-256 校验 + 原地无缝重启）。
2. **Apple macOS Sequoia 风格一体化主工作台**
   - **左侧毛玻璃边栏**：自动发现局域网在线设备 + 自动记忆收藏/常用设备（自定义别名、星标置顶、显示屏幕数胶囊与离线 WOL 状态），以及「快速直连」「本机被控状态」「设置与安装」。
   - **实景桌面缩略图预览**：选中在线设备即可预览低占用桌面缩略图（可在被控端一键关闭保隐私）。
   - **多屏物理阵直达**：详情页直接列出对方 1~5 块物理屏幕的分辨率、刷新率与所属显卡，点哪块屏直接进入哪块屏，也支持一键弹出独立副屏窗口。
3. **被控端隐私屏（黑屏防窥，零驱动侵入）**
   - 基于 Windows 10 2004+ / Win11 原生 `WDA_EXCLUDEFROMCAPTURE`（`SetWindowDisplayAffinity`）实现：开启后被控端所有物理屏幕瞬间变为纯黑隐私保护幕，**DXGI 硬件抓屏与键鼠注入完全穿透不受影响**，控制端依然满帧清晰可见。
   - 支持在远控顶部灵动岛一键开关、或在被控端开启「被远控时自动启用隐私屏」；**断开最后一个远控会话或进程退出时 100% 自动恢复显示**。
4. **纯 Go 流式双栏高速文件传输**
   - 左栏 **本机** ↔ 右栏 **远端被控**（Apple Finder 风格双栏布局），支持此电脑磁盘/桌面/下载/文档快跳、新建文件夹、实时筛选、多选文件与**整个文件夹递归传输**。
   - 传输完全由 Go 后端直接磁盘 ↔ HTTP 512KB 流式读写，不经过浏览器内存，**多 GB 大文件也能跑满 2.5G 局域网带宽，零中转、零会员限速**。
5. **一键免注册跨网 / 异地直连（内置 EasyTier 按需组网 + 兼容 Tailscale / ZeroTier / IPv6）**
   - **内置组网**。在「连接新电脑」中复制异地连接码，在另一台电脑粘贴并选择「开通异地连接」。首次使用会准备独立组网组件，也支持在高级网络选项中导入离线包。当前每台电脑同时使用一组内置网络，切换网络会影响原网络的可达性。
   - **外部虚拟组网与双栈兼容**：同样自动识别独立安装的 Tailscale / EasyTier / ZeroTier / WireGuard / OpenVPN 隧道与宽带公网 IPv6，自动发现同组网 Windows 设备。
   - **多路径重连**。设备首次验证后会保存对方提供的连接地址。从主界面打开的远控窗口断线后会重新检测已知地址，优先尝试其他可用路径。
   - **跨网省流与安全加固**：跨网连接自动切入「跨网省流」模式（H.265 优先、8 Mbps 低带宽自适应、30ms 防抖缓冲）；内置 IPv6 `/64` 防爆破限速、公网空 PIN 强拦截以及一键「仅限局域网与虚拟组网接入」开关。
6. **超低延迟端到端串流架构**
   - **全显卡真实硬件自检 + 物理限幅**：启动并发实测 `NVIDIA NVENC → Intel QuickSync → AMD AMF → MediaFoundation → libx264`，按屏幕物理刷新率与编码器能力动态限幅，杜绝超限灰屏。
   - 音视频独立 `MediaStream` 解耦 + WebRTC `playout-delay (0,0)` + `DPB = 1` 零重排 + 默认 **0ms 本地硬件光标与指针形态同步**。
   - 支持 **观看模式**（只看不控防误触，灵动岛随时切换操控）、**自由拖拽透明自定义性能悬浮窗**、4 套主题（深色 / 浅色 / 纯黑 / 星际牛仔）与 5 套强调色。

---

## 快速开始

1. **下载运行**：在 [Releases](https://github.com/Hukerr/airpane/releases) 下载单文件 **`AirPane.exe`**，在局域网内的两台或多台 Windows 10/11 电脑上直接双击运行。
   - *作为被控端使用时，请确保本机已安装 [FFmpeg](https://ffmpeg.org/)（`ffmpeg.exe` 位于系统 `PATH`、`C:\ffmpeg\bin\` 或与 `AirPane.exe` 同目录）。*
2. **准备被控电脑**。点左下角「本机 PIN」查看验证码。如果提示缺少桌面组件，把 `ffmpeg.exe` 放在 `AirPane.exe` 旁边，点「设置 → 关于 → 重新检测」。
3. **在另一台电脑上连接**。同一局域网内，从「我的设备」选中电脑，点击「进入桌面」「观看模式」「隐私屏」或「文件传输」，按提示输入 PIN。如果列表中找不到对方，也可以在「连接新电脑」输入对方左上角显示的地址。
4. **准备异地使用**。在被控电脑选择「连接新电脑 → 复制异地连接码」，另一台电脑粘贴后点「开通异地连接」。在家仅需临时访问时，使用「连接桌面」即可优先尝试局域网。带 PIN 的连接码只应在自己的设备之间传递。

---

## 远控常用快捷键

| 快捷键 | 功能说明 |
| :--- | :--- |
| `Ctrl + Alt + 1~5` | 快速切换被控端 1~5 号显示器 |
| `Ctrl + Alt + G` | 进入 / 退出游戏锁鼠模式（原始相对视角） |
| `Ctrl + Alt + T` | 唤出中文防冲突直打输入框 |
| `Ctrl + Alt + S` | 显示 / 隐藏可拖拽自定义性能监控浮窗 |
| `F11` | 切换原生无边框全屏 |
| 拖拽文件到远控画面 | 快速流式上传到被控端接收目录（或点击顶栏打开双栏文件管理器） |

---

## 从源码编译（纯 Go，无需 C 编译器）

```powershell
.\build.ps1
```

产物输出至 `dist\AirPane.exe`（支持 `--tray` / `--headless` / `--session` / `--files` 等多角色参数）。

---

## 项目结构

```text
cmd/airpane/           # 单一融合应用入口（守护进程 / Hub 主界面 / 远控会话 / 双栏文件传输 / headless）
internal/
  hub/                 # 统一纯 Go 守护调度器、设备收藏存储与 Apple macOS 风格主工作台 UI
  filesui/             # 纯 Go 流式双栏文件传输引擎（支持多 GB 与文件夹递归）与 Finder 风格 UI
  client/              # 超低延迟 WebRTC 远控会话窗口（观看模式 / 隐私屏开关 / 灵动岛 / 悬浮性能窗）
  host/                # 被控端 WebRTC 会话、桌面缩略图、隐私屏联动与局域网 HTTP/信令服务
  capture/             # 硬件编码真实探测、多显卡 DXGI/NVENC/QSV/AMF/MF/x264、缩略图与 WASAPI Opus
  transfer/            # 被控端指定目录流式上传、跨盘符浏览、新建文件夹与 RFC 5987 中文下载
  discovery/           # 局域网 UDP 自动发现、虚拟组网节点探测、网卡过滤与 WOL 魔术包
  mesh/                # 内置 EasyTier 按需下载（SHA-256 校验）、离线 zip 导入与独立进程托管
  protocol/            # 共享 DTO 与控制消息协议
  winapi/              # 纯 Go Win32：免采集隐私屏 / DXGI COM / WASAPI / 快捷键钩子 / 剪贴板 / 托盘 / 快捷方式
```

---

## License & 开源致谢

本项目基于 [MIT License](LICENSE) 开源。

- 内置「跨网组网」能力由开源项目 [EasyTier](https://github.com/EasyTier/EasyTier)（LGPL-3.0）驱动：AirPane **不打包或静态链接** EasyTier 代码，仅在用户主动开启时按需从 EasyTier 官方 Releases 下载原版压缩包（或由用户本地导入），并以独立子进程方式运行。
