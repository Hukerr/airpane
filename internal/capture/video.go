//go:build windows

package capture

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pion/rtp"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// VideoPipeline captures a specific Windows monitor via DXGI Desktop Duplication (ddagrab)
// with hardware encoding auto-selected across NVIDIA NVENC, Intel QuickSync (QSV), AMD AMF,
// Windows MediaFoundation (MF), and hardened libx264 fallback.
type VideoPipeline struct {
	Display  protocol.DisplayInfo
	Config   protocol.StreamConfig
	OnPacket func(pkt *rtp.Packet)
	OnState  func(encoderLabel string, warning string)

	mu      sync.Mutex
	cancel  context.CancelFunc
	cmd     *exec.Cmd
	running bool
	stopped bool
}

func NewVideoPipeline(disp protocol.DisplayInfo, cfg protocol.StreamConfig, onPacket func(*rtp.Packet), onState func(string, string)) *VideoPipeline {
	if cfg.FPS <= 0 {
		cfg.FPS = 60
	}
	if cfg.FPS > 144 {
		cfg.FPS = 144
	}
	if cfg.BitrateKbps <= 0 {
		cfg.BitrateKbps = 25000
	}
	if cfg.BitrateKbps < 1000 {
		cfg.BitrateKbps = 1000
	}
	if cfg.BitrateKbps > 100000 {
		cfg.BitrateKbps = 100000
	}
	if cfg.Codec == "" {
		cfg.Codec = "h264"
	}
	if cfg.Profile != "game" && cfg.Profile != "remote" {
		cfg.Profile = "office"
	}
	return &VideoPipeline{
		Display:  disp,
		Config:   cfg,
		OnPacket: onPacket,
		OnState:  onState,
	}
}

type captureCandidate struct {
	label string
	args  []string
}

