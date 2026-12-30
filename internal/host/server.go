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
	"airpane/internal/lan"
	"airpane/internal/peer"
	"airpane/internal/protocol"
	"airpane/internal/transfer"
	"airpane/internal/winapi"
)

// DashboardSnapshot represents the full host status displayed in AirPane's Host view.
type DashboardSnapshot struct {
	Standby           bool                       `json:"standby"`
	PeerID            string                     `json:"peer_id,omitempty"`
	Grants            []peer.Grant               `json:"grants,omitempty"`
	PairedOnly        bool                       `json:"paired_only"`
	Hostname          string                     `json:"hostname"`
	DeviceName        string                     `json:"device_name"`
	SystemName        string                     `json:"system_name"`
	NamePrompted      bool                       `json:"name_prompted"`
	ControlPrompted   bool                       `json:"control_prompted"`
	LANIP             string                     `json:"lan_ip"`
	LANIPs            []string                   `json:"lan_ips,omitempty"`
	Endpoints         []protocol.NetworkEndpoint `json:"endpoints,omitempty"`
	LANMAC            string                     `json:"lan_mac"`
	Port              int                        `json:"port"`
	ExpectedPort      int                        `json:"expected_port"`
	PortConflict      bool                       `json:"port_conflict"`
	DiscoverOK        bool                       `json:"discover_ok"`
	WebRTCUDPPort     int                        `json:"webrtc_udp_port,omitempty"`
	PIN               string                     `json:"pin"`
	ReceiveDir        string                     `json:"receive_dir"`
	AllowControl      bool                       `json:"allow_control"`
	AllowPreview      bool                       `json:"allow_preview"`
	AutoPrivacyScreen bool                       `json:"auto_privacy_screen"`
	AudioEnabled      bool                       `json:"audio_enabled"`
	PreventSleep      bool                       `json:"prevent_sleep"`
	PrivacyScreen     bool                       `json:"privacy_screen"`
	DetectingEncoder  bool                       `json:"detecting_encoder"`
	FFmpegPath        string                     `json:"ffmpeg_path"`
	Encoders          []string                   `json:"encoders"`
	Caps              protocol.HostCapabilities  `json:"caps"`
	HasNVENC          bool                       `json:"has_nvenc"`
	HasHEVC           bool                       `json:"has_hevc"`
	HasOpus           bool                       `json:"has_opus"`
	Autostart         bool                       `json:"autostart"`
	ElevatedTask      bool                       `json:"elevated_task"`
	AdminLoginReady   bool                       `json:"admin_login_ready"`
	RunningAsAdmin    bool                       `json:"running_as_admin"`
	AppInstall        winapi.AppInstallStatus    `json:"app_install"`
	HostMemMB         float64                    `json:"host_mem_mb"`
	Displays          []protocol.DisplayInfo     `json:"displays"`
	Sessions          []SessionSnapshot          `json:"sessions"`
}

type pinAttemptState struct {
	failures    int
	firstFailAt time.Time
	lockedUntil time.Time
}

type sessionClipboard interface {
	Watch(context.Context, func() bool, func(string), func([]byte))
	ApplyRemote(string) error
	ApplyRemoteImage(io.Reader) error
	CopyForSession(string) error
}

