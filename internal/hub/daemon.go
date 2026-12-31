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
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"airpane/internal/capture"
	"airpane/internal/discovery"
	"airpane/internal/host"
	"airpane/internal/lan"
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
	Info         *protocol.HostInfo `json:"info,omitempty"`
}

type daemonController struct {
	updateGate updateGate
	srv        *host.Server
	local      *peer.Identity
	devices    *DeviceStore
	upd        *updater.Manager
	childJob   *winapi.ProcessJob
	hubAPIBase string
	hubToken   string
	quitCh     chan struct{}
	quitOnce   sync.Once
	httpCli    *http.Client
	pingCli    *http.Client
	webViewEnv string

	startup      DashboardLaunch // first dashboard only, protected by hubMu
	networkMu    sync.Mutex
	adminMu      sync.Mutex
	customConfig bool
	hubLaunchMu  sync.Mutex
	hubMu        sync.Mutex
	hubCmd       *exec.Cmd
	hubPID       int

	launchMu   sync.Mutex // serializes session & files spawns to prevent duplicate race clicks
	sessMu     sync.Mutex
	outgoing   map[string]*OutgoingSession
	sessCmds   map[string]*exec.Cmd
	filesProcs map[string]*filesWindowEntry

	selfIdentityFn func() (ips map[string]bool, port int, mac, hostname string)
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
	if b, err := json.Marshal(info); err == nil {
		_ = winapi.WriteUserData(p, b)
	}
}

// WakeExistingDaemon uses only the per-run authenticated loopback channel.
func WakeExistingDaemon() bool { return signalDaemon("wake", 0) }

// QuitOldDaemon requires the PID independently verified by the upgrade plan.
func QuitOldDaemon(pid int) bool { return pid > 0 && signalDaemon("quit", pid) }

func signalDaemon(action string, expectedPID int) bool {
	b, err := os.ReadFile(daemonIPCFilePath())
	if err != nil {
		return false
	}
	var info daemonIPCInfo
	if json.Unmarshal(b, &info) != nil {
		return false
	}
	return sendDaemonSignal(info, action, expectedPID)
}

