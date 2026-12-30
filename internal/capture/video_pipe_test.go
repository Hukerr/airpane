//go:build windows

package capture

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pion/rtp"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// This fixture uses only a preconnected local Windows pipe. It never
// launches desktop capture or falls back to opening a network socket.
func TestLANVideoPipeLifecycle(t *testing.T) {
	for _, tc := range []string{"static", "exit", "incompatible", "oversize", "cancel-start"} {
		t.Run(tc, func(t *testing.T) {
			out, err := openVideoPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer out.reader.Close()
			defer out.writer.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ready := make(chan struct{})
			count := 0
			v := VideoPipeline{
				OnPacket: func(p *rtp.Packet) { count++ },
				OnState:  func(label, warning string) { close(ready) },
			}
			type result struct{ started, fallback bool }
			done := make(chan result, 1)
			go func() {
				started, fallback := v.readVideo(ctx, "fixture", out, false)
				done <- result{started, fallback}
			}()
			write := func(data []byte) {
				t.Helper()
				if _, err := out.writer.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			want := result{}
			packets := 0
			switch tc {
			case "static", "exit":
				write(localMessage(false, 41, true, 0x65, 7))
				select {
				case <-ready:
				case <-time.After(2 * time.Second):
					t.Fatal("single frame was buffered")
				}
				want.started = true
				packets = 1
				if tc == "static" {
					cancel() // writer still open and no more frames
				} else {
					write(localMessage(false, 42, true, 0x61, 8))
					_ = out.writer.Close()
					packets++
				}
			case "cancel-start":
				cancel()
			case "incompatible":
				write([]byte("v=0\r\n"))
				want.fallback = true
			case "oversize":
				write(make([]byte, localPacketSize(false)+1))
				want.fallback = true
			}
			select {
			case got := <-done:
				if got != want || count != packets {
					t.Fatalf("got %+v, packets %d, want %+v, packets %d", got, count, want, packets)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked waiting for an additional packet")
			}
		})
	}
	if !unsupportedVideoPipe("Unrecognized option 'packetsize'") || unsupportedVideoPipe("Failed to create D3D11 device") {
		t.Fatal("incompatible FFmpeg and capture failures must use different fallbacks")
	}
}

func TestLANVideoPipeSynthetic(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("separate FFmpeg installation not available")
	}
	out, err := openVideoPipe()
	if err != nil {
		t.Fatal(err)
	}
	frames, packets := 0, 0
	var next uint16
	v := VideoPipeline{OnPacket: func(p *rtp.Packet) {
		if (packets > 0 && p.SequenceNumber != next) || p.MarshalSize() > 1200 {
			t.Errorf("packet %d, seq=%d, size=%d", packets, p.SequenceNumber, p.MarshalSize())
		}
		next = p.SequenceNumber + 1
		packets++
		if p.Marker {
			frames++
		}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Use the actual CPU fallback, including its sliced output and VBV.
	// Only replace the capture input with generated pictures.
	selection := NewVideoPipeline(protocol.DisplayInfo{Width: 640, Height: 360, RefreshRate: 60},
		protocol.StreamConfig{FPS: 60, BitrateKbps: 8000, Profile: "office"}, nil, nil).buildCandidates(Capabilities{HasX264: true})
	candidate := selection[0].args
	i := slices.Index(candidate, "-c:v")
	if i < 0 || candidate[i+1] != "libx264" {
		t.Fatal("missing software encoder", candidate)
	}
	args := []string{"-v", "error", "-nostdin", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=60", "-frames:v", "12"}
	args = append(args, candidate[i:]...)
	ok, log, legacy := v.runCandidate(ctx, ffmpeg, captureCandidate{label: "synthetic", args: args}, out)
	if !ok && (strings.Contains(log, "Unknown encoder") || strings.Contains(log, "Unknown input format") || strings.Contains(log, "No such filter")) {
		t.Skipf("FFmpeg test components missing: %s", log)
	}
	if !ok || legacy || frames != 12 || packets <= frames {
		t.Fatalf("started=%t fallback=%t frames=%d packets=%d error=%s", ok, legacy, frames, packets, log)
	}

	// Closing stdin or supplying more frames would also flush a frame-
	// threaded encoder, hiding the startup stall on a stationary desktop.
	t.Run("static-before-EOF", func(t *testing.T) {
		out, err := openVideoPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer out.reader.Close()
		defer out.writer.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		args := []string{"-v", "error", "-f", "rawvideo", "-pix_fmt", "nv12",
			"-video_size", "640x360", "-framerate", "60", "-probesize", "32", "-analyzeduration", "0", "-i", "pipe:0"}
		args = append(args, candidate[i:]...)
		cmd := exec.CommandContext(ctx, ffmpeg, append(args, out.args(false)...)...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
		cmd.Stdout = out.writer
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()
		if err := winapi.StartOrdinary(cmd); err != nil {
			t.Fatal(err)
		}
		defer func() { cancel(); _ = cmd.Wait() }()
		_ = out.writer.Close()
		if _, err := input.Write(make([]byte, 640*360*3/2)); err != nil {
			t.Fatal(err)
		}
		complete := false
		pipe := VideoPipeline{OnPacket: func(pkt *rtp.Packet) {
			if pkt.Marker {
				complete = true
				cancel()
			}
		}}
		pipe.readVideo(ctx, "static", out, false)
		if !complete {
			t.Fatal("one raw frame did not yield a complete RTP frame while stdin was still open")
		}
	})
}
