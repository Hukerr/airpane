//go:build windows

package host

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"

	"airpane/internal/protocol"
)

func TestResolveDisplay(t *testing.T) {
	old := protocol.DisplayInfo{ID: 1, Name: "external"}
	now := []protocol.DisplayInfo{
		{ID: 1, Name: "laptop", Primary: true},
		{ID: 2, Name: "external", Width: 2560},
	}
	if resolveDisplay(now, old) != now[1] {
		t.Fatal("renumbered screen was lost")
	}
	if resolveDisplay(now[:1], old) != now[0] || resolveDisplay(nil, old) != old {
		t.Fatal("unplug or temporary loss selected the wrong display")
	}
}

func TestOverlayIPAndRemoteSignalClassification(t *testing.T) {
	overlayIPs := []string{"10.126.126.1", "10.126.126.254", "100.64.0.1", "100.127.255.254", "fd7a:115c:a1e0::12"}
	for _, s := range overlayIPs {
		if !isOverlayTunnelIP(net.ParseIP(s)) {
			t.Fatalf("expected %s to be overlay tunnel IP", s)
		}
		addr := net.JoinHostPort(s, "54321")
		if !isRemoteSignalAddr(addr) {
			t.Fatalf("expected %s to count as remote signal addr", addr)
		}
	}

	directLAN := []string{"192.168.50.202", "192.168.31.13", "10.0.0.5", "172.16.1.9", "127.0.0.1", "::1"}
	for _, s := range directLAN {
		if isOverlayTunnelIP(net.ParseIP(s)) {
			t.Fatalf("did not expect %s to be overlay tunnel IP", s)
		}
		addr := net.JoinHostPort(s, "54321")
		if isRemoteSignalAddr(addr) {
			t.Fatalf("did not expect LAN/loopback %s to be remote signal addr", addr)
		}
	}

	if !isRemoteSignalAddr("240e:3b4:1234::5") {
		t.Fatal("expected public IPv6 to be remote signal addr")
	}
	if !isRemoteSignalAddr("1.2.3.4:12345") {
		t.Fatal("expected public IPv4 to be remote signal addr")
	}
}

func TestDeprioritizeOverlayCandidatesSDP(t *testing.T) {
	raw := strings.Join([]string{
		"v=0",
		"a=candidate:1 1 udp 2122260223 192.168.50.202 9479 typ host generation 0",
		"a=candidate:2 1 udp 2122194687 10.126.126.2 9479 typ host generation 0",
		"a=candidate:3 1 udp 2122129151 100.88.1.5 9479 typ host generation 0",
		"a=candidate:4 1 udp 1686052607 1.2.3.4 45678 typ srflx raddr 192.168.50.202 rport 9479",
		"a=candidate:5 1 udp 2122063615 fd7a:115c:a1e0::2 9479 typ host generation 0",
		"a=candidate:6 1 tcp 1518280447 10.126.126.2 9 typ host tcptype active",
		"",
	}, "\r\n")

	out := deprioritizeOverlayCandidatesSDP(raw)
	if !strings.Contains(out, "\r\n") {
		t.Fatal("expected CRLF line endings to be preserved")
	}
	if !strings.Contains(out, "a=candidate:1 1 udp 2122260223 192.168.50.202 9479 typ host") {
		t.Fatalf("physical LAN host priority must stay untouched:\n%s", out)
	}
	if !strings.Contains(out, "a=candidate:4 1 udp 1686052607 1.2.3.4 45678 typ srflx") {
		t.Fatalf("srflx candidate must stay untouched:\n%s", out)
	}
	if !strings.Contains(out, "a=candidate:6 1 tcp 1518280447 10.126.126.2 9 typ host") {
		t.Fatalf("tcp candidate must stay untouched:\n%s", out)
	}

	for _, line := range strings.Split(out, "\r\n") {
		if strings.Contains(line, " 10.126.126.2 9479 ") || strings.Contains(line, " 100.88.1.5 9479 ") || strings.Contains(line, " fd7a:115c:a1e0::2 9479 ") {
			f := strings.Fields(line)
			if f[3] == "2122194687" || f[3] == "2122129151" || f[3] == "2122063615" {
				t.Fatalf("overlay candidate priority was not lowered: %s", line)
			}
			if !strings.HasPrefix(f[3], "84") && !strings.HasPrefix(f[3], "83") {
				t.Fatalf("expected type_pref=50 (~840M), got %s in %s", f[3], line)
			}
		}
	}

	// Idempotent when applied twice.
	if again := deprioritizeOverlayCandidatesSDP(out); again != out {
		t.Fatal("deprioritizeOverlayCandidatesSDP must be idempotent")
	}
}

