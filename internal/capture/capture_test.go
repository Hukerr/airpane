//go:build windows

package capture

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pion/rtp"

	"airpane/internal/protocol"
)

func TestCachedCapabilitiesDuringStartup(t *testing.T) {
	// A request for the local PIN or a LAN scan must not queue behind FFmpeg.
	capsMu.Lock()
	done := make(chan bool, 1)
	go func() {
		_, ready := CachedCapabilities()
		done <- ready
	}()
	select {
	case ready := <-done:
		capsMu.Unlock()
		if ready {
			t.Fatal("reported encoder results while a probe was running")
		}
	case <-time.After(time.Second):
		capsMu.Unlock()
		t.Fatal("dashboard waited for the hardware probe")
	}
}

func TestDetectCapabilities(t *testing.T) {
	caps := DetectCapabilities()
	if cached, ready := CachedCapabilities(); !ready || cached.FFmpegPath != caps.FFmpegPath {
		t.Fatal("dashboard did not see the completed hardware probe")
	}
	t.Logf("Capabilities: %+v", caps)
	if caps.FFmpegPath == "" {
		t.Fatal("ffmpeg not found")
	}
	if !caps.HasNVENC {
		t.Fatal("expected h264_nvenc on RTX 5060")
	}
	if !caps.HasHEVC {
		t.Fatal("expected hevc_nvenc on RTX 5060")
	}
	if !caps.HasOpus {
		t.Fatal("expected libopus")
	}
	if !caps.HasDDAGrab {
		t.Fatal("expected ddagrab")
	}
}

func runNVENCRTPTest(t *testing.T, codec, profile, pt string) {
	t.Helper()
	caps := DetectCapabilities()

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer udpConn.Close()
	_ = udpConn.SetReadBuffer(4 * 1024 * 1024)
	port := udpConn.LocalAddr().(*net.UDPAddr).Port

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, caps.FFmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=60",
		"-t", "0.5",
		"-pix_fmt", "nv12",
		"-c:v", codec,
		"-preset", "p1",
		"-tune", "ull",
		"-zerolatency", "1",
		"-profile:v", profile,
		"-bf", "0",
		"-rc", "cbr",
		"-b:v", "25000k",
		"-maxrate", "25000k",
		"-bufsize", "6250k",
		"-spatial-aq", "1",
		"-g", "60",
		"-forced-idr", "1",
		"-bsf:v", "dump_extra",
		"-flush_packets", "1",
		"-payload_type", pt,
		"-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", port),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	var pktCount, markerCount int
	_ = udpConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	for {
		n, err := udpConn.Read(buf)
		if err != nil {
			break
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf[:n]); err == nil {
			pktCount++
			if pkt.Marker {
				markerCount++
			}
			if markerCount >= 20 {
				break
			}
		}
	}
	cancel()
	<-done

	t.Logf("%s RTP output: %d packets, %d complete video frames", codec, pktCount, markerCount)
	if pktCount < 20 || markerCount < 10 {
		t.Fatalf("%s expected >= 20 packets & >= 10 frames, got pkts=%d frames=%d", codec, pktCount, markerCount)
	}
}

func TestH264HighNVENCRTP(t *testing.T) {
	runNVENCRTPTest(t, "h264_nvenc", "high", "96")
}

func TestHEVCNVENCRTP(t *testing.T) {
	runNVENCRTPTest(t, "hevc_nvenc", "main", "98")
}

