//go:build windows

package host

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pion/webrtc/v4"

	"airpane/internal/lan"
	"airpane/internal/winapi"
)

func policyFixture(t *testing.T) (*Server, *winapi.LANProfile) {
	t.Helper()
	store := LoadConfigStore(filepath.Join(t.TempDir(), "host.json"))
	s := NewServer(store)
	profile := &winapi.LANProfile{
		Token: "home", Index: 4, Category: "public", Adapter: "Wi-Fi", Name: "Home",
		Nets: lan.Networks{
			{Name: "Wi-Fi", MAC: "01:02:03:04:05:06", Network: &net.IPNet{IP: net.ParseIP("192.168.6.10").To4(), Mask: net.CIDRMask(24, 32)}},
			{Name: "Wi-Fi", Network: &net.IPNet{IP: net.ParseIP("fd12:34::10"), Mask: net.CIDRMask(64, 128)}},
		},
	}
	s.resolveLAN = func(token string) (winapi.LANProfile, error) {
		if token != profile.Token {
			return winapi.LANProfile{}, winapi.ErrNetworkChanged
		}
		return *profile, nil
	}
	return s, profile
}

func TestLANPolicySelectedAdapter(t *testing.T) {
	s, p := policyFixture(t)
	local, peer := p.Nets[0].Network.IP, net.ParseIP("192.168.6.20")
	gate := s.withNetworkPolicy(func(w http.ResponseWriter, r *http.Request) {
		if profile := r.Context().Value(requestLANKey{}).(winapi.LANProfile); profile.Token != "home" {
			t.Fatal("signalling lost the selected network")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	call := func() int {
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		req.RemoteAddr = net.JoinHostPort(peer.String(), "12345")
		ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: local})
		rec := httptest.NewRecorder()
		gate(rec, req.WithContext(ctx))
		return rec.Code
	}
	checkDenied := func() {
		t.Helper()
		if _, ok := s.discoveryReply(peer, p.Index); ok {
			t.Fatal("unapproved discovery")
		}
		if _, ok := s.allowTCP(local, peer); ok || call() != http.StatusForbidden {
			t.Fatal("unapproved inbound connection")
		}
		if len(s.ShareEndpoints()) != 0 {
			t.Fatal("invitation leaked on an unapproved network")
		}
	}
	checkDenied()
	if err := s.cfgStore.Update(func(c *Config) { c.SharedNetwork = p.Token }); err != nil {
		t.Fatal(err)
	}
	s.cfgStore = LoadConfigStore(s.cfgStore.path)
	if got := call(); got != http.StatusNoContent {
		t.Fatalf("approved profile failed after restart: %d", got)
	}
	if pkt, ok := s.discoveryReply(peer, p.Index); !ok || pkt.IP != local.String() || pkt.MAC != p.Nets[0].MAC {
		t.Fatal("wrong discovery interface")
	}
	for _, idx := range []int{0, p.Index + 1} {
		if _, ok := s.discoveryReply(peer, idx); ok {
			t.Fatal("accepted discovery via unapproved adapter")
		}
	}
	if _, ok := s.discoveryReply(net.ParseIP("192.168.7.20"), p.Index); ok {
		t.Fatal("cross-subnet broadcast")
	}
	for _, tc := range []struct {
		local, remote string
		allowed       bool
	}{
		{"192.168.6.10", "192.168.6.20", true},
		{"192.168.6.11", "192.168.6.20", false},
		{"192.168.6.10", "192.168.7.20", false},
		{"fd12:34::10", "fd12:34::20", true},
		{"fd12:34::10", "fd12:35::20", false},
		{"127.0.0.1", "192.168.6.20", false},
		{"192.168.6.10", "127.0.0.1", false},
		{"127.0.0.1", "127.0.0.1", true},
	} {
		if _, ok := s.allowTCP(net.ParseIP(tc.local), net.ParseIP(tc.remote)); ok != tc.allowed {
			t.Errorf("unexpected access %+v", tc)
		}
	}
	if eps := s.ShareEndpoints(); len(eps) != 2 || eps[0].IP != local.String() || eps[1].Interface != p.Adapter {
		t.Fatalf("bad invitation addresses: %v", eps)
	}
	// The new Wi-Fi has exactly the same addresses, Windows category and NIC.
	p.Token = "hotel"
	checkDenied()
}

type testLANConn struct{ net.Conn }

func (c testLANConn) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.ParseIP("192.168.6.10")} }
func (c testLANConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("192.168.6.20")} }

func TestLANPolicyDisconnectOnChange(t *testing.T) {
	s, p := policyFixture(t)
	if err := s.cfgStore.Update(func(c *Config) { c.SharedNetwork = p.Token }); err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer b.Close()
	c := &sharedConn{testLANConn{a}, s}
	defer c.Close()
	s.inbound.Store(c, p.Token)
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess := &Session{ID: "shared", server: s, ctx: ctx, cancel: cancel, pc: pc, injector: winapi.NewInputInjector(), networkToken: p.Token}
	defer sess.Close()
	s.sessions[sess.ID] = sess
	s.recheckConnections()
	if _, ok := s.inbound.Load(c); !ok || sess.IsClosed() {
		t.Fatal("dropped a valid transfer or media session")
	}
	p.Token = "hotel"
	s.recheckConnections()
	if _, ok := s.inbound.Load(c); ok || !sess.IsClosed() || ctx.Err() == nil || s.hasActiveSessions() {
		t.Fatal("active connection survived network change")
	}
}

type multiAdapterMux struct{ spyUDPMux }

func (m *multiAdapterMux) GetListenAddresses() []net.Addr {
	return []net.Addr{
		&net.UDPAddr{IP: net.ParseIP("192.168.6.11")},
		&net.UDPAddr{IP: net.ParseIP("127.0.0.1")},
		&net.UDPAddr{IP: net.ParseIP("192.168.6.10")},
	}
}

func TestLANPolicyMediaAddresses(t *testing.T) {
	_, p := policyFixture(t)
	mux := scopedMux{&multiAdapterMux{}, func(ip net.IP) bool { return localCandidate(p.Nets, ip) }}
	addresses := mux.GetListenAddresses()
	if len(addresses) != 1 || !addresses[0].(*net.UDPAddr).IP.Equal(p.Nets[0].Network.IP) {
		t.Fatalf("other adapter in ICE candidates: %v", addresses)
	}
}
