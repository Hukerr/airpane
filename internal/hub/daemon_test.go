//go:build windows

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	addr := "127.0.0.1:9477"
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
		Addr:      "http://127.0.0.1",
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

func TestSessionProgressAndReconnection(t *testing.T) {
	store := &DeviceStore{path: filepath.Join(t.TempDir(), "devices.json"), devices: make(map[string]SavedDevice)}
	ctrl := &daemonController{
		devices:  store,
		httpCli:  &http.Client{Timeout: time.Second},
		outgoing: map[string]*OutgoingSession{"window": {ID: "window", Phase: "connecting"}},
	}
	mux := http.NewServeMux()
	ctrl.registerAPI(mux)
	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/hub/"+path, strings.NewReader(body))
		r.Header.Set("X-AirPane-Session", "window")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body.String())
		}
		return w
	}
	newEndpoint := func(name string) (string, *atomic.Int32) {
		requests := new(atomic.Int32)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ping":
				writeJSON(w, map[string]any{"ok": true, "hostname": name, "pin_req": true})
			case "/api/info":
				requests.Add(1)
				writeJSON(w, protocol.HostInfo{Hostname: name, MAC: "11:22:33:44:55:66", FFmpegFound: true})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		return strings.TrimPrefix(srv.URL, "http://"), requests
	}
	lan, _ := newEndpoint("studio")
	other, wrongHostAuth := newEndpoint("other")
	remote, _ := newEndpoint("studio")
	device := SavedDevice{
		Addr: lan, Hostname: "studio", PIN: "123456", MAC: "11:22:33:44:55:66",
		Endpoints: []protocol.NetworkEndpoint{
			{Addr: lan, Kind: "lan"}, {Addr: other, Kind: "lan"}, {Addr: remote, Kind: "lan"},
		},
	}
	body, err := json.Marshal(device)
	if err != nil {
		t.Fatal(err)
	}
	post("devices/save", string(body))
	saved, ok := store.Get(normalizeDeviceID(device))
	if !ok || len(saved.Endpoints) != 3 {
		t.Fatalf("first save lost backup routes: %+v", saved.Endpoints)
	}
	ctrl.outgoing["window"].DeviceID = saved.ID
	post("session/status", `{"phase":"connecting","revision":1}`)
	if store.List()[0].LastConnected != 0 {
		t.Fatal("opening a window should not count as a successful connection")
	}
	// The old address still answers HTTP even though its stream failed.
	reply := post("session/resolve", `{"failed_addr":"`+lan+`"}`)
	var route ProbeResult
	if err := json.NewDecoder(reply.Body).Decode(&route); err != nil {
		t.Fatal(err)
	}
	if route.ActiveAddr != remote || !route.AuthOK || wrongHostAuth.Load() != 0 {
		t.Fatalf("wanted an authenticated alternative without contacting the wrong host for auth: %+v", route)
	}
	post("session/status", `{"phase":"connected","revision":3,"view_only":true,"addr":"`+remote+`"}`)
	post("session/status", `{"phase":"reconnecting","revision":2,"addr":"`+lan+`"}`)
	session := ctrl.listOutgoing()[0]
	if session.Phase != "connected" || !session.ViewOnly || session.Addr != remote || store.List()[0].LastConnected == 0 {
		t.Fatalf("stale window event overwrote the active session: %+v", session)
	}
}

