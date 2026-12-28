//go:build windows

package filesui

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	webview2 "github.com/jchv/go-webview2"

	"airpane/internal/host"
	"airpane/internal/protocol"
	"airpane/internal/ui"
	"airpane/internal/winapi"
)

//go:embed assets/*
var uiAssets embed.FS

// Options configures the dual-pane file transfer window.
type Options struct {
	Bridge           string
	HostAddr         string
	PIN              string
	RemoteName       string
	InitialRemoteDir string
}

// Run opens the native WebView2 dual-pane LAN file manager window.
func Run(opts Options) error {
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--no-proxy-server --disable-background-networking --disable-sync --disable-extensions --disable-component-update "+
			"--no-first-run --no-default-browser-check --disable-features=Translate,OptimizationHints,MediaRouter")

	subFS, err := fs.Sub(uiAssets, "assets")
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	srv := &http.Server{Handler: ui.Assets(subFS)}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	remoteName := opts.RemoteName
	if remoteName == "" {
		remoteName = opts.HostAddr
	}
	localName := host.SavedDisplayName()

	// OS-level singleton guard: strictly at most 1 dual-pane file transfer window per remote host!
	var filesGuard *winapi.SingleInstanceGuard
	if normHost := normalizeFilesAddr(opts.HostAddr); normHost != "" {
		if guard, ok, _ := winapi.AcquireSingleInstance("Local\\AirPaneFiles_" + winapi.SanitizeMutexKey(normHost)); !ok {
			if !winapi.FocusWindowByTitleSubstring("AirPane 文件传输 · " + localName + " ↔ " + remoteName) {
				winapi.FocusWindowByTitleSubstring("AirPane 文件传输")
			}
			return nil
		} else {
			filesGuard = guard
		}
	}

	dataPath := filepath.Join(os.TempDir(), "AirPane", fmt.Sprintf("wv2-files-%d", os.Getpid()))
	defer winapi.RemoveDirWithRetry(dataPath, 8, 200*time.Millisecond)
	// Release singleton mutex BEFORE RemoveDirWithRetry (LIFO defer) so re-opening within 1.6s NEVER fails!
	if filesGuard != nil {
		defer filesGuard.Release()
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  fmt.Sprintf("AirPane 文件传输 · %s ↔ %s", localName, remoteName),
			Width:  1040,
			Height: 680,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("无法初始化 WebView2 运行时")
	}

	hwnd := uintptr(w.Window())
	winapi.SetWindowAppIcon(hwnd)
	winapi.SetWindowDarkTitleBar(hwnd, true)
	// Keep Dual-Pane File Manager comfortably bounded & DPI-scaled (no sprawling 4K empty margins)
	defW, defH, minW, minH, maxW, maxH := winapi.ComputeWindowBounds(hwnd, 1040, 680, 820, 540, 1360, 860)
	w.SetSize(minW, minH, webview2.HintMin)
	w.SetSize(maxW, maxH, webview2.HintMax)
	winapi.SetWindowMaximizable(hwnd, false)
	winapi.CenterAndResizeWindow(hwnd, defW, defH)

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

	var eng *Engine
	var lastPushMu sync.Mutex
	var lastPushPayload string
	pushQueue := func() {
		if eng == nil {
			return
		}
		uiMu.RLock()
		alive := uiAlive
		uiMu.RUnlock()
		if !alive {
			return
		}
		b, err := json.Marshal(eng.QueueSnapshot())
		if err != nil {
			return
		}
		payload := string(b)
		lastPushMu.Lock()
		if payload == lastPushPayload {
			lastPushMu.Unlock()
			return
		}
		lastPushPayload = payload
		lastPushMu.Unlock()
		safeEval("window.__onTransferQueue && window.__onTransferQueue(" + payload + ");")
	}

	eng = NewEngine(opts.HostAddr, opts.PIN, pushQueue)
	if opts.Bridge != "" {
		eng.hostBase = opts.Bridge
	}

	// Throttled live speed/progress ticker (only pushes while transfers are active -> 0% idle overhead)
	stopTick := make(chan struct{})
	go func() {
		tk := time.NewTicker(160 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopTick:
				return
			case <-tk.C:
				if eng.HasActiveTasks() {
					pushQueue()
				}
			}
		}
	}()

	_ = w.Bind("filesInit", func() map[string]any {
		return map[string]any{
			"local_name":         localName,
			"remote_name":        remoteName,
			"remote_addr":        opts.HostAddr,
			"initial_remote_dir": opts.InitialRemoteDir,
			"prefs":              protocol.LoadUIPrefs(),
		}
	})

	_ = w.Bind("filesSaveUIPrefs", func(patchJSON string) map[string]any {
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

	// Non-blocking async listing so remote HTTP timeouts or disconnected mapped drives NEVER freeze the Win32 UI thread!
	_ = w.Bind("filesListAsync", func(reqID int, side, dir string) {
		go func() {
			var res DirListing
			var err error
			if side == "local" {
				res, err = eng.ListLocal(dir)
			} else {
				res, err = eng.ListRemote(dir)
			}
			resp := map[string]any{"req_id": reqID, "side": side}
			if err != nil {
				resp["error"] = err.Error()
			} else {
				resp["data"] = res
			}
			if b, mErr := json.Marshal(resp); mErr == nil {
				safeEval("window.__onFilesList && window.__onFilesList(" + string(b) + ");")
			}
		}()
	})

	_ = w.Bind("filesMkdirAsync", func(reqID int, side, dir, name string) {
		go func() {
			var err error
			if side == "local" {
				_, err = eng.MkdirLocal(dir, name)
			} else {
				err = eng.MkdirRemote(dir, name)
			}
			resp := map[string]any{"req_id": reqID, "side": side, "ok": err == nil}
			if err != nil {
				resp["error"] = err.Error()
			}
			if b, mErr := json.Marshal(resp); mErr == nil {
				safeEval("window.__onFilesMkdir && window.__onFilesMkdir(" + string(b) + ");")
			}
		}()
	})

	_ = w.Bind("filesOpenLocal", func(dir string) {
		go func() { _ = eng.OpenLocalDir(dir) }()
	})

	_ = w.Bind("filesOpenRemote", func(dir string) {
		go func() { _ = eng.OpenRemoteDir(dir) }()
	})

	_ = w.Bind("filesUpload", func(pathsJSON, remoteDir string) map[string]any {
		var paths []string
		if err := json.Unmarshal([]byte(pathsJSON), &paths); err != nil {
			return map[string]any{"error": err.Error()}
		}
		tasks := eng.EnqueueUploads(paths, remoteDir)
		return map[string]any{"ok": true, "count": len(tasks)}
	})

	_ = w.Bind("filesDownload", func(itemsJSON, localDir string) map[string]any {
		var items []RemoteItem
		if err := json.Unmarshal([]byte(itemsJSON), &items); err != nil {
			return map[string]any{"error": err.Error()}
		}
		tasks := eng.EnqueueDownloads(items, localDir)
		return map[string]any{"ok": true, "count": len(tasks)}
	})

	_ = w.Bind("filesGetQueue", func() QueueState {
		return eng.QueueSnapshot()
	})

	_ = w.Bind("filesCancel", func(id string) {
		eng.CancelTask(id)
	})

	_ = w.Bind("filesCancelAll", func() {
		eng.CancelAll()
	})

	_ = w.Bind("filesClearDone", func() {
		eng.ClearCompleted()
	})

	_ = w.Bind("filesSetDarkChrome", func(dark bool) {
		winapi.SetWindowDarkTitleBar(hwnd, dark)
	})

	w.Navigate(fmt.Sprintf("http://%s/", ln.Addr().String()))
	w.Run()

	// Strict shutdown order: disable UI dispatch FIRST, stop ticker & engine, THEN destroy WebView2!
	uiMu.Lock()
	uiAlive = false
	uiMu.Unlock()
	close(stopTick)
	eng.Close()
	w.Destroy()
	return nil
}

func normalizeFilesAddr(raw string) string {
	return protocol.NormalizeHostAddr(raw)
}
