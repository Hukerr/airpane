package mesh

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultPeerNode   = "tcp://et-cn-02.kivotos.online:11010"
	DefaultRPCPortal  = "127.0.0.1:15898"
	DefaultListenPort = 29488
	DefaultDevName    = "easytier-ap"

	InviteScheme          = "airpane-mesh"
	EasyTierRepoWeb       = "https://github.com/EasyTier/EasyTier"
	EasyTierRelWeb        = "https://github.com/EasyTier/EasyTier/releases"
	EasyTierRelAtom       = "https://github.com/EasyTier/EasyTier/releases.atom"
	EasyTierLatestWeb     = "https://github.com/EasyTier/EasyTier/releases/latest"
	EasyTierExpandedBase  = "https://github.com/EasyTier/EasyTier/releases/expanded_assets"
	EasyTierLatestAPI     = "https://api.github.com/repos/EasyTier/EasyTier/releases/latest"
	EasyTierRelListAPI    = "https://api.github.com/repos/EasyTier/EasyTier/releases?per_page=8"
	CommunityUptimeStatus = "https://info.qtet.cn/uptime/status/easytier"
)

// DefaultPeerNodes is a live-verified multi-node public EasyTier bootstrap pool
// (replacing the retired public.easytier.top / public.easytier.cn NXDOMAIN).
// Both computers share this same pool by default so they meet reliably as long as
// any single node is reachable, then automatically upgrade to direct P2P.
// Includes one raw-IP fallback in case DNS resolution hiccups.
var DefaultPeerNodes = []string{
	"tcp://et-cn-02.kivotos.online:11010",
	"tcp://net.vpspersonxu.xyz:11010",
	"tcp://et.sumnight.top:11010",
	"tcp://183.230.36.171:11010",
}

// DefaultPeers returns a fresh copy of DefaultPeerNodes.
func DefaultPeers() []string {
	out := make([]string, len(DefaultPeerNodes))
	copy(out, DefaultPeerNodes)
	return out
}

func isRetiredDefaultPeer(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "public.easytier.top" || host == "public.easytier.cn"
}

func filterRetiredPeers(peers []string) ([]string, bool) {
	if len(peers) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(peers))
	removed := false
	for _, p := range peers {
		if isRetiredDefaultPeer(p) {
			removed = true
			continue
		}
		out = append(out, p)
	}
	return out, removed
}

func isDefaultPeerList(peers []string) bool {
	if len(peers) != len(DefaultPeerNodes) {
		return false
	}
	want := make(map[string]bool, len(DefaultPeerNodes))
	for _, p := range DefaultPeerNodes {
		want[strings.ToLower(p)] = true
	}
	for _, p := range peers {
		if !want[strings.ToLower(strings.TrimSpace(p))] {
			return false
		}
	}
	return true
}

// Config persists the user's built-in EasyTier mesh VPN settings in %APPDATA%\AirPane\mesh.json.
type Config struct {
	Enabled           bool     `json:"enabled"`
	AutoStart         bool     `json:"auto_start"`
	AutoStartExplicit bool     `json:"auto_start_explicit,omitempty"`
	NetworkName       string   `json:"network_name"`
	NetworkSecret     string   `json:"network_secret"`
	Peers             []string `json:"peers"`
	CustomIPv4        string   `json:"custom_ipv4,omitempty"`
	RPCPortal         string   `json:"rpc_portal,omitempty"`
	ListenPort        int      `json:"listen_port,omitempty"`
	DevName           string   `json:"dev_name,omitempty"`
	Version           string   `json:"version,omitempty"`
}

// runtimeSpec is written to <installDir>/runtime.json (0600) for the elevated supervisor helper.
type runtimeSpec struct {
	NetworkName   string   `json:"network_name"`
	NetworkSecret string   `json:"network_secret"`
	Hostname      string   `json:"hostname"`
	Peers         []string `json:"peers"`
	CustomIPv4    string   `json:"custom_ipv4,omitempty"`
	RPCPortal     string   `json:"rpc_portal"`
	ListenPort    int      `json:"listen_port"`
	DevName       string   `json:"dev_name"`
	StopNonce     string   `json:"stop_nonce"`
}