func TestRediscoveryRetainsFallbackAndSkipsOtherDevices(t *testing.T) {
	saved := SavedDevice{
		Hostname:  "STUDIO",
		MAC:       "11:22:33:44:55:66",
		Endpoints: []protocol.NetworkEndpoint{{Addr: "192.168.1.7:9477"}},
	}
	addDiscoveredRoutes(&saved, []protocol.DiscoveryPacket{
		{Hostname: "studio", IP: "192.168.1.15", Port: 8080, MAC: saved.MAC},
		{Hostname: "studio", IP: "192.168.1.16", MAC: "11:22:33:44:55:77"},
		{Hostname: "studio", IP: "192.168.1.7", MAC: saved.MAC},
		{Hostname: "studio", IP: "10.126.126.9"},
		{Hostname: "different", IP: "10.126.126.10"},
	})
	if len(saved.Endpoints) != 3 || saved.Endpoints[0].Addr != "192.168.1.15:8080" ||
		saved.Endpoints[1].Addr != "10.126.126.9:9477" || saved.Endpoints[2].Addr != "192.168.1.7:9477" {
		t.Fatalf("unexpected candidates: %v", saved.Endpoints)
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

func TestNetworkAccessRequiresConsent(t *testing.T) {
	// Leave srv unset. Rejections must precede even reading the host ports.
	d := &daemonController{hubToken: "local-hub"}
	mux := http.NewServeMux()
	d.registerAPI(mux)
	handler := d.wrapIPC(mux)
	tok := strings.Repeat("c", 64)
	valid := `{"confirm":true,"token":"` + tok + `"}`
	for _, tc := range []struct {
		method, secret, body string
		want                 int
	}{
		{"POST", "", valid, http.StatusForbidden},
		{"GET", "local-hub", valid, http.StatusMethodNotAllowed},
		{"POST", "local-hub", "{}", http.StatusBadRequest},
		{"POST", "local-hub", `{"token":"` + tok + `"}`, http.StatusBadRequest},
		{"POST", "local-hub", `{"confirm":true}`, http.StatusBadRequest},
	} {
		req := httptest.NewRequest(tc.method, "/api/hub/host/firewall", strings.NewReader(tc.body))
		req.Header.Set("X-AirPane-Hub-Token", tc.secret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s returned HTTP %d, want %d", tc.method, tc.body, rec.Code, tc.want)
		}
	}
	d.networkMu.Lock()
	defer d.networkMu.Unlock()
	req := httptest.NewRequest(http.MethodPost, "/api/hub/host/firewall", strings.NewReader(valid))
	req.Header.Set("X-AirPane-Hub-Token", "local-hub")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "请勿重复操作") {
		t.Fatalf("duplicate approval not blocked: %d %s", rec.Code, rec.Body.String())
	}
}

func TestVerifyDiscoveryRequiresLiveSource(t *testing.T) {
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

	_, bad, addr := ctrl.verifyDiscoveredHost(context.Background(), protocol.DiscoveryPacket{IP: "127.0.0.1", Port: deadPort}, nil)
	if bad.Online || addr != "" {
		t.Fatalf("persisted unverified address %q: %+v", addr, bad)
	}
	liveHostPort := strings.TrimPrefix(liveSrv.URL, "http://")
	_, livePortStr, _ := strings.Cut(liveHostPort, ":")
	livePort, _ := strconv.Atoi(livePortStr)
	_, good, addr := ctrl.verifyDiscoveredHost(context.Background(), protocol.DiscoveryPacket{IP: "127.0.0.1", Port: livePort}, nil)
	if !good.Online || addr != liveHostPort {
		t.Fatalf("missing live source %q: %+v", addr, good)
	}
}

func TestProbeSavedDeviceMultiRouteFailover(t *testing.T) {
	alternateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer alternateSrv.Close()
	alternateAddr := strings.TrimPrefix(alternateSrv.URL, "http://")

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
		http.Error(w, "仅限局域网连接", http.StatusForbidden)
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
			{Kind: "lan", Label: "局域网", Addr: alternateAddr},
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

	// An unreachable saved address must not delay a valid alternative.
	res := ctrl.probeSavedDevice(context.Background(), saved, true)
	if !res.Online || res.ActiveAddr != alternateAddr || res.NetworkKind != "lan" {
		t.Fatalf("expected LAN failover, got %+v", res)
	}
	list := store.List()
	if len(list) != 1 || len(list[0].Endpoints) < 2 {
		t.Fatalf("both LAN addresses should survive failover, got %+v", list)
	}

	// Discard old virtual addresses even when still reachable.
	candidates := mergeDeviceEndpoints(nil, []protocol.NetworkEndpoint{
		{Addr: liveLANAddr, Kind: "lan"}, {Addr: alternateAddr, Kind: "tailscale"},
	}, liveLANAddr)
	if len(candidates) != 1 || candidates[0].Addr != liveLANAddr {
		t.Fatalf("unexpected routes %v", candidates)
	}
	// 3. HTTP 403 policy rejection must surface cleanly as policy_blocked with host message
	resBlk := ctrl.probeHost(context.Background(), blockedAddr, "", false)
	if resBlk.Online || resBlk.ErrorCode != "policy_blocked" || !strings.Contains(resBlk.ErrorHint, "仅限局域网") {
		t.Fatalf("expected policy_blocked diagnostic, got %+v", resBlk)
	}
}

func TestMergeDeviceEndpointsPrunesStaleDHCP(t *testing.T) {
	existing := []protocol.NetworkEndpoint{
		{Kind: "lan", Label: "局域网", Interface: "以太网", IP: "192.168.31.13", Addr: "192.168.31.13:9477", Priority: 5},
		{Kind: "lan", Label: "局域网", Interface: "WLAN", IP: "192.168.31.88", Addr: "192.168.31.88:9477", Priority: 10},
		{Kind: "ipv6", Addr: "[2001:db8::1]:9477"},
		{Kind: "vpn", Addr: "10.126.126.1:9477"},
	}
	incoming := []protocol.NetworkEndpoint{
		{Kind: "lan", Label: "局域网", Interface: "以太网", IP: "192.168.31.99", Addr: "192.168.31.99:9477", Priority: 5},
	}
	merged := mergeDeviceEndpoints(existing, incoming, "192.168.31.13:9477")
	has := make(map[string]bool, len(merged))
	for _, ep := range merged {
		has[ep.Addr] = true
	}
	if len(merged) != 2 {
		t.Fatalf("retained a non-LAN route: %v", merged)
	}
	if has["192.168.31.13:9477"] {
		t.Fatalf("stale Ethernet IPv4 must be replaced by fresh address on same interface: %+v", merged)
	}
	for _, want := range []string{"192.168.31.99:9477", "192.168.31.88:9477"} {
		if !has[want] {
			t.Fatalf("expected %s to remain after merge, got %+v", want, merged)
		}
	}

	// Updating DHCP data without an explicit primary address must advance cur.Addr
	// and must NEVER merge two distinct machines that happen to share a recycled DHCP IP.
	store := &DeviceStore{
		path:    filepath.Join(t.TempDir(), "devices.json"),
		devices: make(map[string]SavedDevice),
	}
	devA := store.Upsert(SavedDevice{
		Hostname: "DESKTOP-EMF4EP8",
		MAC:      "fc:9d:05:67:04:d3",
		Addr:     "10.126.126.1:9477",
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Interface: "以太网", IP: "192.168.31.13", Addr: "192.168.31.13:9477", Priority: 5},
			{Kind: "lan", Label: "局域网", Interface: "Ethernet 2", IP: "10.126.126.1", Addr: "10.126.126.1:9477"},
		},
	})
	updatedA := store.Upsert(SavedDevice{
		ID: devA.ID,
		Endpoints: []protocol.NetworkEndpoint{
			// Both adapters renewed at once. The first IPv4 address belongs to another NIC.
			{Kind: "lan", Interface: "以太网", Addr: "192.168.31.99:9477"},
			{Kind: "lan", Interface: "Ethernet 2", Addr: "[fd12::2]:9477"},
			{Kind: "lan", Interface: "Ethernet 2", Addr: "10.126.126.2:9477"},
		},
	})
	if updatedA.Addr != "10.126.126.2:9477" {
		t.Fatalf("expected replacement LAN address, got %q", updatedA.Addr)
	}
	store.Upsert(SavedDevice{
		Hostname: "LAPTOP-OTHER",
		MAC:      "aa:bb:cc:dd:ee:ff",
		Addr:     "10.126.126.2:9477",
	})
	if len(store.List()) != 2 {
		t.Fatalf("distinct MAC/hostname on recycled IP must not overwrite existing device: %+v", store.List())
	}
}

