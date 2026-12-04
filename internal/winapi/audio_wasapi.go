//go:build windows

package winapi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"runtime"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
)

// WASAPIFormat describes the native mix format captured from Windows system audio.
type WASAPIFormat struct {
	SampleRate int
	Channels   int
	IsFloat32  bool
	BitsPerSmp int
}

// CaptureWASAPILoopback captures live Windows system output audio (WASAPI Loopback)
// and continuously writes normalized 48000Hz stereo s16le (or native f32le -> converted s16le)
// PCM frames to dst. During Windows silence it emits zero PCM frames every 10ms so downstream
// Opus/WebRTC encoders never stall or drift.
func CaptureWASAPILoopback(ctx context.Context, onFormat func(sampleRate, channels int), dst io.Writer) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		errCh <- runWASAPILoopback(ctx, onFormat, dst)
	}()
	return <-errCh
}

func runWASAPILoopback(ctx context.Context, onFormat func(sampleRate, channels int), dst io.Writer) error {
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		// S_FALSE (1) or RPC_E_CHANGED_MODE can happen if COM was already initialized on this thread
		if oleErr, ok := err.(*ole.OleError); !ok || (oleErr.Code() != 1 && oleErr.Code() != 0x80010106) {
			return fmt.Errorf("CoInitializeEx: %w", err)
		}
	}
	defer ole.CoUninitialize()

	var mmde *wca.IMMDeviceEnumerator
	if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
		return fmt.Errorf("CoCreateInstance IMMDeviceEnumerator: %w", err)
	}
	defer mmde.Release()

	var mmd *wca.IMMDevice
	if err := mmde.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &mmd); err != nil {
		return fmt.Errorf("GetDefaultAudioEndpoint: %w", err)
	}
	defer mmd.Release()

	var ac *wca.IAudioClient
	if err := mmd.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return fmt.Errorf("Activate IAudioClient: %w", err)
	}
	defer ac.Release()

	var wfx *wca.WAVEFORMATEX
	if err := ac.GetMixFormat(&wfx); err != nil {
		return fmt.Errorf("GetMixFormat: %w", err)
	}
	defer ole.CoTaskMemFree(uintptr(unsafe.Pointer(wfx)))

	sampleRate := int(wfx.NSamplesPerSec)
	channels := int(wfx.NChannels)
	bits := int(wfx.WBitsPerSample)
	blockAlign := int(wfx.NBlockAlign)
	// Inspect WAVEFORMATEX.WFormatTag + WAVEFORMATEXTENSIBLE.SubFormat (C offset 24) to distinguish
	// IEEE float32 vs 32-bit/24-bit/16-bit integer PCM (prevents static on 32-bit int USB DACs!).
	const (
		waveFormatPCM        = 1
		waveFormatIEEEFloat  = 3
		waveFormatExtensible = 0xFFFE
	)
	isFloat32 := false
	switch wfx.WFormatTag {
	case waveFormatIEEEFloat:
		isFloat32 = bits == 32
	case waveFormatPCM:
		isFloat32 = false
	case waveFormatExtensible:
		if wfx.CbSize >= 22 {
			rawExt := (*[40]byte)(unsafe.Pointer(wfx))
			subData1 := binary.LittleEndian.Uint32(rawExt[24:28])
			isFloat32 = (subData1 == waveFormatIEEEFloat) && (bits == 32)
		} else {
			isFloat32 = bits == 32
		}
	default:
		isFloat32 = bits == 32
	}

	// 20ms buffer (in 100ns units)
	const bufDuration wca.REFERENCE_TIME = 200000
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_LOOPBACK, bufDuration, 0, wfx, nil); err != nil {
		return fmt.Errorf("IAudioClient.Initialize: %w", err)
	}

	var acc *wca.IAudioCaptureClient
	if err := ac.GetService(wca.IID_IAudioCaptureClient, &acc); err != nil {
		return fmt.Errorf("GetService IAudioCaptureClient: %w", err)
	}
	defer acc.Release()

	outChannels := 2
	if channels == 1 {
		outChannels = 1
	}
	if onFormat != nil {
		onFormat(sampleRate, outChannels)
	}

	if err := ac.Start(); err != nil {
		return fmt.Errorf("IAudioClient.Start: %w", err)
	}
	defer ac.Stop()

	// 5ms low-latency polling with phase-jitter immunity & wall-clock drift-free silence fill:
	// - While real audio plays, NEVER inject false silence ticks on phase slips (zero crackles/drift!).
	// - Only after >= 35ms without any WASAPI packet (genuine silence), emit exact wall-clock paced silence.
	const (
		pollMs           = 5
		silenceThreshold = 35 * time.Millisecond
	)
	minSilenceFrames := max(sampleRate/100, 1) // 10ms chunk
	maxSilenceFrames := max(sampleRate/20, 1)  // 50ms cap per write
	silenceBuf := make([]byte, maxSilenceFrames*outChannels*2)
	pcmBuf := make([]byte, 0, maxSilenceFrames*outChannels*2*2)

	inSilence := true
	silenceStart := time.Now()
	var silenceFramesSent int64
	lastRealAudioAt := time.Time{}

	ticker := time.NewTicker(pollMs * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			gotFrames := false
			for {
				var packetFrames uint32
				if err := acc.GetNextPacketSize(&packetFrames); err != nil {
					return fmt.Errorf("GetNextPacketSize: %w", err)
				}
				if packetFrames == 0 {
					break
				}

				var dataPtr *byte
				var numFrames uint32
				var flags uint32
				if err := acc.GetBuffer(&dataPtr, &numFrames, &flags, nil, nil); err != nil {
					return fmt.Errorf("GetBuffer: %w", err)
				}

				gotFrames = true
				nFrames := int(numFrames)
				outBytes := nFrames * outChannels * 2
				if cap(pcmBuf) < outBytes {
					pcmBuf = make([]byte, outBytes)
				} else {
					pcmBuf = pcmBuf[:outBytes]
				}

				if (flags&wca.AUDCLNT_BUFFERFLAGS_SILENT) != 0 || dataPtr == nil {
					clear(pcmBuf)
				} else {
					raw := unsafe.Slice(dataPtr, nFrames*blockAlign)
					convertToS16LE(raw, pcmBuf, nFrames, channels, outChannels, bits, isFloat32)
				}

				_ = acc.ReleaseBuffer(numFrames)

				if _, err := dst.Write(pcmBuf); err != nil {
					return err
				}
			}

			if gotFrames {
				lastRealAudioAt = now
				inSilence = false
				continue
			}

			// Enter wall-clock paced silence ONLY after genuine silence (>= 35ms with no packets)
			if !inSilence {
				if now.Sub(lastRealAudioAt) < silenceThreshold {
					continue
				}
				inSilence = true
				silenceStart = now
				silenceFramesSent = 0
			}

			wantFrames := int64(now.Sub(silenceStart).Seconds()*float64(sampleRate)) - silenceFramesSent
			if wantFrames >= int64(minSilenceFrames) {
				if wantFrames > int64(maxSilenceFrames) {
					wantFrames = int64(maxSilenceFrames)
					silenceStart = now
					silenceFramesSent = 0
				} else {
					silenceFramesSent += wantFrames
				}
				if _, err := dst.Write(silenceBuf[:int(wantFrames)*outChannels*2]); err != nil {
					return err
				}
			}
		}
	}
}

