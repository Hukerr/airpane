//go:build windows

package capture

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

// CaptureThumbnailJPEG grabs a single lightweight JPEG preview frame of a host display
// using DXGI Desktop Duplication (ddagrab) with gdigrab fallback, zero zombie processes.
func CaptureThumbnailJPEG(ctx context.Context, disp protocol.DisplayInfo, maxWidth int) ([]byte, error) {
	caps := DetectCapabilities()
	if caps.FFmpegPath == "" {
		return nil, fmt.Errorf("未检测到 ffmpeg.exe")
	}
	if maxWidth <= 0 || maxWidth > 1280 {
		maxWidth = 720
	}
	targetW := maxWidth
	if disp.Width > 0 && disp.Width < targetW {
		targetW = disp.Width
	}
	targetW &^= 1 // even width for yuvj420p
	if targetW < 64 {
		targetW = 640
	}

	var candidates [][]string

	// Candidate 1: Hardware DXGI Desktop Duplication (instant 1-frame capture, works cleanly with WDA_EXCLUDEFROMCAPTURE)
	if caps.HasDDAGrab && disp.AdapterIdx >= 0 && disp.OutputIdx >= 0 {
		fg := fmt.Sprintf(
			"ddagrab=output_idx=%d:framerate=15:dup_frames=1:draw_mouse=0,hwdownload,format=bgra,scale=%d:-2:flags=fast_bilinear,format=yuvj420p[out]",
			disp.OutputIdx, targetW,
		)
		candidates = append(candidates, []string{
			"-hide_banner", "-loglevel", "error",
			"-init_hw_device", fmt.Sprintf("d3d11va=dx:%d", disp.AdapterIdx),
			"-filter_hw_device", "dx",
			"-filter_complex", fg,
			"-map", "[out]",
			"-frames:v", "1",
			"-c:v", "mjpeg", "-q:v", "6",
			"-f", "image2pipe", "pipe:1",
		})
	}

	// Candidate 2: Universal GDI screen region grab fallback
	w, h := disp.Width, disp.Height
	if w <= 0 || h <= 0 {
		w, h = 1920, 1080
	}
	candidates = append(candidates, []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "gdigrab",
		"-framerate", "15",
		"-draw_mouse", "0",
		"-offset_x", fmt.Sprintf("%d", disp.X),
		"-offset_y", fmt.Sprintf("%d", disp.Y),
		"-video_size", fmt.Sprintf("%dx%d", w, h),
		"-i", "desktop",
		"-vf", fmt.Sprintf("scale=%d:-2:flags=fast_bilinear,format=yuvj420p", targetW),
		"-frames:v", "1",
		"-c:v", "mjpeg", "-q:v", "6",
		"-f", "image2pipe", "pipe:1",
	})

	var errs []string
	for idx, args := range candidates {
		tctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		cmd := exec.CommandContext(tctx, caps.FFmpegPath, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		if err := winapi.StartOrdinary(cmd); err != nil {
			cancel()
			errs = append(errs, fmt.Sprintf("cand%d start: %v", idx, err))
			continue
		}
		AssignChildProcess(cmd)
		waitErr := cmd.Wait()
		cancel()
		data := outBuf.Bytes()
		// Verify JPEG SOI header (0xFF 0xD8)
		if waitErr == nil && len(data) > 256 && data[0] == 0xFF && data[1] == 0xD8 {
			return data, nil
		}
		errs = append(errs, fmt.Sprintf("cand%d: %v (%s)", idx, waitErr, strings.TrimSpace(errBuf.String())))
	}
	return nil, fmt.Errorf("thumbnail capture failed: %s", strings.Join(errs, " | "))
}
