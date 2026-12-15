package protocol

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

const (
	Version              = "1.0.0"
	DefaultHTTPPort      = 9477
	DefaultDiscoverPort  = 9478
	DefaultWebRTCUDPPort = 9479
)

// NetworkEndpoint represents a reachable network address exposed by an AirPane Host
// across physical LAN, Mesh VPN tunnels (Tailscale/ZeroTier/EasyTier/WireGuard), or public IPv6.
type NetworkEndpoint struct {
	Kind      string `json:"kind"`                // "lan" | "tailscale" | "zerotier" | "easytier" | "wireguard" | "vpn" | "ipv6" | "wan"
	Label     string `json:"label"`               // e.g. "局域网", "Tailscale", "ZeroTier", "EasyTier", "WireGuard", "公网 IPv6"
	Interface string `json:"interface,omitempty"` // OS adapter name (host-side)
	IP        string `json:"ip"`                  // Raw IPv4 or IPv6 (no brackets)
	Addr      string `json:"addr"`                // Canonical "ip:port" or "[ipv6]:port"
	Encrypted bool   `json:"encrypted,omitempty"` // True when carried over an encrypted Mesh/VPN tunnel
	Priority  int    `json:"priority,omitempty"`  // Lower value = preferred route
}

// IsCGNATIP reports whether ip falls within RFC 6598 shared address space (100.64.0.0/10),
// used by Tailscale, EasyTier, Headscale, and similar overlay mesh networks.
func IsCGNATIP(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

// IsTailscaleIPv6 reports whether ip falls within Tailscale's ULA prefix fd7a:115c:a1e0::/48.
func IsTailscaleIPv6(ip net.IP) bool {
	if ip == nil || ip.To4() != nil {
		return false
	}
	ip16 := ip.To16()
	return len(ip16) == 16 &&
		ip16[0] == 0xfd && ip16[1] == 0x7a &&
		ip16[2] == 0x11 && ip16[3] == 0x5c &&
		ip16[4] == 0xa1 && ip16[5] == 0xe0
}

// IsPublicGlobalIPv6 reports whether ip is a globally routable unicast IPv6 address
// (excluding loopback, link-local, ULA fc00::/7, Teredo 2001:0000::/32, and 6to4 2002::/16).
func IsPublicGlobalIPv6(ip net.IP) bool {
	if ip == nil || ip.To4() != nil {
		return false
	}
	ip16 := ip.To16()
	if len(ip16) != 16 || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback() {
		return false
	}
	// Exclude Teredo (2001:0000::/32) and legacy 6to4 (2002::/16)
	if ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ip16[3] == 0x00 {
		return false
	}
	if ip16[0] == 0x20 && ip16[1] == 0x02 {
		return false
	}
	return true
}

// IsPrivateOrMeshIP reports whether ip belongs to loopback, RFC1918 LAN, IPv6 ULA,
// link-local, or RFC6598 CGNAT Mesh space (i.e. NOT raw public Internet).
func IsPrivateOrMeshIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || IsCGNATIP(ip) || IsTailscaleIPv6(ip)
}

// ClassifyHostAddr inspects a host address (with or without port) and returns a
// route kind ("lan" | "tailscale" | "ipv6" | "vpn" | "wan"), human-friendly Chinese label,
// and whether it represents a cross-network/remote route that benefits from WAN stream tuning.
func ClassifyHostAddr(raw string) (kind, label string, remote bool) {
	norm := NormalizeHostAddr(raw)
	if norm == "" {
		return "lan", "局域网", false
	}
	host, _, err := net.SplitHostPort(norm)
	if err != nil {
		host = norm
	}
	low := strings.ToLower(strings.Trim(host, "[]"))
	if low == "localhost" {
		return "lan", "本机", false
	}
	if strings.HasSuffix(low, ".ts.net") {
		return "tailscale", "Tailscale", true
	}
	if ip := net.ParseIP(low); ip != nil {
		if ip.IsLoopback() {
			return "lan", "本机", false
		}
		if IsTailscaleIPv6(ip) {
			return "tailscale", "Tailscale", true
		}
		if IsCGNATIP(ip) {
			return "tailscale", "虚拟组网", true
		}
		if ip.To4() == nil {
			if IsPublicGlobalIPv6(ip) {
				return "ipv6", "公网 IPv6", true
			}
			return "vpn", "IPv6 专网", true
		}
		if ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			return "lan", "局域网", false
		}
		return "wan", "公网直连", true
	}
	if strings.HasSuffix(low, ".local") || !strings.Contains(low, ".") {
		return "lan", "局域网", false
	}
	return "wan", "域名直连", true
}

