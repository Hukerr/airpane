//go:build windows

package host

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"

	"airpane/internal/capture"
	"airpane/internal/discovery"
	"airpane/internal/peer"
	"airpane/internal/protocol"
	"airpane/internal/transfer"
	"airpane/internal/winapi"
)

// DashboardSnapshot represents the full host status displayed in AirPane's Host view.
type DashboardSnapshot struct {
	Standby           bool                      `json:"standby"`
	PeerID            string                    `json:"peer_id,omitempty"`
	Grants            []peer.Grant              `json:"grants,omitempty"`
	Relay             peer.Relay                `json:"relay"`
	PairedOnly        bool                      `json:"paired_only"`
	Hostname          string                    `json:"hostname"`
	LANIP             string                    `json:"lan_ip"`
	LANIPs            []string                  `json:"lan_ips,omitempty"`
	Endpoints         []protocol.NetworkEndpoint `json:"endpoints,omitempty"`
	LANMAC            string                    `json:"lan_mac"`
	Port              int                       `json:"port"`
	ExpectedPort      int                       `json:"expected_port"`
	PortConflict      bool                      `json:"port_conflict"`
	DiscoverOK        bool                      `json:"discover_ok"`
	WebRTCUDPPort     int                       `json:"webrtc_udp_port,omitempty"`
	PIN               string                    `json:"pin"`
	ReceiveDir        string                    `json:"receive_dir"`
	AllowControl      bool                      `json:"allow_control"`
	AllowPreview      bool                      `json:"allow_preview"`
	AutoPrivacyScreen bool                      `json:"auto_privacy_screen"`
	AudioEnabled      bool                      `json:"audio_enabled"`
	PreventSleep      bool                      `json:"prevent_sleep"`
	LANAndVPNOnly     bool                      `json:"lan_and_vpn_only"`
	PrivacyScreen     bool                      `json:"privacy_screen"`
	FFmpegPath        string                    `json:"ffmpeg_path"`
	Encoders          []string                  `json:"encoders"`
	Caps              protocol.HostCapabilities `json:"caps"`
	HasNVENC          bool                      `json:"has_nvenc"`
	HasHEVC           bool                      `json:"has_hevc"`
	HasOpus           bool                      `json:"has_opus"`
	Autostart         bool                      `json:"autostart"`
	ElevatedTask      bool                      `json:"elevated_task"`
	AppInstall        winapi.AppInstallStatus   `json:"app_install"`
	HostMemMB         float64                   `json:"host_mem_mb"`
	Displays          []protocol.DisplayInfo    `json:"displays"`
	Sessions          []SessionSnapshot         `json:"sessions"`
}

type pinAttemptState struct {
	failures    int
	firstFailAt time.Time
	lockedUntil time.Time
}

// Server hosts signaling, file transfer, LAN discovery, text+image clipboard sync, privacy screen, and WebRTC sessions.
type Server struct {
	identity *peer.Identity
	peerListener *peer.Listener
	relayMu sync.Mutex
	stopRelay context.CancelFunc
	serviceCtx context.Context
	cfgStore *ConfigStore
	transfer *transfer.Manager
	audio    *capture.AudioBroadcaster
	clipSync *winapi.ClipboardSync
	privacy  *winapi.PrivacyScreen

	mu          sync.RWMutex
	sessions    map[string]*Session
	onChange    func()
	onShowPanel func()
	stopping    atomic.Bool

	// Per-IP / IPv6-/64 PIN brute-force protection + global public-IP burst shield
	pinRateMu      sync.Mutex
	pinRates       map[string]*pinAttemptState
	pubFailCount   int
	pubFirstFailAt time.Time
	pubLockedUntil time.Time

	// Cached hardware discovery to eliminate idle DXGI/NIC/schtasks polling
	cacheMu         sync.RWMutex
	cachedDisp      []protocol.DisplayInfo
	cachedDispAt    time.Time
	cachedIP        string
	cachedMAC       string
	cachedIPAt      time.Time
	cachedEndpoints []protocol.NetworkEndpoint
	cachedEndpAt    time.Time
	cachedTask      bool
	cachedTaskAt    time.Time

	// Latest host clipboard image for LAN HTTP fetch by clients
	clipImgMu  sync.RWMutex
	clipImgID  string
	clipImgPNG []byte

	// On-demand desktop preview thumbnail cache (3s TTL)
	thumbMu     sync.Mutex
	thumbDispID int
	thumbBytes  []byte
	thumbAt     time.Time

	httpServer    *http.Server
	listener      net.Listener
	boundPort     int
	portConflict  bool
	discoverOK    bool
	udpMuxConns   []net.PacketConn
	udpMux        ice.UDPMux
	webrtcUDPPort int
	cancel        context.CancelFunc
}

