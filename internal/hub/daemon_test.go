//go:build windows

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

func TestNormalizeAndSessionWindowKeys(t *testing.T) {
	if got := normalizeHostAddr("http://192.168.31.13/"); got != "192.168.31.13:9477" {
		t.Fatalf("unexpected normalizeHostAddr: %q", got)
	}
	if got := normalizeHostAddr("192.168.31.13:49307/"); got != "192.168.31.13:49307" {
		t.Fatalf("unexpected custom port normalizeHostAddr: %q", got)
	}

	k1 := sessionWindowKey("192.168.31.13", false, 1)
	k2 := sessionWindowKey("http://192.168.31.13:9477/", false, 2)
	if k1 != k2 {
		t.Fatalf("main control window keys for same host must match so duplicate windows never open: %q vs %q", k1, k2)
	}

	p1 := sessionWindowKey("192.168.31.13:9477", true, 1)
	p2 := sessionWindowKey("192.168.31.13:9477", true, 2)
	if p1 == p2 || p1 == k1 {
		t.Fatalf("popout keys must distinguish per-display and main windows: p1=%q p2=%q main=%q", p1, p2, k1)
	}
}

func TestClassifyDialErrorFriendlyChinese(t *testing.T) {
	code, hint := classifyDialError("192.168.31.13:9477", errors.New("dial tcp 192.168.31.13:9477: connectex: No connection could be made because the target machine actively refused it."))
	if code != "refused" || !strings.Contains(hint, "拒绝连接") {
		t.Fatalf("expected refused classification, got code=%q hint=%q", code, hint)
	}

	code, hint = classifyDialError("192.168.31.13:9477", errors.New("context deadline exceeded (Client.Timeout exceeded)"))
	if code != "timeout" || !strings.Contains(hint, "防火墙") {
		t.Fatalf("expected timeout classification, got code=%q hint=%q", code, hint)
	}
}

