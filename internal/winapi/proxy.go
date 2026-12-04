//go:build windows

package winapi

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modWinHTTP                  = windows.NewLazySystemDLL("winhttp.dll")
	procWinHttpOpen             = modWinHTTP.NewProc("WinHttpOpen")
	procWinHttpCloseHandle      = modWinHTTP.NewProc("WinHttpCloseHandle")
	procWinHttpGetProxyForUrl   = modWinHTTP.NewProc("WinHttpGetProxyForUrl")
)

const (
	winhttpAccessTypeNoProxy     = 1
	winhttpAutoProxyConfigURL    = 0x00000002
	winhttpAutoProxyAutoDetect   = 0x00000001
	winhttpAutoDetectTypeDHCP    = 0x00000001
	winhttpAutoDetectTypeDNSA    = 0x00000002
)

type winhttpAutoProxyOptions struct {
	DwFlags                uint32
	DwAutoDetectFlags      uint32
	LpszAutoConfigUrl      *uint16
	LpvReserved            uintptr
	DwReserved             uint32
	FAutoLogonIfChallenged int32
}

type winhttpProxyInfo struct {
	DwAccessType    uint32
	LpszProxy       *uint16
	LpszProxyBypass *uint16
}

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
// GitHub Releases update checks/downloads). It respects environment proxy variables first
// (including NO_PROXY), then falls back to Windows WinINET manual proxy or PAC AutoConfigURL,
// while always bypassing loopback addresses.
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
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func hasEnvProxyConfigured() bool {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

// SystemProxyFunc resolves the proxy URL for an outbound HTTP request:
// 1. Loopback hosts always bypass proxies (safe for local IPC & unit tests).
// 2. If environment proxy variables are configured, trust http.ProxyFromEnvironment (respecting NO_PROXY).
// 3. Otherwise read Windows HKCU Internet Settings (manual ProxyServer or PAC AutoConfigURL).
func SystemProxyFunc(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	host := req.URL.Hostname()
	if isLoopbackHost(host) {
		return nil, nil
	}
	if hasEnvProxyConfigured() {
		return http.ProxyFromEnvironment(req)
	}
	enabled, server, override, autoConfigURL := readWindowsSystemProxy()
	if enabled && strings.TrimSpace(server) != "" {
		return resolveWindowsProxyURL(req.URL, server, override)
	}
	if strings.TrimSpace(autoConfigURL) != "" {
		if pacProxy, pacBypass, ok := resolveWindowsPACProxy(req.URL.String(), autoConfigURL); ok && pacProxy != "" {
			return resolveWindowsProxyURL(req.URL, pacProxy, pacBypass)
		}
	}
	return nil, nil
}

func readWindowsSystemProxy() (enabled bool, server, override, autoConfigURL string) {
	k, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return false, "", "", ""
	}
	defer k.Close()

	if en, _, err := k.GetIntegerValue("ProxyEnable"); err == nil && en != 0 {
		if srv, _, err := k.GetStringValue("ProxyServer"); err == nil {
			server = strings.TrimSpace(srv)
			enabled = server != ""
		}
	}
	if ov, _, err := k.GetStringValue("ProxyOverride"); err == nil {
		override = strings.TrimSpace(ov)
	}
	if pac, _, err := k.GetStringValue("AutoConfigURL"); err == nil {
		autoConfigURL = strings.TrimSpace(pac)
	}
	return enabled, server, override, autoConfigURL
}

