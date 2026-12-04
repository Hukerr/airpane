//go:build windows

package host

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"

	"airpane/internal/capture"
	"airpane/internal/discovery"
	"airpane/internal/protocol"
	"airpane/internal/transfer"
	"airpane/internal/winapi"
)

// DashboardSnapshot represents the full host status displayed in AirPane's Host view.
type DashboardSnapshot struct {
	Hostname          string                    `json:"hostname"`
	LANIP             string                    `json:"lan_ip"`
	LANIPs            []string                  `json:"lan_ips,omitempty"`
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
	PrivacyScreen     bool                      `json:"privacy_screen"`
	AudioEnabled      bool                      `json:"audio_enabled"`
	PreventSleep      bool                      `json:"prevent_sleep"`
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

// Server hosts signaling, file transfer, LAN discovery, text+image clipboard sync, privacy screen, and WebRTC sessions.
type Server struct {
	cfgStore *ConfigStore
	transfer *transfer.Manager
	audio    *capture.AudioBroadcaster
	clipSync *winapi.ClipboardSync
	privacy  *winapi.PrivacyScreen

	mu          sync.RWMutex
	sessions    map[string]*Session
	onChange    func()
	onShowPanel func()

	// Cached hardware discovery to eliminate idle DXGI/NIC/schtasks polling
	cacheMu        sync.RWMutex
	cachedDisp     []protocol.DisplayInfo
	cachedDispAt   time.Time
	cachedIP       string
	cachedMAC      string
	cachedIPAt     time.Time
	cachedTask     bool
	cachedTaskAt   time.Time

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
	udpMuxConn    net.PacketConn
	udpMux        ice.UDPMux
	webrtcUDPPort int
	cancel        context.CancelFunc
}

func NewServer(cfgStore *ConfigStore) *Server {
	cfg := cfgStore.Get()
	return &Server{
		cfgStore: cfgStore,
		transfer: transfer.NewManager(cfg.ReceiveDir),
		audio:    capture.NewAudioBroadcaster(),
		clipSync: winapi.NewClipboardSync(),
		privacy:  winapi.NewPrivacyScreen(),
		sessions: make(map[string]*Session),
	}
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
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	cfg := s.cfgStore.Get()
	winapi.SetPreventSystemSleep(cfg.PreventSleep)

	ln, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", cfg.Port))
	if err != nil {
		// Fall back in-memory without corrupting the saved port in host.json,
		// and record portConflict so the UI alerts the user immediately.
		s.portConflict = true
		appendHostLog(fmt.Sprintf("TCP port %d already in use (%v); falling back to ephemeral port", cfg.Port, err))
		ln, err = net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			cancel()
			return "", err
		}
	} else {
		s.portConflict = false
	}
	s.listener = ln
	s.boundPort = ln.Addr().(*net.TCPAddr).Port

	// Bind single well-known UDP mux port (9479) for firewall-friendly WebRTC ICE.
	// Falls back silently to ephemeral UDP ports if 9479 is occupied.
	if udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: protocol.DefaultWebRTCUDPPort}); err == nil {
		s.udpMuxConn = udpConn
		s.udpMux = webrtc.NewICEUDPMux(nil, udpConn)
		s.webrtcUDPPort = protocol.DefaultWebRTCUDPPort
	} else {
		appendHostLog(fmt.Sprintf("WebRTC UDP mux port %d unavailable (%v); using ephemeral UDP", protocol.DefaultWebRTCUDPPort, err))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/ping", s.withRecovery(s.withCORS(s.handlePing)))
	mux.HandleFunc("/api/local/show-panel", s.withRecovery(s.handleLocalShowPanel))
	mux.HandleFunc("/api/info", s.withRecovery(s.withCORS(s.withPIN(s.handleInfo))))
	mux.HandleFunc("/api/thumbnail", s.withRecovery(s.withCORS(s.withPIN(s.handleThumbnail))))
	mux.HandleFunc("/api/privacy", s.withRecovery(s.withCORS(s.withPIN(s.handlePrivacy))))
	mux.HandleFunc("/api/signal/offer", s.withRecovery(s.withCORS(s.withPIN(s.handleOffer))))
	mux.HandleFunc("/api/clipboard/image", s.withRecovery(s.withCORS(s.withPIN(s.handleClipboardImage))))
	mux.HandleFunc("/api/files/upload", s.withRecovery(s.withCORS(s.withPIN(s.transfer.HandleUpload))))
	mux.HandleFunc("/api/files/list", s.withRecovery(s.withCORS(s.withPIN(s.transfer.HandleList))))
	mux.HandleFunc("/api/files/mkdir", s.withRecovery(s.withCORS(s.withPIN(s.transfer.HandleMkdir))))
	mux.HandleFunc("/api/files/download", s.withRecovery(s.withCORS(s.withPIN(s.transfer.HandleDownload))))
	mux.HandleFunc("/api/files/open", s.withRecovery(s.withCORS(s.withPIN(s.transfer.HandleOpenFolder))))

	s.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = s.httpServer.Serve(ln)
	}()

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
		s.discoverOK = true
	} else {
		s.discoverOK = false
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

	return ln.Addr().String(), nil
}

