//go:build windows

package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"airpane/internal/peer"
	"airpane/internal/protocol"
)

func TestWindowBridgeUsesPinnedDeviceAcrossAddresses(t *testing.T) {
	client, err := peer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server, err := peer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &DeviceStore{path: filepath.Join(t.TempDir(), "devices.json"), devices: make(map[string]SavedDevice)}
	first := store.Upsert(SavedDevice{Hostname: "old", Addr: "192.168.1.1", PIN: "cert:" + server.ID})
	renamed := store.Upsert(SavedDevice{Hostname: "new", Addr: "192.168.2.1", PIN: first.auth()})
	if first.ID != renamed.ID || renamed.PIN != "" || renamed.PeerID != server.ID || len(store.List()) != 1 {
		t.Fatalf("identity drifted after address change: %+v", renamed)
	}
	endpoint := func(status int) string {
		api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/files/list" || r.Header.Get("X-AirPane-PIN") != "" || r.URL.Query().Has("pin") || peer.Fingerprint(r.TLS.PeerCertificates[0]) != client.ID {
				t.Error("unexpected credentials or path")
			}
			w.WriteHeader(status)
		}))
		api.TLS = server.ServerTLS()
		api.StartTLS()
		t.Cleanup(api.Close)
		return strings.TrimPrefix(api.URL, "https://")
	}
	bridge, err := newWindowBridge(endpoint(200), client.Transport(server.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	for _, want := range []int{200, 204} {
		if want == 204 {
			bridge.target.Store(endpoint(204))
		}
		req, _ := http.NewRequest("GET", bridge.base+"/api/files/list?pin=value", nil)
		req.Header.Set("X-AirPane-PIN", "value")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("bridge got %d, want %d", resp.StatusCode, want)
		}
	}
}

func TestDiscoveredPINStaysWithSelectedPeer(t *testing.T) {
	openIdentity := func() *peer.Identity {
		t.Helper()
		id, err := peer.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	local, selected, replacement := openIdentity(), openIdentity(), openIdentity()
	d := &daemonController{
		local: local, devices: &DeviceStore{path: filepath.Join(t.TempDir(), "devices.json"), devices: make(map[string]SavedDevice)},
		pingCli: http.DefaultClient, httpCli: http.DefaultClient,
	}
	mux := http.NewServeMux()
	d.registerAPI(mux)

	var submissions atomic.Int32
	var inviteOnly atomic.Bool
	endpoint := func(id *peer.Identity) *net.TCPAddr {
		api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/ping" {
				writeJSON(w, map[string]any{"ok": true, "pin_req": true, "peer_id": id.ID})
				return
			}
			if r.URL.Path == "/api/info" && !id.Allowed(local.ID) {
				if inviteOnly.Load() {
					w.Header().Set("X-AirPane-Pairing", "invite")
				}
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/api/pair" {
				submissions.Add(1)
				if r.TLS == nil || id != selected || r.Header.Get("X-AirPane-PIN") != "123456" {
					t.Error("PIN submitted to the wrong peer or over the wrong transport")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if err := id.Authorize(peer.Grant{ID: peer.Fingerprint(r.TLS.PeerCertificates[0])}, ""); err != nil {
					t.Error(err)
				}
			}
			writeJSON(w, protocol.HostInfo{PeerID: id.ID, Hostname: "Desk"})
		}))
		api.Listener = peer.Listen(api.Listener, id.ServerTLS())
		api.Start()
		t.Cleanup(api.Close)
		return api.Listener.Addr().(*net.TCPAddr)
	}
	first := endpoint(selected)
	other := endpoint(replacement)
	discover := func(addr *net.TCPAddr) ProbeResult {
		_, r, _ := d.verifyDiscoveredHost(context.Background(), protocol.DiscoveryPacket{
			PeerID: selected.ID, IP: addr.IP.String(), Port: addr.Port, Hostname: "Desk",
		}, nil)
		return r
	}
	if r := discover(first); !r.Online || !r.NeedPIN || r.AuthOK {
		t.Fatalf("discovery should prompt for a PIN: %+v", r)
	}
	if r := discover(other); r.Online || r.ErrorCode != "host_mismatch" {
		t.Fatalf("discovery accepted another key: %+v", r)
	}
	submit := func(addr *net.TCPAddr) ProbeResult {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"addr": addr.String(), "peer_id": selected.ID, "pin": "123456"})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/hub/probe", strings.NewReader(string(data))))
		var result ProbeResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if r := d.probeStandalone(context.Background(), other.String(), "123456", selected.ID); r.ErrorCode != "host_mismatch" || submissions.Load() != 0 {
		t.Fatalf("standalone session sent a PIN to a replacement: %+v", r)
	}
	if r := submit(other); r.AuthOK || r.ErrorCode != "host_mismatch" || submissions.Load() != 0 {
		t.Fatalf("IP reuse must stop pairing before the PIN is sent: %+v", r)
	}
	inviteOnly.Store(true)
	if r := submit(first); !r.Online || r.NeedPIN || r.ErrorCode != "invite_required" || submissions.Load() != 0 {
		t.Fatalf("controller sent a PIN in invitation-only mode: %+v", r)
	}
	inviteOnly.Store(false)
	if r := submit(first); !r.AuthOK || r.Info.PeerID != selected.ID || submissions.Load() != 1 {
		t.Fatalf("first pairing failed: %+v", r)
	}
	if r := discover(first); !r.AuthOK || submissions.Load() != 1 {
		t.Fatalf("paired discovery should use only the certificate: %+v", r)
	}
	if r := d.probeStandalone(context.Background(), first.String(), "cert:"+selected.ID, ""); !r.AuthOK || submissions.Load() != 1 {
		t.Fatalf("standalone session should reuse the certificate: %+v", r)
	}
}

