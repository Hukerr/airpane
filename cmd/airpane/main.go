//go:build windows

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"airpane/internal/client"
	"airpane/internal/discovery"
	"airpane/internal/filesui"
	"airpane/internal/host"
	"airpane/internal/hub"
	"airpane/internal/protocol"
	"airpane/internal/updater"
	"airpane/internal/winapi"
)

func initCrashLog() {
	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		return
	}
	dir := filepath.Join(cfgDir, "AirPane")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	path := filepath.Join(dir, "crash.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 1<<20 {
		_ = os.Truncate(path, 0)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	_ = f.Close()
}

func main() {
	// Offline inspection of the final, unmodified binary. This never enters
	// the daemon, acquires its singleton, inspects LAN or changes settings.
	if len(os.Args) == 2 && os.Args[1] == "--verify-update-bundle" {
		if err := updater.VerifyBundle(); err != nil {
			os.Exit(1)
		}
		return
	}
	if handled, err := updater.RunStandbyMaintenance(); handled {
		if err != nil {
			os.Exit(1)
		}
		return
	}
	if handled, err := updater.RunSupervisor(); handled {
		if err != nil {
			os.Exit(1)
		}
		return
	}
	_ = winapi.AsOrdinary(func() error { initCrashLog(); return nil })
	winapi.EnablePerMonitorDPI()

	// Unified multi-role flags (single AirPane.exe powers daemon, Hub UI, remote session, and dual-pane files!)
	hubURL := flag.String("hub", "", "内部参数：启动一体化主工作台子窗口")
	sessionMode := flag.Bool("session", false, "以独立远程桌面会话窗口启动")
	filesMode := flag.Bool("files", false, "以双栏高速文件传输窗口启动")
	headless := flag.Bool("headless", false, "无界面纯命令行被控常驻模式")
	tray := flag.Bool("tray", false, "开机静默隐入系统托盘（0 WebView2 内存常驻）")
	waitPID := flag.Int("wait-pid", 0, "内部参数：更新重启时等待旧进程退出后再接管")
	adminRestart := flag.Int("admin-restart", 0, "内部参数：经被控端本机确认后以管理员身份重启")
	controlMode := flag.String("configure-control", "", "内部参数：配置本机管理员窗口控制")
	controlOwner := flag.Int("control-owner", 0, "内部参数：请求权限切换的本机进程")
	controlSwitch := flag.Bool("control-switch", false, "内部参数：切换本机托盘权限")
	standbyService := flag.Bool("standby-service", false, "Windows 登录前保持唤醒服务")
	standbyOwner := flag.Int("standby-owner", 0, "内部参数：待机服务维护请求")
	standbyConfig := flag.String("configure-standby", "", "安装或移除登录前待机服务")

	// Host daemon overrides
	port := flag.Int("port", 0, "覆盖本机被控监听端口 (默认 9477)")
	pin := flag.String("pin", "", "覆盖本机或目标连接的 PIN 码")
	configPath := flag.String("config", "", "自定义本机配置文件路径")

	// Session / Files launch parameters
	hostAddr := flag.String("host", "", "远端被控端地址，如 192.168.1.100:9477")
	alias := flag.String("name", "", "远端设备显示名称")
	profile := flag.String("profile", "", "初始画面模式 (office 办公超清 / remote 省流流畅 / game 游戏高刷)")
	displayID := flag.Int("display", 1, "初始连接的显示器编号 (1..N)")
	viewOnly := flag.Bool("view-only", false, "以仅观看模式启动（只看屏幕不发送键鼠）")
	privacy := flag.Bool("privacy", false, "连接后自动开启被控端隐私屏（黑屏防窥）")
	popout := flag.Bool("popout", false, "以独立副屏窗口模式启动")
	muted := flag.Bool("muted", false, "初始静音启动")
	remoteDir := flag.String("dir", "", "双栏文件传输的远端初始目录")
	daemonAPI := flag.String("daemon-api", "", "内部参数：主守护进程本地 IPC 地址")
	sessionID := flag.String("session-id", "", "内部参数：远控窗口会话标识")
	retireLegacy := flag.String("retire-legacy", "", "内部参数：确认后退出旧版和移除旧版常驻任务")
	allowNetwork := flag.String("allow-lan-network", "", "内部参数：用户确认的本机网络标识")
	applyFirewallTCP := flag.String("apply-firewall-tcp", "", "内部参数：提权配置本机 TCP 防火墙放行端口")
	applyFirewallUDP := flag.String("apply-firewall-udp", "", "内部参数：提权配置本机 UDP 防火墙放行端口")

	trial, incomingErr := updater.Incoming()
	if incomingErr != nil {
		return
	}
	if trial != nil {
		*tray = trial.Dashboard.Tray
	} else {
		flag.Parse()
	}
	if *controlMode != "" || *controlOwner != 0 {
		n := 2
		if *allowNetwork != "" {
			if *controlMode != "on" || !winapi.ValidControlNetwork(*allowNetwork) {
				os.Exit(1)
			}
			n++
		}
		if flag.NFlag() != n || flag.NArg() != 0 || *controlOwner <= 0 || (*controlMode != "on" && *controlMode != "off") {
			os.Exit(1)
		}
		done, err := hub.ConfigureControlLogin(*controlMode, *controlOwner, *allowNetwork)
		if err != nil {
			code := winapi.ControlFailureExit(err)
			if code == 1 {
				winapi.AdminRestartNotice(err.Error())
			}
			os.Exit(code)
		}
		if !done {
			os.Exit(winapi.ControlDeclined)
		}
		return
	}
	if *controlSwitch && (*waitPID <= 0 || flag.NFlag() != 2 || flag.NArg() != 0) {
		os.Exit(1)
	}
	if *retireLegacy != "" {
		if err := updater.RetireElevated(*retireLegacy); err != nil {
			log.Print(err)
			os.Exit(1)
		}
		return
	}
	if *standbyService {
		if err := winapi.RunStandby(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *standbyConfig == "upgrade" || *standbyOwner != 0 {
		if *standbyConfig != "upgrade" || *standbyOwner <= 0 || flag.NFlag() != 2 || flag.NArg() != 0 || updater.InstallLegacyStandby(*standbyOwner) != nil {
			os.Exit(1)
		}
		return
	}
	if *standbyConfig != "" {
		if err := winapi.ConfigureStandby(*standbyConfig); err != nil {
			log.Fatal(err)
		}
		return
	}

	// Role 0: apply only the specific network the local user approved.
	if *allowNetwork != "" || *applyFirewallTCP != "" || *applyFirewallUDP != "" {
		if err := winapi.ApplyLANAccess(*allowNetwork, *applyFirewallTCP, *applyFirewallUDP); err != nil {
			log.Printf("配置局域网访问失败: %v", err)
			switch {
			case errors.Is(err, winapi.ErrNetworkChanged):
				os.Exit(winapi.NetworkChangedExit)
			case errors.Is(err, winapi.ErrRuleConflict):
				os.Exit(winapi.RuleConflictExit)
			default:
				os.Exit(1)
			}
		}
		return
	}

	// Read secrets passed from daemon via short-lived env vars and immediately clear them from process env
	envPIN := os.Getenv("AIRPANE_SESSION_PIN")
	_ = os.Unsetenv("AIRPANE_SESSION_PIN")
	if *pin == "" && envPIN != "" {
		*pin = envPIN
	}
	hubToken := os.Getenv("AIRPANE_HUB_TOKEN")
	_ = os.Unsetenv("AIRPANE_HUB_TOKEN")
	bridge := os.Getenv("AIRPANE_BRIDGE")
	_ = os.Unsetenv("AIRPANE_BRIDGE")

	// Role 1: Ephemeral Unified Hub Window (exits completely on close -> 100% WebView2 RAM reclaimed!)
	if *hubURL != "" {
		if err := hub.RunHubWindow(*hubURL, hubToken); err != nil {
			log.Fatalf("AirPane 主界面启动失败: %v", err)
		}
		return
	}

	// Role 2: Dedicated Remote Desktop Session Window
	if *sessionMode {
		opts := client.LaunchOptions{
			Bridge:        bridge,
			HostAddr:      *hostAddr,
			PIN:           *pin,
			Alias:         *alias,
			Profile:       *profile,
			DisplayID:     *displayID,
			ViewOnly:      *viewOnly,
			PrivacyScreen: *privacy,
			Popout:        *popout,
			Muted:         *muted,
			AutoConn:      *hostAddr != "",
			DaemonAPIBase: *daemonAPI,
			SessionID:     *sessionID,
			DaemonToken:   hubToken,
		}
		if err := client.Run(opts); err != nil {
			log.Fatalf("AirPane 远控会话启动失败: %v", err)
		}
		return
	}

	// Role 3: Dedicated Dual-Pane Full-Speed LAN File Manager Window
	if *filesMode {
		if bridge == "" {
			base, id, closeBridge, err := hub.StandaloneBridge(context.Background(), *hostAddr, *pin, "")
			if err != nil {
				log.Fatal(err)
			}
			defer closeBridge()
			bridge = base
			if id != "" {
				*pin = "cert:" + id
			}
		}
		opts := filesui.Options{
			Bridge:           bridge,
			HostAddr:         *hostAddr,
			PIN:              *pin,
			RemoteName:       *alias,
			InitialRemoteDir: *remoteDir,
		}
		if err := filesui.Run(opts); err != nil {
			log.Fatalf("AirPane 文件传输窗口启动失败: %v", err)
		}
		return
	}

	// Role 4 (Default): Single-instance lightweight pure-Go daemon + Tray + On-demand Unified Hub
	if *adminRestart != 0 {
		if *configPath != "" || *waitPID != 0 || *headless || *tray || *port != 0 || *pin != "" {
			return
		}
		if !hub.ConfirmAdminRestart(*adminRestart) {
			return
		}
		*waitPID = *adminRestart
	}
	if *waitPID > 0 {
		winapi.WaitForProcessExit(*waitPID, 12*time.Second)
		time.Sleep(250 * time.Millisecond)
	}

	// A preview may be tried by opening the EXE directly. Leave the stable
	// installation intact for rollback. Release builds keep upgrade cleanup.
	preview := strings.Contains(protocol.Version, "-")
	var finishUpgrade func()
	var guard *winapi.SingleInstanceGuard
	if *configPath == "" {
		if trial == nil && updater.SwitchBusy() {
			return
		}
		if trial == nil && !preview && !*controlSwitch && *adminRestart == 0 && !*headless && (!*tray || *waitPID > 0) {
			upgradeGuard, first, err := winapi.AcquireSingleInstance(`Local\AirPaneUpgradePrompt`)
			if err == nil && !first {
				return
			}
			defer upgradeGuard.Release()
			cleanup, proceed := updater.PrepareUpgrade(hub.QuitOldDaemon)
			// A self-update already replaced the old binary. Declining extra
			// cleanup must not leave an unattended machine offline.
			if !proceed && *waitPID == 0 {
				return
			}
			finishUpgrade = func() {
				defer upgradeGuard.Release()
				cleanup.Finish()
			}
		}
		acquired := false
		maxAttempts := 1
		if *waitPID > 0 || finishUpgrade != nil {
			maxAttempts = 4
			if *waitPID > 0 {
				maxAttempts = 25
			}
		}
		for i := 0; i < maxAttempts; i++ {
			guard, acquired, _ = winapi.AcquireSingleInstance("Local\\AirPaneAppSingleton")
			if acquired {
				break
			}
			if i+1 < maxAttempts {
				time.Sleep(200 * time.Millisecond)
			}
		}
		if !acquired {
			if trial != nil {
				return
			}
			// Another AirPane daemon is already running! Focus or reopen its Hub window immediately.
			if !*tray && !*headless {
				winapi.AllowAnyForegroundWindow()
				if hub.WakeExistingDaemon() {
					if finishUpgrade != nil {
						finishUpgrade()
					}
				} else {
					winapi.UpgradeNotice("AirPane 已在后台运行，暂时无法打开窗口。请右键托盘图标，选择“打开 AirPane 主窗口”。")
				}
			}
			return
		}
		defer guard.Release()
	}

	// The updater restarts the EXE with --wait-pid and the old startup flags.
	// Restore the dashboard for this interactive update, not at every logon.
	updatePID := 0
	if !*controlSwitch && *adminRestart == 0 {
		updatePID = *waitPID
	}
	launch := hub.DashboardStart(*tray, *controlSwitch, updatePID)
	if trial == nil && *configPath == "" && *port == 0 && !*headless && *adminRestart == 0 && !*controlSwitch {
		if updater.RecoverInterrupted(*tray, guard.Release) {
			return
		}
	}
	// Child windows and independent test instances never touch updater files.
	if !*controlSwitch && *adminRestart == 0 && *configPath == "" {
		updater.CleanupOldBinary()
	}

	// If the UAC policy later changes, never silently launch the managed
	// desktop and encoders with a full administrator token.
	if (*tray || *controlSwitch || updatePID > 0) && winapi.IsCurrentProcessElevated() {
		exe, exeErr := os.Executable()
		dest, destErr := winapi.ManagedHostPath()
		if exeErr == nil && destErr == nil && strings.EqualFold(exe, dest) {
			if err := winapi.WaitForOrdinaryDesktop(); err != nil {
				winapi.AdminRestartNotice(err.Error())
				return
			}
		}
	}

	cfgStore := host.LoadConfigStore(*configPath)

	if *port > 0 || *pin != "" {
		_ = cfgStore.Update(func(c *host.Config) {
			if *port > 0 {
				c.Port = *port
			}
			if *pin != "" {
				c.PIN = *pin
			}
		})
	}

	srv := host.NewServer(cfgStore)

	if *headless {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		addr, err := srv.Start(ctx)
		if err != nil {
			log.Fatalf("启动 AirPane 无界面模式失败: %v", err)
		}
		cfg := cfgStore.Get()
		fmt.Printf("AirPane 已启动 (无界面轻量化模式 · %.1f MB)\n", winapi.CurrentWorkingSetMB())
		fmt.Printf("监听地址: %s (局域网 IP: %s:%d)\n", addr, discovery.GetBestLANIP(), cfg.Port)
		fmt.Printf("访问 PIN: %s\n", cfg.PIN)
		fmt.Printf("文件接收目录: %s\n", cfg.ReceiveDir)
		<-ctx.Done()
		srv.Stop()
		return
	}

	var relaunchArgs []string
	if *tray {
		relaunchArgs = append(relaunchArgs, "--tray")
	}
	if *port > 0 {
		relaunchArgs = append(relaunchArgs, "--port", strconv.Itoa(*port))
	}
	if *configPath != "" {
		relaunchArgs = append(relaunchArgs, "--config", *configPath)
	}
	life := &hub.Lifecycle{Incoming: trial}
	if err := hub.RunLifecycle(srv, launch, relaunchArgs, finishUpgrade, life); err != nil {
		log.Fatalf("AirPane 启动失败: %v", err)
	}
	if life.Next != nil {
		guard.Release()
		if err := life.Next.Supervise(); err != nil {
			log.Printf("AirPane 自动恢复失败: %v", err)
		}
	}
}
