//go:build windows

package hub

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"airpane/internal/peer"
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
	bridge, err := newWindowBridge(endpoint(200), client.Transport(server.ID, peer.Relay{}))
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
