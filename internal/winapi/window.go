//go:build windows

package winapi

import (
	"sync"
	"unsafe"
)

var (
	procGetForegroundWindow = modUser32.NewProc("GetForegroundWindow")
	procGetAncestor         = modUser32.NewProc("GetAncestor")
	procGetWindowLongPtrW   = modUser32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW   = modUser32.NewProc("SetWindowLongPtrW")
	procGetWindowPlacement  = modUser32.NewProc("GetWindowPlacement")
	procSetWindowPlacement  = modUser32.NewProc("SetWindowPlacement")
	procMonitorFromWindow   = modUser32.NewProc("MonitorFromWindow")
	procSetWindowPos        = modUser32.NewProc("SetWindowPos")
)

const (
	gaRoot               = 2
	gwlStyle             = ^uintptr(15) // -16
	wsOverlappedWindow   = 0x00CF0000
	monitorDefaultToNear = 2
	swpNoOwnerZOrder     = 0x0200
	swpFrameChanged      = 0x0020
	hwndTop              = 0
)

type point struct {
	X, Y int32
}

type windowPlacement struct {
	Length           uint32
	Flags            uint32
	ShowCmd          uint32
	PtMinPosition    point
	PtMaxPosition    point
	RcNormalPosition rect
}

type monitorInfo struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
}

// IsWindowForeground returns true if targetHWND or any of its child controls (like WebView2)
// is currently the active foreground window.
func IsWindowForeground(targetHWND uintptr) bool {
	if targetHWND == 0 {
		return false
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == 0 {
		return false
	}
	if fg == targetHWND {
		return true
	}
	root, _, _ := procGetAncestor.Call(fg, gaRoot)
	return root == targetHWND
}

// FullscreenController toggles borderless true fullscreen on a Win32 HWND.
type FullscreenController struct {
	mu           sync.Mutex
	isFullscreen bool
	savedStyle   uintptr
	savedPlace   windowPlacement
}

func (f *FullscreenController) Toggle(hwnd uintptr) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if hwnd == 0 {
		return false
	}
	if !f.isFullscreen {
		style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle)
		f.savedStyle = style
		f.savedPlace.Length = uint32(unsafe.Sizeof(f.savedPlace))
		procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&f.savedPlace)))

		hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNear)
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			procSetWindowLongPtrW.Call(hwnd, gwlStyle, style & ^uintptr(wsOverlappedWindow))
			procSetWindowPos.Call(
				hwnd,
				hwndTop,
				uintptr(mi.RcMonitor.Left),
				uintptr(mi.RcMonitor.Top),
				uintptr(mi.RcMonitor.Right-mi.RcMonitor.Left),
				uintptr(mi.RcMonitor.Bottom-mi.RcMonitor.Top),
				swpNoOwnerZOrder|swpFrameChanged,
			)
			f.isFullscreen = true
		}
	} else {
		procSetWindowLongPtrW.Call(hwnd, gwlStyle, f.savedStyle)
		procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&f.savedPlace)))
		procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, 0x0001|0x0002|0x0004|swpNoOwnerZOrder|swpFrameChanged)
		f.isFullscreen = false
	}
	return f.isFullscreen
}
