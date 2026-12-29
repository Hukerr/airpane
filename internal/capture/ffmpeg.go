//go:build windows

package capture

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

const (
	createNoWindow           = 0x08000000
	aboveNormalPriorityClass = 0x00008000
)

var (
	jobOnce   sync.Once
	sharedJob *winapi.ProcessJob
)

// AssignChildProcess binds a spawned child command (e.g. ffmpeg.exe) to a Win32
// KILL_ON_JOB_CLOSE Job Object so zero orphan processes can survive if the host exits.
func AssignChildProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	jobOnce.Do(func() {
		sharedJob = winapi.NewKillOnCloseJob()
	})
	if sharedJob != nil {
		sharedJob.AssignPID(cmd.Process.Pid)
	}
}

// Capabilities lists REAL hardware-verified FFmpeg encoders & capture filters on the host machine.
// Unlike grepping `ffmpeg -encoders` (which falsely reports NVENC on Intel-only PCs!), every
// hardware encoder flag here is verified by an actual 1-frame dummy hardware encode probe!
type Capabilities struct {
	FFmpegPath    string
	HasDDAGrab    bool
	HasVPPQSV     bool
	HasScaleD3D11 bool

	HasNVENC     bool
	HasNVENCHEVC bool
	HasQSV       bool
	HasQSVHEVC   bool
	HasAMF       bool
	HasAMFHEVC   bool
	HasMF        bool
	HasMFHEVC    bool
	HasX264      bool
	HasOpus      bool

	// Aggregate convenience fields
	HasHEVC  bool
	Encoders []string
}

// BestBackend selects the highest-tier verified encoder backend for this host.
func (c Capabilities) BestBackend() string {
	switch {
	case c.HasNVENC || c.HasNVENCHEVC:
		return "nvenc"
	case c.HasQSV || c.HasQSVHEVC:
		return "qsv"
	case c.HasAMF || c.HasAMFHEVC:
		return "amf"
	case c.HasMF || c.HasMFHEVC:
		return "mf"
	default:
		return "x264"
	}
}

// ToProtocol converts internal capabilities into the wire DTO sent to clients and the dashboard.
func (c Capabilities) ToProtocol() protocol.HostCapabilities {
	backend := c.BestBackend()
	out := protocol.HostCapabilities{
		Backend: backend,
		HasH264: c.HasNVENC || c.HasQSV || c.HasAMF || c.HasMF || c.HasX264,
		HasHEVC: c.HasHEVC,
	}
	switch backend {
	case "nvenc":
		out.BackendLabel = "NVIDIA NVENC 硬编"
		out.HasHardwareEnc = true
		out.MaxFPSCap = 144
		out.MaxBitrateKbps = 100000
	case "qsv":
		out.BackendLabel = "Intel QuickSync 硬编"
		out.HasHardwareEnc = true
		out.MaxFPSCap = 120
		out.MaxBitrateKbps = 50000
	case "amf":
		out.BackendLabel = "AMD AMF 硬编"
		out.HasHardwareEnc = true
		out.MaxFPSCap = 120
		out.MaxBitrateKbps = 50000
	case "mf":
		out.BackendLabel = "MediaFoundation 硬编"
		out.HasHardwareEnc = true
		out.MaxFPSCap = 60
		out.MaxBitrateKbps = 30000
	default:
		out.BackendLabel = "CPU 软编 (无硬件加速)"
		out.HasHardwareEnc = false
		out.MaxFPSCap = 60
		out.MaxBitrateKbps = 25000
	}
	return out
}