func convertToS16LE(src, dst []byte, frames, inCh, outCh, bits int, isFloat32 bool) {
	if isFloat32 && bits == 32 {
		for f := 0; f < frames; f++ {
			for c := 0; c < outCh; c++ {
				srcCh := c
				if srcCh >= inCh {
					srcCh = 0
				}
				off := (f*inCh + srcCh) * 4
				val := math.Float32frombits(binary.LittleEndian.Uint32(src[off : off+4]))
				if val > 1.0 {
					val = 1.0
				} else if val < -1.0 {
					val = -1.0
				}
				s := int16(val * 32767.0)
				dstOff := (f*outCh + c) * 2
				binary.LittleEndian.PutUint16(dst[dstOff:dstOff+2], uint16(s))
			}
		}
		return
	}

	// 32-bit signed integer PCM (high-res USB DACs)
	if bits == 32 && !isFloat32 {
		for f := 0; f < frames; f++ {
			for c := 0; c < outCh; c++ {
				srcCh := c
				if srcCh >= inCh {
					srcCh = 0
				}
				off := (f*inCh + srcCh) * 4
				s32 := int32(binary.LittleEndian.Uint32(src[off : off+4]))
				dstOff := (f*outCh + c) * 2
				binary.LittleEndian.PutUint16(dst[dstOff:dstOff+2], uint16(int16(s32>>16)))
			}
		}
		return
	}

	// 24-bit signed integer PCM (top 16 bits are bytes [1..2] in little-endian)
	if bits == 24 {
		for f := 0; f < frames; f++ {
			for c := 0; c < outCh; c++ {
				srcCh := c
				if srcCh >= inCh {
					srcCh = 0
				}
				off := (f*inCh + srcCh) * 3
				dstOff := (f*outCh + c) * 2
				dst[dstOff] = src[off+1]
				dst[dstOff+1] = src[off+2]
			}
		}
		return
	}

	// 16-bit signed PCM
	if bits == 16 {
		for f := 0; f < frames; f++ {
			for c := 0; c < outCh; c++ {
				srcCh := c
				if srcCh >= inCh {
					srcCh = 0
				}
				off := (f*inCh + srcCh) * 2
				dstOff := (f*outCh + c) * 2
				dst[dstOff] = src[off]
				dst[dstOff+1] = src[off+1]
			}
		}
		return
	}
	clear(dst)
}
