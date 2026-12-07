//go:build windows

package winapi

import (
	"sync"

	"golang.org/x/sys/windows"
)

var (
	modWinmm            = windows.NewLazySystemDLL("winmm.dll")
	procTimeBeginPeriod = modWinmm.NewProc("timeBeginPeriod")
	procTimeEndPeriod   = modWinmm.NewProc("timeEndPeriod")

	highResTimerMu  sync.Mutex
	highResTimerRef int
)

// AcquireHighResTimer raises the Windows multimedia timer resolution to 1 ms while
// at least one caller holds the lease, reducing scheduling jitter for RTP pacing,
// FFmpeg frame polling, and WASAPI audio. Call the returned release function once done.
func AcquireHighResTimer() func() {
	highResTimerMu.Lock()
	if highResTimerRef == 0 && procTimeBeginPeriod.Find() == nil {
		_, _, _ = procTimeBeginPeriod.Call(1)
	}
	highResTimerRef++
	highResTimerMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			highResTimerMu.Lock()
			if highResTimerRef > 0 {
				highResTimerRef--
				if highResTimerRef == 0 && procTimeEndPeriod.Find() == nil {
					_, _, _ = procTimeEndPeriod.Call(1)
				}
			}
			highResTimerMu.Unlock()
		})
	}
}