// EffectiveLimits computes the safe physical FPS and bitrate ceilings for a specific monitor
// given both its real Windows refresh rate and the host's verified encoder tier.
func (c Capabilities) EffectiveLimits(disp protocol.DisplayInfo) (maxFPS int, maxBitrateKbps int) {
	hc := c.ToProtocol()
	monHz := disp.RefreshRate
	if monHz <= 0 {
		monHz = 60
	}
	maxFPS = min(monHz, hc.MaxFPSCap)
	maxBitrateKbps = hc.MaxBitrateKbps

	is4K := disp.Width >= 3000 || disp.Height >= 1800
	switch hc.Backend {
	case "qsv", "amf":
		if is4K {
			maxFPS = min(maxFPS, 60)
		}
	case "x264":
		if is4K {
			maxFPS = min(maxFPS, 30)
			maxBitrateKbps = min(maxBitrateKbps, 20000)
		} else {
			maxFPS = min(maxFPS, 60)
		}
	}
	if maxFPS < 30 {
		maxFPS = 30
	}
	return maxFPS, maxBitrateKbps
}

var (
	capsMu     sync.Mutex
	capsProbed bool
	capsVal    Capabilities
)

// FindFFmpeg locates ffmpeg.exe next to the current binary, on PATH, or in common Windows folders.
func FindFFmpeg() string {
	if exe, err := os.Executable(); err == nil {
		local := filepath.Join(filepath.Dir(exe), "ffmpeg.exe")
		if _, err := os.Stat(local); err == nil {
			return local
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	for _, cand := range []string{
		managedEncoderPath(),
		`C:\ffmpeg\bin\ffmpeg.exe`,
		`C:\Program Files\ffmpeg\bin\ffmpeg.exe`,
		`C:\Tools\ffmpeg\bin\ffmpeg.exe`,
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// probeHardwareEncoder runs a fast 1-frame 256x256 dummy encode to verify whether a hardware
// encoder actually initializes on this PC's GPU (eliminates false positives from `ffmpeg -encoders`).
func probeHardwareEncoder(ffmpegPath, enc string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=256x256:r=30:d=0.04",
		"-frames:v", "1",
		"-pix_fmt", "nv12",
		"-c:v", enc,
		"-f", "null", "-",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := winapi.StartOrdinary(cmd); err != nil {
		return false
	}
	AssignChildProcess(cmd)
	return cmd.Wait() == nil
}

func runBoundedOutput(ffmpegPath string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := winapi.StartOrdinary(cmd); err != nil {
		return "", err
	}
	err := cmd.Wait()
	return out.String(), err
}

// CachedCapabilities never waits for a hardware probe on the dashboard path.
func CachedCapabilities() (Capabilities, bool) {
	if !capsMu.TryLock() {
		return Capabilities{}, false
	}
	defer capsMu.Unlock()
	return capsVal, capsProbed
}

// DetectCapabilities shares the first hardware probe with concurrent callers.
func DetectCapabilities() Capabilities {
	capsMu.Lock()
	defer capsMu.Unlock()
	if capsProbed {
		return capsVal
	}
	return probeCapabilitiesLocked()
}

// ReprobeCapabilities forces a fresh check after installing FFmpeg or changing drivers.
func ReprobeCapabilities() Capabilities {
	capsMu.Lock()
	defer capsMu.Unlock()
	return probeCapabilitiesLocked()
}

func probeCapabilitiesLocked() Capabilities {
	var c Capabilities
	p := FindFFmpeg()
	c.FFmpegPath = p
	if p == "" {
		capsVal = c
		capsProbed = true
		return c
	}

	var encText string
	if out, err := runBoundedOutput(p, 5*time.Second, "-hide_banner", "-encoders"); err == nil {
		encText = out
		c.HasX264 = strings.Contains(encText, "libx264")
		c.HasOpus = strings.Contains(encText, "libopus")
	}
	if out, err := runBoundedOutput(p, 5*time.Second, "-hide_banner", "-filters"); err == nil {
		c.HasDDAGrab = strings.Contains(out, "ddagrab")
		c.HasVPPQSV = strings.Contains(out, "vpp_qsv")
		c.HasScaleD3D11 = strings.Contains(out, "scale_d3d11")
	}

	// Enumerate ALL DXGI adapters (including Optimus discrete GPUs with no attached monitor!)
	hasNvidiaGPU, hasAmdGPU, hasIntelGPU := false, false, false
	adapterNames := winapi.EnumAllDXGIAdapterNames()
	if len(adapterNames) == 0 {
		if disps, err := winapi.EnumDisplays(); err == nil {
			for _, d := range disps {
				if d.AdapterName != "" {
					adapterNames = append(adapterNames, d.AdapterName)
				}
			}
		}
	}
	for _, name := range adapterNames {
		low := strings.ToLower(name)
		if strings.Contains(low, "nvidia") {
			hasNvidiaGPU = true
		}
		if strings.Contains(low, "amd") || strings.Contains(low, "radeon") {
			hasAmdGPU = true
		}
		if strings.Contains(low, "intel") {
			hasIntelGPU = true
		}
	}
	if !hasNvidiaGPU && !hasAmdGPU && !hasIntelGPU {
		hasNvidiaGPU, hasAmdGPU, hasIntelGPU = true, true, true
	}

	// Single fast parallel batch across present GPU vendors + MediaFoundation (~300-700ms total!)
	var wg sync.WaitGroup
	var nv264, nv265, amf264, amf265, qsv264, qsv265, mf264, mf265 bool
	runProbe := func(name string, dst *bool) {
		if !strings.Contains(encText, name) {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			*dst = probeHardwareEncoder(p, name)
		}()
	}
	if hasNvidiaGPU {
		runProbe("h264_nvenc", &nv264)
		runProbe("hevc_nvenc", &nv265)
	}
	if hasAmdGPU {
		runProbe("h264_amf", &amf264)
		runProbe("hevc_amf", &amf265)
	}
	// A laptop or a second display may scan out on Intel even if NVENC is
	// available. Verify QSV for the D3D11 mapping path in the same batch.
	probeQSV := hasIntelGPU && (!hasNvidiaGPU || c.HasDDAGrab && c.HasVPPQSV)
	if probeQSV {
		runProbe("h264_qsv", &qsv264)
		runProbe("hevc_qsv", &qsv265)
	}
	if !hasNvidiaGPU {
		runProbe("h264_mf", &mf264)
		runProbe("hevc_mf", &mf265)
	}
	wg.Wait()

	c.HasNVENC = nv264
	c.HasNVENCHEVC = nv265
	c.HasAMF = amf264
	c.HasAMFHEVC = amf265
	c.HasQSV = qsv264
	c.HasQSVHEVC = qsv265
	c.HasMF = mf264
	c.HasMFHEVC = mf265

	if hasNvidiaGPU && !c.HasNVENC && !c.HasNVENCHEVC {
		if hasIntelGPU && !probeQSV {
			runProbe("h264_qsv", &qsv264)
			runProbe("hevc_qsv", &qsv265)
		}
		runProbe("h264_mf", &mf264)
		runProbe("hevc_mf", &mf265)
		wg.Wait()
		c.HasQSV = qsv264
		c.HasQSVHEVC = qsv265
		c.HasMF = mf264
		c.HasMFHEVC = mf265
	}

	if c.HasNVENC {
		c.Encoders = append(c.Encoders, "h264_nvenc")
	}
	if c.HasNVENCHEVC {
		c.Encoders = append(c.Encoders, "hevc_nvenc")
	}
	if c.HasQSV {
		c.Encoders = append(c.Encoders, "h264_qsv")
	}
	if c.HasQSVHEVC {
		c.Encoders = append(c.Encoders, "hevc_qsv")
	}
	if c.HasAMF {
		c.Encoders = append(c.Encoders, "h264_amf")
	}
	if c.HasAMFHEVC {
		c.Encoders = append(c.Encoders, "hevc_amf")
	}
	if c.HasMF {
		c.Encoders = append(c.Encoders, "h264_mf")
	}
	if c.HasMFHEVC {
		c.Encoders = append(c.Encoders, "hevc_mf")
	}
	if c.HasX264 {
		c.Encoders = append(c.Encoders, "libx264")
	}

	c.HasHEVC = c.HasNVENCHEVC || c.HasQSVHEVC || c.HasAMFHEVC || c.HasMFHEVC
	capsVal = c
	capsProbed = true
	return c
}