func TestPairInviteAndReconnectAfterRename(t *testing.T) {
	local, err := peer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	remote, err := peer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const newName = "Renamed"
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := peer.Fingerprint(r.TLS.PeerCertificates[0])
		if r.URL.Path == "/api/pair" {
			var body struct{ Token string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || remote.Authorize(peer.Grant{ID: id}, body.Token) != nil {
				http.Error(w, "expired", http.StatusForbidden)
				return
			}
		}
		if !remote.Allowed(id) {
			http.Error(w, "pair first", http.StatusUnauthorized)
			return
		}
		writeJSON(w, protocol.HostInfo{PeerID: remote.ID, Hostname: newName, FFmpegFound: true})
	}))
	srv.TLS = remote.ServerTLS()
	srv.StartTLS()
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	store := &DeviceStore{path: filepath.Join(t.TempDir(), "devices.json"), devices: make(map[string]SavedDevice)}
	d := &daemonController{local: local, devices: store}
	data, _ := json.Marshal(invitation{PeerID: remote.ID, Name: "original", Addresses: []string{addr}, Token: remote.Invite()})
	code := "AP1-" + base64.RawURLEncoding.EncodeToString(data)
	if res, err := d.pairInvite(context.Background(), code); err != nil || !res.AuthOK {
		t.Fatalf("first invitation failed: %v %v", res, err)
	}
	if _, err := d.pairInvite(context.Background(), code); err == nil {
		t.Fatal("invitation replay accepted")
	}
	device := store.List()[0]
	device.Hostname = "previous hostname"
	device.MAC = "11:22:33:44:55:66"
	device.Addr = "127.0.0.1:1"
	device.Endpoints = nil
	live := srv.Listener.Addr().(*net.TCPAddr)
	addDiscoveredRoutes(&device, []protocol.DiscoveryPacket{
		{PeerID: local.ID, Hostname: device.Hostname, MAC: device.MAC, IP: "127.0.0.1", Port: 2},
		{PeerID: remote.ID, Hostname: newName, MAC: "11:22:33:44:55:77", IP: live.IP.String(), Port: live.Port},
	})
	if len(device.Endpoints) != 1 || device.Endpoints[0].Addr != addr {
		t.Fatalf("expected only the renamed peer's new address, got %v", device.Endpoints)
	}
	res := d.probeDeviceRoutes(context.Background(), device, true, device.Addr)
	if !res.AuthOK || res.Hostname != newName || res.Info.PeerID != remote.ID || res.ActiveAddr != addr {
		t.Fatalf("could not recover by pinned identity: %+v", res)
	}
}
