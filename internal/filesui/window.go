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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	webview2 "github.com/jchv/go-webview2"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

//go:embed assets/*
var uiAssets embed.FS

// Options configures the standalone Apple Finder-style dual-pane file transfer window.
type Options struct {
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
	srv := &http.Server{Handler: http.FileServer(http.FS(subFS))}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	remoteName := opts.RemoteName
	if remoteName == "" {
		remoteName = opts.HostAddr
	}
	localName, _ := os.Hostname()

	// OS-level singleton guard: strictly at most 1 dual-pane file transfer window per remote host!
	if normHost := normalizeFilesAddr(opts.HostAddr); normHost != "" {
		if guard, ok, _ := winapi.AcquireSingleInstance("Local\\AirPaneFiles_" + winapi.SanitizeMutexKey(normHost)); !ok {
			if !winapi.FocusWindowByTitleSubstring("AirPane 文件传输 · " + localName + " ↔ " + remoteName) {
				winapi.FocusWindowByTitleSubstring("AirPane 文件传输")
			}
			return nil
		} else if guard != nil {
			defer guard.Release()
		}
	}

	dataPath := filepath.Join(os.TempDir(), "AirPane", fmt.Sprintf("wv2-files-%d", os.Getpid()))
	defer winapi.RemoveDirWithRetry(dataPath, 8, 200*time.Millisecond)

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  fmt.Sprintf("AirPane 文件传输 · %s ↔ %s", localName, remoteName),
			Width:  1100,
			Height: 720,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("无法初始化 WebView2 运行时")
	}
	defer w.Destroy()

	hwnd := uintptr(w.Window())
	winapi.SetWindowAppIcon(hwnd)
	winapi.SetWindowDarkTitleBar(hwnd, true)

	var uiAlive atomic.Bool
	uiAlive.Store(true)
	defer uiAlive.Store(false)

	var eng *Engine
	var lastPushMu sync.Mutex
	var lastPushPayload string
	pushQueue := func() {
		if !uiAlive.Load() || eng == nil {
			return
		}
		b, err := json.Marshal(eng.Snapshot())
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
		w.Dispatch(func() {
			if uiAlive.Load() {
				w.Eval("window.__onTransferQueue && window.__onTransferQueue(" + payload + ");")
			}
		})
	}

	eng = NewEngine(opts.HostAddr, opts.PIN, pushQueue)
	defer eng.Close()

	// Throttled live speed/progress ticker (only pushes while transfers are active -> 0% idle overhead)
	stopTick := make(chan struct{})
	defer close(stopTick)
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
		}
	})

	_ = w.Bind("filesListLocal", func(dir string) map[string]any {
		res, err := eng.ListLocal(dir)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"data": res}
	})

	_ = w.Bind("filesListRemote", func(dir string) map[string]any {
		res, err := eng.ListRemote(dir)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"data": res}
	})

	_ = w.Bind("filesMkdirLocal", func(dir, name string) map[string]any {
		p, err := eng.MkdirLocal(dir, name)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"ok": true, "path": p}
	})

	_ = w.Bind("filesMkdirRemote", func(dir, name string) map[string]any {
		if err := eng.MkdirRemote(dir, name); err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"ok": true}
	})

	_ = w.Bind("filesOpenLocal", func(dir string) {
		_ = eng.OpenLocalDir(dir)
	})

	_ = w.Bind("filesOpenRemote", func(dir string) {
		_ = eng.OpenRemoteDir(dir)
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

	_ = w.Bind("filesGetQueue", func() []TransferTask {
		return eng.Snapshot()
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
	return nil
}

func normalizeFilesAddr(raw string) string {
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