func TestOfficeVBRHEVCNVENCRTP(t *testing.T) {
	caps := DetectCapabilities()
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer udpConn.Close()
	_ = udpConn.SetReadBuffer(4 * 1024 * 1024)
	port := udpConn.LocalAddr().(*net.UDPAddr).Port

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Static 4K desktop frame encoded with Office VBR CQ16 + long GOP
	cmd := exec.CommandContext(ctx, caps.FFmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=#1e1e1e:s=3840x2160:r=60:d=1",
		"-pix_fmt", "nv12",
		"-c:v", "hevc_nvenc",
		"-preset", "p1", "-tune", "ull", "-zerolatency", "1",
		"-profile:v", "main", "-bf", "0",
		"-spatial-aq", "1", "-aq-strength", "10",
		"-rc", "vbr", "-cq", "16", "-b:v", "0",
		"-maxrate", "25000k", "-bufsize", "6250k",
		"-g", "300", "-forced-idr", "1", "-bsf:v", "dump_extra",
		"-flush_packets", "1", "-payload_type", "98",
		"-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", port),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	var totalBytes, frames int
	_ = udpConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()

	for {
		n, err := udpConn.Read(buf)
		if err != nil {
			break
		}
		var pkt rtp.Packet
		if pkt.Unmarshal(buf[:n]) == nil {
			totalBytes += len(pkt.Payload)
			if pkt.Marker {
				frames++
			}
			if frames >= 30 {
				break
			}
		}
	}
	cancel()
	<-done

	t.Logf("Office 4K VBR CQ16 static desktop: %d frames in only %d bytes (%.2f KB!)", frames, totalBytes, float64(totalBytes)/1024)
	if frames < 15 {
		t.Fatalf("expected >= 15 frames, got %d", frames)
	}
}

func TestAudioBroadcasterWASAPItoOpusRTP(t *testing.T) {
	ab := NewAudioBroadcaster()
	defer ab.Stop()

	var count atomic.Int32
	if err := ab.Subscribe("test-sess", func(pkt *rtp.Packet) {
		count.Add(1)
	}); err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if count.Load() >= 5 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	ab.Unsubscribe("test-sess")

	got := count.Load()
	t.Logf("Received %d real Opus RTP packets from WASAPI Loopback", got)
	if got < 5 {
		t.Fatalf("expected >= 5 Opus RTP packets, got %d", got)
	}

	// Verify clean teardown and re-subscribe cycle without socket/pipe leaks
	time.Sleep(150 * time.Millisecond)
	count.Store(0)
	if err := ab.Subscribe("test-sess-2", func(pkt *rtp.Packet) {
		count.Add(1)
	}); err != nil {
		t.Fatalf("Re-Subscribe failed: %v", err)
	}
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		if count.Load() >= 3 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	ab.Unsubscribe("test-sess-2")
	if count.Load() < 3 {
		t.Fatalf("re-subscribe expected >= 3 packets, got %d", count.Load())
	}
}

func TestMultiGPUCandidateBuilder(t *testing.T) {
	caps := Capabilities{HasDDAGrab: true, HasVPPQSV: true, HasNVENC: true, HasNVENCHEVC: true, HasQSV: true, HasQSVHEVC: true}

	// 1. NVIDIA adapter 0 native -> must use -filter_complex (NOT -f lavfi), zero-DPB flags, draw_mouse=0 default, and 120Hz phase-halving on 60Hz monitor
	nvDisp := protocol.DisplayInfo{
		ID: 1, Width: 3840, Height: 2160, RefreshRate: 60, Primary: true,
		AdapterIdx: 0, OutputIdx: 0, AdapterName: "NVIDIA GeForce RTX 5060",
	}
	nvPipe := NewVideoPipeline(nvDisp, protocol.StreamConfig{
		DisplayID: 1, FPS: 60, BitrateKbps: 25000, Codec: "h265", Profile: "office",
	}, nil, nil)
	nvCands := nvPipe.buildCandidates(caps)
	if len(nvCands) < 2 {
		t.Fatalf("expected >= 2 NVIDIA candidates, got %d", len(nvCands))
	}
	nvCmd0 := strings.Join(nvCands[0].args, " ")
	if strings.Contains(nvCmd0, "-f lavfi") {
		t.Fatalf("candidate 0 must NOT use -f lavfi (ignores -filter_hw_device): %s", nvCmd0)
	}
	if !strings.Contains(nvCmd0, "-filter_complex") || !strings.Contains(nvCmd0, "d3d11va=dx:0") ||
		!strings.Contains(nvCmd0, "dup_frames=0") || !strings.Contains(nvCmd0, "draw_mouse=0") ||
		!strings.Contains(nvCmd0, "-delay 0 -dpb_size 1 -rc-lookahead 0") || !strings.Contains(nvCmd0, "framerate=120") {
		t.Fatalf("NVIDIA office zero-latency args unexpected: %s", nvCmd0)
	}

	// Intel display on the same machine: keep the direct path and a verified fallback.
	intelDisp := protocol.DisplayInfo{
		ID: 5, X: 3840, Y: 1080, Width: 1920, Height: 1080,
		AdapterIdx: 1, OutputIdx: 0, AdapterName: "Intel(R) Graphics",
	}
	intelPipe := NewVideoPipeline(intelDisp, protocol.StreamConfig{
		DisplayID: 5, FPS: 60, BitrateKbps: 25000, Codec: "h265", Profile: "office",
	}, nil, nil)
	intelCands := intelPipe.buildCandidates(caps)
	if len(intelCands) < 2 {
		t.Fatalf("expected direct and fallback candidates, got %d", len(intelCands))
	}
	direct := strings.Join(intelCands[0].args, " ")
	fallback := strings.Join(intelCands[1].args, " ")
	if !strings.Contains(direct, "d3d11va=dx:1") || !strings.Contains(direct, "qsv=qs@dx") ||
		!strings.Contains(direct, "hevc_qsv") || !strings.Contains(direct, "vpp_qsv") || strings.Contains(direct, "hwdownload") ||
		!strings.Contains(intelCands[0].label, "QSV") {
		t.Fatalf("missing Intel direct path: %s", direct)
	}
	for _, part := range []string{"d3d11va=dx:1", "cuda=cu:0", "hwdownload", "out_color_matrix=bt709", "hevc_nvenc", "-gpu 0"} {
		if !strings.Contains(fallback, part) {
			t.Fatalf("missing NVENC fallback %q: %s", part, fallback)
		}
	}
}