func TestProbeHostAndAutoEnrichDeviceStore(t *testing.T) {
	const secretPIN = "654321"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "TEST-PC-02",
				"version":  protocol.Version,
				"pin_req":  true,
			})
		case "/api/info":
			if r.Header.Get("X-AirPane-PIN") != secretPIN {
				http.Error(w, "PIN 码错误", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "TEST-PC-02",
				MAC:      "aa:bb:cc:dd:ee:ff",
				Version:  protocol.Version,
				Caps:     protocol.HostCapabilities{Backend: "qsv", BackendLabel: "Intel QuickSync 硬编"},
				Displays: []protocol.DisplayInfo{
					{ID: 1, Width: 1920, Height: 1080, AdapterName: "Intel(R) UHD Graphics 730"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	addr := strings.TrimPrefix(ts.URL, "http://")
	store := &DeviceStore{
		path:    filepath.Join(t.TempDir(), "devices.json"),
		devices: make(map[string]SavedDevice),
	}
	store.Upsert(SavedDevice{Alias: addr, Addr: addr})

	ctrl := &daemonController{
		devices:    store,
		httpCli:    &http.Client{Timeout: 3 * time.Second},
		pingCli:    &http.Client{Timeout: 2 * time.Second},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}

	// 1) Wrong PIN should report online + need_pin + friendly Chinese hint
	rWrong := ctrl.probeHost(context.Background(), addr, "000000", true)
	if !rWrong.Online || !rWrong.NeedPIN || rWrong.AuthOK || rWrong.ErrorCode != "auth_failed" {
		t.Fatalf("unexpected wrong-PIN probe result: %+v", rWrong)
	}

	// 2) Correct PIN should succeed AND auto-enrich saved device with real hostname/MAC/GPU
	rOK := ctrl.probeHost(context.Background(), addr, secretPIN, true)
	if !rOK.Online || !rOK.AuthOK || rOK.NeedPIN || rOK.Info == nil || rOK.Info.Hostname != "TEST-PC-02" {
		t.Fatalf("unexpected valid-PIN probe result: %+v", rOK)
	}

	list := store.List()
	if len(list) != 1 {
		t.Fatalf("expected 1 device in store, got %d", len(list))
	}
	if list[0].Alias != "TEST-PC-02" || list[0].Hostname != "TEST-PC-02" || list[0].MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("device store was not auto-enriched after probe: %+v", list[0])
	}
}

func TestLaunchSessionDeduplicatesActiveWindow(t *testing.T) {
	// Register a synthetic live entry using current test process PID (which is guaranteed alive)
	// and verify launchSession reuses it instead of spawning a second control window!
	addr := "192.168.31.13:9477"
	key := sessionWindowKey(addr, false, 1)
	ctrl := &daemonController{
		devices: &DeviceStore{
			path:    filepath.Join(t.TempDir(), "devices.json"),
			devices: make(map[string]SavedDevice),
		},
		outgoing: map[string]*OutgoingSession{
			"existing1": {
				ID:        "existing1",
				WindowKey: key,
				Addr:      addr,
				Alias:     "PC2",
				DisplayID: 1,
				PID:       os.Getpid(),
			},
		},
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}

	sess, reused, err := ctrl.launchSession(launchSessionReq{
		Addr:      "http://192.168.31.13",
		PIN:       "123456",
		DisplayID: 1,
	})
	if err != nil {
		t.Fatalf("launchSession failed: %v", err)
	}
	if !reused || sess.ID != "existing1" {
		t.Fatalf("expected existing window to be reused, got reused=%v sess=%+v", reused, sess)
	}
	if len(ctrl.outgoing) != 1 {
		t.Fatalf("expected exactly 1 tracked session, got %d", len(ctrl.outgoing))
	}
}

func TestCleanupStaleWebViewDirs(t *testing.T) {
	base := t.TempDir()
	deadSess := filepath.Join(base, "wv2-sess-999999")
	deadFiles := filepath.Join(base, "wv2-files-999998")
	liveSess := filepath.Join(base, "wv2-sess-"+strconv.Itoa(os.Getpid()))
	hubDir := filepath.Join(base, "wv2-hub")

	for _, d := range []string{deadSess, deadFiles, liveSess, hubDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(d, "dummy.dat"), []byte("x"), 0o600)
	}

	removed := winapi.CleanupStaleWebViewDirs(base)
	if removed != 2 {
		t.Fatalf("expected 2 dead WebView2 dirs cleaned, got %d", removed)
	}
	if _, err := os.Stat(deadSess); !os.IsNotExist(err) {
		t.Fatalf("dead session dir should be removed")
	}
	if _, err := os.Stat(deadFiles); !os.IsNotExist(err) {
		t.Fatalf("dead files dir should be removed")
	}
	if _, err := os.Stat(liveSess); err != nil {
		t.Fatalf("live process WebView2 dir must NOT be removed: %v", err)
	}
	if _, err := os.Stat(hubDir); err != nil {
		t.Fatalf("wv2-hub dir must NOT be removed: %v", err)
	}
}

func TestDaemonMalformedAddrNoPINAndTokenAuth(t *testing.T) {
	noPINSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "OPEN-HOST",
				"version":  protocol.Version,
				"pin_req":  false,
			})
		case "/api/info":
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "OPEN-HOST",
				Version:  protocol.Version,
				Displays: []protocol.DisplayInfo{{ID: 1, Width: 1920, Height: 1080}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer noPINSrv.Close()

	ctrl := &daemonController{
		devices: &DeviceStore{
			path:    filepath.Join(t.TempDir(), "devices.json"),
			devices: make(map[string]SavedDevice),
		},
		hubToken:   "secret-hub-token-test",
		httpCli:    &http.Client{Timeout: 2 * time.Second},
		pingCli:    &http.Client{Timeout: 2 * time.Second},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}

	// 1. Malformed addresses must NEVER panic in probeHost
	for _, bad := range []string{"", "   ", "192.168.1.5\tbad", "evil@127.0.0.1:9477", "192.168.1.5:99999"} {
		res := ctrl.probeHost(context.Background(), bad, "", false)
		if res.Online {
			t.Errorf("malformed addr %q unexpectedly reported Online=true: %+v", bad, res)
		}
	}

	// 2. Host with empty PIN (pin_req: false) must report AuthOK=true and populate Info
	openRes := ctrl.probeHost(context.Background(), strings.TrimPrefix(noPINSrv.URL, "http://"), "", false)
	if !openRes.Online || !openRes.AuthOK || openRes.NeedPIN || openRes.Info == nil || openRes.Info.Hostname != "OPEN-HOST" {
		t.Fatalf("no-PIN host probe failed: %+v", openRes)
	}

	// 3. wrapIPC must enforce X-AirPane-Hub-Token and reject GET on mutating routes
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	guarded := ctrl.wrapIPC(inner)

	reqNoTok := httptest.NewRequest(http.MethodGet, "/api/hub/state", nil)
	recNoTok := httptest.NewRecorder()
	guarded.ServeHTTP(recNoTok, reqNoTok)
	if recNoTok.Code != http.StatusForbidden {
		t.Fatalf("missing hub token expected 403, got %d", recNoTok.Code)
	}

	reqBadTok := httptest.NewRequest(http.MethodPost, "/api/hub/quit", nil)
	reqBadTok.Header.Set("X-AirPane-Hub-Token", "wrong")
	recBadTok := httptest.NewRecorder()
	guarded.ServeHTTP(recBadTok, reqBadTok)
	if recBadTok.Code != http.StatusForbidden {
		t.Fatalf("wrong hub token expected 403, got %d", recBadTok.Code)
	}

	reqGetMut := httptest.NewRequest(http.MethodGet, "/api/hub/quit", nil)
	reqGetMut.Header.Set("X-AirPane-Hub-Token", "secret-hub-token-test")
	recGetMut := httptest.NewRecorder()
	guarded.ServeHTTP(recGetMut, reqGetMut)
	if recGetMut.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET on mutating IPC route expected 405, got %d", recGetMut.Code)
	}

	reqValid := httptest.NewRequest(http.MethodPost, "/api/hub/quit", nil)
	reqValid.Header.Set("X-AirPane-Hub-Token", "secret-hub-token-test")
	recValid := httptest.NewRecorder()
	guarded.ServeHTTP(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Fatalf("valid token POST expected 200, got %d", recValid.Code)
	}
}

