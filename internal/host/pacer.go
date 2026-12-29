//go:build windows

package host

import "time"

// rtpBurstPacer runs under Session.writeMu. Small updates leave immediately.
// Budget larger frames in batches to avoid overflowing receive queues without
// blocking the FFmpeg reader for a full frame interval.
type rtpBurstPacer struct {
	bitrateKbps int
	fps         int
	curTS       uint32
	hasTS       bool
	frameStart  time.Time
	freeBytes   int
	frameBytes  int
	excessPkts  int
	nowFn       func() time.Time
	sleepFn     func(time.Duration)
}

const (
	pacerFreeBurstPkts = 12
	pacerMaxBurstBytes = 16 * 1200
	pacerBatchPkts     = 12
	pacerMinSleep      = 600 * time.Microsecond
	// Windows often wakes a sleeping sender slightly late. Advance
	// each absolute deadline by a fixed margin, never once per packet.
	pacerWakeMargin    = pacerMinSleep / 2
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
	// A whole frame at 50 Mbps can exceed a Windows UDP receive buffer.
	// Limit the unpaced prefix even on fast LANs.
	frameBytes := int64(bitrateKbps) * 1000 / 8 / int64(fps)
	p.freeBytes = int(min(pacerMaxBurstBytes, max(pacerFreeBurstPkts*1200, frameBytes+frameBytes/12)))
	p.Reset()
}

func (p *rtpBurstPacer) Reset() {
	p.hasTS = false
	p.frameBytes = 0
	p.excessPkts = 0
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
	if !p.hasTS || ts != p.curTS {
		p.hasTS = true
		p.curTS = ts
		p.frameBytes = 0
		p.excessPkts = 0
	}
	p.frameBytes += pktBytes
	if p.frameBytes <= p.freeBytes {
		return 0
	}

	nowFn := p.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	p.excessPkts++
	if p.excessPkts == 1 {
		p.frameStart = nowFn()
	}
	if p.excessPkts%pacerBatchPkts != 0 {
		return 0
	}

	// Pace relative to the first excess packet. This credits time already
	// spent sending and timer overshoot, and accumulates sub-ms batches.
	elapsed := max(0, nowFn().Sub(p.frameStart))
	// Above 60 Mbps, accumulating a full timer tick at 3.5x can put a
	// whole socket buffer in one burst. Keep those batches spread out.
	pacingKbps := min(max(int64(p.bitrateKbps)*7/2, 24000), 200000)
	due := time.Duration(int64(p.frameBytes-p.freeBytes) * 8 * 1_000_000 / pacingKbps)
	wait := min(due, p.frameBudget()) - elapsed
	if p.bitrateKbps >= 24000 {
		// Avoid an extra short sleep at the tail of a high-rate frame.
		// Keep the original pacing for lower-rate Wi-Fi links.
		wait -= pacerWakeMargin
	}
	if wait < pacerMinSleep {
		return 0
	}
	return min(wait, pacerMaxSingleWait)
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