func TestProbeSavedDeviceDHCPSwapAndIdentity(t *testing.T) {
	const remotePIN = "828102"
	var selfHits atomic.Int32
	selfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selfHits.Add(1)
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "DESKTOP-C7K3L5V",
				"version":  protocol.Version,
				"pin_req":  true,
			})
		case "/api/info":
			http.Error(w, "wrong pin", http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer selfSrv.Close()
	selfAddr := strings.TrimPrefix(selfSrv.URL, "http://")
	selfHost, selfPortStr, err := net.SplitHostPort(selfAddr)
	if err != nil {
		t.Fatalf("split selfAddr: %v", err)
	}
	selfPort, err := strconv.Atoi(selfPortStr)
	if err != nil {
		t.Fatalf("parse selfPort: %v", err)
	}

	var remoteAddr string
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Intentionally slower than selfSrv (which replies in ~0-1ms) to reproduce the 1ms vs 16ms bug.
		time.Sleep(30 * time.Millisecond)
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "DESKTOP-EMF4EP8",
				"version":  protocol.Version,
				"pin_req":  true,
			})
		case "/api/info":
			if r.Header.Get("X-AirPane-PIN") != remotePIN {
				http.Error(w, "wrong pin", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "DESKTOP-EMF4EP8",
				MAC:      "fc:9d:05:67:04:d3",
				Version:  protocol.Version,
				Displays: []protocol.DisplayInfo{{ID: 1, Width: 1920, Height: 1080}},
				Endpoints: []protocol.NetworkEndpoint{
					{Kind: "lan", Label: "局域网", Interface: "以太网", IP: "192.168.31.13", Addr: "192.168.31.13:9477", Priority: 5},
					{Kind: "lan", Label: "局域网", Interface: "Ethernet 2", Addr: remoteAddr},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()
	remoteAddr = strings.TrimPrefix(remoteSrv.URL, "http://")

	// Fast 3rd PC (or same PIN!) reusing the stale EasyTier IP
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "LAPTOP-OTHER",
				"version":  protocol.Version,
				"pin_req":  true,
			})
		case "/api/info":
			_ = json.NewEncoder(w).Encode(protocol.HostInfo{
				Hostname: "LAPTOP-OTHER",
				MAC:      "aa:bb:cc:dd:ee:ff",
				Version:  protocol.Version,
				Displays: []protocol.DisplayInfo{{ID: 1, Width: 1920, Height: 1080}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer otherSrv.Close()
	otherAddr := strings.TrimPrefix(otherSrv.URL, "http://")

	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadLANAddr := strings.TrimPrefix(deadSrv.URL, "http://")
	deadSrv.Close()

	// 1. Self DHCP swap: selfAddr must be skipped without any HTTP request, remoteAddr must win & prune selfAddr.
	store := &DeviceStore{
		path:    filepath.Join(t.TempDir(), "devices.json"),
		devices: make(map[string]SavedDevice),
	}
	saved := store.Upsert(SavedDevice{
		Alias:    "DESKTOP-EMF4EP8",
		Hostname: "DESKTOP-EMF4EP8",
		MAC:      "fc:9d:05:67:04:d3",
		PIN:      remotePIN,
		Addr:     selfAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Interface: "以太网", Addr: deadLANAddr, Priority: 5},
			{Kind: "lan", Label: "局域网", Interface: "Ethernet 2", Addr: selfAddr},
			{Kind: "lan", Label: "局域网", Interface: "Ethernet 2", Addr: remoteAddr},
		},
	})
	ctrl := &daemonController{
		devices:    store,
		httpCli:    &http.Client{Timeout: 2 * time.Second},
		pingCli:    &http.Client{Timeout: 2 * time.Second},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
		selfIdentityFn: func() (map[string]bool, int, string, string) {
			return map[string]bool{strings.ToLower(selfHost): true}, selfPort, "00:11:22:33:44:55", "DESKTOP-C7K3L5V"
		},
	}

	res := ctrl.probeSavedDevice(context.Background(), saved, true)
	if !res.Online || !res.AuthOK || res.ActiveAddr != remoteAddr {
		t.Fatalf("expected remoteAddr %s with AuthOK=true, got %+v", remoteAddr, res)
	}
	if hits := selfHits.Load(); hits != 0 {
		t.Fatalf("expected self address to be skipped before probing, got %d HTTP hits", hits)
	}
	list := store.List()
	if len(list) != 1 || list[0].Addr != remoteAddr {
		t.Fatalf("expected saved device addr updated to %s, got %+v", remoteAddr, list)
	}
	for _, ep := range list[0].Endpoints {
		if ep.Addr == selfAddr {
			t.Fatalf("expected stale selfAddr %s to be pruned from saved endpoints, got %+v", selfAddr, list[0].Endpoints)
		}
	}

	// 2. All saved endpoints occupied by self -> offline host_mismatch (never fake PIN error)
	onlySelf := SavedDevice{
		ID:       saved.ID,
		Hostname: "DESKTOP-EMF4EP8",
		MAC:      "fc:9d:05:67:04:d3",
		PIN:      remotePIN,
		Addr:     selfAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: selfAddr},
		},
	}
	resSelfOnly := ctrl.probeSavedDevice(context.Background(), onlySelf, true)
	if resSelfOnly.Online || resSelfOnly.ErrorCode != "host_mismatch" {
		t.Fatalf("expected offline host_mismatch when only self addr remains, got %+v", resSelfOnly)
	}

	// 3. Third PC reusing old DHCP IP (even with matching PIN & 0ms RTT) must be rejected and must NOT overwrite saved record.
	store3 := &DeviceStore{
		path:    filepath.Join(t.TempDir(), "devices.json"),
		devices: make(map[string]SavedDevice),
	}
	saved3 := store3.Upsert(SavedDevice{
		Alias:    "DESKTOP-EMF4EP8",
		Hostname: "DESKTOP-EMF4EP8",
		MAC:      "fc:9d:05:67:04:d3",
		PIN:      remotePIN,
		Addr:     otherAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: otherAddr},
			{Kind: "lan", Label: "局域网", Addr: remoteAddr},
		},
	})
	ctrl3 := &daemonController{
		devices:    store3,
		httpCli:    &http.Client{Timeout: 2 * time.Second},
		pingCli:    &http.Client{Timeout: 2 * time.Second},
		outgoing:   make(map[string]*OutgoingSession),
		sessCmds:   make(map[string]*exec.Cmd),
		filesProcs: make(map[string]*filesWindowEntry),
	}
	res3 := ctrl3.probeSavedDevice(context.Background(), saved3, true)
	if !res3.Online || !res3.AuthOK || res3.ActiveAddr != remoteAddr {
		t.Fatalf("expected real remoteAddr %s over faster wrong host %s, got %+v", remoteAddr, otherAddr, res3)
	}
	got3 := store3.List()
	if len(got3) != 1 || got3[0].MAC != "fc:9d:05:67:04:d3" || got3[0].Hostname != "DESKTOP-EMF4EP8" {
		t.Fatalf("wrong host auto-enriched saved device: %+v", got3)
	}

	// 4. Target offline, only wrong host replies on recycled IP -> host_mismatch (not auth_failed)
	offlineSaved := SavedDevice{
		ID:       saved3.ID,
		Hostname: "DESKTOP-EMF4EP8",
		MAC:      "fc:9d:05:67:04:d3",
		PIN:      remotePIN,
		Addr:     otherAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: deadLANAddr, Priority: 5},
			{Kind: "lan", Label: "局域网", Addr: otherAddr},
		},
	}
	resMis := ctrl3.probeSavedDevice(context.Background(), offlineSaved, true)
	if resMis.Online || resMis.ErrorCode != "host_mismatch" || resMis.Hostname != "" {
		t.Fatalf("expected offline host_mismatch without hijacking hostname, got %+v", resMis)
	}

	// 5. Renamed remote PC keeping the same MAC must still connect when PIN is valid.
	renamedSaved := SavedDevice{
		ID:       saved3.ID,
		Hostname: "OLD-PC-NAME",
		MAC:      "fc:9d:05:67:04:d3",
		PIN:      remotePIN,
		Addr:     remoteAddr,
	}
	resRen := ctrl3.probeSavedDevice(context.Background(), renamedSaved, true)
	if !resRen.Online || !resRen.AuthOK || resRen.Hostname != "DESKTOP-EMF4EP8" {
		t.Fatalf("renamed PC with matching MAC should succeed, got %+v", resRen)
	}

	// 6. Cloned hostname (same hostname as local PC, different MAC) must still allow unauthenticated ping on remote IP.
	clonedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"hostname": "DESKTOP-C7K3L5V",
			"version":  protocol.Version,
			"pin_req":  true,
		})
	}))
	defer clonedSrv.Close()
	clonedAddr := strings.TrimPrefix(clonedSrv.URL, "http://")
	clonedSaved := SavedDevice{
		ID:       "mac:99:88:77:66:55:44",
		Hostname: "DESKTOP-C7K3L5V",
		MAC:      "99:88:77:66:55:44",
		Addr:     clonedAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: selfAddr},
			{Kind: "lan", Label: "局域网", Addr: clonedAddr},
		},
	}
	resCloned := ctrl.probeSavedDevice(context.Background(), clonedSaved, false)
	if !resCloned.Online || resCloned.ActiveAddr != clonedAddr {
		t.Fatalf("cloned hostname on distinct remote IP should stay reachable, got %+v", resCloned)
	}

	// 7. AuthOK must win over a faster 401 endpoint even when both advertise the same hostname.
	unauthSameHostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"hostname": "DESKTOP-EMF4EP8",
				"version":  protocol.Version,
				"pin_req":  true,
			})
		case "/api/info":
			http.Error(w, "wrong pin", http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer unauthSameHostSrv.Close()
	unauthSameAddr := strings.TrimPrefix(unauthSameHostSrv.URL, "http://")
	authPrefSaved := SavedDevice{
		ID:       saved3.ID,
		Hostname: "DESKTOP-EMF4EP8",
		MAC:      "fc:9d:05:67:04:d3",
		PIN:      remotePIN,
		Addr:     unauthSameAddr,
		Endpoints: []protocol.NetworkEndpoint{
			{Kind: "lan", Label: "局域网", Addr: unauthSameAddr},
			{Kind: "lan", Label: "局域网", Addr: remoteAddr},
		},
	}
	resAuthPref := ctrl3.probeSavedDevice(context.Background(), authPrefSaved, true)
	if !resAuthPref.Online || !resAuthPref.AuthOK || resAuthPref.ActiveAddr != remoteAddr {
		t.Fatalf("expected authenticated route %s to beat faster 401 route %s, got %+v", remoteAddr, unauthSameAddr, resAuthPref)
	}
}
