//go:build windows

package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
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
	Addr      string `json:"addr"`
	Alias     string `json:"alias"`
	DisplayID int    `json:"display_id"`
	Profile   string `json:"profile"`
	ViewOnly  bool   `json:"view_only"`
	PID       int    `json:"pid"`
	StartedAt int64  `json:"started_at"`
}

type daemonController struct {
	srv         *host.Server
	devices     *DeviceStore
	upd         *updater.Manager
	childJob    *winapi.ProcessJob
	hubAPIBase  string
	quitCh      chan struct{}
	quitOnce    sync.Once
	httpCli     *http.Client

	hubMu  sync.Mutex
	hubCmd *exec.Cmd
	hubPID int

	sessMu   sync.Mutex
	outgoing map[string]*OutgoingSession
	sessCmds map[string]*exec.Cmd
}

func (d *daemonController) triggerQuit() {
	d.quitOnce.Do(func() { close(d.quitCh) })
}

func (d *daemonController) openOrFocusHub() {
	d.hubMu.Lock()
	if d.hubCmd != nil && d.hubPID != 0 {
		pid := d.hubPID
		d.hubMu.Unlock()
		if winapi.FocusWindowByPID(pid) {
			return
		}
		d.hubMu.Lock()
	}

	exe, err := os.Executable()
	if err != nil {
		d.hubMu.Unlock()
		return
	}
	cmd := exec.Command(exe, "--hub", d.hubAPIBase)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		d.hubMu.Unlock()
		return
	}
	if d.childJob != nil {
		d.childJob.AssignPID(cmd.Process.Pid)
	}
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

func (d *daemonController) listOutgoing() []OutgoingSession {
	d.sessMu.Lock()
	defer d.sessMu.Unlock()
	out := make([]OutgoingSession, 0, len(d.outgoing))
	for _, s := range d.outgoing {
		out = append(out, *s)
	}
	return out
}

func (d *daemonController) launchSession(req struct {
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
}) (OutgoingSession, error) {
	addr := strings.TrimSpace(req.Addr)
	if addr == "" {
		return OutgoingSession{}, fmt.Errorf("缺少被控端地址")
	}
	if !strings.Contains(addr, ":") {
		addr = fmt.Sprintf("%s:%d", addr, protocol.DefaultHTTPPort)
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
		return OutgoingSession{}, err
	}
	sessID := uuid.NewString()[:8]
	args := []string{
		"--session",
		"--host", addr,
		"--pin", req.PIN,
		"--display", strconv.Itoa(dispID),
		"--name", alias,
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
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return OutgoingSession{}, err
	}
	if d.childJob != nil {
		d.childJob.AssignPID(cmd.Process.Pid)
	}

	sess := &OutgoingSession{
		ID:        sessID,
		Addr:      addr,
		Alias:     alias,
		DisplayID: dispID,
		Profile:   req.Profile,
		ViewOnly:  req.ViewOnly,
		PID:       cmd.Process.Pid,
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
	}()

	return *sess, nil
}