func (s *Server) broadcastControl(msg protocol.ControlMessage) {
	s.mu.RLock()
	for _, sess := range s.sessions {
		sess.SendControl(msg)
	}
	s.mu.RUnlock()
}

func (s *Server) SetPrivacyScreen(enable bool) error {
	if s.privacy == nil {
		return nil
	}
	if err := s.privacy.SetEnabled(enable); err != nil {
		return err
	}
	// Broadcast updated privacy status to all connected remote controllers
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
	return nil
}

func (s *Server) PrivacyScreenEnabled() bool {
	if s.privacy == nil {
		return false
	}
	return s.privacy.Enabled()
}

func (s *Server) Stop() {
	winapi.SetPreventSystemSleep(false)
	if s.privacy != nil {
		s.privacy.Close()
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.DisconnectAll()
	s.audio.Stop()
	if s.udpMux != nil {
		_ = s.udpMux.Close()
		s.udpMux = nil
	}
	if s.udpMuxConn != nil {
		_ = s.udpMuxConn.Close()
		s.udpMuxConn = nil
	}
	if s.httpServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.httpServer.Shutdown(ctx)
		cancel()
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

func (s *Server) withCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-AirPane-PIN, X-Filename")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func (s *Server) withPIN(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expected := s.cfgStore.Get().PIN
		if expected != "" {
			got := r.Header.Get("X-AirPane-PIN")
			if got == "" {
				got = r.URL.Query().Get("pin")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
				http.Error(w, "PIN 码错误", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	hostname, _ := os.Hostname()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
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
		Hostname:    hostname,
		IP:          ip,
		MAC:         mac,
		Port:        s.activePort(),
		Version:     protocol.Version,
		Displays:    displays,
		Encoders:    caps.Encoders,
		Caps:        caps.ToProtocol(),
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
	wasEmpty := len(s.sessions) == 0
	s.sessions[sess.ID] = sess
	s.mu.Unlock()
	if wasEmpty && s.cfgStore.Get().AutoPrivacyScreen {
		_ = s.SetPrivacyScreen(true)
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
	s.mu.RUnlock()

	ip, mac := s.getLANInfoCached(forceRefresh)
	return DashboardSnapshot{
		Hostname:          hostname,
		LANIP:             ip,
		LANIPs:            discovery.GetAllLANIPs(),
		LANMAC:            mac,
		Port:              s.activePort(),
		ExpectedPort:      cfg.Port,
		PortConflict:      s.portConflict,
		DiscoverOK:        s.discoverOK,
		WebRTCUDPPort:     s.webrtcUDPPort,
		PIN:               cfg.PIN,
		ReceiveDir:        cfg.ReceiveDir,
		AllowControl:      cfg.AllowControl,
		AllowPreview:      cfg.AllowPreview,
		AutoPrivacyScreen: cfg.AutoPrivacyScreen,
		PrivacyScreen:     s.PrivacyScreenEnabled(),
		AudioEnabled:      cfg.AudioEnabled,
		PreventSleep:      cfg.PreventSleep,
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
	err := s.cfgStore.Update(func(c *Config) {
		if pin != "" {
			c.PIN = pin
		}
		c.AllowControl = allowControl
		c.AllowPreview = allowPreview
		c.AutoPrivacyScreen = autoPrivacy
		c.AudioEnabled = audioEnabled
		c.PreventSleep = preventSleep
		if receiveDir != "" {
			c.ReceiveDir = receiveDir
		}
	})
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
	if s.boundPort > 0 {
		return s.boundPort
	}
	return s.cfgStore.Get().Port
}

func (s *Server) TransferManager() *transfer.Manager {
	return s.transfer
}