func TestHEVCRTPPayloadRFC7798(t *testing.T) {
	caps := DetectCapabilities()
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer udpConn.Close()
	port := udpConn.LocalAddr().(*net.UDPAddr).Port

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, caps.FFmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30",
		"-t", "0.3",
		"-pix_fmt", "nv12",
		"-c:v", "hevc_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1",
		"-profile:v", "main", "-bf", "0", "-g", "30", "-forced-idr", "1",
		"-bsf:v", "dump_extra", "-flush_packets", "1", "-payload_type", "98",
		"-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", port),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()

	_ = udpConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	var sawVPS, sawSPS, sawPPS, sawIDR bool
	var nalLog []int
	recordHEVCNAL := func(nt int) {
		if len(nalLog) < 20 {
			nalLog = append(nalLog, nt)
		}
		switch nt {
		case 32:
			sawVPS = true
		case 33:
			sawSPS = true
		case 34:
			sawPPS = true
		case 19, 20:
			sawIDR = true
		}
	}
	for i := 0; i < 120; i++ {
		n, err := udpConn.Read(buf)
		if err != nil {
			break
		}
		var pkt rtp.Packet
		if pkt.Unmarshal(buf[:n]) == nil && len(pkt.Payload) >= 3 {
			nalType := int((pkt.Payload[0] >> 1) & 0x3F)
			switch nalType {
			case 48: // RFC 7798 Aggregation Packet (AP): 2-byte PayloadHdr + [2-byte NALU size + NALU]...
				off := 2
				for off+2 < len(pkt.Payload) {
					sz := int(pkt.Payload[off])<<8 | int(pkt.Payload[off+1])
					off += 2
					if sz <= 0 || off+sz > len(pkt.Payload) {
						break
					}
					innerNT := int((pkt.Payload[off] >> 1) & 0x3F)
					recordHEVCNAL(innerNT)
					off += sz
				}
			case 49: // RFC 7798 Fragmentation Unit (FU): 2-byte PayloadHdr + 1-byte FU header (lower 6 bits = FuType)
				fuType := int(pkt.Payload[2] & 0x3F)
				recordHEVCNAL(fuType)
			default:
				recordHEVCNAL(nalType)
			}
		}
		if sawVPS && sawSPS && sawPPS && sawIDR {
			break
		}
	}
	cancel()
	<-done
	t.Logf("HEVC RFC7798 NALs: VPS=%v SPS=%v PPS=%v IDR=%v (first NALs=%v)", sawVPS, sawSPS, sawPPS, sawIDR, nalLog)
	if !sawVPS || !sawSPS || !sawPPS || !sawIDR {
		t.Fatalf("CRITICAL: missing HEVC in-band parameter sets or IDR in RTP stream! first NALs=%v", nalLog)
	}
}

