//go:build windows

package host

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"airpane/internal/capture"
)

func TestMediaResourceDisplayPolling(t *testing.T) {
	view := &Session{videoPipe: &capture.VideoPipeline{}, paused: true}
	s := &Server{sessions: map[string]*Session{
		"audio":  {audioSubbed: true},
		"closed": {closed: true, videoPipe: &capture.VideoPipeline{}},
		"viewer": view,
	}}
	if s.hasActiveVideo() {
		t.Fatal("enumerating monitors without a visible viewer")
	}
	view.paused = false
	if !s.hasActiveVideo() {
		t.Fatal("display changes lost for remaining viewer")
	}
	view.videoPipe = nil
	if s.hasActiveVideo() {
		t.Fatal("polling after video stopped")
	}
}

func TestMediaResourceLifetime(t *testing.T) {
	var stopped, released int
	s := &Session{
		audioSubbed: true, cancelCursor: func() { stopped++ }, releaseHiResTimer: func() { released++ },
	}
	s.updateMediaResourcesLocked()
	if stopped != 1 || released != 0 || s.cancelCursor != nil {
		t.Fatal("video pause should leave the audio timer alone")
	}
	s.audioSubbed = false
	s.updateMediaResourcesLocked()
	s.updateMediaResourcesLocked()
	if stopped != 1 || released != 1 || s.releaseHiResTimer != nil {
		t.Fatal("failed to release media resources once")
	}

	// A zero-value peer has no transport and a stable unknown state.
	s.pc = &webrtc.PeerConnection{}
	s.watchConnection(time.Hour, s.pc.ConnectionState())
	t.Cleanup(s.stopConnectionTimerLocked)
	first := s.connectionTimer
	if first == nil {
		t.Fatal("no watchdog")
	}
	s.watchConnection(time.Hour, s.pc.ConnectionState())
	if first == s.connectionTimer || first.Stop() {
		t.Fatal("watchdog retained")
	}
	s.closeIf(func() bool { return s.connectionTimer == first })
	if s.closed {
		t.Fatal("stale timer closed a replacement connection")
	}
	s.stopConnectionTimerLocked()
	if s.connectionTimer != nil {
		t.Fatal("watchdog still active")
	}
}

func TestMediaClipboardCache(t *testing.T) {
	s := &Server{sessions: map[string]*Session{}}
	shot := []byte("clipboard")
	if s.cacheClipboardImage(shot) {
		t.Fatal("cached without viewer")
	}
	s.sessions["a"], s.sessions["b"] = &Session{}, &Session{}
	if !s.cacheClipboardImage(shot) {
		t.Fatal("missing image")
	}
	s.removeSession("a")
	if len(s.clipImgPNG) == 0 {
		t.Fatal("second session lost clipboard")
	}
	s.removeSession("b")
	if s.clipImgPNG != nil || s.cacheClipboardImage(shot) {
		t.Fatal("image survived last disconnect")
	}
}

func TestRTPNormalizerReplayOwnership(t *testing.T) {
	n := newRTPNormalizer(90000)
	p := &rtp.Packet{Header: rtp.Header{Version: 2, Timestamp: 5, SequenceNumber: 42, CSRC: []uint32{7}}, Payload: []byte{1, 2}}
	if err := p.SetExtension(2, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	n.ReplayFrame([]*rtp.Packet{p}, func(q *rtp.Packet) {
		if &q.Payload[0] != &p.Payload[0] {
			t.Fatal("payload was copied")
		}
		q.CSRC[0] = 1
		q.GetExtension(2)[0] = 4
	})
	if p.GetExtension(2)[0] != 1 || p.CSRC[0] != 7 || p.SequenceNumber != 42 || p.Timestamp != 5 {
		t.Fatal("cached header mutated")
	}
	frame := sampleReplayFrame()
	if allocs := testing.AllocsPerRun(50, func() { n.ReplayFrame(frame, func(*rtp.Packet) {}) }); allocs > 1 {
		t.Fatalf("per-packet allocation on replay: %.1f", allocs)
	}
}

func sampleReplayFrame() []*rtp.Packet {
	frame := make([]*rtp.Packet, 512)
	for i := range frame {
		frame[i] = &rtp.Packet{Header: rtp.Header{Version: 2, Marker: i == 511, Timestamp: 100}, Payload: make([]byte, 1200)}
	}
	return frame
}

func BenchmarkRTPReplayFrame(b *testing.B) {
	n := newRTPNormalizer(90000)
	frame := sampleReplayFrame()
	b.ReportAllocs()
	for b.Loop() {
		n.ReplayFrame(frame, func(*rtp.Packet) {})
	}
}