func sendDaemonSignal(info daemonIPCInfo, action string, expectedPID int) bool {
	if info.PID <= 0 || info.Token == "" || !winapi.IsProcessAlive(info.PID) {
		return false
	}
	if action != "wake" && (action != "quit" || info.PID != expectedPID) {
		return false
	}
	u, err := url.Parse(info.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, info.URL+"/api/hub/"+action, nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-AirPane-Hub-Token", info.Token)
	tr := winapi.NewDirectLANTransport()
	defer tr.CloseIdleConnections()
	cli := &http.Client{Timeout: 800 * time.Millisecond, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cli.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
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
	if errors.Is(err, lan.ErrOutside) {
		return "policy_blocked", lan.ErrOutside.Error()
	}
	if errors.Is(err, peer.ErrIdentityChanged) {
		return "host_mismatch", "这台电脑的身份已变化，请重新搜索并核对设备"
	}
	low := strings.ToLower(err.Error())
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() || strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded") {
		return "timeout", fmt.Sprintf("连接 %s 超时，请检查两台电脑是否在同一局域网，并检查对方的防火墙设置", addr)
	}
	if strings.Contains(low, "actively refused") || strings.Contains(low, "connection refused") {
		return "refused", fmt.Sprintf("目标端口 %s 拒绝连接：被控端可能未启动 AirPane，或端口已变动（请核对被控端显示的端口号）", addr)
	}
	if strings.Contains(low, "no such host") || strings.Contains(low, "unreachable") || strings.Contains(low, "no route") {
		return "unreachable", fmt.Sprintf("无法连接 %s，请检查电脑地址和局域网连接", addr)
	}
	return "network", fmt.Sprintf("无法连接到 %s：%s", addr, err.Error())
}

func (d *daemonController) triggerQuit() {
	d.updateGate.exit.Lock()
	defer d.updateGate.exit.Unlock()
	d.quitOnce.Do(func() { close(d.quitCh) })
}

func (d *daemonController) openOrFocusHub() {
	// Serialize Hub open/focus so tray double-clicks or concurrent wakes NEVER spawn 2 Hub windows on wv2-hub!
	d.hubLaunchMu.Lock()
	defer d.hubLaunchMu.Unlock()
	select {
	case <-d.quitCh:
		return
	default:
	}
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
	cmd.Env = append(os.Environ(), d.webViewEnv, "AIRPANE_HUB_TOKEN="+d.hubToken)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := winapi.StartOrdinary(cmd); err != nil {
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
	if !lan.AllowedAddr(addr) {
		return OutgoingSession{}, false, lan.ErrOutside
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
	cmd.Env = append(os.Environ(), d.webViewEnv, "AIRPANE_SESSION_PIN="+req.PIN, "AIRPANE_HUB_TOKEN="+d.hubToken)
	bridge, err := d.bridge(addr, req.PIN)
	if err != nil {
		return OutgoingSession{}, false, err
	}
	if bridge != nil {
		cmd.Env = append(cmd.Env, "AIRPANE_BRIDGE="+bridge.base)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := winapi.StartOrdinary(cmd); err != nil {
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
	}()

	return initial, false, nil
}

func (d *daemonController) launchFiles(addr, pin, alias, remoteDir string) (bool, error) {
	normAddr := normalizeHostAddr(addr)
	if !lan.AllowedAddr(normAddr) {
		return false, lan.ErrOutside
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
	cmd.Env = append(os.Environ(), d.webViewEnv, "AIRPANE_SESSION_PIN="+pin)
	bridge, err := d.bridge(normAddr, pin)
	if err != nil {
		return false, err
	}
	if bridge != nil {
		cmd.Env = append(cmd.Env, "AIRPANE_BRIDGE="+bridge.base)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := winapi.StartOrdinary(cmd); err != nil {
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
	if req.Rediscover && (saved.PeerID != "" || saved.Hostname != "") && failedAddr != "" {
		// The Hub may be closed when DHCP changes. Only try freshly discovered
		// addresses for this computer; persist them after identity verification.
		hosts := discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 600*time.Millisecond)
		addDiscoveredRoutes(&saved, hosts)
	}
	res := d.probeDeviceRoutes(ctx, saved, true, failedAddr)
	if res.AuthOK && s != nil && s.bridge != nil && res.Info != nil && res.Info.PeerID == saved.PeerID {
		s.bridge.target.Store(res.ActiveAddr)
	}
	writeJSON(w, res)
}

func addDiscoveredRoutes(saved *SavedDevice, hosts []protocol.DiscoveryPacket) {
	var fresh []protocol.NetworkEndpoint
	for _, h := range hosts {
		// The advertised ID is only a hint. The TLS handshake must still verify
		// that address, even if the computer changed both name and adapter.
		if saved.PeerID != "" {
			if h.PeerID != saved.PeerID {
				continue
			}
		} else if h.Hostname == "" || !strings.EqualFold(h.Hostname, saved.Hostname) ||
			identityConflicts(saved.MAC, saved.Hostname, h.MAC, h.Hostname) {
			continue
		}
		port := h.Port
		if port <= 0 {
			port = protocol.DefaultHTTPPort
		}
		ep, ok := makeEndpointFromAddr(net.JoinHostPort(h.IP, strconv.Itoa(port)))
		if ok && !deviceHasAddr(*saved, ep.Addr) {
			fresh = append(fresh, ep)
		}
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
	ip, mac, port := d.srv.LANAddress()
	hostname = d.srv.ConfigStore().Get().DisplayName()
	addIP := func(raw string) {
		raw = strings.ToLower(strings.Trim(strings.TrimSpace(raw), "[]"))
		if i := strings.IndexByte(raw, '%'); i >= 0 {
			raw = raw[:i]
		}
		if raw != "" {
			ips[raw] = true
		}
	}
	addIP(ip)
	// Get fresh addresses, including a DHCP renewal, in a single Windows
	// adapter query instead of enumerating every address once per NIC.
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP != nil && !ipn.IP.IsLoopback() {
				addIP(ipn.IP.String())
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
	hint := fmt.Sprintf("原地址 %s 当前响应的是另一台电脑（%s），目标设备可能已更换 IP 或离线，请等待刷新或通过「更多 → 编辑设备信息」更新地址", r.ActiveAddr, r.Hostname)
	if target != "" {
		hint = fmt.Sprintf("原地址 %s 当前响应的是 %s，不是 %s（IP 可能已重新分配），请等待刷新或通过「更多 → 编辑设备信息」更新地址", r.ActiveAddr, r.Hostname, target)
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
		return ProbeResult{ErrorCode: "invalid", ErrorHint: "请输入局域网 IP 和端口，例如 192.168.1.10:9477"}
	}
	routeKind, routeLabel := protocol.ClassifyHostAddr(addr)
	if id := authID(pin); id != "" {
		return d.secureProbe(ctx, addr, id, "", "")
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
		return ProbeResult{Online: false, ActiveAddr: addr, NetworkKind: routeKind, NetworkLabel: routeLabel, Error: err.Error(), ErrorCode: code, ErrorHint: hint}
	}
	rttMs := int(time.Since(t0).Milliseconds())

	if pResp.StatusCode == http.StatusForbidden {
		msgBytes, _ := io.ReadAll(io.LimitReader(pResp.Body, 256))
		_ = pResp.Body.Close()
		hint := strings.TrimSpace(string(msgBytes))
		if hint == "" {
			hint = "对方拒绝了连接，请确认两台电脑在同一子网"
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
		return d.secureProbe(ctx, addr, pingData.PeerID, pin, "")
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
			res.ErrorHint = "PIN 码不正确，请在对方工作台点击「本机 PIN」核对 6 位数字"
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
	info.Endpoints = mergeDeviceEndpoints(nil, info.Endpoints, addr)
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
		alias := saved.aliasFor(info.Hostname)
		d.devices.Upsert(SavedDevice{
			ID:           saved.ID,
			PeerID:       info.PeerID,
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

// Try the last reachable address and alternate LAN interfaces in parallel.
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
		kind, label = protocol.ClassifyHostAddr(norm)
		cands = append(cands, cand{addr: norm, kind: kind, label: label})
	}

	// Primary saved address first, then all learned endpoints (sorted by priority)
	if saved.Addr != "" {
		k, l := protocol.ClassifyHostAddr(saved.Addr)
		addCand(saved.Addr, k, l)
	}
	for _, ep := range saved.Endpoints {
		addCand(ep.Addr, ep.Kind, ep.Label)
	}
	if len(cands) == 0 {
		if len(skippedSelf) > 0 {
			return ProbeResult{
				Online:    false,
				ErrorCode: "host_mismatch",
				ErrorHint: "该设备上次记录的地址已被本机占用（局域网 IP 已重新分配），请等待对方上线后刷新，或通过「更多 → 编辑设备信息」更新地址",
			}
		}
		return ProbeResult{Online: false, ErrorCode: "invalid", ErrorHint: "设备地址为空"}
	}
	if len(cands) == 1 {
		res := d.inspectHost(ctx, cands[0].addr, saved.auth(), checkAuth, expectedHost)
		if res.NetworkKind == "" || res.NetworkLabel == "" {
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
			res := d.inspectHost(pCtx, c.addr, saved.auth(), checkAuth, expectedHost)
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
		// Stop waiting on stale addresses as soon as a new path is authenticated.
		if r.AuthOK && r.NetworkKind == "lan" && r.ActiveAddr != failedAddr {
			bestIdx = i
			break
		}
		if bestIdx == -1 {
			bestIdx = i
			continue
		}
		cur := results[bestIdx]
		// Prefer authenticated endpoints and avoid the failed address before comparing RTT.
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
		if r.RTTMs < cur.RTTMs {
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
	// Prefer actionable diagnostics over a stale primary address.
	for _, r := range results {
		if r.ErrorCode == "policy_blocked" || r.ErrorCode == "firewall_blocked" {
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
	return RunDaemonWithReady(srv, DashboardStart(startInTray, false, 0), relaunchArgs, nil)
}

// RunDaemonWithReady hands off updater cleanup once the host and IPC are ready.
func RunDaemonWithReady(srv *host.Server, launch DashboardLaunch, relaunchArgs []string, onReady func()) error {
	return RunLifecycle(srv, launch, relaunchArgs, onReady, &Lifecycle{})
}

func RunLifecycle(srv *host.Server, launch DashboardLaunch, relaunchArgs []string, onReady func(), life *Lifecycle) error {
	trial := life.Incoming
	testing := trial != nil && !trial.Rollback
	if testing && !srv.BeginUpdate() {
		return errors.New("host is busy")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := srv.Start(ctx); err != nil {
		return err
	}
	defer srv.Stop()

	webViewEnv, cleanupWebViews := winapi.NewWebViewGroup()
	defer cleanupWebViews()

	job := winapi.NewKillOnCloseJob()
	if job != nil {
		defer job.Close()
	}

	// Reap profile folders left after abnormal termination.
	wv2Base := filepath.Join(os.TempDir(), "AirPane")
	go winapi.CleanupStaleWebViewDirs(wv2Base)

	upd := updater.NewManager()

	lanTr := winapi.NewDirectLANTransport()
	ctrl := &daemonController{
		srv:          srv,
		startup:      launch,
		local:        srv.Identity(),
		devices:      LoadDeviceStore(),
		upd:          upd,
		childJob:     job,
		hubToken:     generateHubToken(),
		webViewEnv:   webViewEnv,
		quitCh:       make(chan struct{}),
		customConfig: slices.Contains(relaunchArgs, "--config") || slices.Contains(relaunchArgs, "--port"),
		httpCli:      &http.Client{Timeout: 5500 * time.Millisecond, Transport: lanTr},
		pingCli:      &http.Client{Timeout: 2500 * time.Millisecond, Transport: lanTr},
		outgoing:     make(map[string]*OutgoingSession),
		sessCmds:     make(map[string]*exec.Cmd),
		filesProcs:   make(map[string]*filesWindowEntry),
	}
	ctrl.updateGate.life = life
	ctrl.updateGate.testing.Store(testing)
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
	ipcDone := make(chan struct{})
	go func() { defer close(ipcDone); _ = ipcSrv.Serve(ln) }()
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

	if onReady != nil {
		onReady()
	}

	// Start pure-Go native Windows system tray icon
	trayTip := func(ip string, port int) string {
		if ip == "" {
			return "AirPane · 未连接局域网"
		}
		return "AirPane · " + net.JoinHostPort(ip, strconv.Itoa(port)) + " (后台轻量化运行)"
	}
	lastTipIP, _, lastTipPort := srv.LANAddress()
	tray := winapi.StartSystemTray(winapi.TrayCallbacks{
		Tooltip: trayTip(lastTipIP, lastTipPort),
		OnOpen:  ctrl.openOrFocusHub,
		OnCopy: func() {
			ip, _, port := srv.LANAddress()
			if ip != "" {
				_ = winapi.WriteClipboardText(net.JoinHostPort(ip, strconv.Itoa(port)) + "  PIN:" + srv.ConfigStore().Get().PIN)
			}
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
					ip, _, port := srv.LANAddress()
					if ip != lastTipIP || port != lastTipPort {
						lastTipIP, lastTipPort = ip, port
						tray.UpdateTooltip(trayTip(lastTipIP, lastTipPort))
					}
				}
			}
		}()
	}

	if launch != LaunchTray {
		ctrl.openOrFocusHub()
	}
	if testing {
		servicesAlive := func() bool {
			select {
			case <-ipcDone:
				return false
			default:
				return tray.Ready()
			}
		}
		if !servicesAlive() {
			return errors.New("tray or IPC unavailable")
		}
		if err := ctrl.confirmTrial(trial, servicesAlive); err != nil {
			return err
		}
		srv.EndUpdate()
		ctrl.updateGate.testing.Store(false)
	}
	select {
	case <-ipcDone:
		return errors.New("hub IPC stopped")
	default:
	}
	if !ctrl.customConfig {
		go ctrl.watchStaged()
		go upd.Run(ctx)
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
		case "/api/hub/state", "/api/hub/thumbnail", "/api/hub/update/status", "/api/hub/prefs":
		default:
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
		}
		if r.URL.Path != "/api/hub/update/idle" {
			if !d.updateGate.TryRLock() {
				http.Error(w, "正在切换到新版", http.StatusServiceUnavailable)
				return
			}
			defer d.updateGate.RUnlock()
			if d.updateGate.testing.Load() && r.Method != http.MethodGet && r.URL.Path != "/api/hub/update/ready" {
				writeJSON(w, map[string]any{"ok": false, "error": "新版正在自检，稍后可用"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (d *daemonController) verifyDiscoveredHost(ctx context.Context, h protocol.DiscoveryPacket, saved *SavedDevice) (protocol.DiscoveryPacket, ProbeResult, string) {
	remoteIP := strings.TrimSpace(h.IP)
	port := h.Port
	if port <= 0 {
		port = protocol.DefaultHTTPPort
		h.Port = port
	}
	// Discovery can suggest a key, but it can never replace a saved one.
	id := h.PeerID
	if saved != nil && saved.PeerID != "" {
		id = saved.PeerID
	}
	candAddr := net.JoinHostPort(remoteIP, strconv.Itoa(port))

	pCtx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	var res ProbeResult
	if id != "" && d.local != nil {
		// Check the identity on the responding interface without replaying a PIN.
		res = d.secureProbe(pCtx, candAddr, id, "", "")
		d.rememberProbe(res)
	} else {
		res = d.probeHost(pCtx, candAddr, "", false)
	}
	cancel()
	// A packet may be stale or spoofed. Only the paired peer can rename
	// its saved record, and its authenticated response wins over UDP.
	if res.AuthOK && res.Info != nil {
		h.Hostname = res.Info.Hostname
	} else if saved != nil && saved.PeerID != "" {
		h.Hostname = saved.Hostname
	}
	if res.Online {
		return h, res, candAddr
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
			"已找到 %s（%s），但设备端口没有响应。请在对方电脑点击「这台电脑」旁的「允许连接」后重试。",
			hostLabel, candAddr,
		)
	}
	return h, res, ""
}

func (d *daemonController) registerAPI(mux *http.ServeMux) {
	d.registerPairing(mux)
	mux.HandleFunc("/api/hub/update/idle", d.idleDashboard)
	mux.HandleFunc("/api/hub/update/ready", d.readyPulse)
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
		var prefs protocol.UIPrefs
		err := winapi.AsOrdinary(func() error {
			var err error
			prefs, err = protocol.PatchUIPrefs(patch)
			return err
		})
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "prefs": prefs})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "prefs": prefs})
	})

	mux.HandleFunc("/api/hub/state", func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		prog, info := d.upd.Status()
		resp := map[string]any{
			"host":              d.srv.Snapshot(force),
			"devices":           d.devices.List(),
			"outgoing":          d.listOutgoing(),
			"current_version":   protocol.Version,
			"startup":           d.takeDashboardLaunch(),
			"restore":           d.restoreState(),
			"trial":             d.updateGate.testing.Load(),
			"update_waiting":    d.upd.Ready() != nil,
			"standby_pending":   d.upd.StandbyPending(),
			"standby_automatic": d.upd.StandbyAutomatic(),
			"update_status":     map[string]any{"progress": prog, "info": info, "checks": d.upd.Checks()},
		}
		writeJSON(w, resp)
	})

	mux.HandleFunc("/api/hub/discover", func(w http.ResponseWriter, r *http.Request) {
		background := r.URL.Query().Get("background") == "1"
		hostIP, _, _ := d.srv.LANAddress()
		selfIPs, selfPort, selfMAC, _ := d.getSelfIdentity()

		found := discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 700*time.Millisecond)
		now := time.Now().Unix()

		var candidates []protocol.DiscoveryPacket
		for _, h := range found {
			if h.Port == selfPort {
				if h.MAC != "" && selfMAC != "" && strings.EqualFold(h.MAC, selfMAC) {
					continue
				}
				if h.IP != "" && selfIPs[strings.ToLower(h.IP)] {
					continue
				}
			}
			candidates = append(candidates, h)
		}

		// Verify the datagram source before updating any saved address.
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
				if deviceHasAddr(*sv, hAddr) && !identityConflicts(h.MAC, h.Hostname, sv.MAC, sv.Hostname) {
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

		vWg.Wait()

		live := make([]protocol.DiscoveryPacket, 0, len(verified))
		matchedSavedIDs := make(map[string]bool)
		onlineSavedIDs := make(map[string]bool)
		probes := make(map[string]ProbeResult)

		for _, vh := range verified {
			h := vh.pkt
			if h.IP == "" {
				continue
			}
			live = append(live, h)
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
				alias := sv.aliasFor(h.Hostname)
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

		// Also try saved LAN addresses when broadcast is blocked.
		savedList := d.devices.List()
		var pMu sync.Mutex
		var wg sync.WaitGroup
		for _, sv := range savedList {
			if onlineSavedIDs[sv.ID] || strings.TrimSpace(sv.Addr) == "" {
				continue
			}
			// If UDP already failed on LAN yet device has NO alternate endpoints, keep the fresh LAN diagnostic!
			if matchedSavedIDs[sv.ID] && len(sv.Endpoints) <= 1 {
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
			"host_ip":  hostIP,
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
			writeJSON(w, d.secureProbe(ctx, normalizeHostAddr(req.Addr), req.PeerID, "", req.Token))
			return
		}
		if req.PeerID != "" {
			// The user selected a particular device. Never look up a different
			// key by IP between discovery and submission of the PIN.
			if saved, ok := d.devices.Get(req.DeviceID); ok && saved.PeerID != "" && saved.PeerID != req.PeerID {
				writeJSON(w, ProbeResult{ErrorCode: "host_mismatch", ErrorHint: "设备身份不匹配，请重新选择电脑"})
				return
			}
			pin := strings.TrimSpace(req.PIN)
			if authID(pin) != "" {
				pin = ""
			}
			res := d.secureProbe(r.Context(), req.Addr, req.PeerID, pin, "")
			d.rememberProbe(res)
			writeJSON(w, res)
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
						res := d.secureProbe(r.Context(), sv.Addr, sv.PeerID, sv.PIN, "")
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
			req.URL.Scheme = "https"
			cli = &http.Client{Transport: d.srv.Identity().Transport(id), Timeout: 6 * time.Second}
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
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if req.Addr != nil && normalizeHostAddr(*req.Addr) == "" {
			writeJSON(w, map[string]any{"ok": false, "error": lan.ErrOutside.Error()})
			return
		}
		if req.ID != "" {
			if updated, ok := d.devices.Patch(req.ID, req.Alias, req.PIN, req.Addr, req.MAC, req.Favorite, req.Hostname, req.GPU, req.BackendLabel, req.DisplayCount, req.Endpoints); ok {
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
	mux.HandleFunc("/api/hub/host/standby-update", func(w http.ResponseWriter, r *http.Request) {
		var p struct{ Confirm bool }
		if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 128)).Decode(&p) != nil || !p.Confirm || !d.upd.StandbyPending() || d.customConfig {
			http.Error(w, "请在本机确认待机服务更新", http.StatusBadRequest)
			return
		}
		if !d.adminMu.TryLock() {
			http.Error(w, "正在等待本机授权", http.StatusConflict)
			return
		}
		defer d.adminMu.Unlock()
		if !d.launchMu.TryLock() {
			http.Error(w, "正在启动会话", http.StatusConflict)
			return
		}
		defer d.launchMu.Unlock()
		if d.hasOutgoingWork() || !d.srv.BeginUpdate() {
			writeJSON(w, map[string]any{"ok": false, "error": "请在连接和传输结束后重试"})
			return
		}
		defer d.srv.EndUpdate()
		if err := d.upd.UpdateStandby(true); err != nil {
			msg := "待机服务尚未更新，可稍后重试"
			if errors.Is(err, updater.ErrStandbyLocation) {
				msg = err.Error()
			}
			writeJSON(w, map[string]any{"ok": false, "error": msg})
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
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
		if !ok || !lan.AllowedAddr(addr) || !deviceHasAddr(dev, addr) {
			writeJSON(w, map[string]any{"ok": false, "error": "请先保存这台电脑"})
			return
		}
		if err := winapi.OpenWindowsLogin(addr); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hub/host/name", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name *string `json:"name"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil || req.Name == nil {
			http.Error(w, "电脑名称无效", http.StatusBadRequest)
			return
		}
		if err := d.srv.ConfigStore().SetDeviceName(*req.Name); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(false)})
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
			ReceiveDir        string `json:"receive_dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := d.srv.UpdateAccess(req.PIN, req.AllowControl, req.AllowPreview, req.AutoPrivacyScreen, req.AudioEnabled, req.PreventSleep, req.ReceiveDir, req.PairedOnly); err != nil {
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

	mux.HandleFunc("/api/hub/host/restart-admin", d.restartAdmin)

	mux.HandleFunc("/api/hub/host/autostart", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enable *bool `json:"enable"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req) != nil || req.Enable == nil {
			http.Error(w, "缺少启动选项", http.StatusBadRequest)
			return
		}
		if !d.adminMu.TryLock() {
			writeJSON(w, map[string]any{"ok": false, "error": "正在等待本机确认"})
			return
		}
		defer d.adminMu.Unlock()
		if winapi.ReadLoginState().Installed {
			writeJSON(w, map[string]any{"ok": false, "error": "请先关闭管理员窗口控制，再设置普通自启"})
			return
		}
		if err := winapi.SetAutostart(*req.Enable); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "host": d.srv.Snapshot(false)})
	})

	mux.HandleFunc("/api/hub/host/elevated-task", d.configureLogin)

	mux.HandleFunc("/api/hub/host/network", func(w http.ResponseWriter, r *http.Request) {
		access, err := d.srv.NetworkAccess()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "无法检查 Windows 网络和防火墙，请稍后重试。"})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "access": access, "control_available": d.controlSetupAvailable()})
	})

	// Dismissing the optional upgrade never grants access or changes login.
	mux.HandleFunc("/api/hub/host/dismiss-control", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "请在本机操作", http.StatusMethodNotAllowed)
			return
		}
		err := d.srv.ConfigStore().RememberControlChoice("")
		writeJSON(w, map[string]any{"ok": err == nil})
	})

	mux.HandleFunc("/api/hub/host/firewall", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Confirm  bool   `json:"confirm"`
			Token    string `json:"token"`
			Ordinary bool   `json:"ordinary"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil ||
			!req.Confirm || len(req.Token) != 64 {
			http.Error(w, "请先确认当前网络", http.StatusBadRequest)
			return
		}
		if !d.networkMu.TryLock() {
			writeJSON(w, map[string]any{"ok": false, "error": "正在等待 Windows 确认，请勿重复操作。"})
			return
		}
		defer d.networkMu.Unlock()
		if err := d.srv.AllowNetwork(req.Token, req.Ordinary); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "changed": errors.Is(err, winapi.ErrNetworkChanged)})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/host/open-recv", func(w http.ResponseWriter, r *http.Request) {
		dir := d.srv.TransferManager().GetReceiveDir()
		if err := winapi.AsOrdinary(func() error { return os.MkdirAll(dir, 0o755) }); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		cmd := exec.Command("explorer.exe", dir)
		if winapi.StartOrdinary(cmd) == nil {
			go func() { _ = cmd.Wait() }()
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/app/install-shortcuts", func(w http.ResponseWriter, r *http.Request) {
		var st winapi.AppInstallStatus
		err := winapi.AsOrdinary(func() error {
			var err error
			st, err = winapi.InstallAppShortcuts()
			return err
		})
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "status": st})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": st})
	})

	mux.HandleFunc("/api/hub/app/uninstall-shortcuts", func(w http.ResponseWriter, r *http.Request) {
		var st winapi.AppInstallStatus
		err := winapi.AsOrdinary(func() error {
			var err error
			st, err = winapi.UninstallAppShortcuts()
			return err
		})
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

	// Both controls request the same signed feed. A manual check cannot force
	// activation or bypass a busy session or a quarantined version.
	requestUpdate := func(w http.ResponseWriter, r *http.Request) {
		if d.customConfig {
			writeJSON(w, map[string]any{"ok": false, "error": "指定端口或配置文件的实例不执行应用升级"})
			return
		}
		err := d.upd.Request()
		prog, info := d.upd.Status()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "progress": prog})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "info": info, "progress": prog})
	}
	mux.HandleFunc("/api/hub/update/check", requestUpdate)
	mux.HandleFunc("/api/hub/update/interval", d.saveCheckInterval)

	mux.HandleFunc("/api/hub/update/status", func(w http.ResponseWriter, r *http.Request) {
		prog, info := d.upd.Status()
		writeJSON(w, map[string]any{"ok": true, "progress": prog, "info": info, "current_version": protocol.Version, "checks": d.upd.Checks()})
	})

	mux.HandleFunc("/api/hub/update/apply", requestUpdate)

	mux.HandleFunc("/api/hub/open-url", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		u, err := url.Parse(strings.TrimSpace(req.URL))
		allowedPath := u != nil && (u.Path == "/Hukerr/airpane" || strings.HasPrefix(u.Path, "/Hukerr/airpane/"))
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || !allowedPath {
			http.Error(w, "url not allowed", http.StatusBadRequest)
			return
		}
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", u.String())
		if winapi.StartOrdinary(cmd) == nil {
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
