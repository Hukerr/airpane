//go:build windows

package winapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebViewGroupOwnership(t *testing.T) {
	for _, bad := range []string{"", "wv2-group-0-1", "wv2-group--1", "wv2-group-1-", "wv2-group-24-abc", "wv2-group-1-12345678901", "wv2-group-1-1/../x", "../wv2-group-42-42"} {
		if _, ok := webViewOwner(bad); ok {
			t.Fatalf("accepted invalid profile %q", bad)
		}
	}
	tmp := t.TempDir()
	t.Setenv("TMP", tmp)
	if !strings.EqualFold(os.TempDir(), tmp) {
		t.Skip("Windows temp folder override unavailable")
	}
	t.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "")
	env, remove := NewWebViewGroup()
	defer remove()
	key, name, _ := strings.Cut(env, "=")
	if pid, ok := webViewOwner(name); !ok || pid != os.Getpid() {
		t.Fatalf("unexpected profile %s", name)
	}
	t.Setenv(key, name)
	hub, releaseHub := ConfigureWebView()
	session, releaseSession := ConfigureWebView()
	if hub != session || filepath.Base(session) != name || os.Getenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS") != webViewArguments {
		t.Fatal("windows did not agree on runtime settings")
	}
	releaseHub()
	releaseSession()
	CleanupStaleWebViewDirs(filepath.Dir(session))
	if _, err := os.Stat(session); err != nil {
		t.Fatal("removed an in-use group", err)
	}
	remove()
	if _, err := os.Stat(session); !os.IsNotExist(err) {
		t.Fatal("daemon did not remove the group")
	}
}