func NewServer(cfgStore *ConfigStore) *Server {
	cfg := cfgStore.Get()
	s := &Server{
		cfgStore: cfgStore,
		transfer: transfer.NewManager(cfg.ReceiveDir),
		audio:    capture.NewAudioBroadcaster(),
		clipSync: winapi.NewClipboardSync(),
		privacy:  winapi.NewPrivacyScreen(),
		sessions: make(map[string]*Session),
		pinRates: make(map[string]*pinAttemptState),
	}
	s.privacy.SetOnEscape(func() {
		s.broadcastPrivacyUpdate()
	})
	return s
}

func (s *Server) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Server) SetOnShowPanel(fn func()) {
	s.mu.Lock()
	s.onShowPanel = fn
	s.mu.Unlock()
}

func appendHostLog(msg string) {
	// Never pollute the live user's %APPDATA%\AirPane\host.log during automated `go test` runs
	if flag.Lookup("test.v") != nil {
		return
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return
	}
	logPath := filepath.Join(dir, "AirPane", "host.log")
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	if info, err := os.Stat(logPath); err == nil && info.Size() > 1024*1024 {
		_ = os.Remove(logPath)
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
}

func (s *Server) notifyStateChanged() {
	s.mu.RLock()
	fn := s.onChange
	s.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (s *Server) getDisplaysCached(force bool) ([]protocol.DisplayInfo, error) {
	if !force {
		s.cacheMu.RLock()
		if len(s.cachedDisp) > 0 && time.Since(s.cachedDispAt) < 8*time.Second {
			out := make([]protocol.DisplayInfo, len(s.cachedDisp))
			copy(out, s.cachedDisp)
			s.cacheMu.RUnlock()
			return out, nil
		}
		s.cacheMu.RUnlock()
	}
	displays, err := winapi.EnumDisplays()
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	s.cachedDisp = displays
	s.cachedDispAt = time.Now()
	s.cacheMu.Unlock()
	return displays, nil
}

func (s *Server) getLANInfoCached(force bool) (string, string) {
	if !force {
		s.cacheMu.RLock()
		// Never cache 127.0.0.1 for 10s so boot-before-DHCP self-heals immediately once Ethernet comes up!
		if s.cachedIP != "" && s.cachedIP != "127.0.0.1" && time.Since(s.cachedIPAt) < 10*time.Second {
			ip, mac := s.cachedIP, s.cachedMAC
			s.cacheMu.RUnlock()
			return ip, mac
		}
		s.cacheMu.RUnlock()
	}
	ip, mac := discovery.GetBestLANIPAndMAC()
	s.cacheMu.Lock()
	s.cachedIP = ip
	s.cachedMAC = mac
	s.cachedIPAt = time.Now()
	s.cacheMu.Unlock()
	return ip, mac
}

func (s *Server) hasActiveSessions() bool {
	s.mu.RLock()
	n := len(s.sessions)
	s.mu.RUnlock()
	return n > 0
}

func (s *Server) getLANIPCached(force bool) string {
	ip, _ := s.getLANInfoCached(force)
	return ip
}

func (s *Server) getEndpointsCached(force bool) []protocol.NetworkEndpoint {
	port := s.activePort()
	if !force {
		s.cacheMu.RLock()
		if len(s.cachedEndpoints) > 0 && time.Since(s.cachedEndpAt) < 8*time.Second {
			out := make([]protocol.NetworkEndpoint, len(s.cachedEndpoints))
			copy(out, s.cachedEndpoints)
			s.cacheMu.RUnlock()
			return out
		}
		s.cacheMu.RUnlock()
	}
	eps := discovery.GetAllNetworkEndpoints(port)
	s.cacheMu.Lock()
	s.cachedEndpoints = eps
	s.cachedEndpAt = time.Now()
	s.cacheMu.Unlock()
	out := make([]protocol.NetworkEndpoint, len(eps))
	copy(out, eps)
	return out
}

func (s *Server) getElevatedTaskCached(force bool) bool {
	if !force {
		s.cacheMu.RLock()
		if !s.cachedTaskAt.IsZero() && time.Since(s.cachedTaskAt) < 15*time.Second {
			v := s.cachedTask
			s.cacheMu.RUnlock()
			return v
		}
		s.cacheMu.RUnlock()
	}
	v := winapi.IsElevatedTaskInstalled()
	s.cacheMu.Lock()
	s.cachedTask = v
	s.cachedTaskAt = time.Now()
	s.cacheMu.Unlock()
	return v
}

func (s *Server) InvalidateTaskCache() {
	s.cacheMu.Lock()
	s.cachedTaskAt = time.Time{}
	s.cacheMu.Unlock()
}

func (s *Server) Start(ctx context.Context) (string, error) {
	identity, err := peer.Open(IdentityDir(s.cfgStore.path))
	if err != nil {
		return "", fmt.Errorf("无法读取设备身份: %w", err)
	}
	s.identity = identity
	runCtx, cancel := context.WithCancel(ctx)
	s.serviceCtx = runCtx
	s.cancel = cancel

	cfg := s.cfgStore.Get()
	winapi.SetPreventSystemSleep(cfg.PreventSleep)

	conflict := false
	// Dual-stack TCP listener (accepts IPv4 LAN, Mesh VPNs, AND global IPv6 on one socket),
	// falling back to IPv4-only if IPv6 is disabled in OS networking.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		ln, err = net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", cfg.Port))
	}
	if err != nil {
		// Fall back in-memory without corrupting the saved port in host.json,
		// and record portConflict so the UI alerts the user immediately.
		conflict = true
		appendHostLog(fmt.Sprintf("TCP port %d already in use (%v); falling back to ephemeral port", cfg.Port, err))
		ln, err = net.Listen("tcp", ":0")
		if err != nil {
			ln, err = net.Listen("tcp4", "0.0.0.0:0")
		}
		if err != nil {
			cancel()
			return "", err
		}
	}
	s.mu.Lock()
	s.listener = ln
	s.boundPort = ln.Addr().(*net.TCPAddr).Port
	s.portConflict = conflict
	s.mu.Unlock()

	// Bind separate IPv4 (0.0.0.0:9479) and IPv6 ([::]:9479) wildcard sockets combined via
	// dynamicDualStackUDPMux so IPv4 always routes strictly to the IPv4 socket, NICs added
	// after startup (e.g. turning on built-in EasyTier / Tailscale later) are picked up
	// immediately, and proxy TUN / VM adapters are excluded from ICE host candidates.
	var udpConns []net.PacketConn
	c4, err4 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: protocol.DefaultWebRTCUDPPort})
	if err4 != nil {
		appendHostLog(fmt.Sprintf("WebRTC UDPv4 mux port %d unavailable (%v); using ephemeral UDP", protocol.DefaultWebRTCUDPPort, err4))
	} else {
		// Raise socket buffers above Windows' 64 KB default so IDR keyframe bursts never drop in kernel!
		_ = c4.SetReadBuffer(4 * 1024 * 1024)
		_ = c4.SetWriteBuffer(2 * 1024 * 1024)
		udpConns = append(udpConns, c4)
		var c6 net.PacketConn
		if conn6, err6 := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: protocol.DefaultWebRTCUDPPort}); err6 == nil {
			_ = conn6.SetReadBuffer(4 * 1024 * 1024)
			_ = conn6.SetWriteBuffer(2 * 1024 * 1024)
			c6 = conn6
			udpConns = append(udpConns, conn6)
		}
		combined := newDynamicDualStackUDPMux(c4, c6, func(iface string) bool {
			return !discovery.IsVirtualAdapter(iface)
		}, true)
		if combined != nil {
			s.mu.Lock()
			s.udpMuxConns = udpConns
			s.udpMux = combined
			s.webrtcUDPPort = protocol.DefaultWebRTCUDPPort
			s.mu.Unlock()
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/pair", s.withRecovery(s.withNetworkPolicy(s.handlePair)))
	mux.HandleFunc("/api/ice", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(func(w http.ResponseWriter, r *http.Request) {
		if s.authorizedID(r) == "" {
			http.Error(w, "需要已配对的电脑", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(s.cfgStore.Get().Relay.ICE())
	})))))
	mux.HandleFunc("/api/ping", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.handlePing))))
	mux.HandleFunc("/api/local/show-panel", s.withRecovery(s.handleLocalShowPanel))
	mux.HandleFunc("/api/info", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleInfo)))))
	mux.HandleFunc("/api/thumbnail", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleThumbnail)))))
	mux.HandleFunc("/api/privacy", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handlePrivacy)))))
	mux.HandleFunc("/api/signal/offer", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleOffer)))))
	mux.HandleFunc("/api/clipboard/image", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleClipboardImage)))))
	mux.HandleFunc("/api/files/upload", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.withControlRequired(s.transfer.HandleUpload))))))
	mux.HandleFunc("/api/files/list", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.transfer.HandleList)))))
	mux.HandleFunc("/api/files/mkdir", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.withControlRequired(s.transfer.HandleMkdir))))))
	mux.HandleFunc("/api/files/download", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.transfer.HandleDownload)))))
	mux.HandleFunc("/api/files/open", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.withControlRequired(s.transfer.HandleOpenFolder))))))

	s.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.peerListener = peer.Listen(ln, identity.ServerTLS())
	go func() { _ = s.httpServer.Serve(s.peerListener) }()
	s.RefreshRelay()
	go s.watchDisplays(runCtx)

	// Warm display, LAN, and real hardware encoder probe caches once at startup
	_, _ = s.getDisplaysCached(true)
	_ = s.getLANIPCached(true)
	go func() {
		_ = capture.DetectCapabilities()
		time.Sleep(600 * time.Millisecond)
		runtime.GC()
		debug.FreeOSMemory()
		winapi.TrimWorkingSet()
	}()
	debug.SetGCPercent(50)

	// Start LAN UDP discovery responder
	if err := discovery.StartResponder(runCtx, cfg.DiscoverPort, func() protocol.DiscoveryPacket {
		hostname, _ := os.Hostname()
		displays, _ := s.getDisplaysCached(false)
		ip, mac := s.getLANInfoCached(false)
		caps := capture.DetectCapabilities().ToProtocol()
		gpu := ""
		if len(displays) > 0 {
			gpu = displays[0].AdapterName
		}
		return protocol.DiscoveryPacket{
			PeerID:       s.identity.ID,
			Hostname:     hostname,
			IP:           ip,
			MAC:          mac,
			Port:         s.activePort(),
			DisplayCount: len(displays),
			GPU:          gpu,
			BackendLabel: caps.BackendLabel,
			Version:      protocol.Version,
		}
	}); err == nil {
		s.mu.Lock()
		s.discoverOK = true
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		s.discoverOK = false
		s.mu.Unlock()
		appendHostLog(fmt.Sprintf("UDP discovery port %d unavailable (%v)", cfg.DiscoverPort, err))
	}

	// Watch host clipboard for BOTH text and screenshot images; skips clipboard open & PNG encode
	// completely when 0 remote clients are connected (zero idle RAM/CPU spikes!)
	go s.clipSync.Watch(runCtx, s.hasActiveSessions, func(text string) {
		s.broadcastControl(protocol.ControlMessage{Type: "clipboard", Text: text})
	}, func(pngBytes []byte) {
		if !s.hasActiveSessions() {
			return
		}
		id := uuid.NewString()[:8]
		s.clipImgMu.Lock()
		s.clipImgID = id
		s.clipImgPNG = pngBytes
		s.clipImgMu.Unlock()
		s.broadcastControl(protocol.ControlMessage{Type: "clipboard_img", ImageID: id})
	})

	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.IP.IsUnspecified() {
		return fmt.Sprintf("127.0.0.1:%d", tcpAddr.Port), nil
	}
	return ln.Addr().String(), nil
}