func (p *VideoPipeline) buildCandidates(caps Capabilities, rtpPort int) []captureCandidate {
	// Hard safety clamp against real monitor refresh rate & verified backend limits
	maxFPS, maxBR := caps.EffectiveLimits(p.Display)
	fps := min(p.Config.FPS, maxFPS)
	brKbps := min(p.Config.BitrateKbps, maxBR)

	isGame := p.Config.Profile == "game"
	isLowBandwidth := p.Config.Profile == "remote"
	isOffice := !isGame
	drawMouse := "0"
	if p.Config.DrawMouse != nil && *p.Config.DrawMouse {
		drawMouse = "1"
	}
	br := fmt.Sprintf("%dk", brKbps)
	// VBV rate-control budgets. No lookahead or B frames on the interactive path.
	// Let complex game frames use the full peak while simpler frames
	// leave headroom. Both hardware encoders need a target below maxrate.
	targetBR := fmt.Sprintf("%dk", brKbps*4/5)
	hwBufSize := fmt.Sprintf("%dk", max(brKbps/20, 1000))
	midHWBufSize := fmt.Sprintf("%dk", max(brKbps/16, 1200))
	swBufSize := fmt.Sprintf("%dk", max(brKbps/4, 3000))
	gop := strconv.Itoa(fps)
	if isLowBandwidth {
		gop = strconv.Itoa(max(fps*2, 60)) // 2s GOP balances Wi-Fi bandwidth savings with fast packet-loss recovery
	} else if isOffice {
		gop = strconv.Itoa(max(fps*5, 300)) // 5s GOP cuts idle IDR storms by 5x!
	}

	wantHEVC := strings.EqualFold(p.Config.Codec, "h265") || strings.EqualFold(p.Config.Codec, "hevc")
	modeTag := "游戏高刷"
	rcTag := "CBR"
	if isLowBandwidth {
		modeTag = "省流流畅"
		rcTag = "VBR"
	} else if isOffice {
		modeTag = "办公超清"
		rcTag = "VBR"
	}

	// Use the faster presets only for high pixel rates or the low-bandwidth mode.
	nvPreset, qsvPreset := "p3", "fast"
	if isLowBandwidth || int64(p.Display.Width)*int64(p.Display.Height)*int64(fps) > 2560*1440*60 {
		nvPreset, qsvPreset = "p1", "veryfast"
	}
	qsvName := "H.264 High QSV VBR"
	if wantHEVC {
		qsvName = "H.265 QSV VBR"
	}

	buildNVENC := func(codec, profile string, forceGPU0 bool) []string {
		args := []string{"-c:v", codec}
		if forceGPU0 {
			args = append(args, "-gpu", "0")
		}
		args = append(args,
			"-preset", nvPreset,
			"-tune", "ull",
			"-zerolatency", "1",
			"-delay", "0",
			"-dpb_size", "1",
			"-rc-lookahead", "0",
			"-surfaces", "4",
			"-profile:v", profile,
			"-bf", "0",
			"-g", gop,
			"-forced-idr", "1",
			"-colorspace", "bt709",
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-bsf:v", "dump_extra",
		)
		if isOffice {
			cq := "16"
			aqStr := "10"
			if isLowBandwidth {
				cq = "22"
				aqStr = "8"
			}
			args = append(args,
				"-spatial-aq", "1",
				"-rc", "vbr",
				"-cq", cq,
				"-b:v", "0",
				"-maxrate", br,
				"-bufsize", hwBufSize,
				"-aq-strength", aqStr,
			)
		} else {
			args = append(args,
				"-spatial-aq", "0",
				"-rc", "vbr",
				"-b:v", targetBR,
				"-maxrate", br,
				"-bufsize", fmt.Sprintf("%dk", max(1000, brKbps/10)),
			)
		}
		return args
	}

	buildQSV := func(isHEVC bool) []string {
		codec := "h264_qsv"
		profile := "high"
		if isHEVC {
			codec = "hevc_qsv"
			profile = "main"
		}
		scenario := "remotegaming"
		if isOffice {
			scenario = "displayremoting"
		}
		// FFmpeg can silently switch global_quality + maxrate to default
		// CQP. Use explicit VBR for both codecs, with extra room for the
		// first detailed office frame and no fixed-size padding on idle.
		vbv := max(1200, min(brKbps/8, 5000))
		if isOffice {
			vbv = max(1200, min(brKbps/4, 7500))
		}
		args := []string{
			"-c:v", codec,
			"-preset", qsvPreset,
			"-scenario", scenario,
			"-async_depth", "1",
			"-low_delay_brc", "0",
			"-mbbrc", "0",
			"-extbrc", "0",
			"-bf", "0",
			"-refs", "1",
			"-profile:v", profile,
			"-g", gop,
			"-forced_idr", "1",
			"-colorspace", "bt709",
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-bsf:v", "dump_extra",
		}
		if !isHEVC {
			args = append(args, "-look_ahead", "0", "-max_dec_frame_buffering", "1")
		}
		return append(args, "-b:v", targetBR, "-maxrate", br, "-bufsize", fmt.Sprintf("%dk", vbv))
	}

	buildAMF := func(isHEVC bool) []string {
		codec := "h264_amf"
		if isHEVC {
			codec = "hevc_amf"
		}
		args := []string{
			"-c:v", codec,
			"-usage", "ultralowlatency",
			"-quality", "speed",
			"-bf", "0",
			"-g", gop,
			"-b:v", br,
			"-maxrate", br,
			"-bufsize", midHWBufSize,
			"-colorspace", "bt709",
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-bsf:v", "dump_extra",
		}
		if !isHEVC {
			args = append(args, "-profile:v", "high")
		}
		return args
	}

	buildMF := func(isHEVC bool) []string {
		codec := "h264_mf"
		if isHEVC {
			codec = "hevc_mf"
		}
		return []string{
			"-c:v", codec,
			"-scenario", "display_remoting",
			"-rate_control", "cbr",
			"-b:v", br,
			"-g", gop,
			"-bf", "0",
			"-bsf:v", "dump_extra",
		}
	}

	x264CRF := "21"
	if isLowBandwidth {
		x264CRF = "24"
	}
	// Hardened libx264 fallback: dump_extra + high profile + sliced-threads=0 + safe VBV buffer
	// so software fallback NEVER triggers VBV underflow (QP=51 grey screen) or missing SPS/PPS!
	x264Args := []string{
		"-c:v", "libx264",
		"-preset", "ultrafast",
		"-tune", "zerolatency",
		"-profile:v", "high",
		"-bf", "0",
		"-refs", "1",
		"-crf", x264CRF,
		"-maxrate", br,
		"-bufsize", swBufSize,
		"-g", gop,
		"-colorspace", "bt709",
		"-color_primaries", "bt709",
		"-color_trc", "bt709",
		"-x264-params", "repeat-headers=1:sliced-threads=0",
		"-bsf:v", "dump_extra",
	}

	// Select primary verified hardware encoder matching the negotiated codec (H.265 vs H.264)
	var (
		encBackend      string // "nvenc" | "qsv" | "amf" | "mf" | "x264"
		encName         string
		payloadType     string
		encArgsZeroCopy []string
		encArgsCPU      []string
	)
	if wantHEVC {
		payloadType = "98"
		switch {
		case caps.HasNVENCHEVC:
			encBackend = "nvenc"
			encName = "H.265 NVENC VBR"
			encArgsZeroCopy = buildNVENC("hevc_nvenc", "main", false)
			encArgsCPU = buildNVENC("hevc_nvenc", "main", true)
		case caps.HasQSVHEVC:
			encBackend = "qsv"
			encName = qsvName
			encArgsCPU = buildQSV(true)
		case caps.HasAMFHEVC:
			encBackend = "amf"
			encName = fmt.Sprintf("H.265 AMF %s", rcTag)
			encArgsCPU = buildAMF(true)
		case caps.HasMFHEVC:
			encBackend = "mf"
			encName = "H.265 MF 硬编"
			encArgsCPU = buildMF(true)
		}
	} else {
		payloadType = "96"
		switch {
		case caps.HasNVENC:
			encBackend = "nvenc"
			encName = "H.264 High NVENC VBR"
			encArgsZeroCopy = buildNVENC("h264_nvenc", "high", false)
			encArgsCPU = buildNVENC("h264_nvenc", "high", true)
		case caps.HasQSV:
			encBackend = "qsv"
			encName = qsvName
			encArgsCPU = buildQSV(false)
		case caps.HasAMF:
			encBackend = "amf"
			encName = fmt.Sprintf("H.264 High AMF %s", rcTag)
			encArgsCPU = buildAMF(false)
		case caps.HasMF:
			encBackend = "mf"
			encName = "H.264 MF 硬编"
			encArgsCPU = buildMF(false)
		default:
			encBackend = "x264"
			encName = "libx264 软编"
			encArgsCPU = x264Args
		}
	}

	rtpOutArgs := []string{
		"-max_delay", "0",
		"-flush_packets", "1",
		"-payload_type", payloadType,
		"-f", "rtp",
		fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", rtpPort),
	}

	scaleBT709 := ",scale=out_color_matrix=bt709"
	hasDownscale := p.Config.MaxHeight > 0 && p.Display.Height > p.Config.MaxHeight
	scaledW, scaledH := 0, 0
	if hasDownscale {
		mh := p.Config.MaxHeight - (p.Config.MaxHeight % 2)
		scaledH = max(mh, 2)
		if p.Display.Height > 0 && p.Display.Width > 0 {
			scaledW = max(((p.Display.Width*scaledH)/p.Display.Height)&^1, 2)
		}
		filter := "bicubic"
		if isLowBandwidth || encBackend == "x264" {
			filter = "fast_bilinear"
		}
		scaleBT709 = fmt.Sprintf(",scale=-2:%d:flags=%s:out_color_matrix=bt709", scaledH, filter)
	}

	// Office mode uses dup_frames=0 + passthrough -> ZERO frames captured/encoded on static screens!
	// For hardware encoders on 60Hz monitors, polling ddagrab at 2x refresh cuts phase-miss delay in half.
	dupFlag := "1"
	ddaRate := fps
	var fpsModeArgs []string
	if isOffice {
		dupFlag = "0"
		fpsModeArgs = []string{"-fps_mode", "passthrough"}
		if encBackend != "x264" && p.Display.RefreshRate > 0 && p.Display.RefreshRate <= fps {
			ddaRate = min(fps*2, 120)
		}
	}

	var list []captureCandidate

	// Candidate 1: DXGI Desktop Duplication (ddagrab) on the exact GPU owning this monitor
	if len(encArgsCPU) > 0 && caps.HasDDAGrab && p.Config.CaptureMode != "gdigrab" && p.Display.AdapterIdx >= 0 && p.Display.OutputIdx >= 0 {
		lowAdapter := strings.ToLower(p.Display.AdapterName)
		isNvidiaAdapter := strings.Contains(lowAdapter, "nvidia")
		isIntelAdapter := strings.Contains(lowAdapter, "intel")

		// On a hybrid PC, prefer the monitor's own GPU only if it can honor
		// the negotiated stream. NVENC remains the fallback if hwmap fails.
		qsvCodec := caps.HasQSV
		if wantHEVC {
			qsvCodec = caps.HasQSVHEVC
		}
		qsvFPS, qsvBR := (Capabilities{HasQSV: true}).EffectiveLimits(p.Display)
		directQSV := isIntelAdapter && caps.HasVPPQSV && qsvCodec &&
			(encBackend == "qsv" || (encBackend == "nvenc" && fps <= qsvFPS && brKbps <= qsvBR))

		// DDA can wait half a poll interval for a desktop change. Poll more
		// often on zero-copy paths, discard extra surfaces before GPU work,
		// and keep the encoder and RTP clock at the negotiated frame rate.
		gpuRate, cadence, gpuTiming := ddaRate, "", fpsModeArgs
		pixels := p.Display.Width * p.Display.Height
		if isGame && (pixels <= 2560*1440 || (isNvidiaAdapter && encBackend == "nvenc" && pixels <= 3840*2160)) {
			gpuRate = min(fps*4, 240)
			cadence = fmt.Sprintf(",select='isnan(prev_selected_t)+gt(floor(t*%d),floor(prev_selected_t*%d))'", fps, fps)
			gpuTiming = []string{"-r", strconv.Itoa(fps), "-fps_mode", "cfr"}
		}

		// Fast zero-copy path A: NVIDIA monitor + NVENC (native OR GPU scale_d3d11 downscale -> 100% VRAM!)
		if encBackend == "nvenc" && len(encArgsZeroCopy) > 0 && isNvidiaAdapter && (!hasDownscale || (caps.HasScaleD3D11 && scaledW > 0 && scaledH > 0)) {
			scaleFilter := ""
			if hasDownscale {
				scaleFilter = fmt.Sprintf(",scale_d3d11=width=%d:height=%d:format=nv12", scaledW, scaledH)
			}
			fc := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=%s:dup_frames=%s%s[out]",
				p.Display.OutputIdx, gpuRate, drawMouse, dupFlag, cadence+scaleFilter)
			args := []string{
				"-hide_banner", "-loglevel", "warning",
				"-fflags", "nobuffer", "-flags", "low_delay",
				"-init_hw_device", fmt.Sprintf("d3d11va=dx:%d", p.Display.AdapterIdx),
				"-filter_hw_device", "dx",
				"-filter_complex", fc,
				"-map", "[out]",
			}
			args = append(args, gpuTiming...)
			args = append(args, encArgsZeroCopy...)
			args = append(args, rtpOutArgs...)
			grabTag := "DXGI 零拷贝"
			if isOffice {
				grabTag = "DXGI 按需"
			}
			list = append(list, captureCandidate{
				label: fmt.Sprintf("%s · %s · %s", modeTag, grabTag, encName),
				args:  args,
			})
		}

		// Intel D3D11 -> QSV uses the same adapter for capture, color
		// conversion, optional scaling, and encoding.
		if directQSV {
			vppArgs := "format=nv12:out_color_matrix=bt709:async_depth=1:out_range=limited"
			if hasDownscale && scaledW > 0 && scaledH > 0 {
				vppArgs = fmt.Sprintf("w=%d:h=%d:%s", scaledW, scaledH, vppArgs)
			}
			fc := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=%s:dup_frames=%s%s,hwmap=derive_device=qsv:extra_hw_frames=16,format=qsv,vpp_qsv=%s[out]",
				p.Display.OutputIdx, gpuRate, drawMouse, dupFlag, cadence, vppArgs)
			args := []string{
				"-hide_banner", "-loglevel", "warning",
				"-fflags", "nobuffer", "-flags", "low_delay",
				"-init_hw_device", fmt.Sprintf("d3d11va=dx:%d", p.Display.AdapterIdx),
				"-init_hw_device", "qsv=qs@dx",
				"-filter_hw_device", "dx",
				"-filter_complex", fc,
				"-map", "[out]",
			}
			args = append(args, gpuTiming...)
			args = append(args, buildQSV(wantHEVC)...)
			args = append(args, rtpOutArgs...)
			grabTag := "DXGI 零拷贝"
			if isOffice {
				grabTag = "DXGI 按需零拷贝"
			}
			list = append(list, captureCandidate{
				label: fmt.Sprintf("%s · %s(Intel) · %s", modeTag, grabTag, qsvName),
				args:  args,
			})
		}

		// Cross-GPU / Intel QSV / AMD AMF / MF / scaled DXGI path
		fc := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=%s:dup_frames=%s,hwdownload,format=bgra%s,format=nv12[out]",
			p.Display.OutputIdx, ddaRate, drawMouse, dupFlag, scaleBT709)
		args := []string{
			"-hide_banner", "-loglevel", "warning",
			"-fflags", "nobuffer", "-flags", "low_delay",
			"-init_hw_device", fmt.Sprintf("d3d11va=dx:%d", p.Display.AdapterIdx),
		}
		if encBackend == "nvenc" {
			// Explicitly attach CUDA GPU 0 so NVENC never tries to open on Intel D3D11 adapter 1!
			args = append(args, "-init_hw_device", "cuda=cu:0")
		}
		args = append(args,
			"-filter_hw_device", "dx",
			"-filter_complex", fc,
			"-map", "[out]",
		)
		args = append(args, fpsModeArgs...)
		args = append(args, encArgsCPU...)
		args = append(args, rtpOutArgs...)
		list = append(list, captureCandidate{
			label: fmt.Sprintf("%s · DXGI(%s) · %s", modeTag, shortGPU(p.Display.AdapterName), encName),
			args:  args,
		})
	}

	// Candidate 2: GDI exact monitor region + primary encoder
	w := p.Display.Width - (p.Display.Width % 2)
	h := p.Display.Height - (p.Display.Height % 2)
	gdiVF := strings.TrimPrefix(scaleBT709, ",") + ",format=nv12"
	if len(encArgsCPU) > 0 {
		gdiArgs := []string{
			"-hide_banner", "-loglevel", "warning",
			"-fflags", "nobuffer", "-flags", "low_delay",
			"-probesize", "32", "-analyzeduration", "0",
			"-f", "gdigrab",
			"-framerate", strconv.Itoa(fps),
			"-draw_mouse", drawMouse,
			"-offset_x", strconv.Itoa(p.Display.X),
			"-offset_y", strconv.Itoa(p.Display.Y),
			"-video_size", fmt.Sprintf("%dx%d", w, h),
			"-i", "desktop",
			"-vf", gdiVF,
		}
		gdiArgs = append(gdiArgs, encArgsCPU...)
		gdiArgs = append(gdiArgs, rtpOutArgs...)
		list = append(list, captureCandidate{
			label: fmt.Sprintf("%s · GDI · %s", modeTag, encName),
			args:  gdiArgs,
		})
	}

	// Candidate 3: Secondary conservative HEVC fallback (MediaFoundation) if primary QSV/AMF HEVC fails at runtime
	if wantHEVC && encBackend != "mf" && caps.HasMFHEVC {
		mfHevcArgs := []string{
			"-c:v", "hevc_mf",
			"-rate_control", "cbr",
			"-b:v", fmt.Sprintf("%dk", brKbps),
			"-g", gop,
			"-bf", "0",
		}
		mfGdi := []string{
			"-hide_banner", "-loglevel", "warning",
			"-fflags", "nobuffer", "-flags", "low_delay",
			"-probesize", "32", "-analyzeduration", "0",
			"-f", "gdigrab",
			"-framerate", strconv.Itoa(fps),
			"-draw_mouse", drawMouse,
			"-offset_x", strconv.Itoa(p.Display.X),
			"-offset_y", strconv.Itoa(p.Display.Y),
			"-video_size", fmt.Sprintf("%dx%d", w, h),
			"-i", "desktop",
			"-vf", gdiVF,
		}
		mfGdi = append(mfGdi, mfHevcArgs...)
		mfGdi = append(mfGdi, rtpOutArgs...)
		list = append(list, captureCandidate{
			label: fmt.Sprintf("%s · GDI · hevc_mf 备选", modeTag),
			args:  mfGdi,
		})
	}

	// Candidate 4: Hardened DXGI / GDI + libx264 software fallback (only when H.264 is negotiated and not already x264)
	if !wantHEVC && encBackend != "x264" && caps.HasX264 {
		if caps.HasDDAGrab && p.Config.CaptureMode != "gdigrab" && p.Display.AdapterIdx >= 0 && p.Display.OutputIdx >= 0 {
			fc := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=%s:dup_frames=%s,hwdownload,format=bgra%s,format=nv12[out]",
				p.Display.OutputIdx, fps, drawMouse, dupFlag, scaleBT709)
			dxSW := []string{
				"-hide_banner", "-loglevel", "warning",
				"-fflags", "nobuffer", "-flags", "low_delay",
				"-init_hw_device", fmt.Sprintf("d3d11va=dx:%d", p.Display.AdapterIdx),
				"-filter_hw_device", "dx",
				"-filter_complex", fc,
				"-map", "[out]",
			}
			dxSW = append(dxSW, fpsModeArgs...)
			dxSW = append(dxSW, x264Args...)
			dxSW = append(dxSW, rtpOutArgs...)
			list = append(list, captureCandidate{
				label: "DXGI · libx264 软编兜底",
				args:  dxSW,
			})
		}

		swArgs := []string{
			"-hide_banner", "-loglevel", "warning",
			"-fflags", "nobuffer", "-flags", "low_delay",
			"-probesize", "32", "-analyzeduration", "0",
			"-f", "gdigrab",
			"-framerate", strconv.Itoa(fps),
			"-draw_mouse", drawMouse,
			"-offset_x", strconv.Itoa(p.Display.X),
			"-offset_y", strconv.Itoa(p.Display.Y),
			"-video_size", fmt.Sprintf("%dx%d", w, h),
			"-i", "desktop",
			"-vf", gdiVF,
		}
		swArgs = append(swArgs, x264Args...)
		swArgs = append(swArgs, rtpOutArgs...)
		list = append(list, captureCandidate{
			label: "GDI · libx264 软编兜底",
			args:  swArgs,
		})
	}

	return list
}

