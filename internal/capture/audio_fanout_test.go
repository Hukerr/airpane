//go:build windows

package capture

import (
	"testing"

	"github.com/pion/rtp"
)

func TestAudioFanout(t *testing.T) {
	b := NewAudioBroadcaster()
	var a, z int
	for id, count := range map[string]*int{"a": &a, "z": &z} {
		b.subs[id] = func(p *rtp.Packet) {
			if p.Timestamp != 5 || p.SequenceNumber != 9 || p.CSRC[0] != 77 || p.Payload[0] != 43 {
				t.Fatal("another subscriber modified the original header")
			}
			*count++
			p.Timestamp, p.SequenceNumber, p.CSRC[0] = 1, 2, 3
		}
	}
	b.snapshotLocked()
	before := b.listeners
	b.Unsubscribe("z")
	if len(b.listeners) != 1 || cap(b.listeners) != 1 {
		t.Fatal("subscriber retained after leaving")
	}
	pkt := rtp.Packet{Header: rtp.Header{Timestamp: 5, SequenceNumber: 9, CSRC: []uint32{77}}, Payload: []byte{43}}
	deliverAudio(&pkt, before)
	if a != 1 || z != 1 {
		t.Fatal("in-flight snapshot changed")
	}
	if pkt.Timestamp != 5 || pkt.SequenceNumber != 9 || pkt.CSRC[0] != 77 {
		t.Fatal("fanout changed original header")
	}
	deliverAudio(&pkt, b.listeners)
	if pkt.Timestamp != 5 || pkt.SequenceNumber != 9 || pkt.CSRC[0] != 77 {
		t.Fatal("single listener changed original header")
	}
	if a != 2 || z != 1 {
		t.Fatal("sent audio to a stale viewer")
	}
	b.Unsubscribe("a")
	if b.listeners != nil {
		t.Fatal("last subscriber retained")
	}

	consume := func(p *rtp.Packet) { p.SequenceNumber++ }
	sinks := []func(*rtp.Packet){consume, consume}
	pkt = rtp.Packet{Payload: make([]byte, 180)}
	for i := 1; i <= len(sinks); i++ {
		if n := testing.AllocsPerRun(250, func() { deliverAudio(&pkt, sinks[:i]) }); n != 0 {
			t.Fatalf("audio fanout allocated %.1f times per packet", n)
		}
		if pkt.SequenceNumber != 0 {
			t.Fatal("mutated sequence number")
		}
	}
}
