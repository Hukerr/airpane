//go:build windows

package hub

import (
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"

	webview2 "github.com/jchv/go-webview2"

	"airpane/internal/winapi"
)

//go:embed assets/*
var hubAssets embed.FS

// RunHubWindow launches the ephemeral Apple-style AirPane Unified Hub WebView2 child window.
// Closing the window exits this process completely so 100% of WebView2 RAM is returned to Windows.
func RunHubWindow(daemonAPIBase, hubToken string) error {
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--no-proxy-server --disable-background-networking --disable-sync --disable-extensions --disable-component-update "+
			"--no-first-run --no-default-browser-check --disable-features=Translate,OptimizationHints,MediaRouter")

	targetURL, err := url.Parse(daemonAPIBase)
	if err != nil {
		return err
	}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = winapi.NewDirectLANTransport()
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		if hubToken != "" {
			req.Header.Set("X-AirPane-Hub-Token", hubToken)
		}
	}

	subFS, err := fs.Sub(hubAssets, "assets")
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	expectedHost := ln.Addr().String()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// Reject DNS rebinding or cross-origin requests from external websites
		if r.Host != expectedHost {
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+expectedHost {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	mux.Handle("/", http.FileServer(http.FS(subFS)))

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	dataPath := filepath.Join(os.TempDir(), "AirPane", "wv2-hub")
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  "AirPane · 超低延迟远程桌面",
			Width:  980,
			Height: 640,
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

	// Constrain Hub to a refined compact desktop utility range (DPI-aware, no fullscreen/maximize void!)
	defW, defH, minW, minH, maxW, maxH := winapi.ComputeWindowBounds(hwnd, 980, 640, 800, 540, 1180, 760)
	w.SetSize(minW, minH, webview2.HintMin)
	w.SetSize(maxW, maxH, webview2.HintMax)
	// Strip WS_MAXIMIZEBOX AFTER SetSize (go-webview2 SetSize re-enables WS_MAXIMIZEBOX)
	winapi.SetWindowMaximizable(hwnd, false)
	winapi.CenterAndResizeWindow(hwnd, defW, defH)

	_ = w.Bind("hubSetDarkChrome", func(dark bool) {
		winapi.SetWindowDarkTitleBar(hwnd, dark)
	})
	_ = w.Bind("hubCopyText", func(s string) {
		_ = winapi.WriteClipboardText(s)
	})
	_ = w.Bind("hubReadClipboard", func() string {
		if s, ok := winapi.ReadClipboardText(); ok {
			return s
		}
		return ""
	})
	_ = w.Bind("hubCloseToTray", func() {
		w.Terminate()
	})
	_ = w.Bind("hubPickZipFile", func() string {
		p, err := winapi.PickZipFile(hwnd, "选择 EasyTier 官方 Windows 压缩包 (.zip)")
		if err != nil {
			return ""
		}
		return p
	})

	w.Navigate(fmt.Sprintf("http://%s/", ln.Addr().String()))
	w.Run()
	return nil
}
