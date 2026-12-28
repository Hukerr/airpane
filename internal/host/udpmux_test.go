//go:build windows

package host

import (
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"

	"airpane/internal/discovery"
)

type spyUDPMux struct {
	mu      sync.Mutex
	got     []string
	removed []string
	closed  bool
}

func (s *spyUDPMux) GetConn(ufrag string, addr net.Addr) (net.PacketConn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, ufrag+"@"+addr.String())
	return nil, nil
}

func (s *spyUDPMux) RemoveConnByUfrag(ufrag string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, ufrag)
}

func (s *spyUDPMux) GetListenAddresses() []net.Addr { return nil }

func (s *spyUDPMux) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func TestDynamicDualStackUDPMuxHotAddAndFilter(t *testing.T) {
	s4 := &spyUDPMux{}
	s6 := &spyUDPMux{}
	var mu sync.Mutex
	ifaces := []ifaceSnapshot{
		{
			Name:  "以太网",
			Flags: net.FlagUp | net.FlagBroadcast,
			Addrs: []net.IP{
				net.ParseIP("192.168.31.13"),
				net.ParseIP("169.254.1.2"),
				net.ParseIP("fd42:1::15"), net.ParseIP("2001:db8::8"), net.ParseIP("203.0.113.4"),
				net.ParseIP("fe80::1"),
				net.ParseIP("::192.0.2.1"),
				net.ParseIP("fec0::1"),
			},
		},
		{
			Name:  "singbox_tun",
			Flags: net.FlagUp,
			Addrs: []net.IP{net.ParseIP("172.18.0.1")},
		},
		{
			Name:  "vEthernet (WSL (Hyper-V firewall))",
			Flags: net.FlagUp | net.FlagBroadcast,
			Addrs: []net.IP{net.ParseIP("192.168.32.1")},
		},
		{
			Name:  "DownNIC",
			Flags: 0,
			Addrs: []net.IP{net.ParseIP("192.168.99.9")},
		},
		{
			Name:  "Loopback Pseudo-Interface 1",
			Flags: net.FlagUp | net.FlagLoopback,
			Addrs: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		},
	}

	dm := &dynamicDualStackUDPMux{
		mux4:            s4,
		port4:           9479,
		mux6:            s6,
		port6:           9479,
		ifaceFilter:     func(name string) bool { return !discovery.IsVirtualAdapter(name) },
		includeLoopback: true,
		listIfaces: func() ([]ifaceSnapshot, error) {
			mu.Lock()
			defer mu.Unlock()
			cp := make([]ifaceSnapshot, len(ifaces))
			copy(cp, ifaces)
			return cp, nil
		},
	}

	toSet := func(addrs []net.Addr) map[string]bool {
		m := make(map[string]bool, len(addrs))
		for _, a := range addrs {
			m[a.String()] = true
		}
		return m
	}

	initial := toSet(dm.GetListenAddresses())
	for _, want := range []string{"192.168.31.13:9479", "169.254.1.2:9479", "[fd42:1::15]:9479", "127.0.0.1:9479", "[::1]:9479"} {
		if !initial[want] {
			t.Fatalf("missing expected initial listen addr %s; got %v", want, initial)
		}
	}
	for _, forbid := range []string{
		"172.18.0.1:9479",
		"192.168.32.1:9479",
		"203.0.113.4:9479", "[2001:db8::8]:9479",
		"192.168.99.9:9479",
		"[fe80::1]:9479",
		"[::192.0.2.1]:9479",
		"[fec0::1]:9479",
	} {
		if initial[forbid] {
			t.Fatalf("unexpected filtered listen addr %s in %v", forbid, initial)
		}
	}

	// Simulate plugging in a second physical LAN adapter.
	mu.Lock()
	ifaces = append(ifaces, ifaceSnapshot{
		Name:  "Ethernet 2",
		Flags: net.FlagUp,
		Addrs: []net.IP{net.ParseIP("10.126.126.1")},
	})
	mu.Unlock()

	after := toSet(dm.GetListenAddresses())
	if !after["10.126.126.1:9479"] {
		t.Fatalf("new Ethernet address missing from GetListenAddresses: %v", after)
	}

	// Verify strict family dispatch (IPv4 -> mux4, IPv6 -> mux6) including hot-added IPv4
	for _, ip4 := range []string{"192.168.31.13", "10.126.126.1", "127.0.0.1"} {
		if _, err := dm.GetConn("ufrag1", &net.UDPAddr{IP: net.ParseIP(ip4), Port: 9479}); err != nil {
			t.Fatalf("GetConn(%s) failed: %v", ip4, err)
		}
	}
	for _, ip6 := range []string{"fd42:1::15", "::1"} {
		if _, err := dm.GetConn("ufrag1", &net.UDPAddr{IP: net.ParseIP(ip6), Port: 9479}); err != nil {
			t.Fatalf("GetConn(%s) failed: %v", ip6, err)
		}
	}
	if len(s4.got) != 3 {
		t.Fatalf("expected 3 IPv4 GetConn calls on mux4, got %d: %v", len(s4.got), s4.got)
	}
	if len(s6.got) != 2 {
		t.Fatalf("expected 2 IPv6 GetConn calls on mux6, got %d: %v", len(s6.got), s6.got)
	}

	dm.RemoveConnByUfrag("ufrag1")
	if len(s4.removed) != 1 || len(s6.removed) != 1 {
		t.Fatalf("expected RemoveConnByUfrag on both muxes; s4=%v s6=%v", s4.removed, s6.removed)
	}

	if err := dm.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if addrs := dm.GetListenAddresses(); len(addrs) != 0 {
		t.Fatalf("expected empty addresses after Close, got %v", addrs)
	}
	if _, err := dm.GetConn("ufrag2", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9479}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected io.ErrClosedPipe after Close, got %v", err)
	}
}