// PeerStatus describes one remote computer currently visible inside the EasyTier mesh.
type PeerStatus struct {
	Hostname    string `json:"hostname"`
	IPv4        string `json:"ipv4"`
	Cost        string `json:"cost"`
	Direct      bool   `json:"direct"`
	ModeLabel   string `json:"mode_label"`
	LatencyMs   string `json:"latency_ms,omitempty"`
	LossRate    string `json:"loss_rate,omitempty"`
	TunnelProto string `json:"tunnel_proto,omitempty"`
	NATType     string `json:"nat_type,omitempty"`
}

// Status is returned to the Hub UI by /api/hub/mesh/status.
type Status struct {
	Installed        bool         `json:"installed"`
	Version          string       `json:"version,omitempty"`
	InstallDir       string       `json:"install_dir"`
	Stage            string       `json:"stage"` // "idle"|"checking"|"downloading"|"verifying"|"extracting"|"starting"|"running"|"needs_auth"|"error"
	Running          bool         `json:"running"`
	Percent          int          `json:"percent"`
	DownloadedBytes  int64        `json:"downloaded_bytes"`
	TotalBytes       int64        `json:"total_bytes"`
	SpeedBps         float64      `json:"speed_bps"`
	Message          string       `json:"message"`
	Error            string       `json:"error,omitempty"`
	LastLog          string       `json:"last_log,omitempty"`
	VirtualIP        string       `json:"virtual_ip,omitempty"`
	InviteCode       string       `json:"invite_code,omitempty"`
	Peers            []PeerStatus `json:"peers,omitempty"`
	DirectCount      int          `json:"direct_count"`
	RelayCount       int          `json:"relay_count"`
	ConnectedRelays  int          `json:"connected_relays"`
	TotalRelays      int          `json:"total_relays"`
	RelayWarning     string       `json:"relay_warning,omitempty"`
	DefaultPeers     []string     `json:"default_peers,omitempty"`
	ElevatedDaemon   bool         `json:"elevated_daemon"`
	ElevatedTask     bool         `json:"elevated_task"`
	ProxyTUNDetected bool         `json:"proxy_tun_detected"`
	ProxyTUNName     string       `json:"proxy_tun_name,omitempty"`
	Config           Config       `json:"config"`
}

