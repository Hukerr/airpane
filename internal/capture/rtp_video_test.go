//go:build windows

package capture

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/pion/rtp"
)

func localMessage(hevc bool, seq uint16, marker bool, data ...byte) []byte {
	pt := byte(avcPT)
	if hevc {
		pt = hevcPT
	}
	if marker {
		pt |= 0x80
	}
	return append([]byte{0x80, pt, byte(seq >> 8), byte(seq), 0, 0, 0, 9, 0, 0, 0, 42}, data...)
}

func TestLANVideoFragments(t *testing.T) {
	for _, hevc := range []bool{false, true} {
		fu := []byte{0x7c, 5} // H.264 IDR
		single := []byte{0x65}
		ap := []byte{0x78}
		if hevc {
			// Also exercise a nonzero HEVC layer and temporal ID.
			fu = []byte{0x63, 0x23, 19}
			single = []byte{0x27, 0x23}
			ap = []byte{0x60, 0x23}
		}
		seq := uint16(65535)
		var got []*rtp.Packet
		s := videoSplitter{hevc: hevc, sink: func(p *rtp.Packet) {
			if p.SequenceNumber != seq || p.Timestamp != 9 || p.SSRC != 42 || p.MarshalSize() > 1200 {
				t.Fatalf("invalid outgoing header %+v (%d bytes)", p.Header, p.MarshalSize())
			}
			seq++
			got = append(got, p.Clone())
			// Simulate normalization and the playout-delay extension.
			p.Timestamp, p.SequenceNumber, p.SSRC, p.Marker = 1, 1, 1, !p.Marker
			_ = p.SetExtension(2, []byte{0, 0, 0})
		}}
		original := make([]byte, 0)
		for i, flags := range []byte{0x80, 0, 0x40} {
			body := bytes.Repeat([]byte{byte(10 + i)}, localPacketSize(hevc)-12-len(fu))
			if i == 2 {
				body = body[:27]
			}
			original = append(original, body...)
			h := bytes.Clone(fu)
			h[len(h)-1] |= flags
			if !s.push(localMessage(hevc, uint16(65535+i), i == 2, append(h, body...)...)) {
				t.Fatal("input fragment rejected")
			}
		}
		check := func(start int, want []byte, marker bool) {
			t.Helper()
			var data []byte
			for i, q := range got[start:] {
				last := i+start == len(got)-1
				h := bytes.Clone(fu)
				if i == 0 {
					h[len(h)-1] |= 0x80
				}
				if last {
					h[len(h)-1] |= 0x40
				}
				if q.Marker != (marker && last) || !bytes.HasPrefix(q.Payload, h) {
					t.Fatalf("packet %d flags %x marker %t", i, q.Payload[:len(h)], q.Marker)
				}
				data = append(data, q.Payload[len(h):]...)
			}
			if !bytes.Equal(data, want) {
				t.Fatalf("reassembled payload changed: %d vs %d bytes", len(data), len(want))
			}
		}
		if len(got) != 33 {
			t.Fatalf("expected 33 fragments, got %d", len(got))
		}
		check(0, original, true)
		got = nil
		data := original[:3500]
		nal := append(bytes.Clone(single), data...)
		if !s.push(localMessage(hevc, 2, false, nal...)) {
			t.Fatal("large NAL rejected")
		}
		check(0, data, false)
		got = nil
		// A short parameter set followed by an oversized slice in an AP.
		prefix := append(bytes.Clone(single), 7)
		agg := binary.BigEndian.AppendUint16(ap, uint16(len(prefix)))
		agg = append(agg, prefix...)
		agg = binary.BigEndian.AppendUint16(agg, uint16(len(nal)))
		agg = append(agg, nal...)
		if !s.push(localMessage(hevc, 3, true, agg...)) || len(got) < 2 || got[0].Marker || !bytes.Equal(got[0].Payload, prefix) {
			t.Fatal("aggregation prefix lost")
		}
		check(1, data, true)
	}
}

func TestLANVideoMessageGuards(t *testing.T) {
	for _, msg := range [][]byte{
		nil, localMessage(false, 1, true), localMessage(true, 1, true, 0x26),
		localMessage(false, 1, true, 0x7c, 5), localMessage(false, 1, true, 0x78, 0, 1, 0x67, 0, 9, 0x65),
		localMessage(true, 1, true, 0x60, 1, 0, 0), localMessage(true, 1, true, 0x60, 1, 1),
		localMessage(false, 1, true, make([]byte, 20000)...),
	} {
		s := videoSplitter{hevc: len(msg) > 1 && msg[1]&127 == hevcPT, sink: func(*rtp.Packet) { t.Fatal("partial message forwarded") }}
		if s.push(msg) {
			t.Fatal("malformed packet accepted")
		}
	}
	for i := range 3 {
		s := videoSplitter{}
		if !s.push(localMessage(false, 10, true, 0x65, 0x99)) {
			t.Fatal("initial message")
		}
		b := localMessage(false, 11, true, 0x61, 0x77)
		b[[]int{1, 3, 11}[i]]++
		if s.push(b) {
			t.Fatal("accepted change in PT, sequence or SSRC")
		}
	}
}

func TestLANVideoSplitAllocations(t *testing.T) {
	total := 0
	s := videoSplitter{sink: func(p *rtp.Packet) { total += len(p.Payload) }}
	msg := make([]byte, localPacketSize(false))
	copy(msg, localMessage(false, 0, false, 0x7c, 0x05))
	allocs := testing.AllocsPerRun(200, func() {
		binary.BigEndian.PutUint16(msg[2:], s.nextIn)
		if !s.push(msg) {
			t.Fatal("split failed")
		}
	})
	if allocs != 0 || total != 201*16*videoPayload {
		t.Fatalf("allocs=%v bytes=%d", allocs, total)
	}
}
