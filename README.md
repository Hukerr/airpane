# AirPane

<p align="center">
  <strong>局域网超低延迟 Windows 多屏远程桌面 · 纯 Go 零依赖 · Apple 液态玻璃美学</strong>
</p>

<p align="center">
  <img alt="Status" src="https://img.shields.io/badge/status-Active%20WIP%20(Beta)-0A84FF?style=flat-square" />
  <img alt="Platform" src="https://img.shields.io/badge/platform-Windows%2010%2F11%20x64-0078D4?style=flat-square" />
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26%20(Pure%20Go%20%2F%20CGO__ENABLED%3D0)-00ADD8?style=flat-square" />
  <img alt="License" src="https://img.shields.io/badge/license-MIT-30D158?style=flat-square" />
</p>

> **开发状态说明（Active WIP）**：AirPane 目前处于早期积极迭代阶段（`v0.1-beta`），核心推流、硬件自检、多屏办公/游戏与液态玻璃客制化界面已可用，仍在持续完善手感、稳定性与跨设备体验。欢迎提 Issue 与 PR 一起打磨。

---

## 为什么做 AirPane？

AirPane 专为**家庭 / 工作室局域网（有线 ↔ Wi-Fi）**的高频远程办公与低延迟串流打造，围绕四个第一性原理设计：

1. **极致轻量化 24/7 常驻**：被控端（`airpane-host.exe`）采用纯 Go 系统托盘守护，**零 WebView2 后台常驻**，待机仅占数 MB 内存；打开控制面板时按需拉起临时子进程，关窗即 100% 回收浏览器内存。
2. **真硬件自检 + 物理限幅**：启动时并发 1 帧实测本机硬件编码能力（`NVIDIA NVENC → Intel QuickSync → AMD AMF → MediaFoundation → libx264`），结合被控端显示器真实物理刷新率自动限制并推荐安全帧率与码率，杜绝超限灰屏或误退软编。
3. **端到端超低延迟链路**：
   - 音视频独立 `MediaStream`（`airpane-video` / `airpane-audio`）解耦 + WebRTC `playout-delay (0, 0)` 扩展头，消除 Chromium 强制唇音同步缓冲。
   - NVENC / QSV 强制 `DPB = 1` 零重排、零前瞻推流；办公模式按需帧采集，静态桌面几乎零 GPU 占用。
   - 默认启用 **本地 0ms 硬件光标 + Win32 远端指针形态同步**，鼠标丝滑跟手、无拖影重影。
4. **Apple macOS / VisionOS 液态玻璃与全客制化界面**：
   - 顶部/底部灵动胶囊边缘控制栏（18px 热区 + 可见触发把手 + 延迟防误收）。
   - 性能监控悬浮窗支持**自由拖拽任意位置、四角快贴、0%–100% 透明度（含 0% 纯透明无底文字）、毛玻璃开关、卡片/极简胶囊样式、字号、指标勾选与点击穿透锁定**。
   - 深色液态玻璃 / 浅色纯净磨砂 / OLED 纯黑 3 套主题 + 5 套苹果强调色，偏好自动持久化。

---

## 核心特性

- **多屏 & 跨显卡零拷贝采集**：原生 DXGI COM 枚举多显卡与多显示器，支持跨独显/核显（如 NVIDIA + Intel 混合 5 屏）零拷贝抓屏、`Ctrl+Alt+1~5` 秒切、2D 物理排布小地图与独立副屏弹窗（最小化自动休眠 0% GPU）。
- **办公 & 游戏双场景切换**：
  - **办公模式**：按需增量抓帧、高清晰度 BT.709 色彩、双向文字 + 原图剪贴板同步、`Ctrl+Alt+T` 中文防冲突直打、一键原图截图、拖拽文件流式上传与跨盘符远程浏览下载。
  - **游戏模式**：`Ctrl+Alt+G` 锁鼠原始相对视角 + `WH_KEYBOARD_LL` 系统热键拦截（`Win` / `Alt+Tab` / `Alt+F4`）、WASAPI Loopback 20ms Opus 立体声自动热愈。