func (d *daemonController) launchFiles(addr, pin, alias, remoteDir string) error {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return fmt.Errorf("缺少被控端地址")
	}
	if !strings.Contains(addr, ":") {
		addr = fmt.Sprintf("%s:%d", addr, protocol.DefaultHTTPPort)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{
		"--files",
		"--host", addr,
		"--pin", pin,
		"--name", alias,
	}
	if remoteDir != "" {
		args = append(args, "--dir", remoteDir)
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return err
	}
	if d.childJob != nil {
		d.childJob.AssignPID(cmd.Process.Pid)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (d *daemonController) focusSession(id string) bool {
	d.sessMu.Lock()
	s := d.outgoing[id]
	d.sessMu.Unlock()
	if s == nil || s.PID == 0 {
		return false
	}
	winapi.AllowAnyForegroundWindow()
	return winapi.FocusWindowByPID(s.PID)
}

func (d *daemonController) closeSession(id string) {
	d.sessMu.Lock()
	cmd := d.sessCmds[id]
	d.sessMu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func (d *daemonController) closeSessionsByAddr(addr string) {
	d.sessMu.Lock()
	var cmds []*exec.Cmd
	for id, s := range d.outgoing {
		if addr == "" || strings.EqualFold(s.Addr, addr) {
			if c := d.sessCmds[id]; c != nil {
				cmds = append(cmds, c)
			}
		}
	}
	d.sessMu.Unlock()
	for _, c := range cmds {
		if c.Process != nil {
			_ = c.Process.Kill()
		}
	}
}

// RunDaemon starts the unified single-app AirPane pure-Go resident daemon (zero WebView2 when in tray).
func RunDaemon(srv *host.Server, startInTray bool) error {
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

	ctrl := &daemonController{
		srv:      srv,
		devices:  LoadDeviceStore(),
		upd:      updater.NewManager(),
		childJob: job,
		quitCh:   make(chan struct{}),
		httpCli:  &http.Client{Timeout: 4500 * time.Millisecond},
		outgoing: make(map[string]*OutgoingSession),
		sessCmds: make(map[string]*exec.Cmd),
	}

	// Loopback-only Hub IPC HTTP server
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctrl.hubAPIBase = fmt.Sprintf("http://%s", ln.Addr().String())
	hubMux := http.NewServeMux()
	ctrl.registerAPI(hubMux)
	ipcSrv := &http.Server{Handler: hubMux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = ipcSrv.Serve(ln) }()
	defer ipcSrv.Close()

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

func (d *daemonController) registerAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/hub/state", func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		writeJSON(w, map[string]any{
			"host":     d.srv.Snapshot(force),
			"devices":  d.devices.List(),
			"outgoing": d.listOutgoing(),
		})
	})

	mux.HandleFunc("/api/hub/discover", func(w http.ResponseWriter, r *http.Request) {
		snap := d.srv.Snapshot(false)
		found := discovery.DiscoverHosts(protocol.DefaultDiscoverPort, 900*time.Millisecond)
		live := make([]protocol.DiscoveryPacket, 0, len(found))
		now := time.Now().Unix()

		for _, h := range found {
			// Exclude THIS PC from remote peer list (this PC is shown under "本机被控状态")
			if strings.EqualFold(h.Hostname, snap.Hostname) && h.Port == snap.Port {
				continue
			}
			if h.MAC != "" && snap.LANMAC != "" && strings.EqualFold(h.MAC, snap.LANMAC) && h.Port == snap.Port {
				continue
			}
			live = append(live, h)
			// Refresh known saved device metadata if already saved
			for _, saved := range d.devices.List() {
				sameMAC := h.MAC != "" && strings.EqualFold(saved.MAC, h.MAC)
				sameHost := h.Hostname != "" && strings.EqualFold(saved.Hostname, h.Hostname)
				sameAddr := strings.EqualFold(saved.Addr, fmt.Sprintf("%s:%d", h.IP, h.Port))
				if sameMAC || sameHost || sameAddr {
					d.devices.Upsert(SavedDevice{
						ID:           saved.ID,
						Hostname:     h.Hostname,
						Addr:         fmt.Sprintf("%s:%d", h.IP, h.Port),
						MAC:          h.MAC,
						GPU:          h.GPU,
						BackendLabel: h.BackendLabel,
						DisplayCount: h.DisplayCount,
						Version:      h.Version,
						LastSeen:     now,
					})
					break
				}
			}
		}

		writeJSON(w, map[string]any{
			"live":     live,
			"saved":    d.devices.List(),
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
		addr := strings.TrimSpace(req.Addr)
		if !strings.Contains(addr, ":") {
			addr = fmt.Sprintf("%s:%d", addr, protocol.DefaultHTTPPort)
		}
		base := "http://" + addr

		// Step 1: Unauthenticated ping for fast RTT + reachability
		t0 := time.Now()
		pResp, err := d.httpCli.Get(base + "/api/ping")
		if err != nil {
			writeJSON(w, map[string]any{"online": false, "error": err.Error()})
			return
		}
		rttMs := int(time.Since(t0).Milliseconds())
		var pingData map[string]any
		_ = json.NewDecoder(pResp.Body).Decode(&pingData)
		_ = pResp.Body.Close()

		// Step 2: Authenticated /api/info if PIN provided (or host has no PIN)
		infoReq, _ := http.NewRequest(http.MethodGet, base+"/api/info", nil)
		if req.PIN != "" {
			infoReq.Header.Set("X-AirPane-PIN", req.PIN)
		}
		iResp, err := d.httpCli.Do(infoReq)
		if err != nil {
			writeJSON(w, map[string]any{"online": true, "rtt_ms": rttMs, "auth_ok": false, "error": err.Error()})
			return
		}
		defer iResp.Body.Close()
		if iResp.StatusCode == http.StatusUnauthorized {
			writeJSON(w, map[string]any{
				"online":   true,
				"rtt_ms":   rttMs,
				"auth_ok":  false,
				"need_pin": true,
				"ping":     pingData,
			})
			return
		}
		if iResp.StatusCode != http.StatusOK {
			writeJSON(w, map[string]any{"online": true, "rtt_ms": rttMs, "auth_ok": false})
			return
		}
		var info protocol.HostInfo
		if err := json.NewDecoder(iResp.Body).Decode(&info); err != nil {
			writeJSON(w, map[string]any{"online": true, "rtt_ms": rttMs, "auth_ok": false})
			return
		}
		writeJSON(w, map[string]any{
			"online":  true,
			"rtt_ms":  rttMs,
			"auth_ok": true,
			"info":    info,
		})
	})

	mux.HandleFunc("/api/hub/thumbnail", func(w http.ResponseWriter, r *http.Request) {
		addr := strings.TrimSpace(r.URL.Query().Get("addr"))
		pin := r.URL.Query().Get("pin")
		disp := r.URL.Query().Get("display")
		force := r.URL.Query().Get("force")
		if addr == "" {
			http.Error(w, "missing addr", http.StatusBadRequest)
			return
		}
		if !strings.Contains(addr, ":") {
			addr = fmt.Sprintf("%s:%d", addr, protocol.DefaultHTTPPort)
		}
		u := fmt.Sprintf("http://%s/api/thumbnail?display=%s&force=%s", addr, url.QueryEscape(disp), url.QueryEscape(force))
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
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
			if updated, ok := d.devices.Patch(req.ID, req.Alias, req.PIN, req.Addr, req.MAC, req.Favorite); ok {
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
		var req struct {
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
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		sess, err := d.launchSession(req)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "session": sess, "outgoing": d.listOutgoing()})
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
		if err := d.launchFiles(req.Addr, req.PIN, req.Alias, req.Dir); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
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
			Enabled bool `json:"enabled"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := d.srv.SetPrivacyScreen(req.Enabled); err != nil {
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
		d.srv.InvalidateTaskCache()
		if err := winapi.RequestInstallElevatedTask(req.Enable); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hub/host/firewall", func(w http.ResponseWriter, r *http.Request) {
		cfg := d.srv.ConfigStore().Get()
		exe, _ := os.Executable()
		safeExe := strings.ReplaceAll(exe, "'", "''")
		ps := fmt.Sprintf(
			`Remove-NetFirewallRule -DisplayName 'AirPane Host*' -ErrorAction SilentlyContinue; `+
				`New-NetFirewallRule -DisplayName 'AirPane Host TCP' -Direction Inbound -Protocol TCP -LocalPort %d -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null; `+
				`New-NetFirewallRule -DisplayName 'AirPane Host UDP Discover' -Direction Inbound -Protocol UDP -LocalPort %d -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null; `+
				`New-NetFirewallRule -DisplayName 'AirPane Host WebRTC' -Direction Inbound -Program '%s' -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null`,
			cfg.Port, cfg.DiscoverPort, safeExe,
		)
		if err := winapi.RunElevatedPowerShell(ps); err != nil {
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
		_ = capture.DetectCapabilities()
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
		if !strings.HasPrefix(req.URL, "https://github.com/Hukerr/airpane") {
			http.Error(w, "url not allowed", http.StatusBadRequest)
			return
		}
		cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", req.URL)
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
