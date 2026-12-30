//go:build windows

package host

import (
	"strings"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Add the negotiated delay hint at the last synchronous write. Pion clones
// headers per track binding and again for the NACK buffer. A constant zero
// delay needs no per-packet storage in either copy, including on retransmit.
type playoutDelay struct{ interceptor.NoOp }

func (playoutDelay) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &playoutDelay{}, nil
}

func (*playoutDelay) BindLocalStream(info *interceptor.StreamInfo, next interceptor.RTPWriter) interceptor.RTPWriter {
	if !strings.HasPrefix(info.MimeType, "video/") {
		return next
	}
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI != playoutDelayExtURI || ext.ID < 1 || ext.ID > 14 {
			continue
		}
		id := uint8(ext.ID)
		var template rtp.Header
		if err := template.SetExtension(id, zeroPlayoutDelayPayload); err != nil {
			return next
		}
		return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
			if h.Extension || len(h.Extensions) != 0 {
				// Preserve existing negotiated extensions and the NACK cache.
				copy := h.Clone()
				_ = copy.SetExtension(id, zeroPlayoutDelayPayload)
				return next.Write(&copy, p, a)
			}
			profile, extensions := h.ExtensionProfile, h.Extensions
			h.Extension, h.ExtensionProfile, h.Extensions = true, template.ExtensionProfile, template.Extensions
			n, err := next.Write(h, p, a)
			h.Extension, h.ExtensionProfile, h.Extensions = false, profile, extensions
			return n, err
		})
	}
	return next
}

// Match Pion v4's defaults except the host-side statistics recorder. It
// clones every outgoing RTP header, but only the viewer calls getStats.
// Preserve loss recovery, sender/receiver reports and transport feedback.
func registerMediaInterceptors(m *webrtc.MediaEngine, ir *interceptor.Registry) error {
	// The first interceptor wraps the wire writer, inside the retransmit buffer.
	ir.Add(playoutDelay{})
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
