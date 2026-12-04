//go:build windows

package winapi

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
)

// NewDirectLANTransport returns an HTTP transport that NEVER routes through HTTP_PROXY or
// Windows System Proxy. Used for all localhost IPC and LAN host connections so VPN/proxy
// tools (Clash, Sing-box, v2rayN, etc.) cannot hijack local signaling or file transfers.
func NewDirectLANTransport() *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 0,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewInternetTransport returns an HTTP transport for outbound Internet requests (such as
// GitHub Releases update checks/downloads). It respects environment proxy variables first,
// then falls back to the active Windows WinINET System Proxy when enabled, while always
// bypassing loopback addresses.
func NewInternetTransport() *http.Transport {
	return &http.Transport{
		Proxy: SystemProxyFunc,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// SystemProxyFunc resolves the proxy URL for an outbound HTTP request:
// 1. Loopback hosts always bypass proxies (safe for local IPC & unit tests).
// 2. Environment variables (HTTPS_PROXY / HTTP_PROXY / NO_PROXY) take precedence if set.
// 3. Otherwise reads Windows HKCU Internet Settings (ProxyEnable / ProxyServer / ProxyOverride).
func SystemProxyFunc(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	host := req.URL.Hostname()
	if isLoopbackHost(host) {
		return nil, nil
	}
	if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
		return u, nil
	}
	enabled, server, override := readWindowsSystemProxy()
	if !enabled || strings.TrimSpace(server) == "" {
		return nil, nil
	}
	return resolveWindowsProxyURL(req.URL, server, override)
}

func readWindowsSystemProxy() (enabled bool, server string, override string) {
	k, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return false, "", ""
	}
	defer k.Close()

	en, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || en == 0 {
		return false, "", ""
	}
	srv, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(srv) == "" {
		return false, "", ""
	}
	ov, _, _ := k.GetStringValue("ProxyOverride")
	return true, strings.TrimSpace(srv), strings.TrimSpace(ov)
}

func resolveWindowsProxyURL(target *url.URL, proxyServer, proxyOverride string) (*url.URL, error) {
	if target == nil {
		return nil, nil
	}
	host := target.Hostname()
	if isLoopbackHost(host) || shouldBypassWindowsProxy(host, proxyOverride) {
		return nil, nil
	}

	scheme := strings.ToLower(target.Scheme)
	if scheme == "" {
		scheme = "https"
	}

	raw := pickWindowsProxyEntry(proxyServer, scheme)
	if raw == "" {
		return nil, nil
	}
	return parseWindowsProxyAddr(raw)
}

func pickWindowsProxyEntry(proxyServer, scheme string) string {
	s := strings.TrimSpace(proxyServer)
	if s == "" {
		return ""
	}
	// Format 1: single server without per-protocol '=' mapping, e.g. "127.0.0.1:7890" or "http://127.0.0.1:7890"
	if !strings.Contains(s, "=") {
		return s
	}
	// Format 2: "http=127.0.0.1:7890;https=127.0.0.1:7890;socks=127.0.0.1:7891"
	entries := make(map[string]string)
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(kv[0]))
		v := strings.TrimSpace(kv[1])
		if k != "" && v != "" {
			entries[k] = v
		}
	}
	if v := entries[scheme]; v != "" {
		return v
	}
	if v := entries["http"]; v != "" {
		return v
	}
	if v := entries["https"]; v != "" {
		return v
	}
	if v := entries["socks"]; v != "" {
		if !strings.Contains(v, "://") {
			return "socks5://" + v
		}
		return v
	}
	return ""
}

func parseWindowsProxyAddr(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, nil
	}
	return u, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func shouldBypassWindowsProxy(host, override string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(host))
	for _, rule := range strings.Split(override, ";") {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == "<local>" {
			if !strings.Contains(h, ".") {
				return true
			}
			continue
		}
		// Strip optional scheme or port from Windows override patterns like "http://192.168.*"
		if idx := strings.Index(r, "://"); idx >= 0 {
			r = r[idx+3:]
		}
		if idx := strings.LastIndex(r, ":"); idx >= 0 && !strings.Contains(r, "]") {
			r = r[:idx]
		}
		if wildcardMatch(r, h) {
			return true
		}
	}
	return false
}

func wildcardMatch(pattern, value string) bool {
	if pattern == "*" || pattern == value {
		return true
	}
	// Simple '*' glob matching (handles "*.local", "192.168.*", "*github*")
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == value
	}
	pos := 0
	for i, p := range parts {
		if p == "" {
			continue
		}
		idx := strings.Index(value[pos:], p)
		if idx < 0 {
			return false
		}
		if i == 0 && idx != 0 {
			return false
		}
		pos += idx + len(p)
	}
	if last := parts[len(parts)-1]; last != "" && !strings.HasSuffix(value, last) {
		return false
	}
	return true
}
