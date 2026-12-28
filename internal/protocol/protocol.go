package protocol

import (
	"net"
	"strconv"
	"strings"

	"airpane/internal/lan"
)

const (
	Version              = "1.3.0-beta.2"
	DefaultHTTPPort      = 9477
	DefaultDiscoverPort  = 9478
	DefaultWebRTCUDPPort = 9479
)

// NetworkEndpoint is a direct LAN address advertised by the host.
type NetworkEndpoint struct {
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Interface string `json:"interface,omitempty"` // OS adapter name (host-side)
	IP        string `json:"ip"`                  // Raw IPv4 or IPv6 (no brackets)
	Addr      string `json:"addr"`                // Canonical "ip:port" or "[ipv6]:port"
	Priority  int    `json:"priority,omitempty"`  // Lower value = preferred route
}

func ClassifyHostAddr(raw string) (kind, label string) {
	host, _, _ := net.SplitHostPort(NormalizeHostAddr(raw))
	if net.ParseIP(host).IsLoopback() {
		return "lan", "本机"
	}
	return "lan", "局域网"
}

// NormalizeHostAddr accepts LAN IP literals and localhost only. The dialer
// separately checks the current interface prefixes before opening a socket.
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
	if host == "localhost" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if !lan.LocalIP(ip) {
		return ""
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port))
}

// HostCapabilities describes the host's real hardware-probed video encoding capabilities
// and safe physical limits used by both host clamping and client UI option gating.
type HostCapabilities struct {
	Backend        string `json:"backend"`       // "nvenc" | "qsv" | "amf" | "mf" | "x264"
	BackendLabel   string `json:"backend_label"` // e.g. "NVIDIA NVENC 硬编", "Intel QuickSync 硬编"
	HasHardwareEnc bool   `json:"has_hardware_enc"`
	HasHEVC        bool   `json:"has_hevc"` // true ONLY if a real hardware HEVC encoder passed probe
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
	Codec       string `json:"codec"`      // "auto" / "h265" / "h264"
	Profile     string `json:"profile"`    // office, remote (bandwidth saving), game (constant frame rate)
	MaxHeight   int    `json:"max_height"` // 0 = native, or 1080 / 1440 / 2160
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
	Locked          bool    `json:"locked"`
	ClipboardAck    bool    `json:"clipboard_ack,omitempty"`
	ControlDisabled bool    `json:"control_disabled,omitempty"`
	DisplayID       int     `json:"display_id"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	FPS             int     `json:"fps"`
	BitrateKbps     int     `json:"bitrate_kbps"`
	Profile         string  `json:"profile"`
	Encoder         string  `json:"encoder"` // e.g. "办公节能 · DXGI 按需 · hevc_nvenc VBR"
	AudioActive     bool    `json:"audio_active"`
	Paused          bool    `json:"paused"`
	PrivacyScreen   bool    `json:"privacy_screen"`
	HostMemMB       float64 `json:"host_mem_mb"`
	Warning         string  `json:"warning,omitempty"`
}

// Leave room for JSON escaping on control channels with small message limits.
const MaxSessionTextBytes = 12 * 1024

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
	DisplayID     int    `json:"disp,omitempty"`
	FPS           int    `json:"fps,omitempty"`
	BitrateKbps   int    `json:"br,omitempty"`
	Profile       string `json:"pr,omitempty"`
	MaxHeight     *int   `json:"mh,omitempty"`
	Audio         *bool  `json:"aud,omitempty"`
	DrawMouse     *bool  `json:"dm,omitempty"`
	Paused        *bool  `json:"pause,omitempty"`
	PrivacyScreen *bool  `json:"priv,omitempty"`
	CaptureMode   string `json:"cm,omitempty"`

	// Clipboard & Unicode direct text
	Text    string `json:"txt,omitempty"`
	ImageID string `json:"img_id,omitempty"`

	// Ping / Pong RTT, or a request ID for explicit clipboard copy and receipt.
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

// DiscoveryPacket is sent over UDP for LAN host discovery.
type DiscoveryPacket struct {
	PeerID       string `json:"peer_id,omitempty"`
	Magic        string `json:"magic"` // "AIRPANE_DISCOVER_V1" or "AIRPANE_HOST_V1"
	Hostname     string `json:"hostname,omitempty"`
	IP           string `json:"ip,omitempty"`
	NetworkKind  string `json:"network_kind,omitempty"`
	NetworkLabel string `json:"network_label,omitempty"`
	MAC          string `json:"mac,omitempty"`
	Port         int    `json:"port,omitempty"`
	DisplayCount int    `json:"display_count,omitempty"`
	GPU          string `json:"gpu,omitempty"`
	BackendLabel string `json:"backend_label,omitempty"`
	Version      string `json:"version,omitempty"`
}
