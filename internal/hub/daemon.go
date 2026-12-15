//go:build windows

package hub

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"airpane/internal/capture"
	"airpane/internal/discovery"
	"airpane/internal/host"
	"airpane/internal/mesh"
	"airpane/internal/peer"
	"airpane/internal/protocol"
	"airpane/internal/updater"
	"airpane/internal/winapi"
)

// OutgoingSession tracks a remote-desktop window spawned from this PC's Hub.
type OutgoingSession struct {
	ID        string `json:"id"`
	DeviceID  string `json:"device_id,omitempty"`
	Phase     string `json:"phase"`
	revision  uint64
	bridge    *windowBridge
	WindowKey string `json:"window_key"`
	Addr      string `json:"addr"`
	Alias     string `json:"alias"`
	DisplayID int    `json:"display_id"`
	Profile   string `json:"profile"`
	ViewOnly  bool   `json:"view_only"`
	Popout    bool   `json:"popout"`
	PID       int    `json:"pid"`
	StartedAt int64  `json:"started_at"`
}

type filesWindowEntry struct {
	Key       string
	Addr      string
	PID       int
	Cmd       *exec.Cmd
	StartedAt int64
}

// ProbeResult is returned by /api/hub/probe and saved-device reachability checks.
type ProbeResult struct {
	Online       bool               `json:"online"`
	RTTMs        int                `json:"rtt_ms,omitempty"`
	ActiveAddr   string             `json:"active_addr,omitempty"`
	NetworkKind  string             `json:"network_kind,omitempty"`
	NetworkLabel string             `json:"network_label,omitempty"`
	AuthOK       bool               `json:"auth_ok"`
	NeedPIN      bool               `json:"need_pin,omitempty"`
	Hostname     string             `json:"hostname,omitempty"`
	Version      string             `json:"version,omitempty"`
	Error        string             `json:"error,omitempty"`
	ErrorCode    string             `json:"error_code,omitempty"`
	ErrorHint    string             `json:"error_hint,omitempty"`
	ReportedIP   string             `json:"reported_ip,omitempty"`
	NATGatewayIP string             `json:"nat_gateway_ip,omitempty"`
	Info         *protocol.HostInfo `json:"info,omitempty"`
}

type natDiscoveryHint struct {
	Hostname   string
	ReportedIP string
	GatewayIP  string
	Port       int
	SeenAt     time.Time
}

type daemonController struct {
	srv        *host.Server
	local      *peer.Identity
	devices    *DeviceStore
	upd        *updater.Manager
	mesh       *mesh.Manager
	childJob   *winapi.ProcessJob
	hubAPIBase string
	hubToken   string
	quitCh     chan struct{}
	quitOnce   sync.Once
	httpCli    *http.Client
	pingCli    *http.Client

	hubLaunchMu sync.Mutex
	hubMu       sync.Mutex
	hubCmd      *exec.Cmd
	hubPID      int

	launchMu   sync.Mutex // serializes session & files spawns to prevent duplicate race clicks
	sessMu     sync.Mutex
	outgoing   map[string]*OutgoingSession
	sessCmds   map[string]*exec.Cmd
	filesProcs map[string]*filesWindowEntry

	natMu          sync.RWMutex
	natHints       map[string]natDiscoveryHint
	selfIdentityFn func() (ips map[string]bool, port int, mac, hostname string)
}

func (d *daemonController) setNATHint(addr string, hint natDiscoveryHint) {
	key := normalizeHostAddr(addr)
	if key == "" {
		return
	}
	d.natMu.Lock()
	if d.natHints == nil {
		d.natHints = make(map[string]natDiscoveryHint)
	}
	d.natHints[key] = hint
	d.natMu.Unlock()
}

func (d *daemonController) clearNATHint(addr string) {
	key := normalizeHostAddr(addr)
	if key == "" {
		return
	}
	d.natMu.Lock()
	delete(d.natHints, key)
	d.natMu.Unlock()
}

func (d *daemonController) getNATHint(addr string) (natDiscoveryHint, bool) {
	key := normalizeHostAddr(addr)
	if key == "" {
		return natDiscoveryHint{}, false
	}
	d.natMu.RLock()
	h, ok := d.natHints[key]
	d.natMu.RUnlock()
	if !ok || time.Since(h.SeenAt) > 2*time.Minute {
		return natDiscoveryHint{}, false
	}
	return h, true
}

func buildNATIsolatedHint(hostname, reportedIP, gatewayIP string, port int) string {
	repAddr := net.JoinHostPort(reportedIP, strconv.Itoa(port))
	hostLabel := strings.TrimSpace(hostname)
	if hostLabel == "" {
		hostLabel = repAddr
	}
	return fmt.Sprintf(
		"已找到 %s（%s），但中间隔着副路由器（%s）无法直连。点「去跨网组网」用口令即可打通；也可改连同一 Wi-Fi 或将副路由设为「有线中继」。",
		hostLabel, repAddr, gatewayIP,
	)
}

func normalizeHostAddr(raw string) string {
	return protocol.NormalizeHostAddr(raw)
}

func generateHubToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uuid.NewString()
	}
	return hex.EncodeToString(b[:])
}

type daemonIPCInfo struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

func daemonIPCFilePath() string {
	return filepath.Join(os.TempDir(), "AirPane", "daemon.ipc")
}

func writeDaemonIPCInfo(info daemonIPCInfo) {
	p := daemonIPCFilePath()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if b, err := json.Marshal(info); err == nil {
		tmp := p + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, p)
		}
	}
}

