//go:build windows

package hub

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"airpane/internal/host"
	"airpane/internal/protocol"
)

func TestDeviceNameLocalAPI(t *testing.T) {
	store := host.LoadConfigStore(filepath.Join(t.TempDir(), "host.json"))
	d := &daemonController{srv: host.NewServer(store)}
	mux := http.NewServeMux()
	d.registerAPI(mux)
	original := store.Get()
	for _, payload := range []string{"{}", `{"name":null}`, `{"name":"A\nB"}`, `{"name":"客厅电脑"}`} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/hub/host/name", strings.NewReader(payload)))
		if strings.Contains(payload, "客厅电脑") {
			if w.Code != 200 || d.localName() != "客厅电脑" || !store.Get().NamePrompted || store.Get().PIN != original.PIN {
				t.Fatal("name not saved via the local API")
			}
		} else if store.Get() != original {
			t.Fatal("invalid update changed the local config")
		}
	}
}

func TestDeviceNameSync(t *testing.T) {
	store := &DeviceStore{path: filepath.Join(t.TempDir(), "devices.json"), devices: make(map[string]SavedDevice)}
	a := store.Upsert(SavedDevice{PeerID: strings.Repeat("a", 64), Hostname: "Desk", Addr: "192.168.2.30"})
	b := store.Upsert(SavedDevice{PeerID: strings.Repeat("b", 64), Hostname: "Desk", Alias: "我的备注", Addr: "192.168.2.31"})
	store.refreshPeerName(a.PeerID, "同名主机")
	store.refreshPeerName(b.PeerID, "同名主机")
	a, _ = store.Get(a.ID)
	b, _ = store.Get(b.ID)
	if a.ID == b.ID || a.Alias != "同名主机" || b.Alias != "我的备注" || a.Hostname != b.Hostname || len(store.List()) != 2 {
		t.Fatal("rename merged two peers or overwrote a nickname")
	}
	if !matchesSavedIdentity(a, ProbeResult{Info: &protocol.HostInfo{PeerID: a.PeerID, Hostname: "新名称"}}, false, nil, 0, "", "") {
		t.Fatal("paired identity lost across rename")
	}
}