func TestVerifyDiscoveredHostNATIsolationAndFallback(t *testing.T) {
	// Start a live AirPane mock host on loopback to test routed cross-subnet fallback
	liveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "HOST-VLAN",
				"version":  protocol.Version,
				"pin_req":  false,
			})
		case "/api/info":
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "HOST-VLAN",
				Version:  protocol.Version,
				Displays: []protocol.DisplayInfo{{ID: 1, Width: 1920, Height: 1080}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer liveSrv.Close()

	// Start and immediately close a test server to get a guaranteed refused loopback port
	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadHostPort := strings.TrimPrefix(deadSrv.URL, "http://")
	deadSrv.Close()
	_, deadPortStr, _ := strings.Cut(deadHostPort, ":")
	deadPort, _ := strconv.Atoi(deadPortStr)

	ctrl := &daemonController{
		devices: &DeviceStore{
			path:    filepath.Join(t.TempDir(), "devices.json"),
			devices: make(map[string]SavedDevice),
		},
		httpCli:    &http.Client{Timeout: 800 * time.Millisecond},
		pingCli:    &http.Client{Timeout: 800 * time.Millisecond},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}

	// 1. NAT-isolated host: router WAN IP (127.0.0.1) refuses connection, host real IP (127.0.0.2) also refuses on deadPort
	savedCorrupted := &SavedDevice{
		ID:       "addr:127.0.0.2:" + deadPortStr,
		Hostname: "DESKTOP-EMF4EP8",
		Addr:     "127.0.0.1:" + deadPortStr, // previously clobbered with router WAN IP
	}
	pkt := protocol.DiscoveryPacket{
		Hostname:   "DESKTOP-EMF4EP8",
		IP:         "127.0.0.1",
		ReportedIP: "127.0.0.2",
		Port:       deadPort,
		Version:    protocol.Version,
	}
	resolved, res, saveAddr := ctrl.verifyDiscoveredHost(context.Background(), pkt, savedCorrupted)
	if res.Online {
		t.Fatalf("NAT-isolated host must NOT report Online=true: %+v", res)
	}
	if res.ErrorCode != "nat_isolated" || res.ReportedIP != "127.0.0.2" || res.NATGatewayIP != "127.0.0.1" {
		t.Fatalf("expected nat_isolated probe metadata, got %+v", res)
	}
	if !strings.Contains(res.ErrorHint, "副路由器") || !strings.Contains(res.ErrorHint, "开启跨网组网") || !strings.Contains(res.ErrorHint, "127.0.0.2") || !strings.Contains(res.ErrorHint, "127.0.0.1") {
		t.Fatalf("expected actionable NAT hint with both IPs, got %q", res.ErrorHint)
	}
	if resolved.IP != "127.0.0.2" {
		t.Fatalf("expected resolved.IP to restore real host IP 127.0.0.2, got %q", resolved.IP)
	}
	if saveAddr != "127.0.0.2:"+deadPortStr {
		t.Fatalf("expected saveAddr to self-heal corrupted router IP, got %q", saveAddr)
	}

	// Follow-up direct probeHost on the healed IP must retain nat_isolated diagnosis via natHints
	follow := ctrl.probeHost(context.Background(), saveAddr, "", true)
	if follow.Online || follow.ErrorCode != "nat_isolated" {
		t.Fatalf("expected follow-up probeHost to preserve nat_isolated hint, got %+v", follow)
	}

	// 2. Routed cross-subnet fallback: UDP source IP (127.0.0.2) fails, ReportedIP (127.0.0.1) succeeds on livePort
	liveHostPort := strings.TrimPrefix(liveSrv.URL, "http://")
	_, livePortStr, _ := strings.Cut(liveHostPort, ":")
	livePort, _ := strconv.Atoi(livePortStr)
	routedPkt := protocol.DiscoveryPacket{
		Hostname:   "HOST-VLAN",
		IP:         "127.0.0.2",
		ReportedIP: "127.0.0.1",
		Port:       livePort,
		Version:    protocol.Version,
	}
	resolved2, res2, saveAddr2 := ctrl.verifyDiscoveredHost(context.Background(), routedPkt, nil)
	if !res2.Online || resolved2.IP != "127.0.0.1" || saveAddr2 != liveHostPort {
		t.Fatalf("expected fallback to reachable ReportedIP, got resolved=%+v res=%+v saveAddr=%q", resolved2, res2, saveAddr2)
	}
}

