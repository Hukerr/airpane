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
	"airpane/internal/protocol"
	"airpane/internal/updater"
	"airpane/internal/winapi"
)

// OutgoingSession tracks a remote-desktop window spawned from this PC's Hub.
type OutgoingSession struct {
	ID        string `json:"id"`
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
	devices    *DeviceStore
	upd        *updater.Manager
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

	natMu    sync.RWMutex
	natHints map[string]natDiscoveryHint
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
	repAddr := fmt.Sprintf("%s:%d", reportedIP, port)
	hostLabel := strings.TrimSpace(hostname)
	if hostLabel == "" {
		hostLabel = repAddr
	}
	return fmt.Sprintf(
		"检测到跨网段 / 二级路由 NAT 隔离：已收到 %s 的发现信号（被控端本机 IP 为 %s），但数据包经路由器 %s NAT 转发，当前无法直接连入。建议将二级路由器改为「有线中继 / AP 模式」或让两台电脑连接同一路由器；也可在路由器 %s 设置端口转发（TCP %d + UDP %d → %s）。",
		hostLabel, repAddr, gatewayIP, gatewayIP, port, protocol.DefaultWebRTCUDPPort, reportedIP,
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
	low := strings.ToLower(err.Error())
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() || strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded") {
		return "timeout", fmt.Sprintf("连接 %s 超时：请确认被控端已运行 AirPane，两台电脑在同一局域网，并在被控端点击「一键配置防火墙」", addr)
	}
	if strings.Contains(low, "actively refused") || strings.Contains(low, "connection refused") {
		return "refused", fmt.Sprintf("目标端口 %s 拒绝连接：被控端可能未启动 AirPane，或端口已变动（请核对被控端显示的端口号）", addr)
	}
	if strings.Contains(low, "no such host") || strings.Contains(low, "unreachable") || strings.Contains(low, "no route") {
		return "unreachable", fmt.Sprintf("无法路由到 %s：请确认 IP 地址正确且与本机处于同一局域网网段", addr)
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
		if s.WindowKey == winKey {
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

	// Remember device automatically on launch
	if req.SaveDevice || req.PIN != "" {
		d.devices.Upsert(SavedDevice{
			Alias:         alias,
			Hostname:      req.Hostname,
			Addr:          addr,
			PIN:           req.PIN,
			MAC:           req.MAC,
			LastSeen:      time.Now().Unix(),
			LastConnected: time.Now().Unix(),
		})
	}

	exe, err := os.Executable()
	if err != nil {
		return OutgoingSession{}, false, err
	}
	sessID := uuid.NewString()[:8]
	args := []string{
		"--session",
		"--host", addr,
		"--display", strconv.Itoa(dispID),
		"--name", alias,
	}
	if d.hubAPIBase != "" {
		args = append(args, "--daemon-api", d.hubAPIBase)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return OutgoingSession{}, false, err
	}
	pid := cmd.Process.Pid
	if d.childJob != nil {
		d.childJob.AssignPID(pid)
	}

	sess := &OutgoingSession{
		ID:        sessID,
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
	d.outgoing[sessID] = sess
	d.sessCmds[sessID] = cmd
	d.sessMu.Unlock()

	go func() {
		_ = cmd.Wait()
		d.sessMu.Lock()
		delete(d.outgoing, sessID)
		delete(d.sessCmds, sessID)
		d.sessMu.Unlock()
		// Reap per-PID WebView2 temp folder after Edge finishes unlocking files -> zero disk bloat!
		tmpDir := filepath.Join(os.TempDir(), "AirPane", fmt.Sprintf("wv2-sess-%d", pid))
		winapi.RemoveDirWithRetry(tmpDir, 8, 250*time.Millisecond)
	}()

	return *sess, false, nil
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
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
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

func (d *daemonController) probeHost(ctx context.Context, rawAddr, pin string, checkAuth bool) ProbeResult {
	addr := normalizeHostAddr(rawAddr)
	if addr == "" {
		return ProbeResult{Online: false, ErrorCode: "invalid", ErrorHint: "请输入有效的 IP:端口 地址（例如 192.168.1.10:9477）"}
	}
	base := "http://" + addr

	// Step 1: Fast unauthenticated /api/ping for reachability & RTT
	t0 := time.Now()
	pReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/ping", nil)
	if err != nil {
		return ProbeResult{Online: false, Error: err.Error(), ErrorCode: "invalid", ErrorHint: "请输入有效的 IP:端口 地址"}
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
				Hostname:     nh.Hostname,
				Error:        err.Error(),
				ErrorCode:    "nat_isolated",
				ReportedIP:   nh.ReportedIP,
				NATGatewayIP: nh.GatewayIP,
				ErrorHint:    buildNATIsolatedHint(nh.Hostname, nh.ReportedIP, nh.GatewayIP, nh.Port),
			}
		}
		return ProbeResult{Online: false, Error: err.Error(), ErrorCode: code, ErrorHint: hint}
	}
	d.clearNATHint(addr)
	rttMs := int(time.Since(t0).Milliseconds())
	var pingData struct {
		OK       bool   `json:"ok"`
		Hostname string `json:"hostname"`
		Version  string `json:"version"`
		PINReq   bool   `json:"pin_req"`
	}
	_ = json.NewDecoder(pResp.Body).Decode(&pingData)
	_ = pResp.Body.Close()

	if pResp.StatusCode != http.StatusOK || !pingData.OK {
		return ProbeResult{
			Online:    false,
			ErrorCode: "bad_response",
			ErrorHint: fmt.Sprintf("地址 %s 响应的不是 AirPane 服务（HTTP %d），请确认端口未被其他程序占用", addr, pResp.StatusCode),
		}
	}

	res := ProbeResult{
		Online:   true,
		RTTMs:    rttMs,
		Hostname: pingData.Hostname,
		Version:  pingData.Version,
		AuthOK:   !pingData.PINReq,
		NeedPIN:  pingData.PINReq && pin == "",
	}
	if !checkAuth && pingData.PINReq {
		return res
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
	res.AuthOK = true
	res.NeedPIN = false
	res.Hostname = info.Hostname
	res.Version = info.Version
	res.Info = &info
	d.clearNATHint(addr)

	// Auto-enrich any matching saved device so manually-added IPs immediately learn Hostname/MAC/GPU/Displays!
	gpu := ""
	if len(info.Displays) > 0 {
		gpu = info.Displays[0].AdapterName
	}
	for _, saved := range d.devices.List() {
		sameAddr := strings.EqualFold(normalizeHostAddr(saved.Addr), addr)
		sameMAC := info.MAC != "" && strings.EqualFold(saved.MAC, info.MAC)
		sameHost := info.Hostname != "" && strings.EqualFold(saved.Hostname, info.Hostname)
		if sameAddr || sameMAC || sameHost {
			alias := saved.Alias
			if alias == "" || strings.EqualFold(normalizeHostAddr(alias), addr) {
				alias = info.Hostname
			}
			d.devices.Upsert(SavedDevice{
				ID:           saved.ID,
				Alias:        alias,
				Hostname:     info.Hostname,
				Addr:         addr,
				MAC:          info.MAC,
				GPU:          gpu,
				BackendLabel: info.Caps.BackendLabel,
				DisplayCount: len(info.Displays),
				Version:      info.Version,
				LastSeen:     time.Now().Unix(),
			})
			break
		}
	}
	return res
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

	lanTr := winapi.NewDirectLANTransport()
	ctrl := &daemonController{
		srv:        srv,
		devices:    LoadDeviceStore(),
		upd:        upd,
		childJob:   job,
		hubToken:   generateHubToken(),
		quitCh:     make(chan struct{}),
		httpCli:    &http.Client{Timeout: 4500 * time.Millisecond, Transport: lanTr},
		pingCli:    &http.Client{Timeout: 1800 * time.Millisecond, Transport: lanTr},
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
		case "/api/hub/state", "/api/hub/thumbnail", "/api/hub/update/status", "/api/hub/prefs":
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
		pin = saved.PIN
	}
	candAddr := fmt.Sprintf("%s:%d", remoteIP, port)

	pCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	res := d.probeHost(pCtx, candAddr, pin, pin != "")
	cancel()

	if res.Online {
		d.clearNATHint(candAddr)
		if reportedIP != "" {
			d.clearNATHint(fmt.Sprintf("%s:%d", reportedIP, port))
		}
		return h, res, candAddr
	}

	// If UDP remote source IP differs from the host's self-reported IP (e.g. secondary NAT router or routed VLAN),
	// try the host's self-reported IP before diagnosing NAT isolation.
	if reportedIP != "" && reportedIP != remoteIP {
		repAddr := fmt.Sprintf("%s:%d", reportedIP, port)
		rCtx, rCancel := context.WithTimeout(ctx, 1800*time.Millisecond)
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
			"已发现 %s（%s），但 TCP 端口 %d 连接超时：大概率是被控端 Windows 防火墙拦截了入站连接，请在被控端「本机被控」点击「一键配置防火墙」后重试。",
			hostLabel, candAddr, port,
		)
	}
	return h, res, ""
}

func (d *daemonController) registerAPI(mux *http.ServeMux) {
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
		writeJSON(w, map[string]any{
			"host":            d.srv.Snapshot(force),
			"devices":         d.devices.List(),
			"outgoing":        d.listOutgoing(),
			"prefs":           protocol.LoadUIPrefs(),
			"current_version": protocol.Version,
		})
	})

	mux.HandleFunc("/api/hub/discover", func(w http.ResponseWriter, r *http.Request) {
		snap := d.srv.Snapshot(false)
		selfIPs := make(map[string]bool)
		if snap.LANIP != "" {
			selfIPs[snap.LANIP] = true
		}
		for _, ip := range snap.LANIPs {
			selfIPs[ip] = true
		}

		found := discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 900*time.Millisecond)
		now := time.Now().Unix()

		// Filter out THIS PC first (check exact MAC or local NIC IP membership)
		var candidates []protocol.DiscoveryPacket
		for _, h := range found {
			if h.Port == snap.Port {
				if h.MAC != "" && snap.LANMAC != "" && strings.EqualFold(h.MAC, snap.LANMAC) {
					continue
				}
				if h.IP != "" && selfIPs[h.IP] {
					continue
				}
				if h.ReportedIP != "" && selfIPs[h.ReportedIP] {
					continue
				}
			}
			candidates = append(candidates, h)
		}

		// Concurrently HTTP-verify every UDP-discovered host so NAT-rewritten router IPs or firewalled
		// hosts NEVER masquerade as "online" and NEVER overwrite saved addresses with a router WAN IP!
		savedSnapshot := d.devices.List()
		findSaved := func(h protocol.DiscoveryPacket) *SavedDevice {
			hAddr := normalizeHostAddr(fmt.Sprintf("%s:%d", h.IP, h.Port))
			repAddr := ""
			if h.ReportedIP != "" {
				repAddr = normalizeHostAddr(fmt.Sprintf("%s:%d", h.ReportedIP, h.Port))
			}
			for i := range savedSnapshot {
				sv := &savedSnapshot[i]
				if h.MAC != "" && strings.EqualFold(sv.MAC, h.MAC) {
					return sv
				}
			}
			for i := range savedSnapshot {
				sv := &savedSnapshot[i]
				if h.Hostname != "" && strings.EqualFold(sv.Hostname, h.Hostname) {
					return sv
				}
			}
			for i := range savedSnapshot {
				sv := &savedSnapshot[i]
				svAddr := normalizeHostAddr(sv.Addr)
				if svAddr != "" && (strings.EqualFold(svAddr, hAddr) || (repAddr != "" && strings.EqualFold(svAddr, repAddr))) {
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
					MAC:      h.MAC,
					Hostname: h.Hostname,
					Addr:     fmt.Sprintf("%s:%d", h.IP, h.Port),
				})
				probes[id] = vh.probe
			}
		}

		// Also concurrently HTTP-ping saved devices that didn't reply to UDP broadcast
		// (e.g., cross-subnet, custom fallback port, or UDP 9478 blocked) so they never show false offline!
		savedList := d.devices.List()
		var pMu sync.Mutex
		var wg sync.WaitGroup
		for _, sv := range savedList {
			if matchedSavedIDs[sv.ID] || strings.TrimSpace(sv.Addr) == "" {
				continue
			}
			sv := sv
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = recover() }()
				res := d.probeHost(r.Context(), sv.Addr, sv.PIN, sv.PIN != "")
				pMu.Lock()
				probes[sv.ID] = res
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
			Addr string `json:"addr"`
			PIN  string `json:"pin"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Addr) == "" {
			http.Error(w, "invalid probe request", http.StatusBadRequest)
			return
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
		if pin != "" {
			req.Header.Set("X-AirPane-PIN", pin)
		}
		resp, err := d.httpCli.Do(req)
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
			ID           string  `json:"id"`
			Alias        *string `json:"alias"`
			Hostname     string  `json:"hostname"`
			Addr         *string `json:"addr"`
			PIN          *string `json:"pin"`
			MAC          *string `json:"mac"`
			Favorite     *bool   `json:"favorite"`
			GPU          string  `json:"gpu"`
			BackendLabel string  `json:"backend_label"`
			DisplayCount int     `json:"display_count"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if req.ID != "" {
			if updated, ok := d.devices.Patch(req.ID, req.Alias, req.PIN, req.Addr, req.MAC, req.Favorite, req.Hostname, req.GPU, req.BackendLabel, req.DisplayCount); ok {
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
	mux.HandleFunc("/api/hub/host/config", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PIN               string `json:"pin"`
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
		if err := d.srv.UpdateConfigEx(req.PIN, req.AllowControl, req.AllowPreview, req.AutoPrivacyScreen, req.AudioEnabled, req.PreventSleep, req.ReceiveDir); err != nil {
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

	mux.HandleFunc("/api/hub/open-url", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		u, err := url.Parse(strings.TrimSpace(req.URL))
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") ||
			(u.Path != "/Hukerr/airpane" && !strings.HasPrefix(u.Path, "/Hukerr/airpane/")) {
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
