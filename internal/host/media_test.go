//go:build windows

package host

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestRTPStartupOwnership(t *testing.T) {
	var frame startupFrame
	p := &rtp.Packet{Header: rtp.Header{Version: 2, CSRC: []uint32{11}}, Payload: make([]byte, 1200)}
	if err := p.SetExtension(2, []byte{3, 4, 5}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 52; i++ {
		p.SequenceNumber = uint16(i)
		p.Payload[0] = byte(i)
		frame.add(p)
	}
	if frame.complete() {
		t.Fatal("partial frame is replayable")
	}
	p.Marker = true
	p.Payload = bytes.Repeat([]byte{99}, 1301)
	frame.add(p)
	p.Payload[0] = 0
	p.CSRC[0] = 0
	p.GetExtension(2)[0] = 0
	frame.add(p)
	if !frame.complete() || len(frame.packets) != 53 || len(frame.packets[52].Payload) != 1301 || frame.packets[52].Payload[0] != 99 {
		t.Fatal("lost marker, oversized payload or frame boundary")
	}
	for i, q := range frame.packets[:52] {
		if q.Payload[0] != byte(i) || q.SequenceNumber != uint16(i) || q.CSRC[0] != 11 || q.GetExtension(2)[0] != 3 || cap(q.Payload) != len(q.Payload) {
			t.Fatalf("shared fragment %d", i)
		}
	}
	single := startupFrame{}
	single.add(p)
	p.Payload[0] = 42
	if !single.complete() || single.packets[0].Payload[0] != 0 {
		t.Fatal("single packet not owned")
	}
}

func TestRTPStartupBounded(t *testing.T) {
	p := &rtp.Packet{Payload: []byte{1}}
	var frame startupFrame
	for i := 0; i < 2048; i++ {
		frame.add(p)
	}
	if len(frame.packets) != 2048 {
		t.Fatal("valid frame dropped early")
	}
	p.Marker = true
	frame.add(p)
	frame.add(p)
	if frame.complete() || frame.block != nil || frame.packets != nil {
		t.Fatal("truncated frame retained or replayed")
	}
	pkts := sampleReplayFrame()
	if n := testing.AllocsPerRun(10, func() {
		frame = startupFrame{}
		for _, p := range pkts {
			frame.add(p)
		}
	}); n > 48 || !frame.complete() {
		t.Fatalf("512 packets cost %v allocations; complete=%v", n, frame.complete())
	}
}

func TestRTPMediaRetransmission(t *testing.T) {
	// Use the production interceptor chain in memory, including the receiver
	// report reader. No peer connection or network interface is necessary.
	reg := &interceptor.Registry{}
	if err := registerMediaInterceptors(&webrtc.MediaEngine{}, reg); err != nil {
		t.Fatal(err)
	}
	chain, err := reg.Build("test-media")
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Close()
	info := &interceptor.StreamInfo{SSRC: 21, PayloadType: 96, MimeType: "video/H264", ClockRate: 90000, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}}}
	info.RTPHeaderExtensions = []interceptor.RTPHeaderExtension{{URI: playoutDelayExtURI, ID: 9}}
	sent := make(chan byte, 2)
	writer := chain.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, data []byte, _ interceptor.Attributes) (int, error) {
		if h.SequenceNumber == 42 && len(data) > 0 {
			if !h.Extension || h.ExtensionProfile != rtp.ExtensionProfileOneByte || !bytes.Equal(h.GetExtension(9), []byte{0, 0, 0}) {
				t.Error("missing negotiated playout delay for original packet or retransmission")
			}
			sent <- data[0]
		}
		return len(data), nil
	}))
	defer chain.UnbindLocalStream(info)
	h := &rtp.Header{Version: 2, SSRC: info.SSRC, PayloadType: 96, SequenceNumber: 42}
	payload := []byte{17, 18, 19}
	if _, err := writer.Write(h, payload, nil); err != nil {
		t.Fatal(err)
	}
	if h.Extension || h.Extensions != nil || h.ExtensionProfile != 0 {
		t.Fatal("playout delay leaked into caller")
	}
	payload[0] = 0
	request, err := (&rtcp.TransportLayerNack{MediaSSRC: info.SSRC, Nacks: []rtcp.NackPair{{PacketID: 42}}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	reader := chain.BindRTCPReader(interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		return copy(b, request), a, nil
	}))
	if _, _, err = reader.Read(make([]byte, 1500), nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case b := <-sent:
			if b != 17 {
				t.Fatal("reused payload in retransmission")
			}
		case <-time.After(time.Second):
			t.Fatal("no retransmission after NACK")
		}
	}
}

func TestRTPMediaPlayoutScope(t *testing.T) {
	for _, tc := range []struct {
		mime string
		id   int
		want bool
	}{
		{"video/H265", 14, true}, {"video/H264", 0, false}, {"video/H264", 15, false}, {"audio/opus", 3, false},
	} {
		stream := &interceptor.StreamInfo{MimeType: tc.mime, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: playoutDelayExtURI, ID: tc.id}}}
		h := rtp.Header{Version: 2}
		if err := h.SetExtension(2, []byte{13}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		writer := (&playoutDelay{}).BindLocalStream(stream, interceptor.RTPWriterFunc(func(hh *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			calls++
			if !bytes.Equal(hh.GetExtension(2), []byte{13}) || bytes.Equal(hh.GetExtension(uint8(tc.id)), []byte{0, 0, 0}) != tc.want {
				t.Errorf("wrong extensions for %+v: %v", tc, hh.Extensions)
			}
			return len(p), nil
		}))
		if _, err := writer.Write(&h, nil, nil); err != nil || calls != 1 || len(h.Extensions) != 1 {
			t.Fatal("changed input extensions", tc, err)
		}
	}
}
