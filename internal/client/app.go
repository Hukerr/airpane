//go:build windows

package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	webview2 "github.com/jchv/go-webview2"

	"airpane/internal/discovery"
	"airpane/internal/hub"
	"airpane/internal/protocol"
	"airpane/internal/ui"
	"airpane/internal/winapi"
)

//go:embed assets/*
var clientAssets embed.FS

// Run starts the native Windows AirPane client with slimmed WebView2 flags, low-level hotkey hook,
// native borderless fullscreen, bidirectional text+image clipboard sync, and multi-window spawning.
func Run(opts LaunchOptions) error {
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
	clipSync := winapi.NewClipboardSync()
	screenshotToken := rand.Text()
	uiMux.HandleFunc("POST /api/screenshot", screenshotHandler(uiLn.Addr().String(), screenshotToken, clipSync.ApplyRemoteImage))
	managed := opts.SessionID != "" && opts.DaemonAPIBase != "" && opts.DaemonToken != ""
	if managed {
		if err := registerSessionProxy(uiMux, uiLn.Addr().String(), opts); err != nil {
			return err
		}
	} else if opts.Bridge == "" {
		var directMu sync.Mutex
		var closeDirect func()
		defer func() {
			directMu.Lock()
			defer directMu.Unlock()
			if closeDirect != nil {
				closeDirect()
			}
		}()
		uiMux.HandleFunc("POST /api/direct", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Addr, PIN string
				PeerID    string `json:"peer_id"`
			}
			if r.Host != uiLn.Addr().String() || r.Header.Get("Origin") != "http://"+r.Host || json.NewDecoder(r.Body).Decode(&req) != nil {
				http.Error(w, "invalid direct request", http.StatusForbidden)
				return
			}
			directMu.Lock()
			defer directMu.Unlock()
			base, id, closeBridge, err := hub.StandaloneBridge(r.Context(), req.Addr, req.PIN, req.PeerID)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if closeDirect != nil {
				closeDirect()
			}
			closeDirect = closeBridge
			_ = json.NewEncoder(w).Encode(map[string]string{"bridge": base, "peer_id": id})
		})
	}
	uiMux.Handle("/", ui.Assets(subFS))
	uiSrv := &http.Server{Handler: uiMux}
	go func() { _ = uiSrv.Serve(uiLn) }()
	defer uiSrv.Close()

	label := opts.Alias
	if label == "" {
		label = opts.HostAddr
	}
	// OS-level window singleton guard: prevent duplicate control windows for the same host (or popout host+display)
	var sessGuard *winapi.SingleInstanceGuard
	if normHost := normalizeClientAddr(opts.HostAddr); normHost != "" {
		key := "main:" + normHost
		if opts.Popout {
			key = fmt.Sprintf("pop:%s:%d", normHost, max(1, opts.DisplayID))
		}
		if guard, ok, _ := winapi.AcquireSingleInstance("Local\\AirPaneSess_" + winapi.SanitizeMutexKey(key)); !ok {
			if opts.Popout {
				if !winapi.FocusWindowByTitleSubstring(fmt.Sprintf("独立副屏 #%d", max(1, opts.DisplayID))) {
					winapi.FocusWindowByTitleSubstring("AirPane · " + label)
				}
			} else if !winapi.FocusWindowByTitleSubstring("AirPane · " + label) {
				winapi.FocusWindowByTitleSubstring("AirPane · " + normHost)
			}
			return nil
		} else {
			sessGuard = guard
		}
	}
	title := "AirPane 控制端 · 超低延迟远程桌面"
	if label != "" {
		title = fmt.Sprintf("AirPane · %s (屏 #%d)", label, max(1, opts.DisplayID))
	}
	winW, winH := uint(1280), uint(800)
	if opts.Popout {
		title = fmt.Sprintf("AirPane · %s 独立副屏 #%d", label, max(1, opts.DisplayID))
		winW, winH = 1120, 680
	}
	dataPath, cleanupWebView := winapi.ConfigureWebView()
	defer cleanupWebView()
	if sessGuard != nil {
		defer sessGuard.Release()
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

	var uiMu sync.RWMutex
	uiAlive := true
	safeEval := func(js string) {
		uiMu.RLock()
		defer uiMu.RUnlock()
		if !uiAlive {
			return
		}
		w.Dispatch(func() {
			uiMu.RLock()
			alive := uiAlive
			uiMu.RUnlock()
			if alive {
				w.Eval(js)
			}
		})
	}

	hwnd := uintptr(w.Window())
	winapi.SetWindowAppIcon(hwnd)
	winapi.SetWindowDarkTitleBar(hwnd, true)
	_, _, minW, minH, _, _ := winapi.ComputeWindowBounds(hwnd, int(winW), int(winH), 720, 480, 0, 0)
	w.SetSize(minW, minH, webview2.HintMin)
	fsCtrl := &winapi.FullscreenController{}
	winapi.EnableFramelessChrome(hwnd, fsCtrl, func(maximized bool) {
		safeEval(fmt.Sprintf("window.__onWindowState && window.__onWindowState(%t,%t)", maximized, fsCtrl.IsFullscreen()))
	})
	releaseTimer := winapi.AcquireHighResTimer()
	defer func() { releaseTimer() }()
	winapi.ObserveMinimized(hwnd, func(minimized bool) {
		if minimized {
			releaseTimer()
		} else {
			releaseTimer = winapi.AcquireHighResTimer()
		}
		safeEval(fmt.Sprintf("window.__onMinimized?.(%t)", minimized))
	})
	var draft winapi.ClipboardDraft
	defer draft.Close()

	var connMu sync.RWMutex
	activeHostURL := ""
	activePIN := ""
	var viewOnlyFlag atomic.Bool
	viewOnlyFlag.Store(opts.ViewOnly)
	httpClient := &http.Client{Timeout: 12 * time.Second, Transport: winapi.NewDirectLANTransport()}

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
			if viewOnlyFlag.Load() {
				return false
			}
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
			"version":          protocol.Version,
			"config":           cfgStore.Get(),
			"options":          opts,
			"managed":          managed,
			"screenshot_token": screenshotToken,
			"prefs":            protocol.LoadUIPrefs(),
			"maximized":        winapi.IsWindowMaximized(hwnd),
			"minimized":        winapi.IsMinimized(hwnd),
			"fullscreen":       fsCtrl.IsFullscreen(),
			"refresh_rate":     winapi.WindowRefreshRate(hwnd),
		}
	})
	_ = w.Bind("clientSaveUIPrefs", func(patchJSON string) map[string]any {
		var patch map[string]any
		if err := json.Unmarshal([]byte(patchJSON), &patch); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		p, err := protocol.PatchUIPrefs(patch)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error(), "prefs": p}
		}
		return map[string]any{"ok": true, "prefs": p}
	})
	_ = w.Bind("clientSetViewOnly", func(on bool) {
		viewOnlyFlag.Store(on)
	})
	_ = w.Bind("clientSyncDevicePIN", func(hostAddr, newPIN string) {
		if opts.DaemonAPIBase == "" || strings.TrimSpace(hostAddr) == "" {
			return
		}
		go func() {
			_ = postDaemonJSON(httpClient, opts.DaemonAPIBase+"/api/hub/devices/save", opts.DaemonToken, map[string]any{
				"addr": normalizeClientAddr(hostAddr),
				"pin":  strings.TrimSpace(newPIN),
			})
		}()
	})
	_ = w.Bind("clientSaveConfig", func(hostAddr, hostMAC, peerID string, fps, bitrateKbps, maxHeight int, codec, profile string, hookHotkeys, hardwareCursor, autoConnect, autoPreset bool) error {
		return cfgStore.Save(ClientConfig{
			HostAddr:       hostAddr,
			HostMAC:        hostMAC,
			PeerID:         peerID,
			FPS:            fps,
			BitrateKbps:    bitrateKbps,
			MaxHeight:      maxHeight,
			Codec:          codec,
			Profile:        profile,
			HookHotkeys:    hookHotkeys,
			HardwareCursor: hardwareCursor,
			AutoConnect:    autoConnect,
			AutoPreset:     autoPreset,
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
			local := discovery.GetAllLANIPs()
			hosts = slices.DeleteFunc(hosts, func(h protocol.DiscoveryPacket) bool {
				return slices.Contains(local, h.IP)
			})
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
		isFS := fsCtrl.Toggle(hwnd)
		safeEval(fmt.Sprintf("window.__onWindowState && window.__onWindowState(%t,%t)", winapi.IsWindowMaximized(hwnd), isFS))
		return isFS
	})
	_ = w.Bind("clientWindowMinimize", func() {
		winapi.MinimizeWindow(hwnd)
	})
	_ = w.Bind("clientWindowToggleMaximize", func() bool {
		if fsCtrl.IsFullscreen() {
			isFS := fsCtrl.Toggle(hwnd)
			isMax := winapi.IsWindowMaximized(hwnd)
			safeEval(fmt.Sprintf("window.__onWindowState && window.__onWindowState(%t,%t)", isMax, isFS))
			return isMax
		}
		isMax := winapi.ToggleMaximizeWindow(hwnd)
		safeEval(fmt.Sprintf("window.__onWindowState && window.__onWindowState(%t,%t)", isMax, false))
		return isMax
	})
	_ = w.Bind("clientWindowDrag", func() {
		if fsCtrl.IsFullscreen() {
			return
		}
		winapi.StartWindowDrag(hwnd)
	})
	_ = w.Bind("clientWindowResize", func(edge string) {
		if fsCtrl.IsFullscreen() {
			return
		}
		winapi.StartWindowResize(hwnd, edge)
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
		go func() {
			if opts.DaemonAPIBase != "" {
				if err := postDaemonJSON(httpClient, opts.DaemonAPIBase+"/api/hub/launch-files", opts.DaemonToken, map[string]any{
					"addr":  hostAddr,
					"pin":   pin,
					"alias": alias,
					"dir":   "desktop",
				}); err == nil {
					return
				}
			}
			exe, err := os.Executable()
			if err != nil {
				return
			}
			cmd := exec.Command(exe,
				"--files",
				"--host", hostAddr,
				"--name", alias,
			)
			cmd.Env = append(os.Environ(), "AIRPANE_SESSION_PIN="+pin)
			if err := cmd.Start(); err == nil {
				go func() { _ = cmd.Wait() }()
			}
		}()
		return nil
	})
	_ = w.Bind("clientSetLocalInput", func(active bool) error {
		err := draft.SetActive(active)
		if !active || err == nil {
			hook.SetLocalInput(active)
		}
		return err
	})
	_ = w.Bind("clientCopySessionText", func(text string) error {
		if text == "" || len(text) > protocol.MaxSessionTextBytes || strings.ContainsRune(text, 0) {
			return fmt.Errorf("请检查要复制的文字")
		}
		return clipSync.CopyForSession(text)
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
			if clipSync.ApplyRemoteImage(io.LimitReader(resp.Body, winapi.MaxClipboardPNG)) == nil {
				safeEval(`window.__onClipToast && window.__onClipToast("已同步被控端截图到控制端剪贴板")`)
			}
		}()
	})
	_ = w.Bind("clientOpenMonitorWindow", func(hostAddr, pin string, displayID int) error {
		go func() {
			if opts.DaemonAPIBase != "" {
				if err := postDaemonJSON(httpClient, opts.DaemonAPIBase+"/api/hub/launch-session", opts.DaemonToken, map[string]any{
					"addr":       hostAddr,
					"pin":        pin,
					"alias":      opts.Alias,
					"display_id": displayID,
					"popout":     true,
					"muted":      true,
				}); err == nil {
					return
				}
			}
			exe, err := os.Executable()
			if err != nil {
				return
			}
			cmd := exec.Command(exe,
				"--session",
				"--host", hostAddr,
				"--display", strconv.Itoa(displayID),
				"--popout",
				"--muted",
			)
			cmd.Env = append(os.Environ(), "AIRPANE_SESSION_PIN="+pin)
			if err := cmd.Start(); err == nil {
				go func() { _ = cmd.Wait() }()
			}
		}()
		return nil
	})

	w.Navigate("http://" + uiLn.Addr().String() + "/")
	w.Run()
	// Stop all JS dispatches BEFORE destroying WebView2 so background goroutines can never race w.Destroy()
	uiMu.Lock()
	uiAlive = false
	uiMu.Unlock()
	w.Destroy()
	return nil
}

