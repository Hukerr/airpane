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
	pubIPv6URL, _ := url.Parse("https://[2606:50c0:8000::154]/")
	linkLocalV6URL, _ := url.Parse("http://[fe80::1]:9477/")
	subDomainURL, _ := url.Parse("https://api.example.com/v1")

	// Single host:port format (Clash / v2rayN default)
	u, err := resolveWindowsProxyURL(ghURL, "127.0.0.1:7890", "localhost;127.*;192.168.*;<local>")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("expected http://127.0.0.1:7890, got %v (err=%v)", u, err)
	}

	// <local> MUST NOT bypass public IPv6 addresses
	u, err = resolveWindowsProxyURL(pubIPv6URL, "127.0.0.1:7890", "<local>")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("expected public IPv6 to use proxy under <local>, got %v (err=%v)", u, err)
	}

	// IPv6 bracketed wildcard bypass
	u, err = resolveWindowsProxyURL(linkLocalV6URL, "127.0.0.1:7890", "[fe80::*]")
	if err != nil || u != nil {
		t.Fatalf("expected [fe80::*] bypass -> nil, got %v (err=%v)", u, err)
	}

	// CIDR bypass (Clash / Sing-box style)
	u, err = resolveWindowsProxyURL(lanURL, "127.0.0.1:7890", "172.16.0.0/12;192.168.0.0/16")
	if err != nil || u != nil {
		t.Fatalf("expected CIDR 192.168.0.0/16 bypass -> nil, got %v (err=%v)", u, err)
	}

	// Leading-dot domain suffix bypass
	u, err = resolveWindowsProxyURL(subDomainURL, "127.0.0.1:7890", ".example.com")
	if err != nil || u != nil {
		t.Fatalf("expected .example.com bypass -> nil, got %v (err=%v)", u, err)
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

	// SOCKS5 / SOCKS fallback
	u, err = resolveWindowsProxyURL(ghURL, "socks5=127.0.0.1:10808", "")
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

func TestEnvNoProxyTakesPrecedence(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")
	t.Setenv("NO_PROXY", "api.github.com")
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/Hukerr/airpane/releases", nil)
	u, err := SystemProxyFunc(req)
	if err != nil || u != nil {
		t.Fatalf("expected NO_PROXY to return nil (not fall through to system proxy), got %v (%v)", u, err)
	}
}