func TestProbeSavedDeviceMultiRouteFailover(t *testing.T) {
	liveMeshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "REMOTE-DESKTOP",
				"version":  protocol.Version,
				"pin_req":  false,
			})
		case "/api/info":
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "REMOTE-DESKTOP",
				MAC:      "11:22:33:44:55:66",
				Version:  protocol.Version,
				Displays: []protocol.DisplayInfo{{ID: 1, Width: 2560, Height: 1440}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer liveMeshSrv.Close()
	liveMeshAddr := strings.TrimPrefix(liveMeshSrv.URL, "http://")

	liveLANSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "REMOTE-DESKTOP",
				"version":  protocol.Version,
				"pin_req":  false,
			})
		case "/api/info":
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "REMOTE-DESKTOP",
				MAC:      "11:22:33:44:55:66",
				Version:  protocol.Version,
				Displays: []protocol.DisplayInfo{{ID: 1, Width: 2560, Height: 1440}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer liveLANSrv.Close()
	liveLANAddr := strings.TrimPrefix(liveLANSrv.URL, "http://")

	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadLANAddr := strings.TrimPrefix(deadSrv.URL, "http://")
	deadSrv.Close()

	blockedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "被控端已开启「仅限局域网与虚拟组网接入」，已拒绝公网直连", http.StatusForbidden)
	}))
	defer blockedSrv.Close()
	blockedAddr := strings.TrimPrefix(blockedSrv.URL, "http://")

	store := &DeviceStore{
		path:    filepath.Join(t.TempDir(), "devices.json"),
		devices: make(map[string]SavedDevice),
	}
	saved := store.Upsert(SavedDevice{
		Alias:    "REMOTE-DESKTOP",
		Hostname: "REMOTE-DESKTOP",
		MAC:      "11:22:33:44:55:66",
		Addr:     deadLANAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: deadLANAddr, Priority: 10},
			{Kind: "tailscale", Label: "Tailscale", Addr: liveMeshAddr, Encrypted: true, Priority: 20},
		},
	})

	ctrl := &daemonController{
		devices:    store,
		httpCli:    &http.Client{Timeout: 2 * time.Second},
		pingCli:    &http.Client{Timeout: 2 * time.Second},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}

	// 1. Primary LAN dead -> automatically fails over to working Tailscale endpoint while preserving LAN endpoint
	res := ctrl.probeSavedDevice(context.Background(), saved, true)
	if !res.Online || res.ActiveAddr != liveMeshAddr || res.NetworkKind != "tailscale" || res.NetworkLabel != "Tailscale" {
		t.Fatalf("expected Tailscale failover success, got %+v", res)
	}
	list := store.List()
	if len(list) != 1 || len(list[0].Endpoints) < 2 {
		t.Fatalf("expected both LAN and Tailscale endpoints preserved after failover, got %+v", list)
	}

	// 2. When BOTH LAN and Tailscale are reachable, LAN MUST win priority over Tailscale!
	bothDev := SavedDevice{
		ID:       saved.ID,
		Hostname: "REMOTE-DESKTOP",
		Addr:     liveMeshAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: liveLANAddr, Priority: 10},
			{Kind: "tailscale", Label: "Tailscale", Addr: liveMeshAddr, Encrypted: true, Priority: 20},
		},
	}
	resBoth := ctrl.probeSavedDevice(context.Background(), bothDev, false)
	if !resBoth.Online || resBoth.ActiveAddr != liveLANAddr || resBoth.NetworkKind != "lan" {
		t.Fatalf("expected LAN route to win when both LAN and Tailscale are online, got %+v", resBoth)
	}

	// 3. HTTP 403 policy rejection must surface cleanly as policy_blocked with host message
	resBlk := ctrl.probeHost(context.Background(), blockedAddr, "", false)
	if resBlk.Online || resBlk.ErrorCode != "policy_blocked" || !strings.Contains(resBlk.ErrorHint, "仅限局域网") {
		t.Fatalf("expected policy_blocked diagnostic, got %+v", resBlk)
	}
}