func runDualStackMuxHandshake(t *testing.T, mux ice.UDPMux, clientNet webrtc.NetworkType, stripClientCandidates bool) string {
	t.Helper()

	hostAPI, err := newWebRTCAPI(mux)
	if err != nil {
		t.Fatalf("host newWebRTCAPI: %v", err)
	}
	hostPC, err := hostAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("host NewPeerConnection: %v", err)
	}
	defer hostPC.Close()

	hostPC.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			_ = dc.SendText("pong:" + string(msg.Data))
		})
	})

	cm := &webrtc.MediaEngine{}
	if err := cm.RegisterDefaultCodecs(); err != nil {
		t.Fatalf("client RegisterDefaultCodecs: %v", err)
	}
	cse := webrtc.SettingEngine{}
	cse.SetIncludeLoopbackCandidate(true)
	cse.SetNetworkTypes([]webrtc.NetworkType{clientNet})
	if clientNet == webrtc.NetworkTypeUDP6 {
		// pion/ice's non-mux gatherer omits ::1 (isSupportedIPv6Partial treats ip[0:12]==0 as deprecated
		// IPv4-compatible IPv6); attach a dedicated IPv6 mux so the client exercises host mux6 over [::1].
		cc6, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: 0})
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		defer cc6.Close()
		cmux := newDynamicDualStackUDPMux(nil, cc6, nil, true)
		defer cmux.Close()
		cse.SetICEUDPMux(cmux)
	}
	clientAPI := webrtc.NewAPI(webrtc.WithMediaEngine(cm), webrtc.WithSettingEngine(cse))
	clientPC, err := clientAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("client NewPeerConnection: %v", err)
	}
	defer clientPC.Close()

	dc, err := clientPC.CreateDataChannel("control", nil)
	if err != nil {
		t.Fatalf("CreateDataChannel: %v", err)
	}
	pongCh := make(chan string, 1)
	dc.OnOpen(func() {
		_ = dc.SendText("hello")
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		select {
		case pongCh <- string(msg.Data):
		default:
		}
	})

	offer, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	cGather := webrtc.GatheringCompletePromise(clientPC)
	if err := clientPC.SetLocalDescription(offer); err != nil {
		t.Fatalf("client SetLocalDescription: %v", err)
	}
	select {
	case <-cGather:
	case <-time.After(2 * time.Second):
	}

	offerSDP := clientPC.LocalDescription().SDP
	if stripClientCandidates {
		// Simulate Chromium/WebView2 mDNS obfuscation where host receives no usable IP candidates
		// and must accept peer-reflexive (prflx) STUN connectivity checks from the client.
		var kept []string
		for _, line := range strings.Split(offerSDP, "\r\n") {
			if strings.HasPrefix(line, "a=candidate:") {
				continue
			}
			kept = append(kept, line)
		}
		offerSDP = strings.Join(kept, "\r\n")
	}

	if err := hostPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offerSDP}); err != nil {
		t.Fatalf("host SetRemoteDescription: %v", err)
	}
	ans, err := hostPC.CreateAnswer(nil)
	if err != nil {
		t.Fatalf("host CreateAnswer: %v", err)
	}
	hGather := webrtc.GatheringCompletePromise(hostPC)
	if err := hostPC.SetLocalDescription(ans); err != nil {
		t.Fatalf("host SetLocalDescription: %v", err)
	}
	select {
	case <-hGather:
	case <-time.After(2 * time.Second):
	}

	ansSDP := hostPC.LocalDescription().SDP
	if err := clientPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ansSDP}); err != nil {
		t.Fatalf("client SetRemoteDescription: %v", err)
	}

	select {
	case got := <-pongCh:
		if got != "pong:hello" {
			t.Fatalf("unexpected DataChannel reply: %q", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatalf("WebRTC DataChannel timed out (%s, strip=%v); host SDP answer:\n%s", clientNet, stripClientCandidates, ansSDP)
	}
	return ansSDP
}

func udp6LoopbackReachable() bool {
	srv, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: 0})
	if err != nil {
		return false
	}
	defer srv.Close()
	cli, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: 0})
	if err != nil {
		return false
	}
	defer cli.Close()
	_ = srv.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	dst := &net.UDPAddr{IP: net.IPv6loopback, Port: srv.LocalAddr().(*net.UDPAddr).Port}
	if _, err := cli.WriteToUDP([]byte("ok"), dst); err != nil {
		return false
	}
	var buf [8]byte
	n, _, err := srv.ReadFromUDP(buf[:])
	return err == nil && n == 2
}

