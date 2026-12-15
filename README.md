# AirPane

<p align="center">
  <strong>Windows 多屏远程桌面 · 局域网优先 · 支持异地连接和双栏文件传输</strong>
</p>

<p align="center">
  <img alt="Status" src="https://img.shields.io/badge/status-v1.0.0-0A84FF?style=flat-square" />
  <img alt="Platform" src="https://img.shields.io/badge/platform-Windows%2010%2F11%20x64-0078D4?style=flat-square" />
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26%20(Pure%20Go%20%2F%20CGO__ENABLED%3D0)-00ADD8?style=flat-square" />
  <img alt="License" src="https://img.shields.io/badge/license-MIT-30D158?style=flat-square" />
</p>

## 第一次连接

两台 Windows 10/11 x64 电脑都使用 **AirPane v1.0.0**。新版本会读取原来的设备、别名和收藏。升级时先退出旧版托盘进程，避免旧进程继续占用端口。早期版本使用的明文远程接口需要双端升级。

1. **准备被控电脑**。如果左下角显示「安装桌面组件」，点进去选择「下载安装」。程序会校验 FFmpeg 安装包并在当前用户目录安装。也可以把 `ffmpeg.exe` 放到 `AirPane.exe` 旁边，再点「设置 → 关于 → 重新检测」。仅控制别的电脑或传文件时可省略这一步。
2. **同一个局域网**。在另一台电脑的「我的设备」中选中目标，选择「进入桌面」「观看模式」「隐私屏」或「文件传输」。第一次连接时输入被控电脑左下角「本机 PIN」显示的验证码。设备列表可按名称、别名或地址搜索。手动输入地址的入口在「连接新电脑」。
3. **异地使用**。两台电脑已有可达的 VPN、IPv6 或配置了个人中继时，在被控电脑点「连接新电脑 → 复制一次性配对码」，粘贴到控制端。双方没有可用的网络路径时，可以选择「复制组网连接码」，粘贴后点「开通异地连接」。首次使用组网功能会下载独立组件并请求创建虚拟网卡的权限。
4. **以后使用**。双击已配对的电脑。AirPane 优先尝试局域网，掉线后重新检查备用地址并定期重新发现设备。状态栏在收到画面且控制通道就绪后显示「远控中」或「观看中」。

## 设备授权

- 每台电脑用独立密钥标识。一次性配对码会绑定对方的公钥，10 分钟内可使用一次，重新生成会使之前的授权码失效。使用地址和 PIN 配对时，首次连接从目标地址获取身份。优先通过可信渠道传递一次性配对码。
- 在被控电脑的「设置 → 安全」查看授权列表和本机指纹。撤销某台电脑会断开它的桌面会话，并拒绝后续请求。只允许自己临时发出的配对码时，开启「仅用一次性配对码新增授权」。更改本机 PIN 和撤销设备授权是两个独立操作。
- 组网连接码包含网络凭据，应当保密。默认附带的设备授权有 10 分钟有效期，组网凭据的有效期由网络设置决定。内置组网一次使用一个网络，多台电脑可加入同一个网络。跨多个独立网络时可选个人中继，按电脑保存各自的中继地址和授权。
- 新版之间的信令、预览、文件、剪贴板图片通过双向 TLS 传输。WebRTC 负责桌面音视频和控制。设备身份位于 `%APPDATA%\AirPane\host.json.identity`，请勿分享该目录或把它复制到另一台电脑。

## 重启与锁屏

「设置 → 常规 → 登录 Windows 后自动启动」通过当前用户的计划任务恢复 AirPane。「登录前保持唤醒」是另外一个可选开关，使用低权限 Windows 服务，在下次开机等待登录期间防止电脑休眠。关闭开关会移除该服务。

AirPane 的桌面采集在用户登录后运行。Windows 锁屏时，远控窗口会等待系统解锁。需要远程完成系统登录时，对方电脑须已开启 Windows 远程桌面，且系统版本支持作为远程桌面主机。可在已保存设备的「更多 → 打开 Windows 登录」中调用系统客户端，使用 Windows 账户进行验证。此入口需要局域网或 VPN 等直接可达的地址，个人中继仅承载 AirPane 通信。

## 个人异地中继（可选）

中继可部署在有公网 IPv4 的 Windows 或 Linux x64 服务器。局域网、已有 VPN 和内置组网均可独立使用。使用中继时，服务器承担信令和经它转发的数据流量，音视频会尝试点对点连接，必要时使用 TURN。

1. 从 `dist` 选用 `AirPaneRelay-windows-amd64.exe` 或 `AirPaneRelay-linux-amd64`。默认信令和 TURN 使用 TCP 9480、9481 及 UDP 9480，媒体分配使用 UDP 49000–49100。请按实际网络配置放行这些端口。
2. 以普通用户在独立目录内运行，下例中的地址需要替换为服务器实际的公网 IPv4。Linux 版本首次运行前需要给文件添加执行权限。

```sh
chmod +x ./AirPaneRelay-linux-amd64
./AirPaneRelay-linux-amd64 --public-ip 203.0.113.10
```

```powershell
.\AirPaneRelay-windows-amd64.exe --public-ip 203.0.113.10
```

3. 在被控电脑「设置 → 常规 → 个人异地中继」中填写程序输出的地址和指纹，注册密钥取自服务器的 `airpane-data/registration.key`。保存时会检查服务器身份和密钥。开启「仅允许局域网与虚拟组网接入」会暂停个人中继。
4. 保持中继运行。重新复制一次性配对码给自己的控制端，控制端即可记住此中继。服务器的 `airpane-data` 目录包含私钥，重新部署时应保留并保护该目录。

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

执行 `.\build.ps1 -IncludeRelay` 可同时构建 Windows 与 Linux x64 中继。桌面程序输出至 `dist\AirPane.exe`（支持 `--tray` / `--headless` / `--session` / `--files` 等多角色参数）。

---

## 项目结构

```text
cmd/airpane-relay/     # 可选的个人中继与 TURN 服务器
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
  peer/                # 设备身份、授权、双向 TLS 与个人中继
  protocol/            # 共享 DTO 与控制消息协议
  winapi/              # 纯 Go Win32：免采集隐私屏 / DXGI COM / WASAPI / 快捷键钩子 / 剪贴板 / 托盘 / 快捷方式
```

---

## License & 开源致谢

本项目基于 [MIT License](LICENSE) 开源。

- 内置「跨网组网」能力由开源项目 [EasyTier](https://github.com/EasyTier/EasyTier)（LGPL-3.0）驱动：AirPane **不打包或静态链接** EasyTier 代码，仅在用户主动开启时按需从 EasyTier 官方 Releases 下载原版压缩包（或由用户本地导入），并以独立子进程方式运行。