func (s *Server) broadcastControl(msg protocol.ControlMessage) {
	s.mu.RLock()
	for _, sess := range s.sessions {
		sess.SendControl(msg)
	}
	s.mu.RUnlock()
}

func (s *Server) broadcastPrivacyUpdate() {
	s.mu.RLock()
	active := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		active = append(active, sess)
	}
	s.mu.RUnlock()
	for _, sess := range active {
		sess.pushStatus()
	}
	s.notifyStateChanged()
}

func (s *Server) SetPrivacyScreen(enable bool) error {
	return s.SetPrivacyScreenWithTimer(enable, 0)
}

func (s *Server) SetPrivacyScreenWithTimer(enable bool, autoOff time.Duration) error {
	if s.privacy == nil {
		return nil
	}
	if enable && s.stopping.Load() {
		return nil
	}
	if err := s.privacy.SetEnabledFor(enable, autoOff); err != nil {
		return err
	}
	s.broadcastPrivacyUpdate()
	return nil
}

func (s *Server) PrivacyScreenEnabled() bool {
	if s.privacy == nil {
		return false
	}
	return s.privacy.Enabled()
}

func (s *Server) Stop() {
	s.stopping.Store(true)
	winapi.SetPreventSystemSleep(false)
	// Shut down HTTP server FIRST so no concurrent /api/signal/offer can race on udpMux or sessions!
	if s.httpServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.httpServer.Shutdown(ctx)
		cancel()
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.DisconnectAll()
	s.audio.Stop()
	s.mu.Lock()
	mux := s.udpMux
	s.udpMux = nil
	conns := s.udpMuxConns
	s.udpMuxConns = nil
	s.mu.Unlock()
	if mux != nil {
		_ = mux.Close()
	}
	for _, conn := range conns {
		if conn != nil {
			_ = conn.Close()
		}
	}
	if s.privacy != nil {
		s.privacy.Close()
	}
}