- **24/7 无值守常驻能力**：一键配置 Windows 防火墙、高权限计划任务自启（免 UAC 控制管理员窗口 + 崩溃自动拉起）、防系统休眠、单实例前置、Win32 Job Object 零僵尸子进程、局域网 WOL 唤醒。
- **零 CGo 纯 Go 编译**：无需安装 GCC / MinGW / MSVC，一条命令直接产出两个独立绿色 `.exe`。

---

## 快速开始

### 环境要求

- **操作系统**：Windows 10 / 11 (x64)
- **被控端依赖**：本机安装 [FFmpeg](https://ffmpeg.org/)（确保 `ffmpeg.exe` 位于系统 `PATH`、`C:\ffmpeg\bin\` 或与 `airpane-host.exe` 同目录）
- **控制端依赖**：免安装，仅依赖 Windows 10/11 自带的 WebView2 Runtime

### 运行步骤

1. **被控端（需要被远程控制的电脑）**
   - 启动 `dist/airpane-host.exe`。
   - 点击 **「一键配置防火墙」** 与 **「高权限常驻守护」**（可选）。
   - 记下局域网地址与 PIN 码，点击 **「关窗回托盘」** 即可 24 小时低占用待命。
2. **控制端（发起远程控制的电脑）**
   - 直接双击 `dist/airpane-client.exe`，自动扫描并列出同一局域网内的在线被控端。
   - 选中目标主机，填入 PIN 码并按需勾选 **「启动时自动连接上次被控端」** 即可直连。

---

## 常用快捷键

| 快捷键 | 功能说明 |
| :--- | :--- |
| `Ctrl + Alt + 1~5` | 快速切换被控端 1~5 号显示器 |
| `Ctrl + Alt + G` | 进入 / 退出游戏锁鼠模式（原始相对视角） |
| `Ctrl + Alt + T` | 唤出中文防冲突直打输入框 |
| `Ctrl + Alt + S` | 显示 / 隐藏可拖拽自定义性能监控浮窗 |
| `F11` | 切换原生无边框全屏 |
| 拖拽文件到画面 | 局域网满速流式上传至被控端 `桌面\AirPane_Received` |

---

## 从源码编译

需要 Go 1.24+（推荐 Go 1.26），纯 Go 编译无需任何 C 编译器：

```powershell
.\build.ps1
```

编译产物输出至：
- `dist\airpane-host.exe`（被控端）
- `dist\airpane-client.exe`（控制端）

---

## 项目结构

```text
cmd/
  airpane-host/        # 被控端入口（单实例托盘守护 / 临时面板子进程 / headless）
  airpane-client/      # 控制端入口（支持命令行直连与独立副屏弹窗）
internal/
  capture/             # 硬件编码真实探测、多显卡 DXGI/NVENC/QSV/AMF/MF/x264 与 WASAPI Opus 推流
  client/              # WebView2 控制端宿主与 Apple 液态玻璃前端资源 (HTML/CSS/JS)
  discovery/           # 局域网 UDP 自动发现、虚拟网卡过滤与 WOL 魔术包
  host/                # WebRTC 信令/媒体会话、RTP 序列号桥接、剪贴板/光标/文件服务与托盘守护
  protocol/            # 控制端与被控端共享 DTO 与控制消息协议
  transfer/            # 流式文件上传、跨盘符目录浏览与 RFC 5987 中文下载
  winapi/              # 纯 Go Win32 / DXGI COM / WASAPI / 低级键盘钩子 / 剪贴板 / 托盘 / 常驻守护
```

---

## Roadmap（开发路线图）

- [x] NVIDIA NVENC / Intel QuickSync / AMD AMF / MediaFoundation 真实硬件探测与限幅
- [x] 音视频解耦 WebRTC + `playout-delay(0,0)` + 0ms 本地硬件光标与形态同步
- [x] 零 WebView2 常驻被控端守护 + 高权限计划任务自启
- [x] Apple 液态玻璃 UI、灵动胶囊控制栏、全客制化可拖拽透明性能悬浮窗
- [ ] 多主机收藏列表与一键快速切换
- [ ] 自定义快捷键映射与预设导入/导出
- [ ] 虚拟音频静音（远控时自动静音被控端本地扬声器）
- [ ] Windows 服务模式（支持锁屏界面 `Win+L` 远程解锁）
- [ ] 手柄透传（ViGEmBus）与跨平台控制端（macOS / Linux）探索

---

## License

本项目基于 [MIT License](LICENSE) 开源。
