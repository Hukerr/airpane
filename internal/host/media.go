//go:build windows

package host

import (
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Match Pion v4's defaults except the host-side statistics recorder. It
// clones every outgoing RTP header, but only the viewer calls getStats.
// Preserve loss recovery, sender/receiver reports and transport feedback.
func registerMediaInterceptors(m *webrtc.MediaEngine, ir *interceptor.Registry) error {
	if err := webrtc.ConfigureNack(m, ir); err != nil {
		return err
	}
	if err := webrtc.ConfigureRTCPReports(ir); err != nil {
		return err
	}
	if err := webrtc.ConfigureSimulcastExtensionHeaders(m); err != nil {
		return err
	}
	return webrtc.ConfigureTWCCSender(m, ir)
}

// A capture packet aliases FFmpeg's receive buffer, which is reused by
// the next read. Own the first frame until the desktop changes. Allocate
// in blocks just below 32 KiB rather than two heap objects per fragment.
type frameBlock struct {
	packets [24]rtp.Packet
	data    [24][1200]byte
}

type startupFrame struct {
	packets   []*rtp.Packet
	block     *frameBlock
	discarded bool
}

func (f *startupFrame) complete() bool {
	return len(f.packets) > 0 && f.packets[len(f.packets)-1].Marker
}

func (f *startupFrame) add(src *rtp.Packet) {
	if f.discarded || f.complete() {
		return
	}
	n := len(f.packets)
	if n >= 2048 {
		// Never replay an incomplete IDR.
		*f = startupFrame{discarded: true}
		return
	}
	if n == 0 && src.Marker {
		f.packets = append(f.packets, src.Clone())
		return
	}
	i := n % len(f.block.packets)
	if i == 0 {
		f.block = new(frameBlock)
	}
	p := &f.block.packets[i]
	p.Header = src.Header.Clone()
	p.PaddingSize = src.PaddingSize
	p.Payload = append(f.block.data[i][:0], src.Payload...)
	p.Payload = p.Payload[:len(p.Payload):len(p.Payload)]
	f.packets = append(f.packets, p)
}