func TestDynamicDualStackUDPMuxRealWebRTC(t *testing.T) {
	c4, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		t.Fatalf("listen udp4: %v", err)
	}
	defer c4.Close()

	c6, err6 := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified, Port: 0})
	if err6 == nil {
		defer c6.Close()
	}

	mux := newDynamicDualStackUDPMux(c4, c6, func(iface string) bool {
		return !discovery.IsVirtualAdapter(iface)
	}, true)
	if mux == nil {
		t.Fatal("expected non-nil dual-stack UDP mux")
	}
	defer mux.Close()

	t.Run("IPv4_with_dual_stack_mux", func(t *testing.T) {
		ansSDP := runDualStackMuxHandshake(t, mux, webrtc.NetworkTypeUDP4, false)
		if !strings.Contains(ansSDP, "127.0.0.1") {
			t.Fatalf("expected 127.0.0.1 candidate in host SDP answer:\n%s", ansSDP)
		}
		if snaps, err := systemInterfaces(); err == nil {
			for _, ifc := range snaps {
				if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
					continue
				}
				isVirt := discovery.IsVirtualAdapter(ifc.Name)
				for _, ip := range ifc.Addrs {
					ip4 := ip.To4()
					if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() || ip4.IsMulticast() {
						continue
					}
					present := strings.Contains(ansSDP, " "+ip4.String()+" ")
					if isVirt && present {
						t.Errorf("virtual adapter %q IP %s leaked into SDP answer", ifc.Name, ip4.String())
					}
					if !isVirt && ip4.IsPrivate() && ifc.Flags&net.FlagPointToPoint == 0 && !present {
						t.Errorf("active adapter %q IP %s missing from SDP answer", ifc.Name, ip4.String())
					}
				}
			}
		}
	})

	t.Run("IPv4_client_prflx_without_offer_candidates", func(t *testing.T) {
		_ = runDualStackMuxHandshake(t, mux, webrtc.NetworkTypeUDP4, true)
	})

	if c6 != nil {
		t.Run("IPv6_with_dual_stack_mux", func(t *testing.T) {
			if !udp6LoopbackReachable() {
				t.Skip("OS/TUN blocks IPv6 [::1] UDP loopback datagrams on this machine")
			}
			ansSDP := runDualStackMuxHandshake(t, mux, webrtc.NetworkTypeUDP6, false)
			if !strings.Contains(ansSDP, "::1") {
				t.Fatalf("expected ::1 candidate in host SDP answer:\n%s", ansSDP)
			}
		})
	}
}