var (
	devNameRe      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,24}$`)
	netTokenSafeRe = regexp.MustCompile(`^[^\r\n\x00]{1,64}$`)
)

const tokenAlphabet = "abcdefghjkmnpqrstuvwxyz23456789" // avoids confusing 0/o/1/i/l

func randomToken(n int) string {
	var b strings.Builder
	b.Grow(n)
	maxIdx := big.NewInt(int64(len(tokenAlphabet)))
	for i := 0; i < n; i++ {
		v, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			b.WriteByte(tokenAlphabet[i%len(tokenAlphabet)])
			continue
		}
		b.WriteByte(tokenAlphabet[v.Int64()])
	}
	return b.String()
}

// GenerateCredentials creates a friendly, hard-to-guess EasyTier network name + secret pair.
func GenerateCredentials() (name, secret string) {
	return "ap-" + randomToken(8), randomToken(12)
}

// DefaultBaseDir returns %APPDATA%\AirPane (matching host.json / devices.json).
func DefaultBaseDir() string {
	if appData, err := os.UserConfigDir(); err == nil && appData != "" {
		return filepath.Join(appData, "AirPane")
	}
	return filepath.Join(".", "AirPaneData")
}

// DefaultInstallDir returns %APPDATA%\AirPane\easytier.
func DefaultInstallDir() string {
	return filepath.Join(DefaultBaseDir(), "easytier")
}

// DefaultConfigPath returns %APPDATA%\AirPane\mesh.json.
func DefaultConfigPath() string {
	return filepath.Join(DefaultBaseDir(), "mesh.json")
}

// NormalizeConfig fills missing defaults and sanitizes peer/port/adapter values.
func NormalizeConfig(cfg Config) Config {
	cfg.NetworkName = strings.TrimSpace(cfg.NetworkName)
	cfg.NetworkSecret = strings.TrimSpace(cfg.NetworkSecret)
	cfg.CustomIPv4 = strings.TrimSpace(cfg.CustomIPv4)
	cfg.RPCPortal = strings.TrimSpace(cfg.RPCPortal)
	cfg.DevName = strings.TrimSpace(cfg.DevName)
	cfg.Version = strings.TrimSpace(cfg.Version)

	if cfg.RPCPortal == "" || !isValidLoopbackAddr(cfg.RPCPortal) {
		cfg.RPCPortal = DefaultRPCPortal
	}
	if cfg.ListenPort < 1024 || cfg.ListenPort > 65535 {
		cfg.ListenPort = DefaultListenPort
	}
	if cfg.DevName == "" || !devNameRe.MatchString(cfg.DevName) {
		cfg.DevName = DefaultDevName
	}
	cfg.Peers, _ = filterRetiredPeers(CleanPeerList(cfg.Peers))
	if len(cfg.Peers) == 0 {
		cfg.Peers = DefaultPeers()
	}
	return cfg
}

func isValidLoopbackAddr(addr string) bool {
	h, pStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	if h != "127.0.0.1" {
		return false
	}
	p, err := strconv.Atoi(pStr)
	return err == nil && p >= 1024 && p <= 65535
}

// IsValidPeerURI allows only safe EasyTier bootstrap URI schemes (tcp/udp/wg/ws/wss) with host:port.
func IsValidPeerURI(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 256 || strings.ContainsAny(s, " \t\r\n\"'`$;|&<>\\") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "tcp", "udp", "wg", "ws", "wss":
	default:
		return false
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil || strings.TrimSpace(host) == "" {
		return false
	}
	p, err := strconv.Atoi(portStr)
	return err == nil && p >= 1 && p <= 65535
}

// CleanPeerList splits comma/semicolon/newline-separated peer entries, deduplicates, and filters invalid URIs.
func CleanPeerList(raw []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, entry := range raw {
		parts := strings.FieldsFunc(entry, func(r rune) bool {
			return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == '\r'
		})
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			// Convenience: if user pastes host:port without scheme, default to tcp://
			if !strings.Contains(p, "://") && strings.Contains(p, ":") {
				p = "tcp://" + p
			}
			if !IsValidPeerURI(p) {
				continue
			}
			key := strings.ToLower(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, p)
			if len(out) >= 8 {
				return out
			}
		}
	}
	return out
}

// ValidateConfig checks user-editable network fields before launching easytier-core.
func ValidateConfig(cfg Config) error {
	if strings.TrimSpace(cfg.NetworkName) == "" {
		return fmt.Errorf("组网名称不能为空")
	}
	if !netTokenSafeRe.MatchString(cfg.NetworkName) {
		return fmt.Errorf("组网名称长度需在 1~64 位之间且不能包含换行")
	}
	if strings.TrimSpace(cfg.NetworkSecret) == "" {
		return fmt.Errorf("组网密码不能为空")
	}
	if !netTokenSafeRe.MatchString(cfg.NetworkSecret) {
		return fmt.Errorf("组网密码长度需在 1~64 位之间且不能包含换行")
	}
	if cfg.CustomIPv4 != "" {
		ipStr := cfg.CustomIPv4
		if idx := strings.IndexByte(ipStr, '/'); idx > 0 {
			ipStr = ipStr[:idx]
		}
		ip := net.ParseIP(strings.TrimSpace(ipStr))
		if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("自定义虚拟 IP 格式无效（例如 10.126.126.2）")
		}
	}
	if len(CleanPeerList(cfg.Peers)) == 0 {
		return fmt.Errorf("请至少填写一个有效的牵线节点（如 %s）", DefaultPeerNode)
	}
	return nil
}

