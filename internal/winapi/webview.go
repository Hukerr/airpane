//go:build windows

package winapi

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Windows in one daemon lifetime must supply the same user-data folder AND
// browser options to reuse WebView2's browser, GPU and utility processes.
// Each still has its own native bindings, loopback origin and page lifecycle.
const webViewArguments = "--no-proxy-server --disable-extensions --disable-background-networking --disable-component-update --disable-sync " +
	"--disable-features=Translate,OptimizationHints,MediaRouter,WebRtcHideLocalIpsWithMdns " +
	"--enable-hardware-overlays=single-fullscreen,single-on-top,underlay " +
	"--autoplay-policy=no-user-gesture-required --enable-gpu-rasterization --enable-zero-copy " +
	"--no-first-run --no-default-browser-check"

const webViewEnv = "AIRPANE_WEBVIEW_GROUP"

func webViewOwner(name string) (int, bool) {
	if !strings.HasPrefix(name, "wv2-group-") {
		return 0, false
	}
	owner, suffix, ok := strings.Cut(strings.TrimPrefix(name, "wv2-group-"), "-")
	if !ok || suffix == "" || len(suffix) > 10 || strings.Trim(owner+suffix, "0123456789") != "" {
		return 0, false
	}
	pid, err := strconv.Atoi(owner)
	return pid, err == nil && pid > 0
}

// NewWebViewGroup is owned solely by the daemon. No child may remove a
// profile still in use by another window, including when the hub closes.
func NewWebViewGroup() (env string, cleanup func()) {
	root := filepath.Join(os.TempDir(), "AirPane")
	if os.MkdirAll(root, 0700) == nil {
		dir, err := os.MkdirTemp(root, "wv2-group-"+strconv.Itoa(os.Getpid())+"-")
		if err == nil {
			return webViewEnv + "=" + filepath.Base(dir), func() {
				RemoveDirWithRetry(dir, 6, 100*time.Millisecond)
			}
		}
	}
	return webViewEnv + "=", func() {}
}

// ConfigureWebView runs once per window process. Direct launches without a
// daemon get their own temporary profile. Never accept a path from the caller.
func ConfigureWebView() (path string, cleanup func()) {
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", webViewArguments)
	root := filepath.Join(os.TempDir(), "AirPane")
	name := os.Getenv(webViewEnv)
	if owner, ok := webViewOwner(name); ok && IsProcessAlive(owner) {
		dir := filepath.Join(root, name)
		if info, err := os.Lstat(dir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			return dir, func() {}
		}
	}
	dir := filepath.Join(root, "wv2-sess-"+strconv.Itoa(os.Getpid()))
	return dir, func() { RemoveDirWithRetry(dir, 8, 200*time.Millisecond) }
}
