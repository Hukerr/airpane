# AirPane

<p align="center">
  <strong>单文件一体化局域网 &amp; 跨网超低延迟远程桌面 · 纯 Go 零依赖 · 支持虚拟组网与公网 IPv6</strong>
</p>

<p align="center">
  <img alt="Status" src="https://img.shields.io/badge/status-v0.5.11--beta-0A84FF?style=flat-square" />
  <img alt="Platform" src="https://img.shields.io/badge/platform-Windows%2010%2F11%20x64-0078D4?style=flat-square" />
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26%20(Pure%20Go%20%2F%20CGO__ENABLED%3D0)-00ADD8?style=flat-square" />
  <img alt="License" src="https://img.shields.io/badge/license-MIT-30D158?style=flat-square" />
</p>

> **开发状态说明（v0.5.11-beta）**：AirPane 已演进为 **单一融合应用 `AirPane.exe`**，支持 **同局域网超低延迟直连** 及 **一键免注册跨网/异地组网**（内置按需下载的开源 [EasyTier](https://github.com/EasyTier/EasyTier) 独立引擎，同时兼容外部 Tailscale / ZeroTier / WireGuard 与公网 IPv6 双栈），集设备工作台、24/7 轻量化被控常驻、被控端硬件级免采集隐私屏、多屏直达与双栏全速文件传输于一体。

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
   - **内置「跨网组网」一键打通**：无需单独装软件、无需注册账号。在侧边栏 **「跨网组网」** 点一下即可按需从官方 GitHub 下载 [EasyTier](https://github.com/EasyTier/EasyTier)（带 SHA-256 校验，亦支持本地离线导入 `.zip` 包），生成 **「组网口令」** 复制到另一台电脑粘贴即可自动直连（同家里跨副路由器或异地均适用，不增大 `AirPane.exe` 本体）。
   - **外部虚拟组网与双栈兼容**：同样自动识别独立安装的 Tailscale / EasyTier / ZeroTier / WireGuard / OpenVPN 隧道与宽带公网 IPv6，自动发现同组网 Windows 设备。
   - **多路径自动切换**：连过一次的设备会自动记住其局域网 + 组网 + IPv6 地址；在家自动走局域网满速，出门或跨路由器自动无缝切到虚拟组网/IPv6，无需手动改 IP。
   - **跨网省流与安全加固**：跨网连接自动切入「跨网省流」模式（H.265 优先、8 Mbps 低带宽自适应、30ms 防抖缓冲）；内置 IPv6 `/64` 防爆破限速、公网空 PIN 强拦截以及一键「仅限局域网与虚拟组网接入」开关。
6. **超低延迟端到端串流架构**
   - **全显卡真实硬件自检 + 物理限幅**：启动并发实测 `NVIDIA NVENC → Intel QuickSync → AMD AMF → MediaFoundation → libx264`，按屏幕物理刷新率与编码器能力动态限幅，杜绝超限灰屏。
   - 音视频独立 `MediaStream` 解耦 + WebRTC `playout-delay (0,0)` + `DPB = 1` 零重排 + 默认 **0ms 本地硬件光标与指针形态同步**。
   - 支持 **观看模式**（只看不控防误触，灵动岛随时切换操控）、**自由拖拽透明自定义性能悬浮窗**、4 套主题（深色 / 浅色 / 纯黑 / 星际牛仔）与 5 套强调色。

---

## 快速开始

1. **下载运行**：在 [Releases](https://github.com/Hukerr/airpane/releases) 下载单文件 **`AirPane.exe`**，在局域网内的两台或多台 Windows 10/11 电脑上直接双击运行。
   - *作为被控端使用时，请确保本机已安装 [FFmpeg](https://ffmpeg.org/)（`ffmpeg.exe` 位于系统 `PATH`、`C:\ffmpeg\bin\` 或与 `AirPane.exe` 同目录）。*
2. **被控端一键就绪**：在左侧切到 **「本机被控状态」**，点击 **「一键配置防火墙」**，按需开启 **「高权限开机常驻守护」** 或 **「被远控时自动开启隐私屏」**，记下 6 位 PIN 码即可关窗回托盘。
3. **控制端一键直连**：另一台电脑打开 `AirPane.exe`，左侧 **「我的设备」** 会自动发现同局域网在线电脑——选中设备、首次输入 PIN 码记住后，即可一键 **进入桌面 / 双栏文件传输 / 观看模式 / 隐私屏远控 / 多屏直达**。
4. **一键安家**：在 **「设置与安装」** 中点击 **「一键安装并创建桌面 / 开始菜单快捷方式」**，即可像标准桌面应用一样随时从桌面或开始菜单启动。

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