// BuildInviteCode encodes a compact, copy-friendly AirPane mesh invite code.
// It omits the peer parameter when using the standard official shared node.
func BuildInviteCode(cfg Config) string {
	cfg = NormalizeConfig(cfg)
	if cfg.NetworkName == "" || cfg.NetworkSecret == "" {
		return ""
	}
	q := url.Values{}
	q.Set("n", cfg.NetworkName)
	q.Set("s", cfg.NetworkSecret)
	if !isDefaultPeerList(cfg.Peers) {
		for _, p := range cfg.Peers {
			q.Add("p", p)
		}
	}
	return InviteScheme + "://v1?" + q.Encode()
}

// ParseInviteCode parses an airpane-mesh://v1?n=...&s=... invite code (including friendly paste formats).
func ParseInviteCode(raw string) (name, secret string, peers []string, err error) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`+"`“”‘’<>[]()（）")
	s = strings.ReplaceAll(s, "？", "?")
	s = strings.ReplaceAll(s, "＆", "&")
	s = strings.ReplaceAll(s, "＝", "=")
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", nil, fmt.Errorf("请先粘贴另一台电脑的组网口令")
	}

	// Extract embedded airpane-mesh:// URI if the user copied a surrounding sentence (e.g. from WeChat/QQ)
	low := strings.ToLower(s)
	if idx := strings.Index(low, InviteScheme+"://"); idx >= 0 {
		sub := s[idx:]
		if end := strings.IndexAny(sub, " \t\r\n"); end > 0 {
			sub = sub[:end]
		}
		u, uErr := url.Parse(sub)
		if uErr != nil {
			return "", "", nil, fmt.Errorf("组网口令格式有误，请重新复制完整口令")
		}
		q := u.Query()
		name = strings.TrimSpace(q.Get("n"))
		secret = strings.TrimSpace(q.Get("s"))
		if name == "" || secret == "" {
			return "", "", nil, fmt.Errorf("组网口令不完整（缺少名称或密码），请重新复制")
		}
		rawPeers := q["p"]
		if len(rawPeers) > 0 {
			peers, _ = filterRetiredPeers(CleanPeerList(rawPeers))
		}
		if len(peers) == 0 {
			peers = DefaultPeers()
		}
		if vErr := ValidateConfig(Config{NetworkName: name, NetworkSecret: secret, Peers: peers}); vErr != nil {
			return "", "", nil, vErr
		}
		return name, secret, peers, nil
	}

	// Friendly fallback: "ap-xxxx / secret123" or "ap-xxxx secret123"
	norm := strings.ReplaceAll(s, "：", ":")
	if strings.Contains(norm, "/") && !strings.Contains(norm, "://") {
		parts := strings.SplitN(norm, "/", 2)
		n, sec := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if n != "" && sec != "" {
			return n, sec, DefaultPeers(), nil
		}
	}
	fields := strings.Fields(norm)
	if len(fields) == 2 {
		n := strings.TrimPrefix(strings.TrimPrefix(fields[0], "名称:"), "name:")
		sec := strings.TrimPrefix(strings.TrimPrefix(fields[1], "密码:"), "secret:")
		if n != "" && sec != "" && !strings.Contains(n, "://") {
			return n, sec, DefaultPeers(), nil
		}
	}
	return "", "", nil, fmt.Errorf("无法识别该组网口令，请粘贴完整的 airpane-mesh://... 口令")
}

