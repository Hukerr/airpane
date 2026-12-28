//go:build windows

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"airpane/internal/discovery"
	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// Reproduce running the separate IPv4-only SaveMM host before AirPane. No
// user config, privileged port or actual desktop viewer is required.
func TestHostPortRecovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	old, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	go http.Serve(old, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"version":"legacy"}`) }))
	oldUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		t.Fatal(err)
	}
	defer oldUDP.Close()
	port := old.Addr().(*net.TCPAddr).Port
	disc := oldUDP.LocalAddr().(*net.UDPAddr).Port
	store := LoadConfigStore(filepath.Join(dir, "host.json"))
	if err := store.Update(func(c *Config) {
		c.Port, c.DiscoverPort = port, disc
		c.AllowControl, c.PairedOnly, c.PreventSleep = false, true, false
		c.ReceiveDir = dir
	}); err != nil {
		t.Fatal(err)
	}
	s := NewServer(store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	state := func() (int, bool, bool) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.boundPort, s.portConflict, s.discoverOK
	}
	temporary, conflict, ok := state()
	if temporary == port || !conflict || ok || store.Get().Port != port {
		t.Fatal("IPv4 conflict not handled", temporary, port, conflict, ok)
	}
	check := func(p int) {
		t.Helper()
		cli := http.Client{Transport: winapi.NewDirectLANTransport(), Timeout: 3 * time.Second}
		defer cli.CloseIdleConnections()
		resp, err := cli.Get(fmt.Sprintf("http://127.0.0.1:%d/api/ping", p))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var pkt protocol.DiscoveryPacket
		if json.NewDecoder(resp.Body).Decode(&pkt) != nil || pkt.PeerID != s.IdentityID() || pkt.Version != protocol.Version {
			t.Fatal("IPv4 routed to wrong service")
		}
	}
	check(temporary)
	s.getEndpointsCached(true)
	old.Close()
	oldUDP.Close()
	deadline := time.Now().Add(7 * time.Second)
	for {
		current, busy, ready := state()
		if current == port && !busy && ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("did not recover without restart", current, busy, ready)
		}
		time.Sleep(40 * time.Millisecond)
	}
	check(port)
	for _, endpoint := range s.getEndpointsCached(false) {
		if _, p, err := net.SplitHostPort(endpoint.Addr); err != nil || p != fmt.Sprint(port) {
			t.Fatal("stale invitation", endpoint)
		}
	}
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: disc})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	msg, _ := json.Marshal(protocol.DiscoveryPacket{Magic: discovery.MagicProbe})
	if _, err = conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4096)
	n, err := conn.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	var pkt protocol.DiscoveryPacket
	if json.Unmarshal(b[:n], &pkt) != nil || pkt.PeerID != s.IdentityID() || pkt.Port != port || pkt.Magic != discovery.MagicHost {
		t.Fatal("discovery returned wrong host or port")
	}
	t.Logf("temporary port %d restored to %d, UDP discovery on %d advertises the same identity", temporary, port, disc)
}
