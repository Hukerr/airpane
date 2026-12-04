//go:build windows

package winapi

import (
	"net/http"
	"net/url"
	"testing"
)

func TestResolveWindowsProxyURL(t *testing.T) {
	ghURL, _ := url.Parse("https://api.github.com/repos/Hukerr/airpane/releases")
	lanURL, _ := url.Parse("http://192.168.31.13:9477/api/ping")
	localURL, _ := url.Parse("http://127.0.0.1:9477/api/ping")

	// Single host:port format (Clash / v2rayN default)
	u, err := resolveWindowsProxyURL(ghURL, "127.0.0.1:7890", "localhost;127.*;192.168.*;<local>")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("expected http://127.0.0.1:7890, got %v (err=%v)", u, err)
	}

	// Bypass rule matches LAN IP
	u, err = resolveWindowsProxyURL(lanURL, "127.0.0.1:7890", "localhost;127.*;192.168.*;<local>")
	if err != nil || u != nil {
		t.Fatalf("expected LAN IP bypass -> nil, got %v (err=%v)", u, err)
	}

	// Loopback always bypassed even with empty override
	u, err = resolveWindowsProxyURL(localURL, "127.0.0.1:7890", "")
	if err != nil || u != nil {
		t.Fatalf("expected loopback bypass -> nil, got %v (err=%v)", u, err)
	}

	// Per-scheme mapping
	u, err = resolveWindowsProxyURL(ghURL, "http=127.0.0.1:10809;https=127.0.0.1:10810;socks=127.0.0.1:10808", "")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:10810" {
		t.Fatalf("expected https entry http://127.0.0.1:10810, got %v (err=%v)", u, err)
	}

	// SOCKS-only fallback
	u, err = resolveWindowsProxyURL(ghURL, "socks=127.0.0.1:10808", "")
	if err != nil || u == nil || u.String() != "socks5://127.0.0.1:10808" {
		t.Fatalf("expected socks5://127.0.0.1:10808, got %v (err=%v)", u, err)
	}

	// <local> bypasses bare hostnames
	bareURL, _ := url.Parse("http://myhost:9477/api/ping")
	u, err = resolveWindowsProxyURL(bareURL, "127.0.0.1:7890", "<local>")
	if err != nil || u != nil {
		t.Fatalf("expected <local> bypass for bare hostname, got %v (err=%v)", u, err)
	}
}

func TestNewDirectLANTransportHasNilProxy(t *testing.T) {
	tr := NewDirectLANTransport()
	if tr.Proxy != nil {
		t.Fatal("expected NewDirectLANTransport().Proxy to be nil")
	}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:9477/api/ping", nil)
	if u, err := SystemProxyFunc(req); err != nil || u != nil {
		t.Fatalf("expected SystemProxyFunc to bypass loopback, got %v (%v)", u, err)
	}
}
