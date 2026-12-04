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
func RunHubWindow(daemonAPIBase string) error {
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--no-proxy-server --disable-background-networking --disable-sync --disable-extensions --disable-component-update "+
			"--no-first-run --no-default-browser-check --disable-features=Translate,OptimizationHints,MediaRouter")

	targetURL, err := url.Parse(daemonAPIBase)
	if err != nil {
		return err
	}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = winapi.NewDirectLANTransport()

	subFS, err := fs.Sub(hubAssets, "assets")
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("/api/", proxy)
	mux.Handle("/", http.FileServer(http.FS(subFS)))

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	dataPath := filepath.Join(os.TempDir(), "AirPane", "wv2-hub")
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  "AirPane · 局域网超低延迟远程桌面",
			Width:  1160,
			Height: 760,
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

	_ = w.Bind("hubSetDarkChrome", func(dark bool) {
		winapi.SetWindowDarkTitleBar(hwnd, dark)
	})
	_ = w.Bind("hubCopyText", func(s string) {
		_ = winapi.WriteClipboardText(s)
	})
	_ = w.Bind("hubCloseToTray", func() {
		w.Terminate()
	})

	w.Navigate(fmt.Sprintf("http://%s/", ln.Addr().String()))
	w.Run()
	return nil
}