// WakeExistingDaemon wakes an already-running AirPane daemon's Hub window using the authenticated
// loopback IPC file (works reliably even when TCP port 9477 had a conflict!).
func WakeExistingDaemon() bool {
	b, err := os.ReadFile(daemonIPCFilePath())
	if err != nil {
		return false
	}
	var info daemonIPCInfo
	if json.Unmarshal(b, &info) != nil || info.URL == "" || !winapi.IsProcessAlive(info.PID) {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, info.URL+"/api/hub/wake", nil)
	if err != nil {
		return false
	}
	if info.Token != "" {
		req.Header.Set("X-AirPane-Hub-Token", info.Token)
	}
	cli := &http.Client{Timeout: 800 * time.Millisecond, Transport: winapi.NewDirectLANTransport()}
	resp, err := cli.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func sessionWindowKey(addr string, popout bool, dispID int) string {
	norm := normalizeHostAddr(addr)
	if popout {
		return fmt.Sprintf("pop:%s:%d", norm, max(1, dispID))
	}
	return "main:" + norm
}

func focusPIDWithRetry(pid int) bool {
	if pid <= 0 {
		return false
	}
	winapi.AllowAnyForegroundWindow()
	for i := 0; i < 6; i++ {
		if winapi.FocusWindowByPID(pid) {
			return true
		}
		if !winapi.IsProcessAlive(pid) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func gracefulCloseProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if winapi.CloseWindowByPID(pid) {
		go func() {
			deadline := time.Now().Add(1500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if !winapi.IsProcessAlive(pid) {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			_ = cmd.Process.Kill()
		}()
		return
	}
	_ = cmd.Process.Kill()
}

func classifyDialError(addr string, err error) (code, hint string) {
	if err == nil {
		return "", ""
	}
	kind, _, isRemote := protocol.ClassifyHostAddr(addr)
	low := strings.ToLower(err.Error())
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() || strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded") {
		if kind == "ipv6" {
			return "timeout", fmt.Sprintf("连接 IPv6 地址 %s 超时：请确认两端宽带均支持公网 IPv6、被控端已运行 AirPane 并点击「一键配置防火墙」，且光猫/路由器未拦截 IPv6 入站", addr)
		}
		if isRemote {
			return "timeout", fmt.Sprintf("跨网连接 %s 超时：请确认两台电脑的组网工具（Tailscale / EasyTier / ZeroTier / WireGuard）均已在线，且被控端已点击「一键配置防火墙」", addr)
		}
		return "timeout", fmt.Sprintf("连接 %s 超时：请确认被控端已运行 AirPane，两台电脑在同一局域网（或已通过 Tailscale/EasyTier 组网），并在被控端点击「一键配置防火墙」", addr)
	}
	if strings.Contains(low, "actively refused") || strings.Contains(low, "connection refused") {
		return "refused", fmt.Sprintf("目标端口 %s 拒绝连接：被控端可能未启动 AirPane，或端口已变动（请核对被控端显示的端口号）", addr)
	}
	if strings.Contains(low, "no such host") || strings.Contains(low, "unreachable") || strings.Contains(low, "no route") {
		if kind == "ipv6" {
			return "unreachable", fmt.Sprintf("无法路由到 IPv6 地址 %s：本机当前网络可能没有公网 IPv6，建议改用 Tailscale / EasyTier / ZeroTier 虚拟组网", addr)
		}
		if isRemote {
			return "unreachable", fmt.Sprintf("无法路由到 %s：请确认组网工具（Tailscale / EasyTier / ZeroTier）已启动并加入同一网络", addr)
		}
		return "unreachable", fmt.Sprintf("无法路由到 %s：请确认 IP 地址正确且与本机互通（跨网段可使用 Tailscale / EasyTier / IPv6）", addr)
	}
	return "network", fmt.Sprintf("无法连接到 %s：%s", addr, err.Error())
}

func (d *daemonController) triggerQuit() {
	d.quitOnce.Do(func() { close(d.quitCh) })
}

func (d *daemonController) openOrFocusHub() {
	// Serialize Hub open/focus so tray double-clicks or concurrent wakes NEVER spawn 2 Hub windows on wv2-hub!
	d.hubLaunchMu.Lock()
	defer d.hubLaunchMu.Unlock()

	d.hubMu.Lock()
	existingPID := d.hubPID
	d.hubMu.Unlock()

	if existingPID != 0 && winapi.IsProcessAlive(existingPID) {
		if focusPIDWithRetry(existingPID) {
			return
		}
		// Still alive (e.g. WebView2 still initializing its HWND) — do NOT spawn a duplicate!
		if winapi.IsProcessAlive(existingPID) {
			return
		}
	}

	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "--hub", d.hubAPIBase)
	cmd.Env = append(os.Environ(), "AIRPANE_HUB_TOKEN="+d.hubToken)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return
	}
	if d.childJob != nil {
		d.childJob.AssignPID(cmd.Process.Pid)
	}
	d.hubMu.Lock()
	d.hubCmd = cmd
	d.hubPID = cmd.Process.Pid
	d.hubMu.Unlock()

	go func() {
		_ = cmd.Wait()
		d.hubMu.Lock()
		if d.hubCmd == cmd {
			d.hubCmd = nil
			d.hubPID = 0
		}
		d.hubMu.Unlock()
		// Reclaim memory immediately after ephemeral Hub WebView2 child closes
		runtime.GC()
		debug.FreeOSMemory()
		winapi.TrimWorkingSet()
	}()
}

// gracefulCloseAllChildren sends WM_CLOSE to all running Hub/Session/Files windows and waits briefly
// before daemon exit/update so WebView2 releases profile locks and active transfers clean up cleanly.
func (d *daemonController) gracefulCloseAllChildren() {
	var pids []int
	d.hubMu.Lock()
	if d.hubPID > 0 {
		pids = append(pids, d.hubPID)
	}
	d.hubMu.Unlock()

	d.sessMu.Lock()
	for _, s := range d.outgoing {
		if s.PID > 0 {
			pids = append(pids, s.PID)
		}
	}
	for _, f := range d.filesProcs {
		if f.PID > 0 {
			pids = append(pids, f.PID)
		}
	}
	d.sessMu.Unlock()

	for _, pid := range pids {
		winapi.CloseWindowByPID(pid)
	}
	if len(pids) == 0 {
		return
	}
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pid := range pids {
			if winapi.IsProcessAlive(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
}

func (d *daemonController) listOutgoing() []OutgoingSession {
	d.sessMu.Lock()
	defer d.sessMu.Unlock()
	out := make([]OutgoingSession, 0, len(d.outgoing))
	for _, s := range d.outgoing {
		out = append(out, *s)
	}
	return out
}

type launchSessionReq struct {
	DeviceID      string `json:"device_id"`
	Addr          string `json:"addr"`
	PIN           string `json:"pin"`
	Alias         string `json:"alias"`
	Hostname      string `json:"hostname"`
	MAC           string `json:"mac"`
	DisplayID     int    `json:"display_id"`
	Profile       string `json:"profile"`
	ViewOnly      bool   `json:"view_only"`
	PrivacyScreen bool   `json:"privacy_screen"`
	Popout        bool   `json:"popout"`
	Muted         bool   `json:"muted"`
	SaveDevice    bool   `json:"save_device"`
}

func (d *daemonController) launchSession(req launchSessionReq) (OutgoingSession, bool, error) {
	addr := normalizeHostAddr(req.Addr)
	if addr == "" {
		return OutgoingSession{}, false, fmt.Errorf("缺少被控端地址")
	}
	dispID := req.DisplayID
	if dispID <= 0 {
		dispID = 1
	}
	alias := strings.TrimSpace(req.Alias)
	if alias == "" {
		alias = strings.TrimSpace(req.Hostname)
	}
	if alias == "" {
		alias = addr
	}

	// Serialize launch deduplication so rapid double/triple clicks NEVER spawn multiple control windows!
	d.launchMu.Lock()
	defer d.launchMu.Unlock()

	winKey := sessionWindowKey(addr, req.Popout, dispID)

	// Deduplication: if a control window for this target already exists, bring it to front instead of spawning!
	d.sessMu.Lock()
	var existing *OutgoingSession
	var staleIDs []string
	for id, s := range d.outgoing {
		sameDevice := req.DeviceID != "" && req.DeviceID == s.DeviceID
		sameWindow := req.Popout == s.Popout && (!req.Popout || dispID == s.DisplayID)
		if s.WindowKey == winKey || (sameDevice && sameWindow) {
			if winapi.IsProcessAlive(s.PID) {
				cp := *s
				existing = &cp
				break
			}
			staleIDs = append(staleIDs, id)
		}
	}
	for _, id := range staleIDs {
		delete(d.outgoing, id)
		delete(d.sessCmds, id)
	}
	d.sessMu.Unlock()

	if existing != nil {
		go focusPIDWithRetry(existing.PID)
		return *existing, true, nil
	}

	// Follow the saved device across IP changes, including sessions launched by
	// older windows which only pass an address.
	deviceID := ""
	if req.SaveDevice || req.PIN != "" {
		saved := d.devices.Upsert(SavedDevice{
			Alias:    alias,
			Hostname: req.Hostname,
			Addr:     addr,
			PIN:      req.PIN,
			MAC:      req.MAC,
			LastSeen: time.Now().Unix(),
		})
		deviceID = saved.ID
	} else {
		for _, saved := range d.devices.List() {
			if deviceHasAddr(saved, addr) && (req.DeviceID == "" || saved.ID == req.DeviceID) {
				deviceID = saved.ID
				break
			}
		}
	}

	exe, err := os.Executable()
	if err != nil {
		return OutgoingSession{}, false, err
	}
	sessID := uuid.NewString()
	args := []string{
		"--session",
		"--host", addr,
		"--display", strconv.Itoa(dispID),
		"--name", alias,
	}
	if d.hubAPIBase != "" {
		args = append(args, "--daemon-api", d.hubAPIBase, "--session-id", sessID)
	}
	if req.Profile != "" {
		args = append(args, "--profile", req.Profile)
	}
	if req.ViewOnly {
		args = append(args, "--view-only")
	}
	if req.PrivacyScreen {
		args = append(args, "--privacy")
	}
	if req.Popout {
		args = append(args, "--popout")
	}
	if req.Muted {
		args = append(args, "--muted")
	}

	cmd := exec.Command(exe, args...)
	// Pass PIN and Hub token via env vars (not CLI args) so other local processes cannot inspect them!
	cmd.Env = append(os.Environ(), "AIRPANE_SESSION_PIN="+req.PIN, "AIRPANE_HUB_TOKEN="+d.hubToken)
	bridge, err := d.bridge(addr, req.PIN)
	if err != nil {
		return OutgoingSession{}, false, err
	}
	if bridge != nil {
		cmd.Env = append(cmd.Env, "AIRPANE_BRIDGE="+bridge.base)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		bridge.Close()
		return OutgoingSession{}, false, err
	}
	pid := cmd.Process.Pid
	if d.childJob != nil {
		d.childJob.AssignPID(pid)
	}

	sess := OutgoingSession{
		ID:        sessID,
		DeviceID:  deviceID,
		bridge:    bridge,
		Phase:     "connecting",
		WindowKey: winKey,
		Addr:      addr,
		Alias:     alias,
		DisplayID: dispID,
		Profile:   req.Profile,
		ViewOnly:  req.ViewOnly,
		Popout:    req.Popout,
		PID:       pid,
		StartedAt: time.Now().Unix(),
	}
	d.sessMu.Lock()
	d.outgoing[sessID] = &sess
	d.sessCmds[sessID] = cmd
	initial := sess
	d.sessMu.Unlock()

	go func() {
		_ = cmd.Wait()
		bridge.Close()
		d.sessMu.Lock()
		delete(d.outgoing, sessID)
		delete(d.sessCmds, sessID)
		d.sessMu.Unlock()
		// Reap per-PID WebView2 temp folder after Edge finishes unlocking files -> zero disk bloat!
		tmpDir := filepath.Join(os.TempDir(), "AirPane", fmt.Sprintf("wv2-sess-%d", pid))
		winapi.RemoveDirWithRetry(tmpDir, 8, 250*time.Millisecond)
	}()

	return initial, false, nil
}

func (d *daemonController) launchFiles(addr, pin, alias, remoteDir string) (bool, error) {
	normAddr := normalizeHostAddr(addr)
	if normAddr == "" {
		return false, fmt.Errorf("缺少被控端地址")
	}

	d.launchMu.Lock()
	defer d.launchMu.Unlock()

	key := "files:" + normAddr
	d.sessMu.Lock()
	if ex, ok := d.filesProcs[key]; ok {
		if winapi.IsProcessAlive(ex.PID) {
			pid := ex.PID
			d.sessMu.Unlock()
			go focusPIDWithRetry(pid)
			return true, nil
		}
		delete(d.filesProcs, key)
	}
	d.sessMu.Unlock()

	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	args := []string{
		"--files",
		"--host", normAddr,
		"--name", alias,
	}
	if remoteDir != "" {
		args = append(args, "--dir", remoteDir)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "AIRPANE_SESSION_PIN="+pin)
	bridge, err := d.bridge(normAddr, pin)
	if err != nil {
		return false, err
	}
	if bridge != nil {
		cmd.Env = append(cmd.Env, "AIRPANE_BRIDGE="+bridge.base)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		bridge.Close()
		return false, err
	}
	pid := cmd.Process.Pid
	if d.childJob != nil {
		d.childJob.AssignPID(pid)
	}

	entry := &filesWindowEntry{
		Key:       key,
		Addr:      normAddr,
		PID:       pid,
		Cmd:       cmd,
		StartedAt: time.Now().Unix(),
	}
	d.sessMu.Lock()
	d.filesProcs[key] = entry
	d.sessMu.Unlock()

	go func() {
		_ = cmd.Wait()
		bridge.Close()
		d.sessMu.Lock()
		if cur, ok := d.filesProcs[key]; ok && cur == entry {
			delete(d.filesProcs, key)
		}
		d.sessMu.Unlock()
		tmpDir := filepath.Join(os.TempDir(), "AirPane", fmt.Sprintf("wv2-files-%d", pid))
		winapi.RemoveDirWithRetry(tmpDir, 8, 250*time.Millisecond)
	}()
	return false, nil
}

func (d *daemonController) focusSession(id string) bool {
	d.sessMu.Lock()
	s := d.outgoing[id]
	d.sessMu.Unlock()
	if s == nil || s.PID == 0 {
		return false
	}
	return focusPIDWithRetry(s.PID)
}

// Session windows report progress independently of the lifetime of their process.
// A late response from an earlier step must not undo a successful reconnect.
func (d *daemonController) handleSessionStatus(w http.ResponseWriter, r *http.Request) {
	var event struct {
		Revision  uint64 `json:"revision"`
		Phase     string `json:"phase"`
		Addr      string `json:"addr"`
		ViewOnly  bool   `json:"view_only"`
		DisplayID int    `json:"display_id"`
	}
	if json.NewDecoder(r.Body).Decode(&event) != nil || event.Revision == 0 {
		http.Error(w, "invalid session update", http.StatusBadRequest)
		return
	}
	switch event.Phase {
	case "connecting", "reconnecting", "connected", "failed", "locked":
	default:
		http.Error(w, "invalid session phase", http.StatusBadRequest)
		return
	}
	var connectedID string
	d.sessMu.Lock()
	s := d.outgoing[r.Header.Get("X-AirPane-Session")]
	if s != nil && event.Revision > s.revision {
		if event.Phase == "connected" && s.Phase != "connected" {
			connectedID = s.DeviceID
		}
		s.revision = event.Revision
		s.Phase = event.Phase
		s.ViewOnly = event.ViewOnly
		if event.DisplayID > 0 {
			s.DisplayID = event.DisplayID
		}
		if addr := normalizeHostAddr(event.Addr); addr != "" {
			s.Addr = addr
			s.WindowKey = sessionWindowKey(addr, s.Popout, s.DisplayID)
		}
	}
	d.sessMu.Unlock()
	if connectedID != "" {
		d.devices.markConnected(connectedID)
	}
	writeJSON(w, map[string]bool{"ok": s != nil})
}

func (d *daemonController) handleSessionResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FailedAddr string `json:"failed_addr"`
		Rediscover bool   `json:"rediscover"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "invalid route request", http.StatusBadRequest)
		return
	}
	d.sessMu.Lock()
	s := d.outgoing[r.Header.Get("X-AirPane-Session")]
	var deviceID string
	if s != nil {
		deviceID = s.DeviceID
	}
	d.sessMu.Unlock()
	if s != nil && deviceID == "" {
		writeJSON(w, ProbeResult{ErrorCode: "unsaved"})
		return
	}
	saved, ok := d.devices.Get(deviceID)
	if !ok {
		writeJSON(w, ProbeResult{ErrorCode: "unknown_device", ErrorHint: "找不到已保存的电脑，请从设备列表重新连接"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	failedAddr := normalizeHostAddr(req.FailedAddr)
	if req.Rediscover && saved.Hostname != "" && failedAddr != "" {
		// The Hub may be closed when DHCP changes. Only try freshly discovered
		// addresses for this computer; persist them after identity verification.
		scanCtx, stop := context.WithTimeout(ctx, time.Second)
		peers := make(chan []discovery.MeshPeer, 1)
		go func() {
			peers <- discovery.DiscoverMeshPeers(scanCtx, protocol.DefaultHTTPPort)
		}()
		hosts := discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 600*time.Millisecond)
		addDiscoveredRoutes(&saved, hosts, <-peers)
		stop()
	}
	res := d.probeDeviceRoutes(ctx, saved, true, failedAddr)
	if res.AuthOK && s != nil && s.bridge != nil && res.Info != nil && res.Info.PeerID == saved.PeerID {
		s.bridge.target.Store(res.ActiveAddr)
	}
	writeJSON(w, res)
}

func addDiscoveredRoutes(saved *SavedDevice, hosts []protocol.DiscoveryPacket, peers []discovery.MeshPeer) {
	var fresh []protocol.NetworkEndpoint
	add := func(name, ip string, port int, kind, label string) {
		if name == "" || !strings.EqualFold(name, saved.Hostname) || net.ParseIP(ip) == nil {
			return
		}
		if port <= 0 {
			port = protocol.DefaultHTTPPort
		}
		addr := net.JoinHostPort(ip, strconv.Itoa(port))
		if !deviceHasAddr(*saved, addr) {
			fresh = append(fresh, protocol.NetworkEndpoint{Addr: addr, Kind: kind, Label: label})
		}
	}
	for _, h := range hosts {
		if !identityConflicts(saved.MAC, saved.Hostname, h.MAC, h.Hostname) {
			add(h.Hostname, h.IP, h.Port, h.NetworkKind, h.NetworkLabel)
		}
	}
	for _, p := range peers {
		add(p.Hostname, p.IP, p.Port, p.NetworkKind, p.NetworkLabel)
	}
	saved.Endpoints = append(fresh, saved.Endpoints...)
}

func (d *daemonController) closeSession(id string) {
	d.sessMu.Lock()
	cmd := d.sessCmds[id]
	delete(d.outgoing, id)
	delete(d.sessCmds, id)
	d.sessMu.Unlock()
	gracefulCloseProcess(cmd)
}

func (d *daemonController) closeSessionsByAddr(addr string) {
	norm := normalizeHostAddr(addr)
	d.sessMu.Lock()
	var cmds []*exec.Cmd
	var ids []string
	for id, s := range d.outgoing {
		if norm == "" || strings.EqualFold(normalizeHostAddr(s.Addr), norm) {
			ids = append(ids, id)
			if c := d.sessCmds[id]; c != nil {
				cmds = append(cmds, c)
			}
		}
	}
	for _, id := range ids {
		delete(d.outgoing, id)
		delete(d.sessCmds, id)
	}
	d.sessMu.Unlock()
	for _, c := range cmds {
		gracefulCloseProcess(c)
	}
}

func (d *daemonController) getSelfIdentity() (ips map[string]bool, port int, mac, hostname string) {
	if d.selfIdentityFn != nil {
		return d.selfIdentityFn()
	}
	ips = make(map[string]bool)
	if d.srv == nil {
		return ips, 0, "", ""
	}
	snap := d.srv.Snapshot(false)
	port = snap.Port
	mac = strings.TrimSpace(snap.LANMAC)
	hostname = strings.TrimSpace(snap.Hostname)
	addIP := func(raw string) {
		raw = strings.ToLower(strings.Trim(strings.TrimSpace(raw), "[]"))
		if i := strings.IndexByte(raw, '%'); i >= 0 {
			raw = raw[:i]
		}
		if raw != "" {
			ips[raw] = true
		}
	}
	addIP(snap.LANIP)
	for _, ip := range snap.LANIPs {
		addIP(ip)
	}
	for _, ep := range snap.Endpoints {
		addIP(ep.IP)
	}
	// Inspect live non-loopback OS unicast addresses so a freshly assigned EasyTier/VPN
	// DHCP IP is recognized immediately without waiting for Snapshot's cache refresh.
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok && ipn.IP != nil && !ipn.IP.IsLoopback() {
					addIP(ipn.IP.String())
				}
			}
		}
	}
	return ips, port, mac, hostname
}

func isSelfAddr(normAddr string, selfIPs map[string]bool, selfPort int) bool {
	if selfPort <= 0 || len(selfIPs) == 0 || normAddr == "" {
		return false
	}
	h, pStr, err := net.SplitHostPort(normAddr)
	if err != nil {
		return false
	}
	p, err := strconv.Atoi(pStr)
	if err != nil || p != selfPort {
		return false
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if i := strings.IndexByte(h, '%'); i >= 0 {
		h = h[:i]
	}
	return selfIPs[h]
}

func isSameAsSelf(mac, hostname, selfMAC, selfHostname string) bool {
	if selfMAC != "" && mac != "" {
		return strings.EqualFold(strings.TrimSpace(mac), strings.TrimSpace(selfMAC))
	}
	if selfHostname != "" && hostname != "" {
		return strings.EqualFold(strings.TrimSpace(hostname), strings.TrimSpace(selfHostname))
	}
	return false
}

func matchesSavedIdentity(saved SavedDevice, r ProbeResult, savedIsSelf bool, selfIPs map[string]bool, selfPort int, selfMAC, selfHostname string) bool {
	if saved.PeerID != "" && r.Info != nil {
		return saved.PeerID == r.Info.PeerID
	}
	resMAC := ""
	if r.Info != nil {
		resMAC = r.Info.MAC
	}
	if !savedIsSelf {
		if isSelfAddr(r.ActiveAddr, selfIPs, selfPort) {
			return false
		}
		if selfMAC != "" && resMAC != "" && strings.EqualFold(strings.TrimSpace(resMAC), strings.TrimSpace(selfMAC)) {
			return false
		}
		if selfHostname != "" && r.Hostname != "" &&
			strings.EqualFold(strings.TrimSpace(r.Hostname), strings.TrimSpace(selfHostname)) &&
			!strings.EqualFold(strings.TrimSpace(saved.Hostname), strings.TrimSpace(selfHostname)) {
			return false
		}
	}
	return !identityConflicts(saved.MAC, saved.Hostname, resMAC, r.Hostname)
}

func hostMismatchResult(saved SavedDevice, r ProbeResult) ProbeResult {
	target := saved.Hostname
	if target == "" {
		target = saved.Alias
	}
	hint := fmt.Sprintf("原地址 %s 当前响应的是另一台电脑（%s），目标设备可能已更换 IP 或离线，请等待刷新或点击「改地址」更新", r.ActiveAddr, r.Hostname)
	if target != "" {
		hint = fmt.Sprintf("原地址 %s 当前响应的是 %s，不是 %s（IP 可能已重新分配），请等待刷新或点击「改地址」更新", r.ActiveAddr, r.Hostname, target)
	}
	return ProbeResult{
		Online:       false,
		ActiveAddr:   r.ActiveAddr,
		NetworkKind:  r.NetworkKind,
		NetworkLabel: r.NetworkLabel,
		ErrorCode:    "host_mismatch",
		ErrorHint:    hint,
	}
}

func resolveRouteMeta(addr string, endpoints []protocol.NetworkEndpoint) (kind, label string) {
	norm := normalizeHostAddr(addr)
	for _, ep := range endpoints {
		if strings.EqualFold(normalizeHostAddr(ep.Addr), norm) && ep.Kind != "" {
			lbl := ep.Label
			if lbl == "" {
				_, lbl, _ = protocol.ClassifyHostAddr(norm)
			}
			return ep.Kind, lbl
		}
	}
	k, l, _ := protocol.ClassifyHostAddr(norm)
	return k, l
}

func (d *daemonController) probeHost(ctx context.Context, rawAddr, pin string, checkAuth bool) ProbeResult {
	res := d.inspectHost(ctx, rawAddr, pin, checkAuth, "")
	d.rememberProbe(res)
	return res
}

// Inspect a candidate without changing the saved route. For an invitation or
// reconnect, reject a recycled address before sending the target's PIN.
func (d *daemonController) inspectHost(ctx context.Context, rawAddr, pin string, checkAuth bool, expectedHost string) ProbeResult {
	addr := normalizeHostAddr(rawAddr)
	if addr == "" {
		return ProbeResult{Online: false, ErrorCode: "invalid", ErrorHint: "请输入有效的 IP:端口 或 [IPv6]:端口 地址（例如 192.168.1.10:9477）"}
	}
	routeKind, routeLabel, _ := protocol.ClassifyHostAddr(addr)
	if id := authID(pin); id != "" {
		saved, _ := d.savedPeer(id)
		return d.secureProbe(ctx, addr, id, "", "", saved.Relay)
	}
	base := "http://" + addr

	// Step 1: Fast unauthenticated /api/ping for reachability & RTT
	t0 := time.Now()
	pReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/ping", nil)
	if err != nil {
		return ProbeResult{Online: false, ActiveAddr: addr, NetworkKind: routeKind, NetworkLabel: routeLabel, Error: err.Error(), ErrorCode: "invalid", ErrorHint: "请输入有效的地址"}
	}
	cli := d.httpCli
	if !checkAuth {
		cli = d.pingCli
	}
	pResp, err := cli.Do(pReq)
	if err != nil {
		code, hint := classifyDialError(addr, err)
		if nh, ok := d.getNATHint(addr); ok {
			return ProbeResult{
				Online:       false,
				ActiveAddr:   addr,
				NetworkKind:  routeKind,
				NetworkLabel: routeLabel,
				Hostname:     nh.Hostname,
				Error:        err.Error(),
				ErrorCode:    "nat_isolated",
				ReportedIP:   nh.ReportedIP,
				NATGatewayIP: nh.GatewayIP,
				ErrorHint:    buildNATIsolatedHint(nh.Hostname, nh.ReportedIP, nh.GatewayIP, nh.Port),
			}
		}
		return ProbeResult{Online: false, ActiveAddr: addr, NetworkKind: routeKind, NetworkLabel: routeLabel, Error: err.Error(), ErrorCode: code, ErrorHint: hint}
	}
	d.clearNATHint(addr)
	rttMs := int(time.Since(t0).Milliseconds())

	if pResp.StatusCode == http.StatusForbidden {
		msgBytes, _ := io.ReadAll(io.LimitReader(pResp.Body, 256))
		_ = pResp.Body.Close()
		hint := strings.TrimSpace(string(msgBytes))
		if hint == "" {
			hint = "被控端拒绝了此网络来源的访问，请检查被控端「安全与隐私」设置"
		}
		return ProbeResult{
			Online:       false,
			ActiveAddr:   addr,
			NetworkKind:  routeKind,
			NetworkLabel: routeLabel,
			ErrorCode:    "policy_blocked",
			ErrorHint:    hint,
		}
	}

	var pingData struct {
		PeerID   string `json:"peer_id"`
		OK       bool   `json:"ok"`
		Hostname string `json:"hostname"`
		Version  string `json:"version"`
		PINReq   bool   `json:"pin_req"`
	}
	_ = json.NewDecoder(pResp.Body).Decode(&pingData)
	_ = pResp.Body.Close()

	if pResp.StatusCode != http.StatusOK || !pingData.OK {
		return ProbeResult{
			Online:       false,
			ActiveAddr:   addr,
			NetworkKind:  routeKind,
			NetworkLabel: routeLabel,
			ErrorCode:    "bad_response",
			ErrorHint:    fmt.Sprintf("地址 %s 响应的不是 AirPane 服务（HTTP %d），请确认端口未被其他程序占用", addr, pResp.StatusCode),
		}
	}

	if expectedHost != "" && !strings.EqualFold(expectedHost, pingData.Hostname) {
		return ProbeResult{ActiveAddr: addr, ErrorCode: "host_mismatch", ErrorHint: "该地址对应另一台电脑，请重新查找设备"}
	}
	res := ProbeResult{
		Online:       true,
		RTTMs:        rttMs,
		ActiveAddr:   addr,
		NetworkKind:  routeKind,
		NetworkLabel: routeLabel,
		Hostname:     pingData.Hostname,
		Version:      pingData.Version,
		NeedPIN:      pingData.PINReq && pin == "",
	}
	h, _, _ := net.SplitHostPort(addr)
	if d.local != nil && !peer.ValidID(pingData.PeerID) && !net.ParseIP(h).IsLoopback() {
		res.NeedPIN = false
		res.ErrorCode, res.ErrorHint = "upgrade", "对方使用旧版 AirPane。请将两台电脑都升级到 v1.0 后再配对"
		return res
	}
	if !checkAuth && pingData.PINReq {
		return res
	}
	if peer.ValidID(pingData.PeerID) && d.local != nil {
		if known, ok := d.savedPeer(pingData.PeerID); ok {
			return d.secureProbe(ctx, addr, known.PeerID, pin, "", known.Relay)
		}
		return d.secureProbe(ctx, addr, pingData.PeerID, pin, "", peer.Relay{})
	}

	// Step 2: Authenticated /api/info (also run when host requires no PIN so hardware info & preview work immediately!)
	iReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/info", nil)
	if err != nil {
		res.Error = err.Error()
		res.ErrorCode = "invalid"
		res.ErrorHint = "地址格式无效"
		return res
	}
	if pin != "" {
		iReq.Header.Set("X-AirPane-PIN", pin)
	}
	iResp, err := d.httpCli.Do(iReq)
	if err != nil {
		code, hint := classifyDialError(addr, err)
		res.Error = err.Error()
		res.ErrorCode = code
		res.ErrorHint = hint
		return res
	}
	defer iResp.Body.Close()

	if iResp.StatusCode == http.StatusForbidden {
		msgBytes, _ := io.ReadAll(io.LimitReader(iResp.Body, 256))
		res.Online = false
		res.AuthOK = false
		res.ErrorCode = "policy_blocked"
		res.ErrorHint = strings.TrimSpace(string(msgBytes))
		if res.ErrorHint == "" {
			res.ErrorHint = "被控端拒绝了此网络来源的访问"
		}
		return res
	}
	if iResp.StatusCode == http.StatusTooManyRequests {
		msgBytes, _ := io.ReadAll(io.LimitReader(iResp.Body, 256))
		res.AuthOK = false
		res.NeedPIN = true
		res.ErrorCode = "rate_limited"
		res.ErrorHint = strings.TrimSpace(string(msgBytes))
		if res.ErrorHint == "" {
			res.ErrorHint = "PIN 错误次数过多，请稍后再试"
		}
		return res
	}
	if iResp.StatusCode == http.StatusUnauthorized {
		res.AuthOK = false
		res.NeedPIN = true
		res.ErrorCode = "auth_failed"
		if pin == "" {
			res.ErrorHint = "此设备需要输入 6 位连接 PIN 码"
		} else {
			res.ErrorHint = "PIN 码不正确，请核对被控端「本机被控」显示的 6 位 PIN 码"
		}
		return res
	}
	if iResp.StatusCode != http.StatusOK {
		res.AuthOK = false
		res.ErrorCode = "bad_response"
		res.ErrorHint = fmt.Sprintf("被控端返回异常状态（HTTP %d）", iResp.StatusCode)
		return res
	}

	var info protocol.HostInfo
	if err := json.NewDecoder(iResp.Body).Decode(&info); err != nil {
		res.AuthOK = false
		res.ErrorCode = "bad_response"
		res.ErrorHint = "无法解析被控端硬件信息"
		return res
	}
	if expectedHost != "" && !strings.EqualFold(expectedHost, info.Hostname) {
		return ProbeResult{ActiveAddr: addr, ErrorCode: "host_mismatch", ErrorHint: "设备名称与预期不符，请重新查找设备"}
	}
	res.AuthOK = true
	res.NeedPIN = false
	res.Hostname = info.Hostname
	res.Version = info.Version
	res.Info = &info
	if k, l := resolveRouteMeta(addr, info.Endpoints); k != "" {
		res.NetworkKind = k
		res.NetworkLabel = l
	}
	d.clearNATHint(addr)
	return res
}

func (d *daemonController) rememberProbe(res ProbeResult) {
	if !res.AuthOK || res.Info == nil {
		return
	}
	info, addr := res.Info, res.ActiveAddr
	// Auto-enrich any matching saved device using strict priority (MAC -> Hostname -> Addr)
	// so a recycled DHCP IP belonging to another machine (or self) never overwrites the wrong record.
	gpu := ""
	if len(info.Displays) > 0 {
		gpu = info.Displays[0].AdapterName
	}
	selfIPs, selfPort, selfMAC, selfHostname := d.getSelfIdentity()
	respIsSelf := isSelfAddr(addr, selfIPs, selfPort) || isSameAsSelf(info.MAC, info.Hostname, selfMAC, selfHostname)
	savedList := d.devices.List()
	var matchedSaved *SavedDevice
	for i := range savedList {
		if info.PeerID != "" && info.PeerID == savedList[i].PeerID {
			matchedSaved = &savedList[i]
			break
		}
	}
	for i := range savedList {
		sv := &savedList[i]
		if matchedSaved != nil || (sv.PeerID != "" && info.PeerID != sv.PeerID) {
			continue
		}
		if info.MAC != "" && strings.EqualFold(sv.MAC, info.MAC) {
			matchedSaved = sv
			break
		}
	}
	if matchedSaved == nil && info.Hostname != "" {
		for i := range savedList {
			sv := &savedList[i]
			if (sv.PeerID == "" || sv.PeerID == info.PeerID) && strings.EqualFold(sv.Hostname, info.Hostname) && !identityConflicts(info.MAC, info.Hostname, sv.MAC, sv.Hostname) {
				matchedSaved = sv
				break
			}
		}
	}
	if matchedSaved == nil {
		for i := range savedList {
			sv := &savedList[i]
			if respIsSelf && !isSameAsSelf(sv.MAC, sv.Hostname, selfMAC, selfHostname) {
				continue
			}
			if (sv.PeerID == "" || sv.PeerID == info.PeerID) && deviceHasAddr(*sv, addr) && !identityConflicts(info.MAC, info.Hostname, sv.MAC, sv.Hostname) {
				matchedSaved = sv
				break
			}
		}
	}
	if matchedSaved != nil && (!respIsSelf || isSameAsSelf(matchedSaved.MAC, matchedSaved.Hostname, selfMAC, selfHostname)) {
		saved := *matchedSaved
		alias := saved.Alias
		if alias == "" || strings.EqualFold(normalizeHostAddr(alias), addr) {
			alias = info.Hostname
		}
		d.devices.Upsert(SavedDevice{
			ID:           saved.ID,
			PeerID:       info.PeerID,
			Relay:        peer.Relay{Address: info.RelayAddress, ID: info.RelayID},
			Alias:        alias,
			Hostname:     info.Hostname,
			Addr:         addr,
			Endpoints:    info.Endpoints,
			MAC:          info.MAC,
			GPU:          gpu,
			BackendLabel: info.Caps.BackendLabel,
			DisplayCount: len(info.Displays),
			Version:      info.Version,
			LastSeen:     time.Now().Unix(),
		})
	}
}

// probeSavedDevice probes a saved device across its primary Addr and all auto-learned Mesh VPN / IPv6
// endpoints concurrently, preferring LAN when reachable and seamlessly failing over to Tailscale /
// EasyTier / ZeroTier / WireGuard / Public IPv6 when across routers or away from home!
func (d *daemonController) probeSavedDevice(ctx context.Context, saved SavedDevice, checkAuth bool) ProbeResult {
	return d.probeDeviceRoutes(ctx, saved, checkAuth, "")
}

func (d *daemonController) probeDeviceRoutes(ctx context.Context, saved SavedDevice, checkAuth bool, failedAddr string) ProbeResult {
	type cand struct {
		addr  string
		kind  string
		label string
	}
	expectedHost := ""
	if failedAddr != "" {
		expectedHost = saved.Hostname
	}
	selfIPs, selfPort, selfMAC, selfHostname := d.getSelfIdentity()
	savedIsSelf := isSameAsSelf(saved.MAC, saved.Hostname, selfMAC, selfHostname)
	skippedSelf := make(map[string]bool)

	var cands []cand
	seen := make(map[string]bool)
	addCand := func(rawAddr, kind, label string) {
		norm := normalizeHostAddr(rawAddr)
		if norm == "" {
			return
		}
		key := strings.ToLower(norm)
		if seen[key] {
			return
		}
		seen[key] = true
		if !savedIsSelf && isSelfAddr(norm, selfIPs, selfPort) {
			skippedSelf[key] = true
			return
		}
		if kind == "" || label == "" {
			k, l := resolveRouteMeta(norm, saved.Endpoints)
			if kind == "" {
				kind = k
			}
			if label == "" {
				label = l
			}
		}
		cands = append(cands, cand{addr: norm, kind: kind, label: label})
	}

	// Primary saved address first, then all learned endpoints (sorted by priority)
	if saved.Addr != "" {
		k, l := resolveRouteMeta(saved.Addr, saved.Endpoints)
		addCand(saved.Addr, k, l)
	}
	for _, ep := range saved.Endpoints {
		addCand(ep.Addr, ep.Kind, ep.Label)
	}
	if saved.Relay.Valid() && peer.ValidID(saved.PeerID) {
		addCand(peer.RelayAddr(saved.PeerID), "relay", "异地中继")
	}
	if len(cands) == 0 {
		if len(skippedSelf) > 0 {
			return ProbeResult{
				Online:    false,
				ErrorCode: "host_mismatch",
				ErrorHint: "该设备上次记录的地址已被本机占用（组网或局域网 IP 已重新分配），请等待对方上线后刷新，或点击「改地址」更新",
			}
		}
		return ProbeResult{Online: false, ErrorCode: "invalid", ErrorHint: "设备地址为空"}
	}
	if len(cands) == 1 {
		res := d.inspectHost(ctx, cands[0].addr, saved.auth(), checkAuth, expectedHost)
		if res.NetworkKind == "" || res.NetworkLabel == "" || (res.NetworkLabel == "虚拟组网" && cands[0].label != "") {
			res.NetworkKind = cands[0].kind
			res.NetworkLabel = cands[0].label
		}
		if res.Online && !matchesSavedIdentity(saved, res, savedIsSelf, selfIPs, selfPort, selfMAC, selfHostname) {
			return hostMismatchResult(saved, res)
		}
		d.rememberProbe(res)
		if res.Online && !savedIsSelf && len(skippedSelf) > 0 {
			d.devices.RemoveEndpoints(saved.ID, skippedSelf)
		}
		return res
	}
	cands = cands[:min(10, len(cands))]
	pCtx, cancel := context.WithTimeout(ctx, 2600*time.Millisecond)
	defer cancel()
	replies := make(chan ProbeResult, len(cands))
	for _, c := range cands {
		go func() {
			// Avoid allocating a public tunnel when the LAN path is healthy.
			if c.kind == "relay" || strings.HasSuffix(c.addr, ".airpane.invalid:9477") {
				select {
				case <-pCtx.Done():
					replies <- ProbeResult{ActiveAddr: c.addr}
					return
				case <-time.After(150 * time.Millisecond):
				}
			}
			res := d.inspectHost(pCtx, c.addr, saved.auth(), checkAuth, expectedHost)
			// Preserve explicit saved endpoint metadata (e.g. ZeroTier/EasyTier/WireGuard RFC1918 IPs
			// or Tailscale) whenever the host's /api/info didn't already supply a specific endpoint match.
			hasExplicitInfoMatch := false
			if res.Info != nil {
				for _, ep := range res.Info.Endpoints {
					if strings.EqualFold(normalizeHostAddr(ep.Addr), c.addr) && ep.Kind != "" {
						hasExplicitInfoMatch = true
						break
					}
				}
			}
			if !hasExplicitInfoMatch && c.kind != "" && res.NetworkKind != "relay" {
				res.NetworkKind = c.kind
				if c.label != "" {
					res.NetworkLabel = c.label
				}
			}
			replies <- res
		}()
	}

	results := make([]ProbeResult, 0, len(cands))
	bestIdx := -1
	var mismatchRes ProbeResult
	hasMismatch := false
	for i := range cands {
		r := <-replies
		results = append(results, r)
		if !r.Online {
			continue
		}
		if !matchesSavedIdentity(saved, r, savedIsSelf, selfIPs, selfPort, selfMAC, selfHostname) {
			if !hasMismatch {
				mismatchRes = r
				hasMismatch = true
			}
			continue
		}
		// Once an authenticated LAN path wins, unreachable VPNs must not hold
		// the user at the Connect button for their entire timeout.
		if r.AuthOK && r.NetworkKind == "lan" && r.ActiveAddr != failedAddr {
			bestIdx = i
			break
		}
		if bestIdx == -1 {
			bestIdx = i
			continue
		}
		cur := results[bestIdx]
		// Prefer verified authenticated endpoints first, then higher-priority (lower number) route, tie-break by RTT.
		if r.AuthOK != cur.AuthOK {
			if r.AuthOK {
				bestIdx = i
			}
			continue
		}
		if (r.ActiveAddr == failedAddr) != (cur.ActiveAddr == failedAddr) {
			if cur.ActiveAddr == failedAddr {
				bestIdx = i
			}
			continue
		}
		curPrio := endpointPriorityForKind(cur.NetworkKind)
		newPrio := endpointPriorityForKind(r.NetworkKind)
		if newPrio < curPrio || (newPrio == curPrio && r.RTTMs < cur.RTTMs) {
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		best := results[bestIdx]
		d.rememberProbe(best)
		if !savedIsSelf && len(skippedSelf) > 0 {
			d.devices.RemoveEndpoints(saved.ID, skippedSelf)
		}
		return best
	}
	// None online: preserve diagnostic from policy/NAT/firewall first, then host mismatch, else primary candidate.
	for _, r := range results {
		if r.ErrorCode == "policy_blocked" || r.ErrorCode == "nat_isolated" || r.ErrorCode == "firewall_blocked" {
			return r
		}
	}
	if hasMismatch {
		return hostMismatchResult(saved, mismatchRes)
	}
	for _, r := range results {
		if r.ActiveAddr == cands[0].addr {
			return r
		}
	}
	return results[0]
}

// RunDaemon starts the unified single-app AirPane pure-Go resident daemon (zero WebView2 when in tray).
func RunDaemon(srv *host.Server, startInTray bool) error {
	return RunDaemonEx(srv, startInTray, nil)
}

// RunDaemonEx starts the resident daemon and preserves relaunchArgs across in-app self-updates.
func RunDaemonEx(srv *host.Server, startInTray bool, relaunchArgs []string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := srv.Start(ctx); err != nil {
		return err
	}
	defer srv.Stop()

	job := winapi.NewKillOnCloseJob()
	if job != nil {
		defer job.Close()
	}

	// Clean up any orphaned wv2-sess-* / wv2-files-* temp folders left over from past crashes/kills
	wv2Base := filepath.Join(os.TempDir(), "AirPane")
	go winapi.CleanupStaleWebViewDirs(wv2Base)

	upd := updater.NewManager()
	upd.SetRelaunchArgs(relaunchArgs)

	meshMgr := mesh.NewManager("", job, func() {
		srv.Snapshot(true)
	})
	defer meshMgr.Shutdown()

	lanTr := winapi.NewDirectLANTransport()
	ctrl := &daemonController{
		srv:        srv,
		local:      srv.Identity(),
		devices:    LoadDeviceStore(),
		upd:        upd,
		mesh:       meshMgr,
		childJob:   job,
		hubToken:   generateHubToken(),
		quitCh:     make(chan struct{}),
		httpCli:    &http.Client{Timeout: 5500 * time.Millisecond, Transport: lanTr},
		pingCli:    &http.Client{Timeout: 2500 * time.Millisecond, Transport: lanTr},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}
	defer ctrl.gracefulCloseAllChildren()

	// Loopback-only Hub IPC HTTP server (protected by per-run random X-AirPane-Hub-Token)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctrl.hubAPIBase = fmt.Sprintf("http://%s", ln.Addr().String())
	writeDaemonIPCInfo(daemonIPCInfo{URL: ctrl.hubAPIBase, Token: ctrl.hubToken, PID: os.Getpid()})
	defer os.Remove(daemonIPCFilePath())

	hubMux := http.NewServeMux()
	ctrl.registerAPI(hubMux)
	ipcSrv := &http.Server{Handler: ctrl.wrapIPC(hubMux), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = ipcSrv.Serve(ln) }()
	defer ipcSrv.Close()

	// Periodically reap orphaned WebView2 temp directories during 24/7 uptime
	go func() {
		tk := time.NewTicker(10 * time.Minute)
		defer tk.Stop()
		for {
			select {
			case <-ctrl.quitCh:
				return
			case <-tk.C:
				winapi.CleanupStaleWebViewDirs(wv2Base)
			}
		}
	}()

	// Duplicate AirPane.exe launch pokes host /api/local/show-panel -> opens/focuses unified Hub!
	srv.SetOnShowPanel(ctrl.openOrFocusHub)

	// Start pure-Go native Windows system tray icon
	snap := srv.Snapshot(false)
	lastTipIP := snap.LANIP
	tray := winapi.StartSystemTray(winapi.TrayCallbacks{
		Tooltip: fmt.Sprintf("AirPane · %s:%d (后台轻量化运行)", lastTipIP, snap.Port),
		OnOpen:  ctrl.openOrFocusHub,
		OnCopy: func() {
			s := srv.Snapshot(false)
			_ = winapi.WriteClipboardText(fmt.Sprintf("%s:%d  PIN:%s", s.LANIP, s.Port, s.PIN))
		},
		OnQuit: ctrl.triggerQuit,
	})
	if tray != nil {
		defer tray.Stop()
		go func() {
			tk := time.NewTicker(15 * time.Second)
			defer tk.Stop()
			for {
				select {
				case <-ctrl.quitCh:
					return
				case <-tk.C:
					s := srv.Snapshot(false)
					if s.LANIP != "" && s.LANIP != lastTipIP {
						lastTipIP = s.LANIP
						tray.UpdateTooltip(fmt.Sprintf("AirPane · %s:%d (后台轻量化运行)", s.LANIP, s.Port))
					}
				}
			}
		}()
	}

	// Cleanly resume built-in EasyTier if the user enabled auto-start (0 popups when elevated)
	meshMgr.MaybeAutoStart()

	if !startInTray {
		ctrl.openOrFocusHub()
	}

	<-ctrl.quitCh
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (d *daemonController) wrapIPC(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				http.Error(w, "internal daemon error", http.StatusInternalServerError)
			}
		}()
		if d.hubToken != "" {
			got := r.Header.Get("X-AirPane-Hub-Token")
			if subtle.ConstantTimeCompare([]byte(got), []byte(d.hubToken)) != 1 {
				http.Error(w, "unauthorized ipc request", http.StatusForbidden)
				return
			}
		}
		// Require POST for all mutating endpoints (except explicit read-only GET routes)
		switch r.URL.Path {
		case "/api/hub/state", "/api/hub/thumbnail", "/api/hub/update/status", "/api/hub/prefs", "/api/hub/mesh/status":
		default:
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (d *daemonController) verifyDiscoveredHost(ctx context.Context, h protocol.DiscoveryPacket, saved *SavedDevice) (protocol.DiscoveryPacket, ProbeResult, string) {
	remoteIP := strings.TrimSpace(h.IP)
	reportedIP := strings.TrimSpace(h.ReportedIP)
	port := h.Port
	if port <= 0 {
		port = protocol.DefaultHTTPPort
		h.Port = port
	}
	pin := ""
	if saved != nil {
		pin = saved.auth()
	}
	candAddr := net.JoinHostPort(remoteIP, strconv.Itoa(port))

	pCtx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	res := d.probeHost(pCtx, candAddr, pin, pin != "")
	cancel()

	if res.Online {
		if h.NetworkKind != "" && (res.NetworkKind == "" || res.NetworkKind == "lan" || res.NetworkLabel == "虚拟组网") {
			res.NetworkKind = h.NetworkKind
			res.NetworkLabel = h.NetworkLabel
		}
		d.clearNATHint(candAddr)
		if reportedIP != "" {
			d.clearNATHint(net.JoinHostPort(reportedIP, strconv.Itoa(port)))
		}
		return h, res, candAddr
	}

	// If UDP remote source IP differs from the host's self-reported IP (e.g. secondary NAT router or routed VLAN),
	// try the host's self-reported IP before diagnosing NAT isolation.
	if reportedIP != "" && reportedIP != remoteIP {
		repAddr := net.JoinHostPort(reportedIP, strconv.Itoa(port))
		rCtx, rCancel := context.WithTimeout(ctx, 2000*time.Millisecond)
		repRes := d.probeHost(rCtx, repAddr, pin, pin != "")
		rCancel()
		if repRes.Online {
			h.IP = reportedIP
			h.ReportedIP = ""
			d.clearNATHint(candAddr)
			d.clearNATHint(repAddr)
			return h, repRes, repAddr
		}

		// Both router WAN IP and host's private IP are unreachable over HTTP -> confirmed secondary NAT isolation.
		// Display the host's real self-reported IP instead of the router's WAN IP, and self-heal saved router IPs!
		h.IP = reportedIP
		h.ReportedIP = reportedIP
		nh := natDiscoveryHint{
			Hostname:   h.Hostname,
			ReportedIP: reportedIP,
			GatewayIP:  remoteIP,
			Port:       port,
			SeenAt:     time.Now(),
		}
		d.setNATHint(repAddr, nh)
		d.setNATHint(candAddr, nh)

		saveAddr := ""
		if saved == nil || strings.TrimSpace(saved.Addr) == "" || strings.EqualFold(normalizeHostAddr(saved.Addr), normalizeHostAddr(candAddr)) {
			saveAddr = repAddr
		}
		natRes := ProbeResult{
			Online:       false,
			ActiveAddr:   repAddr,
			NetworkKind:  "lan",
			NetworkLabel: "局域网",
			Hostname:     h.Hostname,
			Version:      h.Version,
			Error:        res.Error,
			ErrorCode:    "nat_isolated",
			ReportedIP:   reportedIP,
			NATGatewayIP: remoteIP,
			ErrorHint:    buildNATIsolatedHint(h.Hostname, reportedIP, remoteIP, port),
		}
		return h, natRes, saveAddr
	}

	// Same-subnet UDP reply arrived, so the host IS powered on and running AirPane,
	// yet TCP connect failed -> diagnose Windows Firewall / port block clearly.
	hostLabel := strings.TrimSpace(h.Hostname)
	if hostLabel == "" {
		hostLabel = candAddr
	}
	if res.ErrorCode == "timeout" {
		res.ErrorCode = "firewall_blocked"
		res.ErrorHint = fmt.Sprintf(
			"已找到 %s（%s），但连接被拦住了：通常是被控端的 Windows 防火墙没放行。请在被控端「本机被控」里点一下「一键配置防火墙」再试。",
			hostLabel, candAddr,
		)
	}
	return h, res, ""
}

func (d *daemonController) registerAPI(mux *http.ServeMux) {
	d.registerPairing(mux)
	mux.HandleFunc("/api/hub/wake", func(w http.ResponseWriter, r *http.Request) {
		go d.openOrFocusHub()
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/prefs", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, map[string]any{"ok": true, "prefs": protocol.LoadUIPrefs()})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var patch map[string]any
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		prefs, err := protocol.PatchUIPrefs(patch)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "prefs": prefs})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "prefs": prefs})
	})

	mux.HandleFunc("/api/hub/state", func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		resp := map[string]any{
			"host":            d.srv.Snapshot(force),
			"devices":         d.devices.List(),
			"outgoing":        d.listOutgoing(),
			"prefs":           protocol.LoadUIPrefs(),
			"current_version": protocol.Version,
		}
		if d.mesh != nil {
			resp["mesh"] = d.mesh.Status(force)
		}
		writeJSON(w, resp)
	})

	mux.HandleFunc("/api/hub/discover", func(w http.ResponseWriter, r *http.Request) {
		background := r.URL.Query().Get("background") == "1"
		snap := d.srv.Snapshot(false)
		selfIPs, _, _, _ := d.getSelfIdentity()

		// Concurrently discover: (1) LAN + ZeroTier UDP hosts AND (2) Tailscale / EasyTier Mesh peers!
		var (
			found     []protocol.DiscoveryPacket
			meshPeers []discovery.MeshPeer
			discWg    sync.WaitGroup
		)
		discWg.Add(2)
		go func() {
			defer discWg.Done()
			found = discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 900*time.Millisecond)
		}()
		go func() {
			defer discWg.Done()
			meshPeers = discovery.DiscoverMeshPeers(r.Context(), protocol.DefaultHTTPPort)
		}()
		discWg.Wait()

		now := time.Now().Unix()

		// Filter out THIS PC first (check exact MAC or any local LAN/Mesh/IPv6 IP membership)
		var candidates []protocol.DiscoveryPacket
		for _, h := range found {
			if h.Port == snap.Port {
				if h.MAC != "" && snap.LANMAC != "" && strings.EqualFold(h.MAC, snap.LANMAC) {
					continue
				}
				if h.IP != "" && selfIPs[strings.ToLower(h.IP)] {
					continue
				}
				if h.ReportedIP != "" && selfIPs[strings.ToLower(h.ReportedIP)] {
					continue
				}
			}
			candidates = append(candidates, h)
		}

		// Concurrently HTTP-verify every UDP-discovered host so NAT-rewritten router IPs or firewalled
		// hosts NEVER masquerade as "online" and NEVER overwrite saved addresses with a router WAN IP!
		savedSnapshot := d.devices.List()
		// A periodic scan checks reachability only. Replaying a PIN that was
		// changed on the other PC would otherwise cause a lockout.
		if background {
			for i := range savedSnapshot {
				savedSnapshot[i].PIN = ""
			}
		}
		findSaved := func(h protocol.DiscoveryPacket) *SavedDevice {
			if h.PeerID != "" {
				for i := range savedSnapshot {
					if savedSnapshot[i].PeerID == h.PeerID {
						return &savedSnapshot[i]
					}
				}
			}
			port := h.Port
			if port <= 0 {
				port = protocol.DefaultHTTPPort
			}
			portStr := strconv.Itoa(port)
			hAddr := normalizeHostAddr(net.JoinHostPort(h.IP, portStr))
			repAddr := ""
			if h.ReportedIP != "" {
				repAddr = normalizeHostAddr(net.JoinHostPort(h.ReportedIP, portStr))
			}
			for i := range savedSnapshot {
				sv := &savedSnapshot[i]
				if h.PeerID != "" && sv.PeerID != "" && sv.PeerID != h.PeerID {
					continue
				}
				if h.MAC != "" && strings.EqualFold(sv.MAC, h.MAC) {
					return sv
				}
			}
			for i := range savedSnapshot {
				sv := &savedSnapshot[i]
				if h.PeerID != "" && sv.PeerID != "" && sv.PeerID != h.PeerID {
					continue
				}
				if h.Hostname != "" && strings.EqualFold(sv.Hostname, h.Hostname) && !identityConflicts(h.MAC, h.Hostname, sv.MAC, sv.Hostname) {
					return sv
				}
			}
			for i := range savedSnapshot {
				sv := &savedSnapshot[i]
				if h.PeerID != "" && sv.PeerID != "" && sv.PeerID != h.PeerID {
					continue
				}
				if (deviceHasAddr(*sv, hAddr) || (repAddr != "" && deviceHasAddr(*sv, repAddr))) && !identityConflicts(h.MAC, h.Hostname, sv.MAC, sv.Hostname) {
					return sv
				}
			}
			return nil
		}

		type verifiedHost struct {
			pkt      protocol.DiscoveryPacket
			probe    ProbeResult
			saved    *SavedDevice
			saveAddr string
		}
		verified := make([]verifiedHost, len(candidates))
		var vWg sync.WaitGroup
		for i, h := range candidates {
			i, h := i, h
			sv := findSaved(h)
			vWg.Add(1)
			go func() {
				defer vWg.Done()
				defer func() { _ = recover() }()
				resolved, pr, saveAddr := d.verifyDiscoveredHost(r.Context(), h, sv)
				verified[i] = verifiedHost{pkt: resolved, probe: pr, saved: sv, saveAddr: saveAddr}
			}()
		}

		// Concurrently verify online Tailscale / EasyTier Mesh peers for AirPane Host availability!
		var meshCandidates []discovery.MeshPeer
		for _, mp := range meshPeers {
			if mp.IP == "" || selfIPs[strings.ToLower(mp.IP)] {
				continue
			}
			meshCandidates = append(meshCandidates, mp)
		}
		if len(meshCandidates) > 24 {
			meshCandidates = meshCandidates[:24]
		}
		meshVerified := make([]verifiedHost, len(meshCandidates))
		for i, mp := range meshCandidates {
			i, mp := i, mp
			pkt := protocol.DiscoveryPacket{
				Hostname:     mp.Hostname,
				IP:           mp.IP,
				Port:         mp.Port,
				NetworkKind:  mp.NetworkKind,
				NetworkLabel: mp.NetworkLabel,
			}
			sv := findSaved(pkt)
			vWg.Add(1)
			go func() {
				defer vWg.Done()
				defer func() { _ = recover() }()
				addr := net.JoinHostPort(mp.IP, strconv.Itoa(mp.Port))
				pin := ""
				if sv != nil {
					pin = sv.auth()
				}
				pCtx, cancel := context.WithTimeout(r.Context(), 2400*time.Millisecond)
				pr := d.probeHost(pCtx, addr, pin, pin != "")
				cancel()
				if !pr.Online {
					return
				}
				pr.NetworkKind = mp.NetworkKind
				pr.NetworkLabel = mp.NetworkLabel
				if pr.Hostname != "" {
					pkt.Hostname = pr.Hostname
				}
				if pr.Version != "" {
					pkt.Version = pr.Version
				}
				if pr.Info != nil {
					pkt.MAC = pr.Info.MAC
					pkt.DisplayCount = len(pr.Info.Displays)
					pkt.BackendLabel = pr.Info.Caps.BackendLabel
					if len(pr.Info.Displays) > 0 {
						pkt.GPU = pr.Info.Displays[0].AdapterName
					}
				}
				meshVerified[i] = verifiedHost{pkt: pkt, probe: pr, saved: sv, saveAddr: addr}
			}()
		}
		vWg.Wait()

		live := make([]protocol.DiscoveryPacket, 0, len(verified)+len(meshVerified))
		liveOnlineHostnames := make(map[string]bool)
		matchedSavedIDs := make(map[string]bool)
		onlineSavedIDs := make(map[string]bool)
		probes := make(map[string]ProbeResult)

		for _, vh := range verified {
			h := vh.pkt
			if h.IP == "" {
				continue
			}
			live = append(live, h)
			if vh.probe.Online && h.Hostname != "" {
				liveOnlineHostnames[strings.ToLower(h.Hostname)] = true
			}
			if vh.saved != nil {
				sv := vh.saved
				matchedSavedIDs[sv.ID] = true
				probes[sv.ID] = vh.probe
				if vh.probe.Online {
					onlineSavedIDs[sv.ID] = true
				}
				if background {
					continue
				}
				alias := sv.Alias
				if alias == "" || strings.EqualFold(normalizeHostAddr(alias), normalizeHostAddr(sv.Addr)) {
					alias = h.Hostname
				}
				updDev := SavedDevice{
					ID:           sv.ID,
					Alias:        alias,
					Hostname:     h.Hostname,
					MAC:          h.MAC,
					GPU:          h.GPU,
					BackendLabel: h.BackendLabel,
					DisplayCount: h.DisplayCount,
					Version:      h.Version,
					LastSeen:     now,
				}
				// Only update saved Addr if verified reachable or self-healing a stale router WAN IP!
				if vh.saveAddr != "" {
					updDev.Addr = vh.saveAddr
				}
				d.devices.Upsert(updDev)
			} else {
				id := normalizeDeviceID(SavedDevice{
					PeerID:   h.PeerID,
					MAC:      h.MAC,
					Hostname: h.Hostname,
					Addr:     net.JoinHostPort(h.IP, strconv.Itoa(h.Port)),
				})
				probes[id] = vh.probe
			}
		}

		replaceOrAppendLive := func(pkt protocol.DiscoveryPacket) {
			for i := range live {
				cur := live[i]
				sameMAC := pkt.MAC != "" && cur.MAC != "" && strings.EqualFold(pkt.MAC, cur.MAC)
				sameHost := pkt.Hostname != "" && cur.Hostname != "" && strings.EqualFold(pkt.Hostname, cur.Hostname)
				sameAddr := pkt.IP != "" && cur.IP != "" && strings.EqualFold(pkt.IP, cur.IP) && pkt.Port == cur.Port
				if sameMAC || sameHost || sameAddr {
					live[i] = pkt
					return
				}
			}
			live = append(live, pkt)
		}

		// Merge verified online Mesh peers (Tailscale / EasyTier):
		// - If the same computer is ALREADY online on physical LAN, keep LAN as primary (and just record the Mesh endpoint!).
		// - If the computer was NAT-isolated / unreachable on LAN, seamlessly promote the working Mesh route to ONLINE!
		for _, vh := range meshVerified {
			h := vh.pkt
			if !vh.probe.Online || h.IP == "" {
				continue
			}
			meshAddr := net.JoinHostPort(h.IP, strconv.Itoa(h.Port))
			meshEP := protocol.NetworkEndpoint{
				Kind:      h.NetworkKind,
				Label:     h.NetworkLabel,
				IP:        h.IP,
				Addr:      meshAddr,
				Encrypted: true,
				Priority:  endpointPriorityForKind(h.NetworkKind),
			}
			if vh.saved != nil {
				sv := vh.saved
				if onlineSavedIDs[sv.ID] {
					// Already online via LAN; simply learn the Mesh endpoint for future away-from-home failover!
					if !background {
						d.devices.Upsert(SavedDevice{ID: sv.ID, Endpoints: []protocol.NetworkEndpoint{meshEP}})
					}
					continue
				}
				matchedSavedIDs[sv.ID] = true
				onlineSavedIDs[sv.ID] = true
				probes[sv.ID] = vh.probe
				replaceOrAppendLive(h)
				if background {
					continue
				}
				alias := sv.Alias
				if alias == "" || strings.EqualFold(normalizeHostAddr(alias), normalizeHostAddr(sv.Addr)) {
					alias = h.Hostname
				}
				eps := []protocol.NetworkEndpoint{meshEP}
				if vh.probe.Info != nil {
					eps = append(eps, vh.probe.Info.Endpoints...)
				}
				d.devices.Upsert(SavedDevice{
					ID:           sv.ID,
					Alias:        alias,
					Hostname:     h.Hostname,
					Addr:         meshAddr,
					Endpoints:    eps,
					MAC:          h.MAC,
					GPU:          h.GPU,
					BackendLabel: h.BackendLabel,
					DisplayCount: h.DisplayCount,
					Version:      h.Version,
					LastSeen:     now,
				})
			} else {
				if h.Hostname != "" && liveOnlineHostnames[strings.ToLower(h.Hostname)] {
					continue
				}
				replaceOrAppendLive(h)
				id := normalizeDeviceID(SavedDevice{
					MAC:      h.MAC,
					Hostname: h.Hostname,
					Addr:     meshAddr,
				})
				if prev, exists := probes[id]; !exists || !prev.Online {
					probes[id] = vh.probe
				}
			}
		}

		// Also concurrently multi-route probe saved devices that aren't online yet
		// (handles cross-subnet, saved Tailscale/ZeroTier/EasyTier/IPv6 alternate endpoints, or custom ports!).
		savedList := d.devices.List()
		var pMu sync.Mutex
		var wg sync.WaitGroup
		for _, sv := range savedList {
			if onlineSavedIDs[sv.ID] || strings.TrimSpace(sv.Addr) == "" {
				continue
			}
			// If UDP already failed on LAN yet device has NO alternate endpoints, keep the fresh LAN diagnostic!
			if matchedSavedIDs[sv.ID] && len(sv.Endpoints) <= 1 && !sv.Relay.Valid() {
				continue
			}
			sv := sv
			if background {
				sv.PIN = ""
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = recover() }()
				res := d.probeSavedDevice(r.Context(), sv, sv.auth() != "")
				pMu.Lock()
				if res.Online || !matchedSavedIDs[sv.ID] {
					probes[sv.ID] = res
				}
				pMu.Unlock()
			}()
		}
		wg.Wait()

		writeJSON(w, map[string]any{
			"live":     live,
			"saved":    d.devices.List(),
			"probes":   probes,
			"outgoing": d.listOutgoing(),
			"host_ip":  snap.LANIP,
		})
	})

	mux.HandleFunc("/api/hub/probe", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			DeviceID     string `json:"device_id"`
			Addr         string `json:"addr"`
			PIN          string `json:"pin"`
			Exact        bool   `json:"exact"`
			ExpectedHost string `json:"expected_host"`
			PeerID       string `json:"peer_id"`
			Token        string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (strings.TrimSpace(req.Addr) == "" && strings.TrimSpace(req.DeviceID) == "") {
			http.Error(w, "invalid probe request", http.StatusBadRequest)
			return
		}
		if req.Token != "" && peer.ValidID(req.PeerID) {
			ctx, cancel := context.WithTimeout(r.Context(), 2500*time.Millisecond)
			defer cancel()
			writeJSON(w, d.secureProbe(ctx, normalizeHostAddr(req.Addr), req.PeerID, "", req.Token, peer.Relay{}))
			return
		}
		if req.ExpectedHost != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 1200*time.Millisecond)
			defer cancel()
			writeJSON(w, d.inspectHost(ctx, req.Addr, strings.TrimSpace(req.PIN), true, req.ExpectedHost))
			return
		}
		if !req.Exact && req.DeviceID != "" {
			if sv, ok := d.devices.Get(req.DeviceID); ok {
				if strings.TrimSpace(req.PIN) != "" {
					sv.PIN = strings.TrimSpace(req.PIN)
					if authID(sv.PIN) == "" && sv.PeerID != "" {
						res := d.secureProbe(r.Context(), sv.Addr, sv.PeerID, sv.PIN, "", sv.Relay)
						writeJSON(w, res)
						return
					}
				}
				if strings.TrimSpace(req.Addr) != "" {
					sv.Addr = normalizeHostAddr(req.Addr)
				}
				writeJSON(w, d.probeSavedDevice(r.Context(), sv, true))
				return
			}
		}
		res := d.probeHost(r.Context(), req.Addr, strings.TrimSpace(req.PIN), true)
		writeJSON(w, res)
	})

	mux.HandleFunc("/api/hub/thumbnail", func(w http.ResponseWriter, r *http.Request) {
		addr := normalizeHostAddr(r.URL.Query().Get("addr"))
		pin := r.URL.Query().Get("pin")
		disp := r.URL.Query().Get("display")
		force := r.URL.Query().Get("force")
		if addr == "" {
			http.Error(w, "invalid addr", http.StatusBadRequest)
			return
		}
		u := fmt.Sprintf("http://%s/api/thumbnail?display=%s&force=%s", addr, url.QueryEscape(disp), url.QueryEscape(force))
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
		if err != nil {
			http.Error(w, "invalid thumbnail url", http.StatusBadRequest)
			return
		}
		cli := d.httpCli
		if id := authID(pin); id != "" {
			saved, _ := d.savedPeer(id)
			req.URL.Scheme = "https"
			cli = &http.Client{Transport: d.srv.Identity().Transport(id, saved.Relay), Timeout: 6 * time.Second}
			defer cli.CloseIdleConnections()
		} else if pin != "" {
			req.Header.Set("X-AirPane-PIN", pin)
		}
		resp, err := cli.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			w.WriteHeader(resp.StatusCode)
			_, _ = io.Copy(w, io.LimitReader(resp.Body, 512))
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.Copy(w, resp.Body)
	})

	mux.HandleFunc("/api/hub/devices/save", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID           string                     `json:"id"`
			Alias        *string                    `json:"alias"`
			Hostname     string                     `json:"hostname"`
			Addr         *string                    `json:"addr"`
			PIN          *string                    `json:"pin"`
			MAC          *string                    `json:"mac"`
			Favorite     *bool                      `json:"favorite"`
			GPU          string                     `json:"gpu"`
			BackendLabel string                     `json:"backend_label"`
			DisplayCount int                        `json:"display_count"`
			Endpoints    []protocol.NetworkEndpoint `json:"endpoints"`
			Relay        peer.Relay                 `json:"relay"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if req.ID != "" {
			if updated, ok := d.devices.Patch(req.ID, req.Alias, req.PIN, req.Addr, req.MAC, req.Favorite, req.Hostname, req.GPU, req.BackendLabel, req.DisplayCount, req.Endpoints, req.Relay); ok {
				writeJSON(w, map[string]any{"ok": true, "device": updated, "devices": d.devices.List()})
				return
			}
		}
		var dev SavedDevice
		dev.ID = req.ID
		if req.Alias != nil {
			dev.Alias = *req.Alias
		}
		dev.Hostname = req.Hostname
		if req.Addr != nil {
			dev.Addr = *req.Addr
		}
		if req.PIN != nil {
			dev.PIN = *req.PIN
		}
		if req.MAC != nil {
			dev.MAC = *req.MAC
		}
		if req.Favorite != nil {
			dev.Favorite = *req.Favorite
		}
		dev.GPU = req.GPU
		dev.BackendLabel = req.BackendLabel
		dev.DisplayCount = req.DisplayCount
		dev.Endpoints = req.Endpoints
		dev.Relay = req.Relay
		saved := d.devices.Upsert(dev)
		writeJSON(w, map[string]any{"ok": true, "device": saved, "devices": d.devices.List()})
	})

	mux.HandleFunc("/api/hub/devices/delete", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		d.devices.Delete(req.ID)
		writeJSON(w, map[string]any{"ok": true, "devices": d.devices.List()})
	})

	mux.HandleFunc("/api/hub/wol", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MAC string `json:"mac"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := discovery.SendWakeOnLAN(req.MAC); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/launch-session", func(w http.ResponseWriter, r *http.Request) {
		var req launchSessionReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		sess, reused, err := d.launchSession(req)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "reused": reused, "session": sess, "outgoing": d.listOutgoing()})
	})

	mux.HandleFunc("/api/hub/launch-files", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Addr  string `json:"addr"`
			PIN   string `json:"pin"`
			Alias string `json:"alias"`
			Dir   string `json:"dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		reused, err := d.launchFiles(req.Addr, req.PIN, req.Alias, req.Dir)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "reused": reused})
	})

	mux.HandleFunc("/api/hub/session/status", d.handleSessionStatus)
	mux.HandleFunc("/api/hub/session/resolve", d.handleSessionResolve)
	mux.HandleFunc("/api/hub/session/focus", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ok := d.focusSession(req.ID)
		writeJSON(w, map[string]any{"ok": ok})
	})

	mux.HandleFunc("/api/hub/session/close", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID   string `json:"id"`
			Addr string `json:"addr"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.ID != "" {
			d.closeSession(req.ID)
		} else {
			d.closeSessionsByAddr(req.Addr)
		}
		writeJSON(w, map[string]any{"ok": true, "outgoing": d.listOutgoing()})
	})

	// Local Host Management endpoints
	mux.HandleFunc("/api/hub/host/standby", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Enable *bool }
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Enable == nil {
			http.Error(w, "invalid standby mode", http.StatusBadRequest)
			return
		}
		if err := winapi.RequestStandby(*req.Enable); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hub/windows-login", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID, Addr string }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "invalid device", http.StatusBadRequest)
			return
		}
		dev, ok := d.devices.Get(req.ID)
		addr := normalizeHostAddr(req.Addr)
		if !ok || !deviceHasAddr(dev, addr) {
			writeJSON(w, map[string]any{"ok": false, "error": "请先保存这台电脑"})
			return
		}
		if err := winapi.OpenWindowsLogin(addr); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hub/host/config", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PIN               string `json:"pin"`
			PairedOnly        *bool  `json:"paired_only"`
			AllowControl      bool   `json:"allow_control"`
			AllowPreview      bool   `json:"allow_preview"`
			AutoPrivacyScreen bool   `json:"auto_privacy_screen"`
			AudioEnabled      bool   `json:"audio_enabled"`
			PreventSleep      bool   `json:"prevent_sleep"`
			LANAndVPNOnly     *bool  `json:"lan_and_vpn_only"`
			ReceiveDir        string `json:"receive_dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		lanOnly := d.srv.ConfigStore().Get().LANAndVPNOnly
		if req.LANAndVPNOnly != nil {
			lanOnly = *req.LANAndVPNOnly
		}
		if err := d.srv.UpdateAccess(req.PIN, req.AllowControl, req.AllowPreview, req.AutoPrivacyScreen, req.AudioEnabled, req.PreventSleep, lanOnly, req.ReceiveDir, req.PairedOnly); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(false)})
	})

	mux.HandleFunc("/api/hub/host/privacy", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled     bool `json:"enabled"`
			DurationSec int  `json:"duration_sec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var autoOff time.Duration
		if req.Enabled && req.DurationSec > 0 {
			sec := min(req.DurationSec, 300)
			autoOff = time.Duration(sec) * time.Second
		}
		if err := d.srv.SetPrivacyScreenWithTimer(req.Enabled, autoOff); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "enabled": d.srv.PrivacyScreenEnabled()})
	})

	mux.HandleFunc("/api/hub/host/disconnect-all", func(w http.ResponseWriter, r *http.Request) {
		d.srv.DisconnectAll()
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(false)})
	})

	mux.HandleFunc("/api/hub/host/autostart", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enable bool `json:"enable"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := winapi.SetAutostart(req.Enable); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(false)})
	})

	mux.HandleFunc("/api/hub/host/elevated-task", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enable bool `json:"enable"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		err := winapi.RequestInstallElevatedTask(req.Enable)
		d.srv.InvalidateTaskCache()
		if d.mesh != nil {
			d.mesh.InvalidateTaskCache()
		}
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/host/firewall", func(w http.ResponseWriter, r *http.Request) {
		snap := d.srv.Snapshot(false)
		cfg := d.srv.ConfigStore().Get()
		activePort := snap.Port
		if activePort <= 0 {
			activePort = cfg.Port
		}
		if err := winapi.RequestConfigureFirewall(
			[]int{cfg.Port, activePort},
			[]int{cfg.DiscoverPort, protocol.DefaultWebRTCUDPPort},
		); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/host/open-recv", func(w http.ResponseWriter, r *http.Request) {
		dir := d.srv.TransferManager().GetReceiveDir()
		_ = os.MkdirAll(dir, 0o755)
		cmd := exec.Command("explorer.exe", dir)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/app/install-shortcuts", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			CopyToLocalAppData bool `json:"copy_to_local_appdata"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		st, err := winapi.InstallAppShortcuts(req.CopyToLocalAppData)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": st})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": st})
	})

	mux.HandleFunc("/api/hub/app/uninstall-shortcuts", func(w http.ResponseWriter, r *http.Request) {
		st, err := winapi.UninstallAppShortcuts()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": st})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": st})
	})

	mux.HandleFunc("/api/hub/host/install-encoder", func(w http.ResponseWriter, r *http.Request) {
		if err := capture.InstallEncoder(r.Context()); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		capture.ReprobeCapabilities()
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(false)})
	})
	mux.HandleFunc("/api/hub/host/caps-reprobe", func(w http.ResponseWriter, r *http.Request) {
		_ = capture.ReprobeCapabilities()
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(true)})
	})

	// In-app GitHub Releases auto-updater endpoints
	mux.HandleFunc("/api/hub/update/check", func(w http.ResponseWriter, r *http.Request) {
		info, err := d.upd.Check(r.Context())
		prog, _ := d.upd.Status()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "progress": prog, "current_version": protocol.Version})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "info": info, "progress": prog})
	})

	mux.HandleFunc("/api/hub/update/status", func(w http.ResponseWriter, r *http.Request) {
		prog, info := d.upd.Status()
		writeJSON(w, map[string]any{"ok": true, "progress": prog, "info": info, "current_version": protocol.Version})
	})

	mux.HandleFunc("/api/hub/update/apply", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Force bool `json:"force"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := d.upd.StartApply(req.Force, d.triggerQuit); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	// Built-in EasyTier mesh VPN management endpoints (on-demand download + independent process)
	mux.HandleFunc("/api/hub/mesh/status", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		force := r.URL.Query().Get("refresh") == "1"
		writeJSON(w, map[string]any{"ok": true, "status": d.mesh.Status(force)})
	})

	mux.HandleFunc("/api/hub/mesh/start", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		downloading, err := d.mesh.StartOrInstall()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "downloading": downloading, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "downloading": downloading, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/mesh/stop", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		if err := d.mesh.Stop(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/mesh/join", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req struct {
			InviteCode string `json:"invite_code"`
			Passphrase string `json:"passphrase"`
			Server     string `json:"server"`
			AutoStart  *bool  `json:"auto_start"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		startNow := true
		if req.AutoStart != nil {
			startNow = *req.AutoStart
		}
		if strings.TrimSpace(req.Passphrase) != "" {
			srvLabel, downloading, err := d.mesh.JoinWithPassphraseAndServer(req.Passphrase, req.Server, startNow)
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "downloading": downloading, "error": err.Error(), "status": d.mesh.Status(true)})
				return
			}
			writeJSON(w, map[string]any{
				"ok":          true,
				"mode":        "passphrase",
				"server":      srvLabel,
				"downloading": downloading,
				"status":      d.mesh.Status(true),
			})
			return
		}
		payload, downloading, err := d.mesh.JoinWithPayload(req.InviteCode, startNow)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "downloading": downloading, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		resp := map[string]any{
			"ok":          true,
			"mode":        "invite",
			"downloading": downloading,
			"status":      d.mesh.Status(true),
		}
		if payload.PIN != "" || payload.Hostname != "" || payload.LANAddr != "" || payload.VirtualIP != "" {
			resp["hint"] = map[string]any{
				"peer_id":    payload.PeerID,
				"token":      payload.Token,
				"pin":        payload.PIN,
				"hostname":   payload.Hostname,
				"lan_addr":   payload.LANAddr,
				"virtual_ip": payload.VirtualIP,
			}
		}
		writeJSON(w, resp)
	})

	mux.HandleFunc("/api/hub/mesh/share-code", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req struct {
			IncludePIN bool  `json:"include_pin"`
			AutoStart  *bool `json:"auto_start"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		autoStart := true
		if req.AutoStart != nil {
			autoStart = *req.AutoStart
		}
		var downloading bool
		st := d.mesh.Status(false)
		if autoStart && !st.Running {
			var err error
			downloading, err = d.mesh.StartOrInstall()
			st = d.mesh.Status(true)
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "downloading": downloading, "error": err.Error(), "status": st})
				return
			}
		}
		snap := d.srv.Snapshot(false)
		meta := mesh.InviteMeta{
			Hostname: strings.TrimSpace(snap.Hostname),
		}
		if req.IncludePIN {
			meta.PIN = strings.TrimSpace(snap.PIN)
		} else {
			meta.PeerID = snap.PeerID
			meta.Token = d.local.Invite()
		}
		if snap.LANIP != "" && snap.Port > 0 {
			meta.LANAddr = net.JoinHostPort(strings.TrimSpace(snap.LANIP), strconv.Itoa(snap.Port))
		}
		if st.VirtualIP != "" && snap.Port > 0 {
			meta.VirtualIP = net.JoinHostPort(strings.TrimSpace(st.VirtualIP), strconv.Itoa(snap.Port))
		}
		code := d.mesh.BuildShareCode(meta)
		writeJSON(w, map[string]any{
			"ok":          code != "",
			"code":        code,
			"downloading": downloading,
			"status":      st,
		})
	})

	mux.HandleFunc("/api/hub/mesh/rotate", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		if err := d.mesh.RotateCredentials(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/mesh/config", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req mesh.ConfigPatch
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := d.mesh.UpdateConfig(req); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/mesh/refresh-peers", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		peers, err := d.mesh.RefreshCommunityPeers(r.Context())
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "peers": peers, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/mesh/relay-guide", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req struct {
			Server    string `json:"server"`
			Secret    string `json:"secret"`
			Whitelist *bool  `json:"whitelist"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		wl := true
		if req.Whitelist != nil {
			wl = *req.Whitelist
		}
		guide, err := d.mesh.BuildRelayGuide(req.Server, req.Secret, wl)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "guide": guide, "status": d.mesh.Status(false)})
	})

	mux.HandleFunc("/api/hub/mesh/probe-peer", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req struct {
			Server string `json:"server"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		res, err := d.mesh.ProbeRelayServer(r.Context(), req.Server)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "result": res})
	})

	mux.HandleFunc("/api/hub/mesh/download", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req struct {
			AutoStart bool `json:"auto_start"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := d.mesh.StartDownload(req.AutoStart); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(false)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": d.mesh.Status(false)})
	})

	mux.HandleFunc("/api/hub/mesh/cancel", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh != nil {
			d.mesh.CancelDownload()
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/mesh/import", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		var req struct {
			ZipPath string `json:"zip_path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		ver, err := d.mesh.ImportZip(req.ZipPath)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "version": ver, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/mesh/open-dir", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		dir := d.mesh.InstallDir()
		_ = os.MkdirAll(dir, 0o755)
		cmd := exec.Command("explorer.exe", dir)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/mesh/uninstall", func(w http.ResponseWriter, r *http.Request) {
		if d.mesh == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "mesh manager unavailable"})
			return
		}
		if err := d.mesh.Uninstall(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": d.mesh.Status(true)})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": d.mesh.Status(true)})
	})

	mux.HandleFunc("/api/hub/open-url", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		u, err := url.Parse(strings.TrimSpace(req.URL))
		allowedPath := u != nil && (u.Path == "/Hukerr/airpane" || strings.HasPrefix(u.Path, "/Hukerr/airpane/") ||
			u.Path == "/EasyTier/EasyTier" || strings.HasPrefix(u.Path, "/EasyTier/EasyTier/"))
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || !allowedPath {
			http.Error(w, "url not allowed", http.StatusBadRequest)
			return
		}
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", u.String())
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true})
		go func() {
			time.Sleep(80 * time.Millisecond)
			d.triggerQuit()
		}()
	})
}
