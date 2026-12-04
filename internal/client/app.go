//go:build windows

package client

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	webview2 "github.com/jchv/go-webview2"

	"airpane/internal/discovery"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

//go:embed assets/*
var clientAssets embed.FS

// Run starts the native Windows AirPane client with slimmed WebView2 flags, low-level hotkey hook,
// native borderless fullscreen, bidirectional text+image clipboard sync, and multi-window spawning.
func Run(opts LaunchOptions) error {
	// Trim unused Edge background features and bypass Windows system proxy for direct LAN WebRTC/HTTP
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--no-proxy-server --disable-extensions --disable-background-networking --disable-component-update --disable-sync "+
			"--disable-features=Translate,OptimizationHints,MediaRouter "+
			"--autoplay-policy=no-user-gesture-required --enable-gpu-rasterization --enable-zero-copy")

	cfgStore := LoadConfigStore()

	subFS, err := fs.Sub(clientAssets, "assets")
	if err != nil {
		return err
	}
	uiLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer uiLn.Close()

	uiMux := http.NewServeMux()
	uiMux.Handle("/", http.FileServer(http.FS(subFS)))
	uiSrv := &http.Server{Handler: uiMux}
	go func() { _ = uiSrv.Serve(uiLn) }()
	defer uiSrv.Close()

	label := opts.Alias
	if label == "" {
		label = opts.HostAddr
	}
	// OS-level window singleton guard: prevent duplicate control windows for the same host (or popout host+display)
	if normHost := normalizeClientAddr(opts.HostAddr); normHost != "" {
		key := "main:" + normHost
		if opts.Popout {
			key = fmt.Sprintf("pop:%s:%d", normHost, max(1, opts.DisplayID))
		}
		if guard, ok, _ := winapi.AcquireSingleInstance("Local\\AirPaneSess_" + winapi.SanitizeMutexKey(key)); !ok {
			if !winapi.FocusWindowByTitleSubstring("AirPane · " + label) {
				winapi.FocusWindowByTitleSubstring("AirPane · " + normHost)
			}
			return nil
		} else if guard != nil {
			defer guard.Release()
		}
	}
	title := "AirPane 控制端 · 局域网极速远控"
	if label != "" {
		title = fmt.Sprintf("AirPane · %s (屏 #%d)", label, max(1, opts.DisplayID))
	}
	winW, winH := uint(1280), uint(800)
	dataPath := filepath.Join(os.TempDir(), "AirPane", "wv2-client-main")
	if opts.Popout || opts.AutoConn {
		if opts.Popout {
			title = fmt.Sprintf("AirPane · %s 独立副屏 #%d", label, max(1, opts.DisplayID))
			winW, winH = 1120, 680
		}
		dataPath = filepath.Join(os.TempDir(), "AirPane", fmt.Sprintf("wv2-sess-%d", os.Getpid()))
		defer winapi.RemoveDirWithRetry(dataPath, 8, 200*time.Millisecond)
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  winW,
			Height: winH,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("初始化 WebView2 失败，请确认 Windows 已安装 Microsoft Edge WebView2 Runtime")
	}
	defer w.Destroy()

	var uiAlive atomic.Bool
	uiAlive.Store(true)
	safeEval := func(js string) {
		if !uiAlive.Load() {
			return
		}
		w.Dispatch(func() {
			if uiAlive.Load() {
				w.Eval(js)
			}
		})
	}

	hwnd := uintptr(w.Window())
	winapi.SetWindowAppIcon(hwnd)
	winapi.SetWindowDarkTitleBar(hwnd, true)
	fsCtrl := &winapi.FullscreenController{}
	clipSync := winapi.NewClipboardSync()

	var connMu sync.RWMutex
	activeHostURL := ""
	activePIN := ""
	httpClient := &http.Client{Timeout: 8 * time.Second, Transport: winapi.NewDirectLANTransport()}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Native Win32 WH_KEYBOARD_LL hook: Win/Alt+Tab/Alt+F4 interception + Ctrl+Alt+G/S/T/1..9 shortcuts
	hook := winapi.StartHotkeyHook(hwnd, winapi.HookCallbacks{
		OnKey: func(k winapi.InterceptedKey) {
			safeEval(fmt.Sprintf("window.__onNativeKey && window.__onNativeKey(%d,%d,%t,%t)", k.VK, k.Scan, k.Down, k.Extended))
		},
		OnToggleGame: func() {
			safeEval("window.__onToggleGameMode && window.__onToggleGameMode()")
		},
		OnToggleStats: func() {
			safeEval("window.__onToggleStats && window.__onToggleStats()")
		},
		OnQuickText: func() {
			safeEval("window.__onQuickText && window.__onQuickText()")
		},
		OnSwitchDisplay: func(displayID int) {
			safeEval(fmt.Sprintf("window.__onSwitchDisplay && window.__onSwitchDisplay(%d)", displayID))
		},
	})
	defer hook.Stop()

	// Watch local clipboard (BOTH text AND screenshot images!) in primary client window only when connected
	if !opts.Popout {
		isConnected := func() bool {
			connMu.RLock()
			ok := activeHostURL != ""
			connMu.RUnlock()
			return ok
		}
		go clipSync.Watch(ctx, isConnected, func(text string) {
			encoded, err := json.Marshal(text)
			if err != nil {
				return
			}
			safeEval(fmt.Sprintf("window.__onLocalClipboard && window.__onLocalClipboard(%s)", string(encoded)))
		}, func(pngBytes []byte) {
			connMu.RLock()
			base, pin := activeHostURL, activePIN
			connMu.RUnlock()
			if base == "" {
				return
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/clipboard/image", bytes.NewReader(pngBytes))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "image/png")
			req.Header.Set("X-AirPane-PIN", pin)
			resp, err := httpClient.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					safeEval(`window.__onClipToast && window.__onClipToast("已同步截图到被控端剪贴板")`)
				}
			}
		})
	}

	_ = w.Bind("clientGetBootstrap", func() map[string]any {
		return map[string]any{
			"config":  cfgStore.Get(),
			"options": opts,
		}
	})
	_ = w.Bind("clientSaveConfig", func(hostAddr, hostMAC, pin string, fps, bitrateKbps, maxHeight int, codec, profile string, hookHotkeys, hardwareCursor, autoConnect bool) error {
		return cfgStore.Save(ClientConfig{
			HostAddr:       hostAddr,
			HostMAC:        hostMAC,
			PIN:            pin,
			FPS:            fps,
			BitrateKbps:    bitrateKbps,
			MaxHeight:      maxHeight,
			Codec:          codec,
			Profile:        profile,
			HookHotkeys:    hookHotkeys,
			HardwareCursor: hardwareCursor,
			AutoConnect:    autoConnect,
		})
	})
	_ = w.Bind("clientWakeHost", func(mac string) error {
		return discovery.SendWakeOnLAN(mac)
	})
	_ = w.Bind("clientSetActiveHost", func(baseURL, pin string) {
		connMu.Lock()
		activeHostURL = baseURL
		activePIN = pin
		connMu.Unlock()
		hook.SetConnected(baseURL != "")
	})
	// Non-blocking LAN scan: runs off the Win32 UI thread so the window never stalls for 900ms!
	_ = w.Bind("clientDiscoverHostsAsync", func() {
		go func() {
			hosts := discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 900*time.Millisecond)
			if hosts == nil {
				hosts = []protocol.DiscoveryPacket{}
			}
			b, err := json.Marshal(hosts)
			if err != nil {
				return
			}
			safeEval(fmt.Sprintf("window.__onDiscoveredHosts && window.__onDiscoveredHosts(%s)", string(b)))
		}()
	})
	_ = w.Bind("clientSetHookEnabled", func(enabled bool) {
		hook.SetEnabled(enabled)
	})
	_ = w.Bind("clientSetGameMode", func(on bool) {
		hook.SetGameMode(on)
	})
	_ = w.Bind("clientToggleFullscreen", func() bool {
		// go-webview2 invokes Bind callbacks synchronously on the Win32 UI thread;
		// calling Toggle directly avoids a UI-thread Dispatch deadlock!
		return fsCtrl.Toggle(hwnd)
	})
	_ = w.Bind("clientSetTitle", func(t string) {
		w.SetTitle(t)
	})
	_ = w.Bind("clientSetDarkChrome", func(dark bool) {
		winapi.SetWindowDarkTitleBar(hwnd, dark)
	})
	_ = w.Bind("clientCloseWindow", func() {
		w.Terminate()
	})
	_ = w.Bind("clientOpenDualFiles", func(hostAddr, pin, alias string) error {
		if opts.DaemonAPIBase != "" {
			if err := postDaemonJSON(httpClient, opts.DaemonAPIBase+"/api/hub/launch-files", map[string]any{
				"addr":  hostAddr,
				"pin":   pin,
				"alias": alias,
				"dir":   "desktop",
			}); err == nil {
				return nil
			}
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(exe,
			"--files",
			"--host", hostAddr,
			"--pin", pin,
			"--name", alias,
		)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	})
	_ = w.Bind("clientApplyClipboard", func(text string) error {
		return clipSync.ApplyRemote(text)
	})
	_ = w.Bind("clientPullClipboardImage", func(baseURL, pin string) {
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/clipboard/image", nil)
			if err != nil {
				return
			}
			req.Header.Set("X-AirPane-PIN", pin)
			resp, err := httpClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
			if err != nil {
				return
			}
			if clipSync.ApplyRemoteImage(data) == nil {
				safeEval(`window.__onClipToast && window.__onClipToast("已同步被控端截图到控制端剪贴板")`)
			}
		}()
	})
	// Offload heavy 4K PNG->CF_DIB conversion off the Win32 UI thread so screenshots never stutter video!
	_ = w.Bind("clientWriteClipboardImageBase64", func(dataURL, successMsg string) {
		go func() {
			if idx := strings.Index(dataURL, ","); idx >= 0 {
				dataURL = dataURL[idx+1:]
			}
			pngBytes, err := base64.StdEncoding.DecodeString(dataURL)
			if err != nil {
				msg, _ := json.Marshal("截图解码失败: " + err.Error())
				safeEval(fmt.Sprintf("window.__onClipToast && window.__onClipToast(%s)", string(msg)))
				return
			}
			if err := clipSync.ApplyRemoteImage(pngBytes); err != nil {
				msg, _ := json.Marshal("写入剪贴板失败: " + err.Error())
				safeEval(fmt.Sprintf("window.__onClipToast && window.__onClipToast(%s)", string(msg)))
				return
			}
			if successMsg == "" {
				successMsg = "已截取原图到控制端剪贴板 (可直接 Ctrl+V)"
			}
			msg, _ := json.Marshal(successMsg)
			safeEval(fmt.Sprintf("window.__onClipToast && window.__onClipToast(%s)", string(msg)))
		}()
	})
	_ = w.Bind("clientOpenMonitorWindow", func(hostAddr, pin string, displayID int) error {
		if opts.DaemonAPIBase != "" {
			if err := postDaemonJSON(httpClient, opts.DaemonAPIBase+"/api/hub/launch-session", map[string]any{
				"addr":       hostAddr,
				"pin":        pin,
				"alias":      opts.Alias,
				"display_id": displayID,
				"popout":     true,
				"muted":      true,
			}); err == nil {
				return nil
			}
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(exe,
			"--session",
			"--host", hostAddr,
			"--pin", pin,
			"--display", strconv.Itoa(displayID),
			"--popout",
			"--muted",
		)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	})

	w.Navigate("http://" + uiLn.Addr().String() + "/")
	w.Run()
	uiAlive.Store(false)
	return nil
}

func normalizeClientAddr(raw string) string {
	a := strings.TrimSpace(raw)
	a = strings.TrimPrefix(a, "http://")
	a = strings.TrimPrefix(a, "https://")
	a = strings.TrimRight(a, "/")
	if a == "" {
		return ""
	}
	if !strings.Contains(a, ":") {
		a = fmt.Sprintf("%s:%d", a, protocol.DefaultHTTPPort)
	}
	return strings.ToLower(a)
}

func postDaemonJSON(cli *http.Client, endpoint string, body map[string]any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("daemon HTTP %d", resp.StatusCode)
	}
	return nil
}
