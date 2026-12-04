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
	needUninit := true
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		// S_FALSE (1) means already initialized in MTA (still paired with CoUninitialize);
		// RPC_E_CHANGED_MODE (0x80010106) means already STA — MUST NOT call CoUninitialize!
		if oleErr, ok := err.(*ole.OleError); ok && oleErr.Code() == 0x80010106 {
			needUninit = false
		} else if !ok || oleErr.Code() != 1 {
			return fmt.Errorf("CoInitializeEx: %w", err)
		}
	}
	if needUninit {
		defer ole.CoUninitialize()
	}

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

	var activeDevID string
	_ = mmd.GetId(&activeDevID)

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
	if sampleRate <= 0 || channels <= 0 || bits < 16 || blockAlign < channels*(bits/8) {
		return fmt.Errorf("invalid WASAPI mix format: rate=%d ch=%d bits=%d align=%d", sampleRate, channels, bits, blockAlign)
	}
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
	lastDevCheckAt := time.Now()

	ticker := time.NewTicker(pollMs * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			// Periodically detect Windows default output switch (e.g. headphones/Bluetooth plugged in)
			// so superviseLoop seamlessly re-acquires the newly active endpoint instead of streaming silence!
			if activeDevID != "" && now.Sub(lastDevCheckAt) >= 1200*time.Millisecond {
				lastDevCheckAt = now
				var curDef *wca.IMMDevice
				if err := mmde.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &curDef); err == nil && curDef != nil {
					var newID string
					_ = curDef.GetId(&newID)
					curDef.Release()
					if newID != "" && newID != activeDevID {
						return fmt.Errorf("default audio endpoint changed")
					}
				}
			}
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

func clampAudioUnit(v float32) int16 {
	if v > 1.0 {
		v = 1.0
	} else if v < -1.0 {
		v = -1.0
	}
	return int16(v * 32767.0)
}

func convertToS16LE(src, dst []byte, frames, inCh, outCh, bits int, isFloat32 bool) {
	if frames <= 0 || inCh <= 0 || outCh <= 0 {
		return
	}
	bytesPerSample := bits / 8
	if bytesPerSample <= 0 || len(src) < frames*inCh*bytesPerSample || len(dst) < frames*outCh*2 {
		clear(dst)
		return
	}

	readSampleNorm := func(frame, ch int) float32 {
		off := (frame*inCh + ch) * bytesPerSample
		switch {
		case isFloat32 && bits == 32:
			return math.Float32frombits(binary.LittleEndian.Uint32(src[off : off+4]))
		case bits == 32:
			return float32(int32(binary.LittleEndian.Uint32(src[off:off+4]))) / 2147483648.0
		case bits == 24:
			v := int32(src[off])<<8 | int32(src[off+1])<<16 | int32(src[off+2])<<24
			return float32(v) / 2147483648.0
		case bits == 16:
			return float32(int16(binary.LittleEndian.Uint16(src[off:off+2]))) / 32768.0
		default:
			return 0
		}
	}

	// Proper 5.1 / 7.1 surround downmix to stereo so Center dialogue & surrounds are preserved!
	if inCh >= 6 && outCh == 2 {
		const centerGain float32 = 0.7071
		const surroundGain float32 = 0.5
		for f := 0; f < frames; f++ {
			fl := readSampleNorm(f, 0)
			fr := readSampleNorm(f, 1)
			fc := readSampleNorm(f, 2)
			sl := readSampleNorm(f, 4)
			sr := readSampleNorm(f, 5)
			l := fl + fc*centerGain + sl*surroundGain
			r := fr + fc*centerGain + sr*surroundGain
			if inCh >= 8 {
				l += readSampleNorm(f, 6) * surroundGain
				r += readSampleNorm(f, 7) * surroundGain
			}
			dstOff := f * 4
			binary.LittleEndian.PutUint16(dst[dstOff:dstOff+2], uint16(clampAudioUnit(l)))
			binary.LittleEndian.PutUint16(dst[dstOff+2:dstOff+4], uint16(clampAudioUnit(r)))
		}
		return
	}

	if isFloat32 && bits == 32 {
		for f := 0; f < frames; f++ {
			for c := 0; c < outCh; c++ {
				srcCh := c
				if srcCh >= inCh {
					srcCh = 0
				}
				off := (f*inCh + srcCh) * 4
				val := math.Float32frombits(binary.LittleEndian.Uint32(src[off : off+4]))
				dstOff := (f*outCh + c) * 2
				binary.LittleEndian.PutUint16(dst[dstOff:dstOff+2], uint16(clampAudioUnit(val)))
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