// Server hosts signaling, file transfer, LAN discovery, text+image clipboard sync, privacy screen, and WebRTC sessions.
type Server struct {
	identity   *peer.Identity
	cfgStore   *ConfigStore
	resolveLAN func(string) (winapi.LANProfile, error)
	inbound    sync.Map // *sharedConn -> confirmed network token
	transfer   *transfer.Manager
	audio      *capture.AudioBroadcaster
	clipSync   sessionClipboard
	privacy    *winapi.PrivacyScreen

	updateGate sync.RWMutex
	loginGate  sync.RWMutex // serialize interactive permission changes with incoming handshakes
	mu         sync.RWMutex
	sessions   map[string]*Session
	onChange   func()
	stopping   atomic.Bool

	// PIN attempt limits per IPv4 address or IPv6 /64.
	pinRateMu sync.Mutex
	pinRates  map[string]*pinAttemptState

	// Cached hardware discovery to eliminate idle DXGI/NIC/schtasks polling
	cacheMu         sync.RWMutex
	cachedDisp      []protocol.DisplayInfo
	cachedDispAt    time.Time
	cachedIP        string
	cachedMAC       string
	cachedIPAt      time.Time
	cachedEndpoints []protocol.NetworkEndpoint
	cachedEndpAt    time.Time
	cachedEndpPort  int
	cachedTask      winapi.LoginState
	cachedTaskAt    time.Time
	cachedInstall   winapi.AppInstallStatus
	cachedInstallAt time.Time

	// Latest host clipboard image for LAN HTTP fetch by clients
	clipImgPNG []byte // guarded by mu, valid only while sharing

	// On-demand desktop preview thumbnail cache (3s TTL)
	thumbMu     sync.Mutex
	thumbDispID int
	thumbBytes  []byte
	thumbAt     time.Time

	httpServer    *http.Server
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
		cfgStore:   cfgStore,
		resolveLAN: winapi.ApprovedLAN,
		transfer:   transfer.NewManager(cfg.ReceiveDir),
		audio:      capture.NewAudioBroadcaster(),
		clipSync:   winapi.NewClipboardSync(),
		privacy:    winapi.NewPrivacyScreen(),
		sessions:   make(map[string]*Session),
		pinRates:   make(map[string]*pinAttemptState),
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
	_ = winapi.AsOrdinary(func() error {
		_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
		if info, err := os.Stat(logPath); err == nil && info.Size() > 1024*1024 {
			_ = os.Remove(logPath)
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
		return err
	})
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
		// Retry immediately if the machine booted before it received a LAN address.
		if s.cachedIP != "" && time.Since(s.cachedIPAt) < 10*time.Second {
			ip, mac := s.cachedIP, s.cachedMAC
			s.cacheMu.RUnlock()
			return ip, mac
		}
		s.cacheMu.RUnlock()
	}
	var ip, mac string
	if p, ok := s.sharedLAN(); ok {
		ip, mac = discovery.PreferredAddress(p.Nets)
	} else {
		ip, mac = discovery.GetBestLANIPAndMAC()
	}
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

// LANAddress skips the monitor, installed services, startup task and
// session queries of a full dashboard refresh for tray and discovery.
func (s *Server) LANAddress() (ip, mac string, port int) {
	ip, mac = s.getLANInfoCached(false)
	return ip, mac, s.activePort()
}

func (s *Server) getEndpointsCached(force bool) []protocol.NetworkEndpoint {
	port := s.activePort()
	if !force {
		s.cacheMu.RLock()
		if port == s.cachedEndpPort && len(s.cachedEndpoints) > 0 && time.Since(s.cachedEndpAt) < 8*time.Second {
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
	s.cachedEndpPort = port
	s.cachedEndpAt = time.Now()
	s.cacheMu.Unlock()
	out := make([]protocol.NetworkEndpoint, len(eps))
	copy(out, eps)
	return out
}

func (s *Server) getElevatedTaskCached(force bool) winapi.LoginState {
	if !force {
		s.cacheMu.RLock()
		if !s.cachedTaskAt.IsZero() && time.Since(s.cachedTaskAt) < 15*time.Second {
			v := s.cachedTask
			s.cacheMu.RUnlock()
			return v
		}
		s.cacheMu.RUnlock()
	}
	v := winapi.ReadLoginState()
	s.cacheMu.Lock()
	s.cachedTask = v
	s.cachedTaskAt = time.Now()
	s.cacheMu.Unlock()
	return v
}

// The three-second hub heartbeat only displays shortcut information in
// Settings. Opening Settings and either shortcut action force a fresh read.
// Never use this display-only cache for a launch or permission decision.
func (s *Server) installStatus(force bool) winapi.AppInstallStatus {
	s.cacheMu.RLock()
	st, at := s.cachedInstall, s.cachedInstallAt
	s.cacheMu.RUnlock()
	if !force && time.Since(at) < 15*time.Second {
		return st
	}
	start := time.Now()
	st = winapi.GetAppInstallStatus()
	s.cacheMu.Lock()
	if !start.Before(s.cachedInstallAt) {
		s.cachedInstall, s.cachedInstallAt = st, start
	}
	st = s.cachedInstall
	s.cacheMu.Unlock()
	return st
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
	s.cancel = cancel

	cfg := s.cfgStore.Get()
	winapi.SetPreventSystemSleep(cfg.PreventSleep)

	listeners, err := listenHost(cfg.Port)
	conflict := err != nil
	if conflict {
		appendHostLog(fmt.Sprintf("TCP port %d unavailable (%v); using a temporary port", cfg.Port, err))
		listeners, err = listenHost(0)
		if err != nil {
			cancel()
			winapi.SetPreventSystemSleep(false)
			return "", err
		}
	}
	ln := listeners[0]
	s.mu.Lock()
	s.boundPort = ln.Addr().(*net.TCPAddr).Port
	s.portConflict = conflict
	s.mu.Unlock()

	// Refresh LAN candidates when a session starts, including after Wi-Fi changes.
	var udpConns []net.PacketConn
	c4, err4 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: protocol.DefaultWebRTCUDPPort})
	if err4 != nil {
		// Reserve a single fallback port before configuring the firewall.
		appendHostLog(fmt.Sprintf("WebRTC UDPv4 port %d unavailable (%v), reserving another", protocol.DefaultWebRTCUDPPort, err4))
		c4, err4 = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	}
	if err4 == nil {
		mediaPort := c4.LocalAddr().(*net.UDPAddr).Port
		// Raise socket buffers above Windows' 64 KB default so IDR keyframe bursts never drop in kernel!
		_ = c4.SetReadBuffer(4 * 1024 * 1024)
		_ = c4.SetWriteBuffer(2 * 1024 * 1024)
		udpConns = append(udpConns, c4)
		var c6 net.PacketConn
		if conn6, err6 := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: mediaPort}); err6 == nil {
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
			s.webrtcUDPPort = mediaPort
			s.mu.Unlock()
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/pair", s.withRecovery(s.withNetworkPolicy(s.handlePair)))
	mux.HandleFunc("/api/ping", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.handlePing))))
	mux.HandleFunc("/api/info", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleInfo)))))
	mux.HandleFunc("/api/thumbnail", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleThumbnail)))))
	mux.HandleFunc("/api/privacy", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handlePrivacy)))))
	mux.HandleFunc("/api/signal/offer", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleOffer)))))
	mux.HandleFunc("/api/clipboard/image", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.handleClipboardImage)))))
	mux.HandleFunc("/api/files/upload", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.withControlRequired(winapi.OrdinaryFiles(s.transfer.HandleUpload)))))))
	mux.HandleFunc("/api/files/list", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(winapi.OrdinaryFiles(s.transfer.HandleList))))))
	mux.HandleFunc("/api/files/mkdir", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.withControlRequired(winapi.OrdinaryFiles(s.transfer.HandleMkdir)))))))
	mux.HandleFunc("/api/files/download", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(winapi.OrdinaryFiles(s.transfer.HandleDownload))))))
	mux.HandleFunc("/api/files/open", s.withRecovery(s.withCORS(s.withNetworkPolicy(s.withPIN(s.withControlRequired(winapi.OrdinaryFiles(s.transfer.HandleOpenFolder)))))))

	s.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.serveHost(listeners)
	go s.watchDisplays(runCtx)
	go s.watchNetwork(runCtx)

	// LAN discovery does not wait for the GPU probe.
	discErr := s.startDiscovery(runCtx, cfg.DiscoverPort)
	if discErr != nil {
		appendHostLog(fmt.Sprintf("UDP discovery port %d unavailable (%v), retrying", cfg.DiscoverPort, discErr))
	}
	if conflict || discErr != nil {
		var temporary []net.Listener
		if conflict {
			temporary = listeners
		}
		go s.recoverPorts(runCtx, cfg, temporary, discErr != nil)
	}

	debug.SetGCPercent(50)
	go func() {
		_, _ = s.getDisplaysCached(false)
		_, _ = s.getLANInfoCached(false)
		_ = capture.DetectCapabilities()
		time.Sleep(600 * time.Millisecond)
		s.releaseIdleMemory()
	}()

	// Watch host clipboard for BOTH text and screenshot images; skips clipboard open & PNG encode
	// completely when 0 remote clients are connected (zero idle RAM/CPU spikes!)
	go s.clipSync.Watch(runCtx, s.hasActiveSessions, func(text string) {
		s.broadcastControl(protocol.ControlMessage{Type: "clipboard", Text: text})
	}, func(pngBytes []byte) {
		id := uuid.NewString()[:8]
		if !s.cacheClipboardImage(pngBytes) {
			return
		}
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

func (s *Server) releaseIdleMemory() {
	if !s.hasActiveSessions() {
		// FreeOSMemory already performs a GC. Never force a working-set
		// trim during a stream or when closing an unrelated UI process.
		debug.FreeOSMemory()
	}
}

func (s *Server) cacheClipboardImage(data []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) == 0 {
		return false
	}
	s.clipImgPNG = data
	return true
}

func (s *Server) removeSession(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	idle := len(s.sessions) == 0
	if idle {
		s.clipImgPNG = nil
	}
	s.mu.Unlock()
	if idle {
		// Safety guarantee: ALWAYS turn off physical privacy screen when the last remote session ends!
		if s.privacy != nil && s.privacy.Enabled() {
			_ = s.privacy.SetEnabled(false)
		}
		go s.releaseIdleMemory()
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

func isAllowedLANOrigin(origin string, allowed func(net.IP) bool) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(u.Hostname(), "localhost") || allowed(net.ParseIP(u.Hostname()))
}

func (s *Server) withCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !isAllowedLANOrigin(origin, lan.Allowed) {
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
func pinRateLimitKey(remoteAddr string) string {
	raw := remoteIPKey(remoteAddr)
	ip := net.ParseIP(raw)
	if ip == nil {
		return raw
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

func (s *Server) withPIN(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.authorizedID(r) != "" {
			next(w, r)
			return
		}
		if s.identity != nil && r.URL.Path != "/api/pair" {
			cfg := s.cfgStore.Get()
			if r.TLS != nil || cfg.PairedOnly {
				if r.URL.Path == "/api/info" && (cfg.PairedOnly || cfg.PIN == "") {
					w.Header().Set("X-AirPane-Pairing", "invite")
				}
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
			ipKey := pinRateLimitKey(r.RemoteAddr)
			now := time.Now()
			s.pinRateMu.Lock()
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
						st.lockedUntil = now.Add(30 * time.Second)
						st.failures = 0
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
	cfg := s.cfgStore.Get()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"peer_id":  s.IdentityID(),
		"ok":       true,
		"hostname": cfg.DisplayName(),
		"version":  protocol.Version,
		"pin_req":  cfg.PIN != "",
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	s.refreshClientName(r)
	displays, _ := s.getDisplaysCached(false)
	p, _ := r.Context().Value(requestLANKey{}).(winapi.LANProfile)
	ip, mac := discovery.PreferredAddress(p.Nets)
	caps := capture.DetectCapabilities()
	cfg := s.cfgStore.Get()

	info := protocol.HostInfo{
		Locked:        winapi.SessionLocked(),
		PeerID:        s.IdentityID(),
		Hostname:      cfg.DisplayName(),
		IP:            ip,
		MAC:           mac,
		Port:          s.activePort(),
		Version:       protocol.Version,
		Displays:      displays,
		Encoders:      caps.Encoders,
		Caps:          caps.ToProtocol(),
		Endpoints:     discovery.Endpoints(p.Nets, s.activePort()),
		AudioReady:    caps.HasOpus && cfg.AudioEnabled,
		FFmpegFound:   caps.FFmpegPath != "",
		AllowPreview:  cfg.AllowPreview,
		PrivacyActive: s.PrivacyScreenEnabled(),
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
	if !s.loginGate.TryRLock() {
		http.Error(w, "本机正在确认管理员窗口控制，请稍后重试", http.StatusServiceUnavailable)
		return
	}
	defer s.loginGate.RUnlock()
	var req protocol.SignalOfferRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	network, _ := r.Context().Value(requestLANKey{}).(winapi.LANProfile)
	sess, resp, err := s.createSession(r.RemoteAddr, req, network)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if network.Token != "" {
		if live, ok := s.sharedLAN(); !ok || network.Token != live.Token {
			sess.Close()
			http.Error(w, "网络已变化，请重新确认", http.StatusForbidden)
			return
		}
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
		s.mu.RLock()
		data := s.clipImgPNG
		s.mu.RUnlock()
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
		if r.ContentLength > winapi.MaxClipboardPNG {
			http.Error(w, "image too large", http.StatusRequestEntityTooLarge)
			return
		}
		body := &io.LimitedReader{R: r.Body, N: winapi.MaxClipboardPNG}
		if err := s.clipSync.ApplyRemoteImage(body); err != nil {
			http.Error(w, "apply clipboard image failed: "+err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "bytes": winapi.MaxClipboardPNG - body.N})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// Freeze new handshakes while a local permission dialog is open. An
// existing controller must not be able to accept a permanent grant.
func (s *Server) BeginLoginChange() bool {
	if !s.loginGate.TryLock() {
		return false
	}
	s.mu.RLock()
	free := len(s.sessions) == 0 && !s.stopping.Load()
	s.mu.RUnlock()
	if !free {
		s.loginGate.Unlock()
	}
	return free
}

func (s *Server) EndLoginChange() { s.loginGate.Unlock() }

// Snapshot builds the live state for the Host dashboard panel.
func (s *Server) Snapshot(forceRefresh bool) DashboardSnapshot {
	displays, _ := s.getDisplaysCached(forceRefresh)
	// The hub can discover other PCs and display this PC's PIN while FFmpeg starts.
	caps, ready := capture.CachedCapabilities()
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
	endpoints := s.getEndpointsCached(forceRefresh)
	ips := make([]string, 0, len(endpoints))
	for _, ep := range endpoints {
		ips = append(ips, ep.IP)
	}
	login := s.getElevatedTaskCached(forceRefresh)
	return DashboardSnapshot{
		Standby:           winapi.StandbyInstalled(),
		PeerID:            s.IdentityID(),
		Grants:            s.grants(),
		PairedOnly:        cfg.PairedOnly,
		Hostname:          cfg.DisplayName(),
		DeviceName:        cfg.DeviceName,
		SystemName:        systemName(),
		NamePrompted:      cfg.NamePrompted,
		ControlPrompted:   cfg.ControlPrompted,
		LANIP:             ip,
		LANIPs:            ips,
		Endpoints:         endpoints,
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
		DetectingEncoder:  !ready,
		FFmpegPath:        caps.FFmpegPath,
		Encoders:          caps.Encoders,
		Caps:              caps.ToProtocol(),
		HasNVENC:          caps.HasNVENC,
		HasHEVC:           caps.HasHEVC,
		HasOpus:           caps.HasOpus,
		Autostart:         winapi.IsAutostartEnabled(),
		ElevatedTask:      login.Installed,
		AdminLoginReady:   login.Enabled,
		RunningAsAdmin:    winapi.IsCurrentProcessElevated(),
		AppInstall:        s.installStatus(forceRefresh),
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
	return s.UpdateAccess(pin, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep, receiveDir, nil)
}

func (s *Server) UpdateAccess(pin string, allowControl, allowPreview, autoPrivacy, audioEnabled, preventSleep bool, receiveDir string, pairedOnly *bool) error {
	err := s.cfgStore.Update(func(c *Config) {
		if pin != "" {
			c.PIN = pin
		}
		c.AllowControl = allowControl
		c.AllowPreview = allowPreview
		c.AutoPrivacyScreen = autoPrivacy
		c.AudioEnabled = audioEnabled
		c.PreventSleep = preventSleep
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
		sess.pushStatus()
	}
	s.notifyStateChanged()
	return err
}

func (s *Server) ConfigStore() *ConfigStore {
	return s.cfgStore
}

// LANPorts returns the live listeners without a full dashboard snapshot or PIN.
func (s *Server) LANPorts() winapi.LANPorts {
	s.mu.RLock()
	media := s.webrtcUDPPort
	s.mu.RUnlock()
	return winapi.LANPorts{TCP: s.activePort(), Discovery: s.cfgStore.Get().DiscoverPort, Media: media}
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