func TestRTPBurstPacerWallClockBoundsAndOvershoot(t *testing.T) {
	fakeNow := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := newRTPBurstPacer(8000, 60)
	p.nowFn = func() time.Time { return fakeNow }
	// Simulate Windows timer overshoot (+600us over requested duration)
	var sleeps int
	var requestedTotal time.Duration
	p.sleepFn = func(d time.Duration) {
		sleeps++
		requestedTotal += d
		fakeNow = fakeNow.Add(d + 600*time.Microsecond)
	}

	// Small interactive P-frame (12 packets): ZERO delay and ZERO sleeps!
	for i := 0; i < pacerFreeBurstPkts; i++ {
		p.Pace(9000, 1200)
	}
	if sleeps != 0 {
		t.Fatalf("small frame must not sleep, got %d sleeps", sleeps)
	}

	// Large IDR keyframe (220 packets ~ 264 KB) under simulated OS timer overshoot:
	// wall-clock guard MUST stop sleeping once 6ms frame cap is reached!
	start := fakeNow
	for i := 0; i < 220; i++ {
		p.Pace(18000, 1200)
	}
	if sleeps == 0 {
		t.Fatal("expected large 220-packet IDR burst to pace")
	}
	actualSpan := fakeNow.Sub(start)
	// At most one final timer overshoot beyond the 6ms cap
	if actualSpan > pacerMaxFrameWait+700*time.Microsecond {
		t.Fatalf("wall-clock guard failed under timer overshoot: span=%v requested=%v sleeps=%d", actualSpan, requestedTotal, sleeps)
	}
	if sleeps > 5 {
		t.Fatalf("expected coarse timer-friendly sleeps (<=5), got %d", sleeps)
	}

	// 120 FPS high-refresh frame cap must stay <= 40% of 8.33ms (~3.33ms)
	p.Configure(8000, 120)
	p.sleepFn = func(d time.Duration) {
		fakeNow = fakeNow.Add(d)
	}
	start = fakeNow
	for i := 0; i < 220; i++ {
		p.Pace(27000, 1200)
	}
	wantCap120 := (time.Second / 120) * 2 / 5
	if got := fakeNow.Sub(start); got > wantCap120 {
		t.Fatalf("120fps total frame pacing %v exceeded %v", got, wantCap120)
	}

	// New frame timestamp immediately resets counter -> first packet 0ms wait.
	if w := p.ComputeWait(36000, 1200); w != 0 {
		t.Fatalf("first packet of new frame got wait=%v, want 0", w)
	}
}

func TestNormalizeInPlaceZeroAllocs(t *testing.T) {
	norm := newRTPNormalizer(90000)
	payload := make([]byte, 1200)
	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    98,
			SSRC:           0x12345678,
			SequenceNumber: 1,
			Timestamp:      9000,
		},
		Payload: payload,
	}
	// Warm up initial state
	norm.NormalizeInPlace(pkt)

	allocs := testing.AllocsPerRun(1000, func() {
		pkt.Timestamp += 1500
		norm.NormalizeInPlace(pkt)
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op in NormalizeInPlace, got %.2f", allocs)
	}
}

func BenchmarkRTPNormalizerInPlace(b *testing.B) {
	norm := newRTPNormalizer(90000)
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 98, SSRC: 1, Timestamp: 9000},
		Payload: make([]byte, 1200),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		pkt.Timestamp = uint32(9000 + (i/8)*1500)
		norm.NormalizeInPlace(pkt)
	}
}

func BenchmarkRTPNormalizerInPlaceOwned(b *testing.B) {
	norm := newRTPNormalizer(90000)
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 98, SSRC: 1, Timestamp: 9000},
		Payload: make([]byte, 1200),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		pkt.Timestamp = uint32(9000 + (i/8)*1500)
		norm.NormalizeInPlaceOwned(pkt)
	}
}

func BenchmarkRTPNormalizerClone(b *testing.B) {
	norm := newRTPNormalizer(90000)
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 98, SSRC: 1, Timestamp: 9000},
		Payload: make([]byte, 1200),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		pkt.Timestamp = uint32(9000 + (i/8)*1500)
		_ = norm.Normalize(pkt)
	}
}

func BenchmarkRTPBurstPacerPacket(b *testing.B) {
	p := newRTPBurstPacer(25000, 60)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		p.Pace(uint32(i/8), 1200)
	}
}

func TestUDPMuxOrdersPhysicalBeforeOverlay(t *testing.T) {
	c4, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer c4.Close()

	m := newDynamicDualStackUDPMux(c4, nil, nil, false)
	defer m.Close()
	m.listIfaces = func() ([]ifaceSnapshot, error) {
		return []ifaceSnapshot{
			{Name: "airpane-et0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.126.126.1")}},
			{Name: "Tailscale", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("100.80.1.2")}},
			{Name: "Ethernet", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("192.168.31.13")}},
		}, nil
	}

	addrs := m.GetListenAddresses()
	if len(addrs) != 3 {
		t.Fatalf("expected 3 addrs, got %v", addrs)
	}
	first := addrs[0].(*net.UDPAddr).IP.String()
	if first != "192.168.31.13" {
		t.Fatalf("expected physical LAN IP first before overlay tunnels, got order: %v", addrs)
	}
}