func (s *Server) DisconnectAll() {
	s.mu.RLock()
	list := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	s.mu.RUnlock()
	for _, sess := range list {
		sess.Close()
	}
}

func (s *Server) removeSession(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	idle := len(s.sessions) == 0
	s.mu.Unlock()
	if idle {
		// Safety guarantee: ALWAYS turn off physical privacy screen when the last remote session ends!
		if s.privacy != nil && s.privacy.Enabled() {
			_ = s.privacy.SetEnabled(false)
		}
		go func() {
			runtime.GC()
			debug.FreeOSMemory()
			winapi.TrimWorkingSet()
		}()
	}
	s.notifyStateChanged()
}

func (s *Server) withRecovery(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				appendHostLog(fmt.Sprintf("HTTP panic on %s: %v\n%s", r.URL.Path, rec, string(debug.Stack())))
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next(w, r)
	}
}

func (s *Server) handleLocalShowPanel(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if host != "127.0.0.1" && host != "::1" && !strings.HasPrefix(host, "127.") {
		http.Error(w, "loopback only", http.StatusForbidden)
		return
	}
	s.mu.RLock()
	fn := s.onShowPanel
	s.mu.RUnlock()
	if fn != nil {
		go fn()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func isAllowedLANOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && protocol.IsPrivateOrMeshIP(ip) {
		return true
	}
	return false
}

func (s *Server) withCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !isAllowedLANOrigin(origin) {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-AirPane-PIN, X-Filename")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func (s *Server) withControlRequired(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.cfgStore.Get().AllowControl {
			http.Error(w, "被控端已关闭远程控制权限", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func remoteIPKey(remoteAddr string) string {
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(remoteAddr, "[]")
}

// pinRateLimitKey buckets IPv4 clients per-IP and IPv6 clients per-/64 prefix so an attacker
// cannot rotate IPv6 interface identifiers (/128) to evade PIN brute-force rate limiting.
func pinRateLimitKey(remoteAddr string) (key string, isPublic bool) {
	raw := remoteIPKey(remoteAddr)
	ip := net.ParseIP(raw)
	if ip == nil {
		return raw, false
	}
	isPublic = !protocol.IsPrivateOrMeshIP(ip)
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String(), isPublic
	}
	masked := ip.Mask(net.CIDRMask(64, 128))
	return masked.String() + "/64", isPublic
}

// withNetworkPolicy enforces WAN access controls for public IPv6 / port-forwarded connections:
// 1. LAN, loopback, and Mesh VPN overlays (Tailscale/ZeroTier/EasyTier/WireGuard/ULA/CGNAT) are always allowed.
// 2. Public Internet clients are rejected if LANAndVPNOnly is enabled, or if Host PIN is empty.
func (s *Server) withNetworkPolicy(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := net.ParseIP(remoteIPKey(r.RemoteAddr))
		if ip != nil && !protocol.IsPrivateOrMeshIP(ip) {
			cfg := s.cfgStore.Get()
			if cfg.LANAndVPNOnly {
				http.Error(w, "被控端已开启「仅限局域网与虚拟组网接入」，已拒绝公网直连", http.StatusForbidden)
				return
			}
			if strings.TrimSpace(cfg.PIN) == "" {
				http.Error(w, "公网/外网直连必须设置连接 PIN 码，请在被控端设置 PIN 后重试", http.StatusForbidden)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) withPIN(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.authorizedID(r) != "" {
			next(w, r)
			return
		}
		if s.identity != nil && r.URL.Path != "/api/pair" {
			if r.TLS != nil || s.cfgStore.Get().PairedOnly {
				http.Error(w, "请重新配对这台电脑", http.StatusUnauthorized)
				return
			}
			ip := net.ParseIP(remoteIPKey(r.RemoteAddr))
			if ip == nil || !ip.IsLoopback() {
				http.Error(w, "请升级控制端，使用加密连接", http.StatusUpgradeRequired)
				return
			}
		}
		expected := s.cfgStore.Get().PIN
		if expected != "" {
			ipKey, isPublic := pinRateLimitKey(r.RemoteAddr)
			now := time.Now()
			s.pinRateMu.Lock()
			if isPublic && now.Before(s.pubLockedUntil) {
				rem := int(time.Until(s.pubLockedUntil).Seconds()) + 1
				s.pinRateMu.Unlock()
				http.Error(w, fmt.Sprintf("公网 PIN 错误尝试过多，请 %d 秒后重试", rem), http.StatusTooManyRequests)
				return
			}
			st := s.pinRates[ipKey]
			if st != nil && now.Before(st.lockedUntil) {
				rem := int(time.Until(st.lockedUntil).Seconds()) + 1
				s.pinRateMu.Unlock()
				http.Error(w, fmt.Sprintf("PIN 错误次数过多，请 %d 秒后重试", rem), http.StatusTooManyRequests)
				return
			}
			s.pinRateMu.Unlock()

			got := r.Header.Get("X-AirPane-PIN")
			if got == "" {
				got = r.URL.Query().Get("pin")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
				// Count failed attempts only when a non-empty wrong PIN was supplied (avoid locking on initial probe)
				if got != "" {
					s.pinRateMu.Lock()
					st := s.pinRates[ipKey]
					if st == nil || now.Sub(st.firstFailAt) > 60*time.Second {
						st = &pinAttemptState{firstFailAt: now}
						s.pinRates[ipKey] = st
					}
					st.failures++
					if st.failures >= 5 {
						lockDur := 30 * time.Second
						if isPublic {
							lockDur = 60 * time.Second
						}
						st.lockedUntil = now.Add(lockDur)
						st.failures = 0
					}
					if isPublic {
						if now.Sub(s.pubFirstFailAt) > 60*time.Second {
							s.pubFirstFailAt = now
							s.pubFailCount = 0
						}
						s.pubFailCount++
						if s.pubFailCount >= 20 {
							s.pubLockedUntil = now.Add(90 * time.Second)
							s.pubFailCount = 0
						}
					}
					if len(s.pinRates) > 256 {
						clear(s.pinRates)
					}
					s.pinRateMu.Unlock()
				}
				http.Error(w, "PIN 码错误", http.StatusUnauthorized)
				return
			}
			s.pinRateMu.Lock()
			delete(s.pinRates, ipKey)
			s.pinRateMu.Unlock()
		}
		next(w, r)
	}
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	hostname, _ := os.Hostname()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"peer_id":  s.IdentityID(),
		"ok":       true,
		"hostname": hostname,
		"version":  protocol.Version,
		"pin_req":  s.cfgStore.Get().PIN != "",
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	hostname, _ := os.Hostname()
	displays, _ := s.getDisplaysCached(false)
	ip, mac := s.getLANInfoCached(false)
	caps := capture.DetectCapabilities()
	cfg := s.cfgStore.Get()

	info := protocol.HostInfo{
		Locked:        winapi.SessionLocked(),
		PeerID:        s.IdentityID(),
		Hostname:      hostname,
		IP:            ip,
		MAC:           mac,
		Port:          s.activePort(),
		Version:       protocol.Version,
		Displays:      displays,
		Encoders:      caps.Encoders,
		Caps:          caps.ToProtocol(),
		Endpoints:     s.getEndpointsCached(false),
		AudioReady:    caps.HasOpus && cfg.AudioEnabled,
		FFmpegFound:   caps.FFmpegPath != "",
		AllowPreview:  cfg.AllowPreview,
		PrivacyActive: s.PrivacyScreenEnabled(),
	}
	if r.TLS != nil && !cfg.LANAndVPNOnly && cfg.Relay.Valid() {
		info.RelayAddress, info.RelayID = cfg.Relay.Address, cfg.Relay.ID
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

func (s *Server) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	if !s.cfgStore.Get().AllowPreview {
		http.Error(w, "被控端已关闭桌面缩略图预览", http.StatusForbidden)
		return
	}
	displays, err := s.getDisplaysCached(false)
	if err != nil || len(displays) == 0 {
		http.Error(w, "未检测到可用显示器", http.StatusServiceUnavailable)
		return
	}
	dispID := displays[0].ID
	if q := r.URL.Query().Get("display"); q != "" {
		if id, err := strconv.Atoi(q); err == nil && id > 0 {
			dispID = id
		}
	}
	chosen := displays[0]
	for _, d := range displays {
		if d.ID == dispID {
			chosen = d
			break
		}
	}
	force := r.URL.Query().Get("force") == "1"

	s.thumbMu.Lock()
	if !force && s.thumbDispID == chosen.ID && len(s.thumbBytes) > 0 && time.Since(s.thumbAt) < 3*time.Second {
		cached := s.thumbBytes
		s.thumbMu.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(cached)
		return
	}
	s.thumbMu.Unlock()

	data, err := capture.CaptureThumbnailJPEG(r.Context(), chosen, 760)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.thumbMu.Lock()
	s.thumbDispID = chosen.ID
	s.thumbBytes = data
	s.thumbAt = time.Now()
	s.thumbMu.Unlock()

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handlePrivacy(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"enabled": s.PrivacyScreenEnabled()})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.cfgStore.Get().AllowControl {
		http.Error(w, "被控端已关闭远程控制权限", http.StatusForbidden)
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := s.SetPrivacyScreen(req.Enabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "enabled": s.PrivacyScreenEnabled()})
}

func (s *Server) handleOffer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.stopping.Load() {
		http.Error(w, "host shutting down", http.StatusServiceUnavailable)
		return
	}
	var req protocol.SignalOfferRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	sess, resp, err := s.createSession(r.RemoteAddr, req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.mu.Lock()
	sess.peerID = s.authorizedID(r)
	if r.TLS != nil && sess.peerID == "" {
		s.mu.Unlock()
		sess.Close()
		http.Error(w, "授权已撤销", http.StatusUnauthorized)
		return
	}
	if s.stopping.Load() || sess.IsClosed() {
		s.mu.Unlock()
		sess.Close()
		http.Error(w, "session closed during handshake", http.StatusServiceUnavailable)
		return
	}
	wasEmpty := len(s.sessions) == 0
	s.sessions[sess.ID] = sess
	s.mu.Unlock()
	if wasEmpty && s.cfgStore.Get().AutoPrivacyScreen && s.hasActiveSessions() {
		_ = s.SetPrivacyScreen(true)
		if !s.hasActiveSessions() {
			_ = s.SetPrivacyScreen(false)
		}
		resp.Active.PrivacyScreen = s.PrivacyScreenEnabled()
	}
	s.notifyStateChanged()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// handleClipboardImage handles bidirectional screenshot/image clipboard sync over LAN HTTP.
func (s *Server) handleClipboardImage(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.clipImgMu.RLock()
		data := s.clipImgPNG
		s.clipImgMu.RUnlock()
		if len(data) == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	case http.MethodPost:
		if !s.cfgStore.Get().AllowControl {
			http.Error(w, "被控端已关闭远程控制权限", http.StatusForbidden)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
		if err != nil || len(data) < 16 {
			http.Error(w, "invalid image payload", http.StatusBadRequest)
			return
		}
		if err := s.clipSync.ApplyRemoteImage(data); err != nil {
			http.Error(w, "apply clipboard image failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "bytes": len(data)})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// Snapshot builds the live state for the Host dashboard panel.
func (s *Server) Snapshot(forceRefresh bool) DashboardSnapshot {
	hostname, _ := os.Hostname()
	displays, _ := s.getDisplaysCached(forceRefresh)
	caps := capture.DetectCapabilities()
	cfg := s.cfgStore.Get()

	s.mu.RLock()
	sessions := make([]SessionSnapshot, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess.Snapshot())
	}
	portConflict := s.portConflict
	discoverOK := s.discoverOK
	webrtcUDPPort := s.webrtcUDPPort
	s.mu.RUnlock()

	ip, mac := s.getLANInfoCached(forceRefresh)
	return DashboardSnapshot{
		Standby:           winapi.StandbyInstalled(),
		PeerID:            s.IdentityID(),
		Grants:            s.grants(),
		Relay:             cfg.Relay.Relay,
		PairedOnly:        cfg.PairedOnly,
		Hostname:          hostname,
		LANIP:             ip,
		LANIPs:            discovery.GetAllLANIPs(),
		Endpoints:         s.getEndpointsCached(forceRefresh),
		LANMAC:            mac,
		Port:              s.activePort(),
		ExpectedPort:      cfg.Port,
		PortConflict:      portConflict,
		DiscoverOK:        discoverOK,
		WebRTCUDPPort:     webrtcUDPPort,
		PIN:               cfg.PIN,
		ReceiveDir:        cfg.ReceiveDir,
		AllowControl:      cfg.AllowControl,
		AllowPreview:      cfg.AllowPreview,
		AutoPrivacyScreen: cfg.AutoPrivacyScreen,
		PrivacyScreen:     s.PrivacyScreenEnabled(),
		AudioEnabled:      cfg.AudioEnabled,
		PreventSleep:      cfg.PreventSleep,
		LANAndVPNOnly:     cfg.LANAndVPNOnly,
		FFmpegPath:        caps.FFmpegPath,
		Encoders:          caps.Encoders,
		Caps:              caps.ToProtocol(),
		HasNVENC:          caps.HasNVENC,
		HasHEVC:           caps.HasHEVC,
		HasOpus:           caps.HasOpus,
		Autostart:         winapi.IsAutostartEnabled(),
		ElevatedTask:      s.getElevatedTaskCached(forceRefresh),
		AppInstall:        winapi.GetAppInstallStatus(),
		HostMemMB:         winapi.CurrentWorkingSetMB(),
		Displays:          displays,
		Sessions:          sessions,
	}
}

func (s *Server) UpdateConfig(pin string, allowControl, audioEnabled, preventSleep bool, receiveDir string) error {
	cur := s.cfgStore.Get()
	return s.UpdateConfigEx(pin, allowControl, cur.AllowPreview, cur.AutoPrivacyScreen, audioEnabled, preventSleep, receiveDir)
}

func (s *Server) UpdateConfigEx(pin string, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep bool, receiveDir string) error {
	cur := s.cfgStore.Get()
	return s.UpdateConfigV2(pin, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep, cur.LANAndVPNOnly, receiveDir)
}

func (s *Server) UpdateConfigV2(pin string, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep, lanAndVPNOnly bool, receiveDir string) error {
	return s.UpdateAccess(pin, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep, lanAndVPNOnly, receiveDir, nil)
}

func (s *Server) UpdateAccess(pin string, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep, lanAndVPNOnly bool, receiveDir string, pairedOnly *bool) error {
	var relayChanged bool
	err := s.cfgStore.Update(func(c *Config) {
		if pin != "" {
			c.PIN = pin
		}
		c.AllowControl = allowControl
		c.AllowPreview = allowPreview
		c.AutoPrivacyScreen = autoPrivacy
		c.AudioEnabled = audioEnabled
		c.PreventSleep = preventSleep
		relayChanged = c.LANAndVPNOnly != lanAndVPNOnly
		c.LANAndVPNOnly = lanAndVPNOnly
		if pairedOnly != nil {
			c.PairedOnly = *pairedOnly
		}
		if receiveDir != "" {
			c.ReceiveDir = receiveDir
		}
	})
	if err != nil {
		return err
	}
	if relayChanged {
		s.RefreshRelay()
	}
	winapi.SetPreventSystemSleep(preventSleep)
	if receiveDir != "" {
		s.transfer.SetReceiveDir(receiveDir)
	}
	// Apply updated control/audio permissions immediately to active sessions
	s.mu.RLock()
	active := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		active = append(active, sess)
	}
	s.mu.RUnlock()
	for _, sess := range active {
		if !allowControl {
			sess.injector.ReleaseAll()
		}
		sess.mu.Lock()
		wantClientAudio := sess.cfg.Audio
		sess.mu.Unlock()
		sess.setAudio(wantClientAudio)
	}
	s.notifyStateChanged()
	return err
}

func (s *Server) ConfigStore() *ConfigStore {
	return s.cfgStore
}

func (s *Server) activePort() int {
	s.mu.RLock()
	bp := s.boundPort
	s.mu.RUnlock()
	if bp > 0 {
		return bp
	}
	return s.cfgStore.Get().Port
}

func (s *Server) currentUDPMux() ice.UDPMux {
	s.mu.RLock()
	m := s.udpMux
	s.mu.RUnlock()
	return m
}

func (s *Server) TransferManager() *transfer.Manager {
	return s.transfer
}
