//go:build windows

package host

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	webview2 "github.com/jchv/go-webview2"

	"airpane/internal/capture"
	"airpane/internal/winapi"
)

//go:embed assets/host.html
var hostAssets embed.FS

// RunDaemon starts the ultra-lightweight (~15MB RAM, 0 WebView2 processes) host daemon
// with a persistent native Win32 system tray icon. Opening the dashboard spawns an
// ephemeral WebView2 child process whose memory is 100% reclaimed by Windows upon close!
func RunDaemon(srv *Server, startInTray bool) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := srv.Start(ctx); err != nil {
		return err
	}
	defer srv.Stop()

	// Localhost-only control API for the ephemeral dashboard UI child process
	panelToken := uuid.NewString()
	uiLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer uiLn.Close()

	quitCh := make(chan struct{})
	var quitOnce sync.Once
	triggerQuit := func() {
		quitOnce.Do(func() { close(quitCh) })
	}

	var uiMu sync.Mutex
	var uiCmd *exec.Cmd

	openPanel := func() {
		uiMu.Lock()
		if uiCmd != nil && uiCmd.Process != nil {
			pid := uiCmd.Process.Pid
			uiMu.Unlock()
			winapi.FocusWindowByPID(pid)
			return
		}
		exePath, err := os.Executable()
		if err != nil {
			uiMu.Unlock()
			return
		}
		panelURL := fmt.Sprintf("http://%s/?token=%s", uiLn.Addr().String(), panelToken)
		cmd := exec.Command(exePath, "--ui-panel", panelURL)
		if err := cmd.Start(); err != nil {
			uiMu.Unlock()
			return
		}
		capture.AssignChildProcess(cmd)
		uiCmd = cmd
		uiMu.Unlock()

		go func() {
			_ = cmd.Wait()
			uiMu.Lock()
			if uiCmd == cmd {
				uiCmd = nil
			}
			uiMu.Unlock()
		}()
	}

	closePanel := func() {
		uiMu.Lock()
		cmd := uiCmd
		uiCmd = nil
		uiMu.Unlock()
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	defer closePanel()

	authPanel := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			tok := r.Header.Get("X-Panel-Token")
			if tok == "" {
				tok = r.URL.Query().Get("token")
			}
			if tok != panelToken {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}

	uiMux := http.NewServeMux()
	uiMux.HandleFunc("/", authPanel(func(w http.ResponseWriter, r *http.Request) {
		data, _ := hostAssets.ReadFile("assets/host.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	}))
	uiMux.HandleFunc("/panel/state", authPanel(func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("force") == "1"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(srv.Snapshot(force))
	}))
	uiMux.HandleFunc("/panel/save", authPanel(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			PIN          string `json:"pin"`
			AllowControl bool   `json:"allow_control"`
			AudioEnabled bool   `json:"audio_enabled"`
			PreventSleep bool   `json:"prevent_sleep"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = srv.UpdateConfig(body.PIN, body.AllowControl, body.AudioEnabled, body.PreventSleep, "")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	uiMux.HandleFunc("/panel/autostart", authPanel(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enable bool `json:"enable"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		err := winapi.SetAutostart(body.Enable)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": err == nil})
	}))
	uiMux.HandleFunc("/panel/elevated-task", authPanel(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enable bool `json:"enable"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		err := winapi.RequestInstallElevatedTask(body.Enable)
		srv.InvalidateTaskCache()
		msg := "已弹出管理员授权，确认后即注册为开机高权限静默常驻 + 异常自动拉起"
		if !body.Enable {
			msg = "已请求卸载高权限常驻计划任务"
		}
		if err != nil {
			msg = "操作失败: " + err.Error()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": err == nil, "msg": msg})
	}))
	uiMux.HandleFunc("/panel/copy", authPanel(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = winapi.WriteClipboardText(body.Text)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	uiMux.HandleFunc("/panel/open-recv", authPanel(func(w http.ResponseWriter, r *http.Request) {
		dir := srv.TransferManager().GetReceiveDir()
		_ = os.MkdirAll(dir, 0o755)
		cmd := exec.Command("explorer.exe", dir)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	uiMux.HandleFunc("/panel/disconnect", authPanel(func(w http.ResponseWriter, r *http.Request) {
		srv.DisconnectAll()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	uiMux.HandleFunc("/panel/firewall", authPanel(func(w http.ResponseWriter, r *http.Request) {
		cfg := srv.ConfigStore().Get()
		exePath, _ := os.Executable()
		safeExe := strings.ReplaceAll(exePath, "'", "''")
		psScript := fmt.Sprintf(
			`Get-NetConnectionProfile | Where-Object { $_.InterfaceAlias -notlike '*tun*' -and $_.InterfaceAlias -notlike '*vEthernet*' } | Set-NetConnectionProfile -NetworkCategory Private -ErrorAction SilentlyContinue; `+
				`Remove-NetFirewallRule -DisplayName 'AirPane Host*' -ErrorAction SilentlyContinue; `+
				`New-NetFirewallRule -DisplayName 'AirPane Host TCP' -Direction Inbound -Protocol TCP -LocalPort %d -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null; `+
				`New-NetFirewallRule -DisplayName 'AirPane Host UDP Discover' -Direction Inbound -Protocol UDP -LocalPort %d -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null; `+
				`New-NetFirewallRule -DisplayName 'AirPane Host WebRTC' -Direction Inbound -Program '%s' -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null`,
			srv.activePort(), cfg.DiscoverPort, safeExe,
		)
		msg := "已请求管理员权限放行防火墙并设为专用网络"
		if err := winapi.RunElevatedPowerShell(psScript); err != nil {
			msg = "启动提权脚本失败: " + err.Error()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"msg": msg})
	}))
	uiMux.HandleFunc("/panel/quit", authPanel(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		go triggerQuit()
	}))

	uiSrv := &http.Server{Handler: uiMux}
	go func() { _ = uiSrv.Serve(uiLn) }()
	defer uiSrv.Close()

	srv.SetOnShowPanel(openPanel)

	lastTipIP := srv.getLANIPCached(false)
	tray := winapi.StartSystemTray(winapi.TrayCallbacks{
		Tooltip: fmt.Sprintf("AirPane Host · %s:%d (后台轻量化运行)", lastTipIP, srv.activePort()),
		OnOpen:  openPanel,
		OnCopy: func() {
			_ = winapi.WriteClipboardText(fmt.Sprintf("%s:%d", srv.getLANIPCached(false), srv.activePort()))
		},
		OnQuit: triggerQuit,
	})
	defer tray.Stop()

	// Keep tray tooltip accurate if DHCP assigns or renews LAN IP after boot
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ip := srv.getLANIPCached(false)
				if ip != "" && ip != lastTipIP {
					lastTipIP = ip
					tray.UpdateTooltip(fmt.Sprintf("AirPane Host · %s:%d (后台轻量化运行)", ip, srv.activePort()))
				}
			}
		}
	}()

	if !startInTray {
		openPanel()
	}

	<-quitCh
	closePanel()
	return nil
}

// RunUIPanelChild runs ONLY the temporary dashboard window in a short-lived child process.
// Closing the window exits this process so Windows reclaims 100% of WebView2 RAM!
func RunUIPanelChild(panelURL string) error {
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--disable-extensions --disable-background-networking --disable-component-update --disable-sync --disable-features=Translate,OptimizationHints,MediaRouter")
	dataPath := filepath.Join(os.TempDir(), "AirPane", "wv2-host-panel")
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  "AirPane 被控端 · 关窗即释放界面内存",
			Width:  860,
			Height: 650,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("初始化 WebView2 失败")
	}
	defer w.Destroy()

	_ = w.Bind("panelCloseWindow", func() {
		w.Terminate()
	})

	w.Navigate(panelURL)
	w.Run()
	return nil
}