func resolveWindowsPACProxy(targetURL, pacURL string) (proxyServer, proxyBypass string, ok bool) {
	if procWinHttpOpen.Find() != nil || procWinHttpGetProxyForUrl.Find() != nil {
		return "", "", false
	}
	ua, _ := windows.UTF16PtrFromString("AirPane/1.0")
	hSession, _, _ := procWinHttpOpen.Call(
		uintptr(unsafe.Pointer(ua)),
		winhttpAccessTypeNoProxy,
		0, 0, 0,
	)
	if hSession == 0 {
		return "", "", false
	}
	defer procWinHttpCloseHandle.Call(hSession)

	tPtr, err := windows.UTF16PtrFromString(targetURL)
	if err != nil {
		return "", "", false
	}
	pacPtr, err := windows.UTF16PtrFromString(pacURL)
	if err != nil {
		return "", "", false
	}
	opts := winhttpAutoProxyOptions{
		DwFlags:           winhttpAutoProxyConfigURL,
		LpszAutoConfigUrl: pacPtr,
	}
	var info winhttpProxyInfo
	r, _, _ := procWinHttpGetProxyForUrl.Call(
		hSession,
		uintptr(unsafe.Pointer(tPtr)),
		uintptr(unsafe.Pointer(&opts)),
		uintptr(unsafe.Pointer(&info)),
	)
	if r == 0 {
		return "", "", false
	}
	if info.LpszProxy != nil {
		proxyServer = strings.TrimSpace(windows.UTF16PtrToString(info.LpszProxy))
		procGlobalFree.Call(uintptr(unsafe.Pointer(info.LpszProxy)))
	}
	if info.LpszProxyBypass != nil {
		proxyBypass = strings.TrimSpace(windows.UTF16PtrToString(info.LpszProxyBypass))
		procGlobalFree.Call(uintptr(unsafe.Pointer(info.LpszProxyBypass)))
	}
	// WinHTTP may return semicolon-separated proxy list ("127.0.0.1:7890;DIRECT")
	if idx := strings.IndexByte(proxyServer, ';'); idx >= 0 && !strings.Contains(proxyServer, "=") {
		proxyServer = strings.TrimSpace(proxyServer[:idx])
	}
	if strings.EqualFold(proxyServer, "DIRECT") {
		return "", "", false
	}
	return proxyServer, proxyBypass, proxyServer != ""
}

func resolveWindowsProxyURL(target *url.URL, proxyServer, proxyOverride string) (*url.URL, error) {
	if target == nil {
		return nil, nil
	}
	host := target.Hostname()
	port := target.Port()
	if isLoopbackHost(host) || shouldBypassWindowsProxy(host, port, proxyOverride) {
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
	for _, k := range []string{"socks5", "socks"} {
		if v := entries[k]; v != "" {
			if !strings.Contains(v, "://") {
				return "socks5://" + v
			}
			return v
		}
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
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func shouldBypassWindowsProxy(host, port, override string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	ip := net.ParseIP(h)
	for _, rule := range strings.Split(override, ";") {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == "<local>" {
			// Bare single-label hostname only (NEVER match public IPv6 literals which lack dots!)
			if ip == nil && !strings.Contains(h, ".") {
				return true
			}
			continue
		}
		// Strip optional scheme like "http://192.168.*"
		if idx := strings.Index(r, "://"); idx >= 0 {
			r = r[idx+3:]
		}
		// CIDR range match (common in Clash / Sing-box / GPO: "192.168.0.0/16", "172.16.0.0/12", "fc00::/7")
		if strings.Contains(r, "/") {
			if ip != nil {
				if _, ipNet, err := net.ParseCIDR(r); err == nil && ipNet.Contains(ip) {
					return true
				}
			}
			continue
		}

		// Parse optional port rule: "[fe80::*]:8080" or "example.com:8443" (do NOT strip IPv6 colons!)
		rulePort := ""
		if strings.HasPrefix(r, "[") {
			if closeIdx := strings.Index(r, "]"); closeIdx > 0 {
				rest := r[closeIdx+1:]
				r = r[1:closeIdx]
				if strings.HasPrefix(rest, ":") {
					rulePort = rest[1:]
				}
			}
		} else if strings.Count(r, ":") == 1 {
			parts := strings.SplitN(r, ":", 2)
			if _, err := strconv.Atoi(parts[1]); err == nil {
				r = parts[0]
				rulePort = parts[1]
			}
		}
		if rulePort != "" && port != "" && rulePort != port {
			continue
		}
		if rulePort != "" && port == "" {
			continue
		}

		// Leading-dot domain suffix (e.g. ".example.com" matches "sub.example.com" and "example.com")
		if strings.HasPrefix(r, ".") {
			if h == r[1:] || strings.HasSuffix(h, r) {
				return true
			}
			continue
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