// NormalizeHostAddr canonicalizes a user- or discovery-supplied host address into a safe
// lowercase "host:port" (or "[ipv6]:port") string, defaulting to port 9477.
// Returns "" for malformed/empty/whitespace/invalid-port inputs so callers never panic or SSRF.
func NormalizeHostAddr(raw string) string {
	a := strings.TrimSpace(raw)
	if a == "" {
		return ""
	}
	// Normalize common fullwidth Chinese punctuation typed on IME keyboards
	a = strings.ReplaceAll(a, "：", ":")
	a = strings.ReplaceAll(a, "。", ".")

	low := strings.ToLower(a)
	switch {
	case strings.HasPrefix(low, "http://"):
		a = a[len("http://"):]
	case strings.HasPrefix(low, "https://"):
		a = a[len("https://"):]
	}
	if idx := strings.IndexAny(a, "/?#"); idx >= 0 {
		a = a[:idx]
	}
	if strings.ContainsAny(a, " \t\r\n@\\") {
		return ""
	}
	a = strings.TrimSpace(a)
	if a == "" {
		return ""
	}

	var host, portStr string
	if strings.HasPrefix(a, "[") {
		if strings.Contains(a, "]:") {
			h, p, err := net.SplitHostPort(a)
			if err != nil {
				return ""
			}
			host, portStr = h, p
		} else if strings.HasSuffix(a, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(a, "["), "]")
			portStr = strconv.Itoa(DefaultHTTPPort)
		} else {
			return ""
		}
	} else if strings.Count(a, ":") == 1 {
		h, p, err := net.SplitHostPort(a)
		if err != nil {
			return ""
		}
		host, portStr = h, p
	} else if strings.Count(a, ":") > 1 {
		if net.ParseIP(a) == nil {
			return ""
		}
		host = a
		portStr = strconv.Itoa(DefaultHTTPPort)
	} else {
		host = a
		portStr = strconv.Itoa(DefaultHTTPPort)
	}

	host = strings.ToLower(strings.TrimSpace(host))
	port, err := strconv.Atoi(strings.TrimSpace(portStr))
	if host == "" || err != nil || port < 1 || port > 65535 {
		return ""
	}
	out := net.JoinHostPort(host, strconv.Itoa(port))
	u, err := url.Parse("http://" + out)
	if err != nil || u.Host == "" {
		return ""
	}
	return out
}

// HostCapabilities describes the host's real hardware-probed video encoding capabilities
// and safe physical limits used by both host clamping and client UI option gating.
type HostCapabilities struct {
	Backend        string `json:"backend"`          // "nvenc" | "qsv" | "amf" | "mf" | "x264"
	BackendLabel   string `json:"backend_label"`    // e.g. "NVIDIA NVENC 硬编", "Intel QuickSync 硬编"
	HasHardwareEnc bool   `json:"has_hardware_enc"`
	HasHEVC        bool   `json:"has_hevc"`         // true ONLY if a real hardware HEVC encoder passed probe
	HasH264        bool   `json:"has_h264"`
	MaxFPSCap      int    `json:"max_fps_cap"`      // backend hard FPS ceiling (144 NVENC, 120 QSV/AMF, 60 MF/x264)
	MaxBitrateKbps int    `json:"max_bitrate_kbps"` // backend safe bitrate ceiling
}

// DisplayInfo describes a physical or virtual Windows monitor with physical pixel coordinates
// and its corresponding DXGI adapter/output mapping for GPU zero-copy capture.
type DisplayInfo struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`         // e.g. \\.\DISPLAY1
	Label       string `json:"label"`        // Human-readable label, e.g. "主屏 1 (3840x2160)"
	X           int    `json:"x"`            // Physical virtual-desktop left
	Y           int    `json:"y"`            // Physical virtual-desktop top
	Width       int    `json:"width"`        // Physical width in pixels
	Height      int    `json:"height"`       // Physical height in pixels
	RefreshRate int    `json:"refresh_rate"` // Hz
	Primary     bool   `json:"primary"`
	AdapterIdx  int    `json:"adapter_idx"`  // DXGI adapter index (-1 if unknown)
	OutputIdx   int    `json:"output_idx"`   // DXGI output index on that adapter (-1 if unknown)
	AdapterName string `json:"adapter_name"` // e.g. "NVIDIA GeForce RTX 5060"
}

// HostInfo is returned by LAN UDP discovery and the HTTP /api/info endpoint.
type HostInfo struct {
	RelayAddress  string            `json:"relay_address,omitempty"`
	RelayID       string            `json:"relay_id,omitempty"`
	Locked        bool              `json:"locked,omitempty"`
	PeerID        string            `json:"peer_id,omitempty"`
	Hostname      string            `json:"hostname"`
	IP            string            `json:"ip"`
	MAC           string            `json:"mac,omitempty"`
	Port          int               `json:"port"`
	Version       string            `json:"version"`
	Displays      []DisplayInfo     `json:"displays"`
	Encoders      []string          `json:"encoders"`
	Caps          HostCapabilities  `json:"caps"`
	Endpoints     []NetworkEndpoint `json:"endpoints,omitempty"`
	AudioReady    bool              `json:"audio_ready"`
	FFmpegFound   bool              `json:"ffmpeg_found"`
	AllowPreview  bool              `json:"allow_preview"`
	PrivacyActive bool              `json:"privacy_active"`
}

// StreamConfig defines video/audio streaming parameters negotiated per client session.
type StreamConfig struct {
	DisplayID   int    `json:"display_id"`
	FPS         int    `json:"fps"`
	BitrateKbps int    `json:"bitrate_kbps"`
	Codec       string `json:"codec"`        // "auto" / "h265" / "h264"
	Profile     string `json:"profile"`      // "office" (event-driven VBR CQ16) or "game" (constant FPS CBR)
	MaxHeight   int    `json:"max_height"`   // 0 = native, or 1080 / 1440 / 2160
	Audio       bool   `json:"audio"`
	DrawMouse   *bool  `json:"draw_mouse,omitempty"` // nil/false = 0ms hardware local cursor; true = embed remote cursor in video
	CaptureMode string `json:"capture_mode"`         // "auto", "ddagrab", "gdigrab"
}

// SignalOfferRequest is sent by client to POST /api/signal/offer.
type SignalOfferRequest struct {
	SDP    string       `json:"sdp"`
	Type   string       `json:"type"`
	Config StreamConfig `json:"config"`
}

// SignalOfferResponse is returned by host from POST /api/signal/offer.
type SignalOfferResponse struct {
	SessionID string           `json:"session_id"`
	SDP       string           `json:"sdp"`
	Type      string           `json:"type"`
	HostMAC   string           `json:"host_mac,omitempty"`
	Caps      HostCapabilities `json:"caps"`
	Displays  []DisplayInfo    `json:"displays"`
	Active    StreamStatus     `json:"active"`
}

// StreamStatus describes the currently active capture & encoder pipeline.
type StreamStatus struct {
	Locked      bool    `json:"locked"`
	DisplayID   int     `json:"display_id"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	FPS         int     `json:"fps"`
	BitrateKbps int     `json:"bitrate_kbps"`
	Profile     string  `json:"profile"`
	Encoder     string  `json:"encoder"` // e.g. "办公节能 · DXGI 按需 · hevc_nvenc VBR"
	AudioActive   bool    `json:"audio_active"`
	Paused        bool    `json:"paused"`
	PrivacyScreen bool    `json:"privacy_screen"`
	HostMemMB     float64 `json:"host_mem_mb"`
	Warning       string  `json:"warning,omitempty"`
}