// ParsePeersOutput parses `easytier-cli -o json peer` output and extracts both the local
// node's assigned virtual IPv4 and all remote peers with human-readable mode labels.
func ParsePeersOutput(raw []byte) (localIP string, peers []PeerStatus) {
	var items []struct {
		CIDR        string `json:"cidr"`
		IPv4        string `json:"ipv4"`
		Hostname    string `json:"hostname"`
		Cost        string `json:"cost"`
		LatMs       string `json:"lat_ms"`
		LossRate    string `json:"loss_rate"`
		TunnelProto string `json:"tunnel_proto"`
		NATType     string `json:"nat_type"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return "", nil
	}
	seen := make(map[string]bool)
	for _, it := range items {
		rawIP := strings.TrimSpace(it.IPv4)
		if rawIP == "" {
			rawIP = strings.TrimSpace(it.CIDR)
		}
		if idx := strings.IndexByte(rawIP, '/'); idx > 0 {
			rawIP = rawIP[:idx]
		}
		ip := net.ParseIP(rawIP)
		ipStr := ""
		if ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
			ipStr = ip.String()
		}
		costRaw := strings.TrimSpace(it.Cost)
		costLow := strings.ToLower(costRaw)
		if costLow == "local" {
			if ipStr != "" && localIP == "" {
				localIP = ipStr
			}
			continue
		}
		if ipStr == "" {
			continue
		}
		if seen[ipStr] {
			continue
		}
		seen[ipStr] = true
		direct := costLow == "p2p" || costLow == "direct"
		mode := "公益节点中转"
		if direct {
			mode = "点对点直连"
		} else if costRaw == "" || costRaw == "-" {
			mode = "连接中"
		}
		host := strings.TrimSpace(it.Hostname)
		if host == "" {
			host = ipStr
		}
		lat := strings.TrimSpace(it.LatMs)
		if lat == "-" || lat == "0" || lat == "0.000" {
			lat = ""
		}
		peers = append(peers, PeerStatus{
			Hostname:    host,
			IPv4:        ipStr,
			Cost:        costRaw,
			Direct:      direct,
			ModeLabel:   mode,
			LatencyMs:   lat,
			LossRate:    strings.TrimSpace(it.LossRate),
			TunnelProto: strings.TrimSpace(it.TunnelProto),
			NATType:     strings.TrimSpace(it.NATType),
		})
	}
	return localIP, peers
}

// ParseConnectorsOutput parses `easytier-cli -o json connector` output and returns
// (connected, total) counts according to EasyTier's ConnectorStatus proto (0 = CONNECTED).
func ParseConnectorsOutput(raw []byte) (connected, total int) {
	var items []struct {
		Status any `json:"status"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return 0, 0
	}
	total = len(items)
	for _, it := range items {
		switch v := it.Status.(type) {
		case float64:
			if int(v) == 0 {
				connected++
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(v), "connected") || strings.TrimSpace(v) == "0" {
				connected++
			}
		}
	}
	return connected, total
}

// ParseNodeIPv4 extracts the local virtual IPv4 from `easytier-cli -o json node`.
func ParseNodeIPv4(raw []byte) string {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return ""
	}
	for _, key := range []string{"ipv4_addr", "virtual_ipv4", "ipv4"} {
		if v, ok := obj[key].(string); ok {
			s := strings.TrimSpace(v)
			if idx := strings.IndexByte(s, '/'); idx > 0 {
				s = s[:idx]
			}
			if ip := net.ParseIP(s); ip != nil && ip.To4() != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
				return ip.To4().String()
			}
		}
	}
	return ""
}

// LoadConfig reads mesh.json from path, returning normalized defaults if absent.
func LoadConfig(path string) Config {
	if path == "" {
		path = DefaultConfigPath()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return NormalizeConfig(Config{AutoStart: true})
	}
	var cfg Config
	if json.Unmarshal(b, &cfg) != nil {
		return NormalizeConfig(Config{AutoStart: true})
	}
	return NormalizeConfig(cfg)
}

// SaveConfig atomically writes mesh.json with restrictive permissions (0600).
func SaveConfig(path string, cfg Config) error {
	if path == "" {
		path = DefaultConfigPath()
	}
	cfg = NormalizeConfig(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ActiveRPCPortal returns the configured loopback RPC portal for AirPane's managed EasyTier,
// used by discovery to find managed peers alongside any standalone EasyTier installation.
func ActiveRPCPortal() string {
	return LoadConfig("").RPCPortal
}
