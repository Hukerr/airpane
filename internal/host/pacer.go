//go:build windows

package host

import (
	"time"
)

// rtpBurstPacer smooths large single-frame RTP bursts (such as IDR keyframes or sharp scene
// cuts) so home router / Wi-Fi / userspace TUN tail-drop queues are not overwhelmed by hundreds
// of back-to-back 1200-byte packets emitted in <0.3 ms.
//
// Design invariants:
//   - Small interactive P-frames (<= pacerFreeBurstPkts) incur ZERO delay.
//   - Batch sizes and minimum sleep (>= 600us) are tuned for Windows 1ms timer quantization
//     so an IDR triggers only a few clean sleeps instead of dozens of overshooting micro-sleeps.
//   - Per-frame budget is enforced against ACTUAL wall-clock elapsed time since the first
//     packet of the frame (<= 6 ms and <= 40% of one frame interval), so OS timer overshoot
//     or preemption can never push a frame past its latency budget.
//
// Once published on Session, rtpBurstPacer is owned by Session.writeMu. The constructor
// initializes it before publication, and all subsequent Configure, Reset, ComputeWait and
// Pace calls are serialized by that session lock, so the hot path needs no second mutex.
type rtpBurstPacer struct {
	bitrateKbps  int
	fps          int
	curTS        uint32
	hasTS        bool
	frameStart   time.Time
	pktsInFrame  int
	pendingBytes int
	nowFn        func() time.Time
	sleepFn      func(time.Duration)
}

const (
	pacerFreeBurstPkts = 12
	pacerBatchPkts     = 12
	pacerMinSleep      = 600 * time.Microsecond
	pacerMaxSingleWait = 1500 * time.Microsecond
	pacerMaxFrameWait  = 6 * time.Millisecond
)

func newRTPBurstPacer(bitrateKbps, fps int) *rtpBurstPacer {
	p := &rtpBurstPacer{
		nowFn:   time.Now,
		sleepFn: time.Sleep,
	}
	p.Configure(bitrateKbps, fps)
	return p
}

func (p *rtpBurstPacer) Configure(bitrateKbps, fps int) {
	if bitrateKbps <= 0 {
		bitrateKbps = 25000
	}
	if fps <= 0 {
		fps = 60
	}
	p.bitrateKbps = bitrateKbps
	p.fps = fps
	p.hasTS = false
	p.pktsInFrame = 0
	p.pendingBytes = 0
}

func (p *rtpBurstPacer) Reset() {
	p.hasTS = false
	p.pktsInFrame = 0
	p.pendingBytes = 0
}

func (p *rtpBurstPacer) frameBudget() time.Duration {
	frameCap := pacerMaxFrameWait
	if p.fps > 0 {
		budget := (time.Second / time.Duration(p.fps)) * 2 / 5 // <= 40% of one frame interval
		if budget < frameCap {
			frameCap = budget
		}
	}
	return frameCap
}

// ComputeWait returns how long to pause before transmitting a packet of pktBytes belonging
// to RTP frame timestamp ts. Enforces the frame latency cap using actual wall-clock elapsed time.
func (p *rtpBurstPacer) ComputeWait(ts uint32, pktBytes int) time.Duration {
	if pktBytes <= 0 {
		pktBytes = 1200
	}
	nowFn := p.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	if !p.hasTS || ts != p.curTS {
		p.hasTS = true
		p.curTS = ts
		p.frameStart = time.Time{}
		p.pktsInFrame = 1
		p.pendingBytes = 0
		return 0
	}

	p.pktsInFrame++
	if p.pktsInFrame <= pacerFreeBurstPkts {
		return 0
	}
	if p.frameStart.IsZero() {
		// Defer time.Now() until a frame actually exceeds the free burst threshold (0 calls on small frames!).
		p.frameStart = nowFn()
	}

	p.pendingBytes += pktBytes
	if (p.pktsInFrame-pacerFreeBurstPkts)%pacerBatchPkts != 0 {
		return 0
	}

	// Pace large bursts at 2.8x target bitrate (floor 24 Mbps) so router/Wi-Fi queues drain cleanly.
	pacingKbps := max(int64(p.bitrateKbps)*28/10, 24000)
	wait := time.Duration((int64(p.pendingBytes) * 8 * 1_000_000) / pacingKbps)
	p.pendingBytes = 0

	if wait < pacerMinSleep {
		return 0
	}
	if wait > pacerMaxSingleWait {
		wait = pacerMaxSingleWait
	}

	elapsed := max(0, nowFn().Sub(p.frameStart))
	remaining := p.frameBudget() - elapsed
	if remaining < pacerMinSleep {
		return 0
	}
	if wait > remaining {
		wait = remaining
	}
	return wait
}

// Pace applies any required micro-wait before emitting a packet.
func (p *rtpBurstPacer) Pace(ts uint32, pktBytes int) {
	if p == nil {
		return
	}
	if wait := p.ComputeWait(ts, pktBytes); wait > 0 {
		fn := p.sleepFn
		if fn == nil {
			fn = time.Sleep
		}
		fn(wait)
	}
}
