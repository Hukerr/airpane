//go:build windows

package host

import (
	"net"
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

func TestPacerBudgetsForLANFrames(t *testing.T) {
	for _, c := range []struct{ bitrate, fps, packets int }{
		{40000, 60, 16}, {50000, 60, 16}, {50000, 100, 16}, {8000, 60, 15},
	} {
		p := newRTPBurstPacer(c.bitrate, c.fps)
		p.nowFn = func() time.Time { t.Fatal("small frame sampled the clock"); return time.Time{} }
		for ts := uint32(1); ts <= 3; ts++ {
			for i := 0; i < c.packets; i++ {
				if wait := p.ComputeWait(ts, 1200); wait != 0 {
					t.Fatalf("%+v packet %d delayed by %s", c, i, wait)
				}
			}
		}
	}
	// A normal full-rate 60 Hz LAN frame must be paced, but should
	// finish well within the budget of a large keyframe.
	for _, rate := range []int{40000, 50000} {
		p := newRTPBurstPacer(rate, 60)
		start := time.Unix(1, 0)
		clock := start
		p.nowFn = func() time.Time { return clock }
		for range rate * 1000 / 8 / 60 / 1200 {
			clock = clock.Add(p.ComputeWait(1, 1200))
		}
		if span := clock.Sub(start); span < time.Millisecond || span > 4*time.Millisecond {
			t.Fatalf("%dk frame pacing delay %s outside [1ms, 4ms]", rate, span)
		}
	}
	// At 100 Mbps a single batch is below timer resolution. Multiple
	// batches of a large IDR should still be paced.
	p := newRTPBurstPacer(100000, 60)
	clock := time.Unix(1, 0)
	p.nowFn = func() time.Time { return clock }
	waits := 0
	for range 220 {
		if w := p.ComputeWait(1, 1200); w > 0 {
			waits++
			clock = clock.Add(w)
		}
	}
	if waits == 0 || clock.Sub(time.Unix(1, 0)) > p.frameBudget() {
		t.Fatalf("IDR pacing failed: %d sleeps, %s", waits, clock.Sub(time.Unix(1, 0)))
	}
}

func TestPacerHighRateDeadline(t *testing.T) {
	// A fixed clock plus a timer overshoot. The wake margin applies once
	// per deadline, even across multiple batches, and not on Wi-Fi.
	for _, kbps := range []int{8000, 50000, 80000} {
		p := newRTPBurstPacer(kbps, 60)
		start := time.Unix(1, 0)
		now := start
		p.nowFn = func() time.Time { return now }
		count := 0
		p.sleepFn = func(wait time.Duration) {
			if wait < pacerMinSleep || wait > pacerMaxSingleWait {
				t.Fatalf("out-of-range sleep %s", wait)
			}
			if kbps == 8000 {
				if count == 0 && wait != pacerMaxSingleWait {
					t.Fatalf("lower rate was advanced: %s", wait)
				}
			} else {
				// Simulate a 300µs late wake. A full batch must remain
				// on the byte clock without drifting ahead on each call.
				k := min(int64(kbps)*7/2, 200000)
				deadline := time.Duration(int64(p.frameBytes-p.freeBytes) * 8_000_000 / k)
				got := now.Sub(start) + wait + 300*time.Microsecond
				if got != min(deadline, p.frameBudget()) {
					t.Fatalf("%d kbps, wait %d: got %s, deadline %s", kbps, count, got, deadline)
				}
			}
			now = now.Add(wait + 300*time.Microsecond)
			count++
		}
		for range 160 {
			p.Pace(1, 1200)
		}
		if count < 2 || now.Sub(start) > p.frameBudget()+300*time.Microsecond {
			t.Fatalf("pacing out of bounds: %d sleeps, %s", count, now.Sub(start))
		}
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

func TestUDPMuxExcludesOverlay(t *testing.T) {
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
	if len(addrs) != 1 {
		t.Fatalf("expected one LAN address, got %v", addrs)
	}
	first := addrs[0].(*net.UDPAddr).IP.String()
	if first != "192.168.31.13" {
		t.Fatalf("unexpected address: %v", addrs)
	}
}