// Receive canvas blobs on the existing window-local UI server. A per-window
// capability from the native binding keeps the clipboard private to this view.
func screenshotHandler(host, token string, apply func(io.Reader) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Host != host || r.Header.Get("Origin") != "http://"+host ||
			token == "" || r.Header.Get("X-AirPane-Screenshot") != token {
			http.Error(w, "无法验证截图请求", http.StatusForbidden)
			return
		}
		if r.Header.Get("Content-Type") != "image/png" {
			http.Error(w, "截图格式不受支持", http.StatusUnsupportedMediaType)
			return
		}
		// Local captures never go through the 16 MiB LAN clipboard path.
		const maxLocalPNG = 65 << 20
		if r.ContentLength > maxLocalPNG {
			http.Error(w, "截图过大", http.StatusRequestEntityTooLarge)
			return
		}
		if err := apply(http.MaxBytesReader(w, r.Body, maxLocalPNG)); err != nil {
			http.Error(w, "写入剪贴板失败，请重试", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func normalizeClientAddr(raw string) string {
	return protocol.NormalizeHostAddr(raw)
}

// Let the session window resolve its own device without exposing daemon
// credentials to the page or blocking the Win32 UI thread on network probes.
func registerSessionProxy(mux *http.ServeMux, expectedHost string, opts LaunchOptions) error {
	target, err := url.Parse(opts.DaemonAPIBase)
	if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" {
		return fmt.Errorf("本地会话管理地址无效")
	}
	proxy := &httputil.ReverseProxy{
		Transport: winapi.NewDirectLANTransport(),
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.URL.Path = "/api/hub/session/" + r.In.PathValue("action")
			r.Out.URL.RawPath = ""
			r.Out.Header.Set("X-AirPane-Hub-Token", opts.DaemonToken)
			r.Out.Header.Set("X-AirPane-Session", opts.SessionID)
		},
	}
	mux.HandleFunc("POST /api/session/{action}", func(w http.ResponseWriter, r *http.Request) {
		action := r.PathValue("action")
		if (action != "status" && action != "resolve") || r.Host != expectedHost || r.Header.Get("Origin") != "http://"+expectedHost {
			http.Error(w, "invalid session request", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	return nil
}

func postDaemonJSON(cli *http.Client, endpoint, token string, body map[string]any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-AirPane-Hub-Token", token)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("daemon HTTP %d", resp.StatusCode)
	}
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err == nil && !res.OK {
		if res.Error != "" {
			return fmt.Errorf("daemon rejected: %s", res.Error)
		}
		return fmt.Errorf("daemon returned ok=false")
	}
	return nil
}