func TestIntelQSVAndHardwareLimits(t *testing.T) {
	// 1. Verify simulated Intel-only UHD 730 host (i5-12400, NO NVIDIA GPU!) selects QSV + DXGI, NOT NVENC/GDI!
	intelCaps := Capabilities{
		FFmpegPath: FindFFmpeg(),
		HasDDAGrab: true,
		HasQSV:     true,
		HasQSVHEVC: true,
		HasHEVC:    true,
		HasX264:    true,
		HasOpus:    true,
	}
	if got := intelCaps.ToProtocol(); got.Backend != "qsv" || !got.HasHardwareEnc || !got.HasHEVC {
		t.Fatalf("unexpected Intel capabilities DTO: %+v", got)
	}

	disp60 := protocol.DisplayInfo{
		ID: 1, Width: 1920, Height: 1080, RefreshRate: 60, Primary: true,
		AdapterIdx: 0, OutputIdx: 0, AdapterName: "Intel(R) UHD Graphics 730",
	}
	// Requesting impossible 90 FPS on a 60Hz monitor must be clamped to 60 FPS and pick hevc_qsv!
	pipe := NewVideoPipeline(disp60, protocol.StreamConfig{
		DisplayID: 1, FPS: 90, BitrateKbps: 100000, Codec: "h265", Profile: "office",
	}, nil, nil)
	cands := pipe.buildCandidates(intelCaps)
	if len(cands) < 1 {
		t.Fatal("expected QSV candidates")
	}
	cmd0 := strings.Join(cands[0].args, " ")
	if !strings.Contains(cmd0, "hevc_qsv") || strings.Contains(cmd0, "nvenc") {
		t.Fatalf("Intel-only host must pick hevc_qsv without nvenc: %s", cmd0)
	}
	if strings.Contains(cmd0, "framerate=90") || strings.Contains(cmd0, "-maxrate 100000k") {
		t.Fatalf("expected 90fps/100M to be clamped for 60Hz QSV host: %s", cmd0)
	}
	t.Logf("Intel UHD 730 cand0: %s", cands[0].label)

	// 2. Verify EffectiveLimits matrix across GPUs & monitor refresh rates
	nvCaps := Capabilities{HasNVENC: true, HasNVENCHEVC: true, HasHEVC: true}
	swCaps := Capabilities{HasX264: true}

	if fps, br := intelCaps.EffectiveLimits(protocol.DisplayInfo{Width: 1920, Height: 1080, RefreshRate: 60}); fps != 60 || br != 50000 {
		t.Fatalf("Intel 1080p@60Hz got (%d,%d), want (60,50000)", fps, br)
	}
	if fps, br := intelCaps.EffectiveLimits(protocol.DisplayInfo{Width: 1920, Height: 1080, RefreshRate: 100}); fps != 100 || br != 50000 {
		t.Fatalf("Intel 1080p@100Hz got (%d,%d), want (100,50000)", fps, br)
	}
	if fps, _ := intelCaps.EffectiveLimits(protocol.DisplayInfo{Width: 3840, Height: 2160, RefreshRate: 120}); fps != 60 {
		t.Fatalf("Intel 4K@120Hz should cap to 60fps, got %d", fps)
	}
	if fps, br := nvCaps.EffectiveLimits(protocol.DisplayInfo{Width: 1920, Height: 1080, RefreshRate: 144}); fps != 144 || br != 100000 {
		t.Fatalf("NVENC 1080p@144Hz got (%d,%d), want (144,100000)", fps, br)
	}
	if fps, br := swCaps.EffectiveLimits(protocol.DisplayInfo{Width: 3840, Height: 2160, RefreshRate: 60}); fps != 30 || br != 20000 {
		t.Fatalf("x264 4K@60Hz got (%d,%d), want (30,20000)", fps, br)
	}

	// 3. Real Intel QSV HEVC + passthrough + dump_extra RTP test on this machine's Intel iGPU
	if intelCaps.FFmpegPath != "" && probeHardwareEncoder(intelCaps.FFmpegPath, "hevc_qsv") {
		udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatal(err)
		}
		defer udpConn.Close()
		port := udpConn.LocalAddr().(*net.UDPAddr).Port

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, intelCaps.FFmpegPath,
			"-hide_banner", "-loglevel", "error",
			"-fflags", "nobuffer", "-flags", "low_delay",
			"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=60",
			"-frames:v", "15",
			"-pix_fmt", "nv12",
			"-fps_mode", "passthrough",
			"-c:v", "hevc_qsv", "-preset", "veryfast", "-scenario", "displayremoting",
			"-async_depth", "1", "-low_delay_brc", "1", "-bf", "0", "-refs", "1",
			"-profile:v", "main", "-g", "300", "-forced_idr", "1",
			"-global_quality", "20", "-maxrate", "25000k", "-bufsize", "4000k",
			"-bsf:v", "dump_extra", "-max_delay", "0", "-flush_packets", "1",
			"-payload_type", "98", "-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", port),
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()

		_ = udpConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 2048)
		var pkts, frames int
		for {
			n, err := udpConn.Read(buf)
			if err != nil {
				break
			}
			var pkt rtp.Packet
			if pkt.Unmarshal(buf[:n]) == nil {
				pkts++
				if pkt.Marker {
					frames++
				}
				if frames >= 10 {
					break
				}
			}
		}
		cancel()
		<-done
		t.Logf("Real Intel QSV HEVC passthrough RTP: %d packets, %d frames", pkts, frames)
		if frames < 5 {
			t.Fatalf("expected >= 5 QSV HEVC RTP frames, got %d", frames)
		}
	}
}