// ControlMessage is exchanged over WebRTC DataChannels ("input-fast" and "control").
type ControlMessage struct {
	Type string `json:"t"`

	// Mouse absolute (normalized [0,1] relative to active display)
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
	HasPos bool    `json:"hp,omitempty"`

	// Mouse relative / wheel
	DX int32 `json:"dx,omitempty"`
	DY int32 `json:"dy,omitempty"`

	// Mouse button: 0=left, 1=middle, 2=right, 3=x1, 4=x2
	Button int  `json:"btn,omitempty"`
	Down   bool `json:"dn,omitempty"`

	// Keyboard
	VK       uint16 `json:"vk,omitempty"`
	Scan     uint16 `json:"sc,omitempty"`
	Extended bool   `json:"ext,omitempty"`

	// Session control
	DisplayID   int    `json:"disp,omitempty"`
	FPS         int    `json:"fps,omitempty"`
	BitrateKbps int    `json:"br,omitempty"`
	Profile     string `json:"pr,omitempty"`
	MaxHeight   *int   `json:"mh,omitempty"`
	Audio       *bool  `json:"aud,omitempty"`
	DrawMouse     *bool  `json:"dm,omitempty"`
	Paused        *bool  `json:"pause,omitempty"`
	PrivacyScreen *bool  `json:"priv,omitempty"`
	CaptureMode   string `json:"cm,omitempty"`

	// Clipboard & Unicode direct text
	Text    string `json:"txt,omitempty"`
	ImageID string `json:"img_id,omitempty"`

	// Ping / Pong RTT
	TS int64 `json:"ts,omitempty"`

	// Host status push
	Status   *StreamStatus     `json:"status,omitempty"`
	Displays []DisplayInfo     `json:"displays,omitempty"`
	Caps     *HostCapabilities `json:"caps,omitempty"`
	Error    string            `json:"err,omitempty"`
}

// FileEntry represents a file or folder in the remote file browser.
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"`
}

// DiscoveryPacket is sent over UDP for zero-config LAN & Mesh host discovery.
type DiscoveryPacket struct {
	PeerID       string `json:"peer_id,omitempty"`
	Magic        string `json:"magic"` // "AIRPANE_DISCOVER_V1" or "AIRPANE_HOST_V1"
	Hostname     string `json:"hostname,omitempty"`
	IP           string `json:"ip,omitempty"`
	ReportedIP   string `json:"reported_ip,omitempty"`   // Original IP claimed by host when different from UDP remote source IP (NAT / dual-NIC)
	NetworkKind  string `json:"network_kind,omitempty"`  // "lan" | "tailscale" | "zerotier" | "easytier" | "wireguard" | "ipv6"
	NetworkLabel string `json:"network_label,omitempty"` // Human-readable network badge (e.g. "Tailscale", "ZeroTier", "EasyTier")
	MAC          string `json:"mac,omitempty"`
	Port         int    `json:"port,omitempty"`
	DisplayCount int    `json:"display_count,omitempty"`
	GPU          string `json:"gpu,omitempty"`
	BackendLabel string `json:"backend_label,omitempty"`
	Version      string `json:"version,omitempty"`
}
