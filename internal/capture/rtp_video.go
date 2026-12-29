//go:build windows

package capture

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

// Only FFmpeg's local output uses larger messages. Keep the WebRTC payload
// budget unchanged, including space for the 12-byte FFmpeg RTP header.
const (
	videoPayload = 1200 - 12
	avcPT        = 96
	hevcPT       = 98
)

// Fit exactly 16 full-size FU payloads per local write, below FFmpeg's
// 32 KiB AVIO buffer. The final short message is flushed immediately.
func localPacketSize(hevc bool) int {
	fu := 2
	if hevc {
		fu = 3
	}
	return 12 + fu + 16*(videoPayload-fu)
}

// videoSplitter consumes plain, ordered FFmpeg RTP messages. The synchronous
// sink may modify the packet header, but cannot retain the payload. There is
// no frame queue or wait for the next picture (important on static desktops).
type videoSplitter struct {
	hevc bool
	sink func(*rtp.Packet)

	started bool
	nextIn  uint16
	nextOut uint16
	ssrc    uint32
	stamp   uint32
	pt      uint8
	packet  rtp.Packet
	scratch [videoPayload]byte
}

func (s *videoSplitter) push(msg []byte) bool {
	// FFmpeg's RTP muxer emits no extensions, CSRCs or padding. A split
	// write or unexpected format must switch to the compatibility path.
	if len(msg) <= 12 || len(msg) > localPacketSize(s.hevc) || msg[0] != 0x80 {
		return false
	}
	pt := msg[1] & 0x7f
	if (s.hevc && pt != hevcPT) || (!s.hevc && pt != avcPT) {
		return false
	}
	seq := binary.BigEndian.Uint16(msg[2:])
	ssrc := binary.BigEndian.Uint32(msg[8:])
	if !s.started {
		s.started, s.ssrc, s.pt, s.nextOut = true, ssrc, pt, seq
	} else if s.nextIn != seq || s.ssrc != ssrc {
		return false
	}
	s.nextIn = seq + 1
	s.stamp = binary.BigEndian.Uint32(msg[4:])
	marker := msg[1]&0x80 != 0
	data := msg[12:]
	typ, agg, fu, header := data[0]&31, byte(24), byte(28), 1
	if s.hevc {
		typ, agg, fu, header = (data[0]>>1)&63, 48, 49, 2
	}
	if len(data) < header {
		return false
	}
	switch {
	case typ < agg:
		s.single(data, marker)
	case typ == fu:
		if len(data) <= header+1 {
			return false
		}
		if len(data) <= videoPayload {
			s.emit(data, marker)
		} else {
			s.fragment(data[:header+1], data[header+1:], marker)
		}
	case typ == agg:
		// STAP-A (RFC 6184) or AP without DONL (RFC 7798). Validate
		// every length before forwarding even the first parameter set.
		body := data[header:]
		if len(body) == 0 {
			return false
		}
		for b := body; len(b) != 0; {
			if len(b) < 2 {
				return false
			}
			n := int(binary.BigEndian.Uint16(b))
			if n < header || n > len(b)-2 {
				return false
			}
			b = b[2+n:]
		}
		if len(data) <= videoPayload {
			s.emit(data, marker)
			return true
		}
		for len(body) > 0 {
			end := 2 + int(binary.BigEndian.Uint16(body))
			s.single(body[2:end], marker && end == len(body))
			body = body[end:]
		}
	default:
		return false
	}
	return true
}

func (s *videoSplitter) single(nal []byte, marker bool) {
	if len(nal) <= videoPayload {
		s.emit(nal, marker)
	} else if s.hevc {
		s.fragment([]byte{nal[0]&0x81 | 49<<1, nal[1], 0xc0 | (nal[0]>>1)&63}, nal[2:], marker)
	} else {
		s.fragment([]byte{nal[0]&0xe0 | 28, 0xc0 | nal[0]&31}, nal[1:], marker)
	}
}

func (s *videoSplitter) fragment(fu, data []byte, marker bool) {
	header := len(fu)
	copy(s.scratch[:], fu)
	flags := fu[header-1]
	for len(data) > 0 {
		n := copy(s.scratch[header:], data)
		data = data[n:]
		s.scratch[header-1] = flags
		if len(data) > 0 {
			s.scratch[header-1] &^= 0x40 // More of this fragment follows.
		}
		s.emit(s.scratch[:header+n], marker && len(data) == 0)
		flags &^= 0x80 // Only the first fragment may carry the start bit.
	}
}

func (s *videoSplitter) emit(payload []byte, marker bool) {
	s.packet = rtp.Packet{
		Header: rtp.Header{Version: 2, PayloadType: s.pt, SequenceNumber: s.nextOut,
			Timestamp: s.stamp, SSRC: s.ssrc, Marker: marker},
		Payload: payload[:len(payload):len(payload)],
	}
	s.nextOut++
	if s.sink != nil {
		s.sink(&s.packet)
	}
}