func TestLANVideoHybridLimits(t *testing.T) {
	caps := Capabilities{HasDDAGrab: true, HasNVENC: true, HasNVENCHEVC: true, HasQSV: true, HasVPPQSV: true}
	d := protocol.DisplayInfo{Width: 1920, Height: 1080, RefreshRate: 144, AdapterName: "Intel Graphics"}
	cfg := protocol.StreamConfig{FPS: 60, BitrateKbps: 50000, Profile: "game", Codec: "h264", MaxHeight: 720}
	first := func() string {
		t.Helper()
		return strings.Join(NewVideoPipeline(d, cfg, nil, nil).buildCandidates(caps)[0].args, " ")
	}
	if got := first(); !strings.Contains(got, "h264_qsv") || !strings.Contains(got, "vpp_qsv=w=1280:h=720") || strings.Contains(got, "hwdownload") {
		t.Fatal(got)
	}
	cfg.FPS = 144
	if got := first(); !strings.Contains(got, "h264_nvenc") || !strings.Contains(got, "framerate=144") {
		t.Fatal(got)
	}
	cfg.FPS = 60
	cfg.BitrateKbps = 80000
	if got := first(); !strings.Contains(got, "h264_nvenc") || !strings.Contains(got, "-maxrate 80000k") {
		t.Fatal(got)
	}
	cfg.BitrateKbps = 30000
	cfg.Codec = "h265"
	if got := first(); !strings.Contains(got, "hevc_nvenc") {
		t.Fatal("unverified HEVC QSV path:", got)
	}
	caps.HasQSVHEVC = true
	caps.HasVPPQSV = false
	if got := first(); !strings.Contains(got, "hevc_nvenc") {
		t.Fatal("missing VPP fallback:", got)
	}
	caps.HasVPPQSV = true
	cfg.CaptureMode = "gdigrab"
	if got := first(); !strings.Contains(got, "gdigrab") || strings.Contains(got, "hwmap") {
		t.Fatal(got)
	}
}