func shortGPU(name string) string {
	low := strings.ToLower(name)
	switch {
	case strings.Contains(low, "nvidia"):
		return "NVIDIA"
	case strings.Contains(low, "intel"):
		return "Intel"
	case strings.Contains(low, "amd") || strings.Contains(low, "radeon"):
		return "AMD"
	default:
		return "GPU"
	}
}

// Start launches the ultra-low-latency direct-RTP capture/encode pipeline.
func (p *VideoPipeline) Start(parentCtx context.Context) error {
	caps := DetectCapabilities()
	if caps.FFmpegPath == "" {
		return errors.New("未找到 ffmpeg.exe，请将 ffmpeg.exe 放到程序同目录或配置到系统 PATH")
	}

	p.mu.Lock()
	if p.stopped || p.running {
		p.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parentCtx)
	p.cancel = cancel
	p.running = true
	p.mu.Unlock()

	go func() {
		defer func() {
			p.mu.Lock()
			p.running = false
			p.mu.Unlock()
		}()

		udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			if p.OnState != nil {
				p.OnState("启动失败", err.Error())
			}
			return
		}
		_ = udpConn.SetReadBuffer(4 * 1024 * 1024)
		defer udpConn.Close()

		rtpPort := udpConn.LocalAddr().(*net.UDPAddr).Port
		candidates := p.buildCandidates(caps, rtpPort)

		// Self-healing supervisor loop: recovers automatically from fullscreen game mode switches,
		// UAC secure desktop prompts, or temporary Win+L lock/unlock without ever giving up permanently!
		for ctx.Err() == nil {
			var lastErr string
			for idx := 0; idx < len(candidates); {
				if ctx.Err() != nil {
					return
				}
				cand := candidates[idx]
				emitted, errMsg := p.runCandidate(ctx, caps.FFmpegPath, udpConn, cand)
				if ctx.Err() != nil {
					return
				}
				if emitted {
					// Candidate WAS working and likely exited due to fullscreen game mode change / UAC.
					// Retry the SAME fast candidate instead of prematurely downgrading to GDI!
					lastErr = errMsg
					select {
					case <-ctx.Done():
						return
					case <-time.After(350 * time.Millisecond):
					}
					continue
				}
				lastErr = errMsg
				idx++
				if idx < len(candidates) && p.OnState != nil {
					p.OnState(cand.label, fmt.Sprintf("%s 启动失败，自动切换备选引擎...", cand.label))
				}
			}
			if ctx.Err() != nil {
				return
			}
			if p.OnState != nil {
				p.OnState("等待桌面恢复", "主机可能处于锁屏或 UAC 安全桌面，恢复正常桌面后将自动重连画面："+lastErr)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()

	return nil
}

func (p *VideoPipeline) runCandidate(ctx context.Context, ffmpegPath string, udpConn *net.UDPConn, cand captureCandidate) (bool, string) {
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	cmd := exec.CommandContext(runCtx, ffmpegPath, cand.args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | aboveNormalPriorityClass}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return false, err.Error()
	}
	// Clear any prior deadline BEFORE launching cmd and watcher goroutines so a fast FFmpeg
	// exit can NEVER race with SetReadDeadline(time.Time{}) and deadlock udpConn.Read forever!
	_ = udpConn.SetReadDeadline(time.Time{})

	if err := winapi.StartOrdinary(cmd); err != nil {
		return false, err.Error()
	}
	AssignChildProcess(cmd)

	p.mu.Lock()
	p.cmd = cmd
	alreadyStopped := p.stopped
	p.mu.Unlock()
	if alreadyStopped {
		_ = cmd.Process.Kill()
	}

	var errLines []string
	var errMu sync.Mutex
	stderrDone := make(chan struct{})
	procDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" {
				errMu.Lock()
				if len(errLines) > 8 {
					errLines = errLines[1:]
				}
				errLines = append(errLines, line)
				errMu.Unlock()
			}
		}
	}()
	go func() {
		// Drain stderr pipe BEFORE cmd.Wait() per Go os/exec StderrPipe contract!
		<-stderrDone
		_ = cmd.Wait()
		close(procDone)
		_ = udpConn.SetReadDeadline(time.Now())
	}()
	// Immediately unblock udpConn.Read on context cancel so Stop()/switch_display returns in < 5ms
	go func() {
		select {
		case <-runCtx.Done():
			_ = udpConn.SetReadDeadline(time.Now())
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		case <-procDone:
		}
	}()

	emittedFirst := false
	firstPacketDeadline := time.Now().Add(4 * time.Second)
	buf := make([]byte, 2048)
	var pkt rtp.Packet
	_ = udpConn.SetReadDeadline(time.Now().Add(280 * time.Millisecond))

	for {
		select {
		case <-procDone:
			goto doneRead
		case <-runCtx.Done():
			goto doneRead
		default:
		}
		n, err := udpConn.Read(buf)
		if err != nil {
			select {
			case <-procDone:
				goto doneRead
			case <-runCtx.Done():
				goto doneRead
			default:
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					// A hung encoder can stay alive without delivering a single RTP packet.
					// Refresh the deadline only after an actual timeout, instead of touching
					// the netpoller timer heap for every packet in a live stream.
					if !emittedFirst && time.Now().After(firstPacketDeadline) {
						goto doneRead
					}
					_ = udpConn.SetReadDeadline(time.Now().Add(280 * time.Millisecond))
					continue
				}
				goto doneRead
			}
		}

		pkt = rtp.Packet{}
		if err := pkt.Unmarshal(buf[:n]); err != nil {
			continue
		}
		if !emittedFirst {
			emittedFirst = true
			// Once the encoder has produced a packet, let the read block indefinitely.
			// Process exit and context cancellation still wake it through procDone and
			// the teardown watcher, while the pre-first-packet watchdog stays bounded.
			_ = udpConn.SetReadDeadline(time.Time{})
			if p.OnState != nil {
				p.OnState(cand.label, "")
			}
		}
		if p.OnPacket != nil {
			p.OnPacket(&pkt)
		}
	}
doneRead:

	runCancel()
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	<-procDone
	_ = udpConn.SetReadDeadline(time.Time{})

	errMu.Lock()
	msg := strings.Join(errLines, " | ")
	errMu.Unlock()
	return emittedFirst, msg
}

// Stop terminates the running FFmpeg capture/encode process cleanly.
func (p *VideoPipeline) Stop() {
	p.mu.Lock()
	p.stopped = true
	cancel := p.cancel
	cmd := p.cmd
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
