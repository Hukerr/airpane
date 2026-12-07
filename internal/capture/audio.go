//go:build windows

package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/pion/rtp"

	"airpane/internal/winapi"
)

// AudioBroadcaster captures Windows system audio via WASAPI Loopback once and fans out
// low-latency 20ms Opus RTP packets to all subscribed WebRTC client sessions.
// Automatically self-heals if the Windows default audio endpoint changes (e.g. plugging in headphones).
type AudioBroadcaster struct {
	mu      sync.Mutex
	subs    map[string]func(*rtp.Packet)
	cancel  context.CancelFunc
	running bool
	gen     uint64
}

func NewAudioBroadcaster() *AudioBroadcaster {
	return &AudioBroadcaster{
		subs: make(map[string]func(*rtp.Packet)),
	}
}

// Subscribe registers an audio listener for a session and starts WASAPI+Opus capture if needed.
func (b *AudioBroadcaster) Subscribe(sessionID string, cb func(*rtp.Packet)) error {
	caps := DetectCapabilities()
	if caps.FFmpegPath == "" || !caps.HasOpus {
		return errors.New("FFmpeg 或 libopus 不可用，无法启动系统声音同步")
	}

	b.mu.Lock()
	b.subs[sessionID] = cb
	needStart := !b.running
	var myGen uint64
	var ctx context.Context
	if needStart {
		b.running = true
		b.gen++
		myGen = b.gen
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(context.Background())
		b.cancel = cancel
	}
	b.mu.Unlock()

	if needStart {
		go b.superviseLoop(ctx, myGen, caps.FFmpegPath)
	}
	return nil
}

// Unsubscribe removes a session's audio listener and stops capture when no listeners remain.
func (b *AudioBroadcaster) Unsubscribe(sessionID string) {
	b.mu.Lock()
	delete(b.subs, sessionID)
	shouldStop := len(b.subs) == 0 && b.running
	var cancel context.CancelFunc
	if shouldStop {
		cancel = b.cancel
		b.cancel = nil
		b.running = false
		b.gen++
	}
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
}

// Stop stops the broadcaster unconditionally.
func (b *AudioBroadcaster) Stop() {
	b.mu.Lock()
	cancel := b.cancel
	b.cancel = nil
	b.running = false
	b.gen++
	b.subs = make(map[string]func(*rtp.Packet))
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// superviseLoop runs WASAPI -> FFmpeg Opus RTP and automatically recovers on audio device changes.
func (b *AudioBroadcaster) superviseLoop(ctx context.Context, myGen uint64, ffmpegPath string) {
	for ctx.Err() == nil {
		b.runOnce(ctx, myGen, ffmpegPath)
		if ctx.Err() != nil {
			return
		}
		// Audio device likely switched (headphones plugged/unplugged); re-acquire default endpoint
		select {
		case <-ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	}
}

func (b *AudioBroadcaster) runOnce(parentCtx context.Context, myGen uint64, ffmpegPath string) {
	runCtx, runCancel := context.WithCancel(parentCtx)
	defer runCancel()

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return
	}
	_ = udpConn.SetReadBuffer(512 * 1024)
	rtpPort := udpConn.LocalAddr().(*net.UDPAddr).Port

	pr, pw := io.Pipe()
	formatReady := make(chan [2]int, 1)
	wasapiDone := make(chan struct{})

	// Capture WASAPI Loopback -> s16le PCM pipe
	go func() {
		defer close(wasapiDone)
		defer pw.Close()
		_ = winapi.CaptureWASAPILoopback(runCtx, func(sampleRate, channels int) {
			select {
			case formatReady <- [2]int{sampleRate, channels}:
			default:
			}
		}, pw)
		// If WASAPI exits unexpectedly (e.g. AUDCLNT_E_DEVICE_INVALIDATED), cancel this run cleanly
		runCancel()
	}()

	var fmtInfo [2]int
	select {
	case fmtInfo = <-formatReady:
	case <-wasapiDone:
		_ = udpConn.Close()
		_ = pr.Close()
		return
	case <-runCtx.Done():
		_ = udpConn.Close()
		_ = pr.Close()
		_ = pw.Close()
		<-wasapiDone
		return
	}

	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-probesize", "32",
		"-analyzeduration", "0",
		"-f", "s16le",
		"-ar", strconv.Itoa(fmtInfo[0]),
		"-ac", strconv.Itoa(fmtInfo[1]),
		"-i", "pipe:0",
		"-ar", "48000",
		"-ac", "2",
		"-c:a", "libopus",
		"-application", "lowdelay",
		"-frame_duration", "10",
		"-b:a", "128k",
		"-max_delay", "0",
		"-flush_packets", "1",
		"-payload_type", "111",
		"-f", "rtp",
		fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", rtpPort),
	}

	cmd := exec.CommandContext(runCtx, ffmpegPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | aboveNormalPriorityClass}
	cmd.Stdin = pr
	if err := cmd.Start(); err != nil {
		runCancel()
		_ = udpConn.Close()
		_ = pr.Close()
		_ = pw.Close()
		<-wasapiDone
		return
	}
	AssignChildProcess(cmd)

	ffmpegDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ffmpegDone)
		runCancel()
	}()

	// Immediate teardown watcher: unblocks udpConn.Read and pipes the instant runCtx cancels
	go func() {
		<-runCtx.Done()
		_ = udpConn.SetReadDeadline(time.Now())
		_ = udpConn.Close()
		_ = pr.Close()
		_ = pw.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	buf := make([]byte, 2048)
	cbs := make([]func(*rtp.Packet), 0, 2)
	for {
		n, err := udpConn.Read(buf)
		if err != nil {
			break
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf[:n]); err != nil {
			continue
		}

		// Snapshot subscriber list under lock (guarded by generation ID so stale runs never leak packets)
		b.mu.Lock()
		if b.gen != myGen || len(b.subs) == 0 {
			b.mu.Unlock()
			continue
		}
		cbs = cbs[:0]
		for _, cb := range b.subs {
			cbs = append(cbs, cb)
		}
		b.mu.Unlock()

		// Single subscriber consumes & normalizes pkt synchronously via WriteRTP before next Read.
		if len(cbs) == 1 {
			cbs[0](&pkt)
		} else {
			for _, cb := range cbs {
				cbsCopy := pkt.Clone()
				cb(cbsCopy)
			}
		}
	}

	runCancel()
	<-ffmpegDone
	<-wasapiDone
}