func TestLANVideoSoftwareLatency(t *testing.T) {
	for _, tc := range []struct{ width, height, limit, threads int }{
		{1920, 1080, 0, 4}, {3840, 2160, 0, 6}, {3840, 2160, 1080, 4},
	} {
		for _, hardware := range []bool{false, true} {
			d := protocol.DisplayInfo{Width: tc.width, Height: tc.height, RefreshRate: 60, AdapterName: "NVIDIA GeForce"}
			cfg := protocol.StreamConfig{FPS: 60, BitrateKbps: 8000, MaxHeight: tc.limit, Profile: "remote"}
			caps := Capabilities{HasDDAGrab: true, HasNVENC: hardware, HasX264: true, HasScaleD3D11: true}
			soft := 0
			for _, cand := range NewVideoPipeline(d, cfg, nil, nil).buildCandidates(caps) {
				args := strings.Join(cand.args, " ")
				converted := strings.Contains(args, "hwdownload") || strings.Contains(args, "gdigrab")
				if strings.Contains(args, "-filter_threads 8") || strings.Contains(args, "-filter_complex_threads 8") {
					if !converted || tc.width > 1920 {
						t.Fatalf("restricted GPU or large conversion %s", args)
					}
				} else if converted && tc.width <= 1920 && runtime.NumCPU() > 8 {
					t.Fatalf("missing small conversion limit %s", args)
				}
				if !strings.Contains(args, "libx264") {
					continue
				}
				soft++
				for _, flag := range []string{"-tune zerolatency", "-bf 0", "-crf 24 -maxrate 8000k -bufsize 3000k", fmt.Sprintf("repeat-headers=1:sliced-threads=1:threads=%d", min(tc.threads, runtime.GOMAXPROCS(0))), "-bsf:v dump_extra"} {
					if !strings.Contains(args, flag) {
						t.Fatalf("missing %q in %s", flag, args)
					}
				}
			}
			if soft != 2 {
				t.Fatalf("need DXGI and GDI, got %d", soft)
			}
		}
	}
}

func TestLANVideoPresets(t *testing.T) {
	intel := Capabilities{HasDDAGrab: true, HasVPPQSV: true, HasQSV: true, HasQSVHEVC: true, HasHEVC: true}
	nvidia := Capabilities{HasDDAGrab: true, HasNVENC: true, HasScaleD3D11: true}
	for _, tc := range []struct {
		name, adapter, profile, codec string
		caps                          Capabilities
		hz, br                        int
		want                          []string
	}{
		{"Intel H264 game", "Intel UHD", "game", "h264", intel, 60, 50000,
			[]string{"-c:v h264_qsv", "-preset fast", "-bf 0", "-async_depth 1", "-low_delay_brc 0", "-b:v 40000k -maxrate 50000k -bufsize 5000k"}},
		{"Intel H265 high refresh", "Intel UHD", "game", "h265", intel, 120, 40000,
			[]string{"-c:v hevc_qsv", "-preset veryfast", "-b:v 32000k -maxrate 40000k -bufsize 5000k"}},
		{"Intel office", "Intel UHD", "office", "h265", intel, 60, 30000,
			[]string{"dup_frames=0", "-fps_mode passthrough", "-low_delay_brc 0", "-b:v 24000k -maxrate 30000k -bufsize 7500k"}},
		{"Intel Wi-Fi", "Intel UHD", "remote", "h264", intel, 60, 8000,
			[]string{"dup_frames=0", "-fps_mode passthrough", "-b:v 6400k -maxrate 8000k -bufsize 2000k"}},
		{"NVIDIA game", "NVIDIA GeForce", "game", "h264", nvidia, 60, 50000,
			[]string{"-c:v h264_nvenc", "-preset p3", "-tune ull", "-bf 0", "-rc-lookahead 0",
				"-rc vbr -b:v 40000k -maxrate 50000k -bufsize 5000k"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := protocol.DisplayInfo{Width: 1920, Height: 1080, RefreshRate: tc.hz, AdapterName: tc.adapter}
			cfg := protocol.StreamConfig{FPS: tc.hz, BitrateKbps: tc.br, Codec: tc.codec, Profile: tc.profile}
			candidates := NewVideoPipeline(d, cfg, nil, nil).buildCandidates(tc.caps)
			if len(candidates) < 2 {
				t.Fatal("missing GPU or fallback candidate")
			}
			gpu := strings.Join(candidates[0].args, " ")
			for _, part := range tc.want {
				if !strings.Contains(gpu, part) {
					t.Errorf("missing %q in %s", part, gpu)
				}
			}
			if tc.profile == "game" {
				if !strings.Contains(gpu, "framerate=240") || !strings.Contains(gpu, ",select=") ||
					!strings.Contains(gpu, fmt.Sprintf("-r %d -fps_mode cfr", tc.hz)) {
					t.Errorf("incorrect game cadence: %s", gpu)
				}
			} else if strings.Contains(gpu, ",select=") {
				t.Error("on-demand mode must not poll for constant-rate output")
			}
			fallback := strings.Join(candidates[1].args, " ")
			if !strings.Contains(fallback, "hwdownload") || strings.Contains(fallback, ",select=") {
				t.Errorf("unexpected fallback: %s", fallback)
			}
		})
	}
}

func TestZeroCopyCandidatesQSVAndNVENCScale(t *testing.T) {
	qsvCaps := Capabilities{
		HasDDAGrab: true,
		HasVPPQSV:  true,
		HasQSV:     true,
		HasQSVHEVC: true,
		HasHEVC:    true,
	}
	intelDisp := protocol.DisplayInfo{
		ID: 1, Width: 2560, Height: 1440, RefreshRate: 60, Primary: true,
		AdapterIdx: 0, OutputIdx: 0, AdapterName: "Intel(R) UHD Graphics 730",
	}
	pipe := NewVideoPipeline(intelDisp, protocol.StreamConfig{
		DisplayID: 1, FPS: 60, BitrateKbps: 16000, MaxHeight: 1080, Codec: "h265", Profile: "remote",
	}, nil, nil)
	cands := pipe.buildCandidates(qsvCaps)
	if len(cands) < 2 {
		t.Fatalf("expected zero-copy + hwdownload fallback candidates for QSV, got %d", len(cands))
	}
	cmd0 := strings.Join(cands[0].args, " ")
	cmd1 := strings.Join(cands[1].args, " ")
	if !strings.Contains(cmd0, "vpp_qsv=w=1920:h=1080:format=nv12:out_color_matrix=bt709:async_depth=1") || !strings.Contains(cmd0, "-mbbrc 0 -extbrc 0") {
		t.Fatalf("unexpected QSV zero-copy candidate 0: %s", cmd0)
	}
	if !strings.Contains(cmd1, "hwdownload,format=bgra") {
		t.Fatalf("expected CPU hwdownload fallback right behind QSV zero-copy: %s", cmd1)
	}

	nvCaps := Capabilities{
		HasDDAGrab:    true,
		HasScaleD3D11: true,
		HasNVENC:      true,
		HasNVENCHEVC:  true,
		HasHEVC:       true,
	}
	nvDisp := protocol.DisplayInfo{
		ID: 1, Width: 3840, Height: 2160, RefreshRate: 60, Primary: true,
		AdapterIdx: 0, OutputIdx: 0, AdapterName: "NVIDIA GeForce RTX 5060",
	}
	nvPipe := NewVideoPipeline(nvDisp, protocol.StreamConfig{
		DisplayID: 1, FPS: 60, BitrateKbps: 25000, MaxHeight: 1080, Codec: "h265", Profile: "game",
	}, nil, nil)
	nvCands := nvPipe.buildCandidates(nvCaps)
	if len(nvCands) < 2 {
		t.Fatalf("expected scale_d3d11 zero-copy + fallback candidates for NVENC, got %d", len(nvCands))
	}
	nvCmd0 := strings.Join(nvCands[0].args, " ")
	if !strings.Contains(nvCmd0, "scale_d3d11=width=1920:height=1080:format=nv12") || !strings.Contains(nvCmd0, "-spatial-aq 0") {
		t.Fatalf("unexpected NVENC scaled zero-copy game candidate 0: %s", nvCmd0)
	}
}
