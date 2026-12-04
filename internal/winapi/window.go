//go:build windows

package winapi

import (
	"math"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modDwmapi               = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmSetWindowAttr    = modDwmapi.NewProc("DwmSetWindowAttribute")
	procSendMessageW        = modUser32.NewProc("SendMessageW")
	procGetForegroundWindow = modUser32.NewProc("GetForegroundWindow")
	procGetAncestor         = modUser32.NewProc("GetAncestor")
	procGetWindowLongPtrW   = modUser32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW   = modUser32.NewProc("SetWindowLongPtrW")
	procGetWindowPlacement  = modUser32.NewProc("GetWindowPlacement")
	procSetWindowPlacement  = modUser32.NewProc("SetWindowPlacement")
	procMonitorFromWindow   = modUser32.NewProc("MonitorFromWindow")
	procSetWindowPos        = modUser32.NewProc("SetWindowPos")
	procGetDpiForWindow     = modUser32.NewProc("GetDpiForWindow")
)

const (
	gaRoot                    = 2
	gwlStyle                  = ^uintptr(15) // -16
	wsOverlappedWindow        = 0x00CF0000
	wsMaximizeBox             = 0x00010000
	wsMaximize                = 0x01000000
	monitorDefaultToNear      = 2
	swpNoZOrder               = 0x0004
	swpNoOwnerZOrder          = 0x0200
	swpFrameChanged           = 0x0020
	hwndTop                   = 0
	wmSetIcon                 = 0x0080
	iconSmall                 = 0
	iconBig                   = 1
	dwmwaUseImmersiveDarkMode = 20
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
			procSetWindowLongPtrW.Call(hwnd, gwlStyle, style & ^uintptr(wsOverlappedWindow|wsMaximize))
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

var (
	appIconOnce  sync.Once
	appIconBig   uintptr
	appIconSmall uintptr
)

// createRoundedAirPaneIcon generates a crisp Apple-style blue gradient icon with layered panes glyph in memory.
func createRoundedAirPaneIcon(size int) uintptr {
	rowBytes := ((size + 15) / 16) * 2 // WORD-aligned 1bpp AND mask
	andMask := make([]byte, size*rowBytes)
	xorMask := make([]byte, size*size*4)

	radius := float64(size) * 0.24
	half := float64(size-1) / 2.0
	inner := half - radius

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := math.Abs(float64(x)-half) - inner
			dy := math.Abs(float64(y)-half) - inner
			if dx > 0 && dy > 0 && math.Hypot(dx, dy) > radius+0.35 {
				andMask[y*rowBytes+(x/8)] |= byte(1 << (7 - (x % 8)))
				continue
			}

			// Normalized coordinates in [0,1]
			nx := float64(x) / float64(size-1)
			ny := float64(y) / float64(size-1)

			// Apple blue-indigo liquid glass gradient (#0A84FF -> #5E5CE6)
			r := uint8(10 + (94-10)*ny)
			g := uint8(148 + (92-148)*ny)
			b := uint8(255 + (235-255)*ny)

			// Draw clean minimalist dual-pane / display glyph in pure white
			inOuterFrame := (ny >= 0.22 && ny <= 0.66 && nx >= 0.18 && nx <= 0.82) &&
				(ny <= 0.29 || ny >= 0.59 || nx <= 0.25 || nx >= 0.75)
			inStand := (ny >= 0.66 && ny <= 0.74 && nx >= 0.44 && nx <= 0.56) ||
				(ny >= 0.74 && ny <= 0.80 && nx >= 0.32 && nx <= 0.68)
			// Inner subtle glass sheen pane
			inInnerPane := ny >= 0.34 && ny <= 0.53 && nx >= 0.31 && nx <= 0.69

			off := (y*size + x) * 4
			if inOuterFrame || inStand {
				xorMask[off+0] = 0xFF
				xorMask[off+1] = 0xFF
				xorMask[off+2] = 0xFF
				xorMask[off+3] = 0xFF
			} else if inInnerPane {
				xorMask[off+0] = uint8(min(255, int(b)+30))
				xorMask[off+1] = uint8(min(255, int(g)+55))
				xorMask[off+2] = uint8(min(255, int(r)+65))
				xorMask[off+3] = 0xFF
			} else {
				xorMask[off+0] = b
				xorMask[off+1] = g
				xorMask[off+2] = r
				xorMask[off+3] = 0xFF
			}
		}
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	icon, _, _ := procCreateIcon.Call(
		hInst,
		uintptr(size), uintptr(size),
		1, 32,
		uintptr(unsafe.Pointer(&andMask[0])),
		uintptr(unsafe.Pointer(&xorMask[0])),
	)
	return icon
}

// SetWindowAppIcon assigns the crisp AirPane icon to a native Win32 window's taskbar & titlebar.
func SetWindowAppIcon(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	appIconOnce.Do(func() {
		appIconBig = createRoundedAirPaneIcon(32)
		appIconSmall = createRoundedAirPaneIcon(16)
	})
	if appIconBig != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconBig, appIconBig)
	}
	if appIconSmall != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, appIconSmall)
	}
}

// SetWindowDarkTitleBar toggles native Windows 10/11 dark titlebar chrome via DWM.
func SetWindowDarkTitleBar(hwnd uintptr, dark bool) {
	if hwnd == 0 || procDwmSetWindowAttr.Find() != nil {
		return
	}
	var val int32
	if dark {
		val = 1
	}
	procDwmSetWindowAttr.Call(hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
}

// GetWindowDPI returns the current Per-Monitor DPI for hwnd (defaults to 96 on fallback).
func GetWindowDPI(hwnd uintptr) int {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi >= 96 && dpi <= 480 {
			return int(dpi)
		}
	}
	return 96
}

func computeScaledBounds(dpi, workW, workH, defW, defH, minW, minH, maxW, maxH int) (w, h, minPW, minPH, maxPW, maxPH int) {
	if dpi < 96 {
		dpi = 96
	}
	scale := func(v int) int {
		if v <= 0 {
			return 0
		}
		return int(math.Round(float64(v) * float64(dpi) / 96.0))
	}

	w, h = scale(defW), scale(defH)
	minPW, minPH = scale(minW), scale(minH)
	maxPW, maxPH = scale(maxW), scale(maxH)

	// Clamp to monitor work area (with a clean margin) so small laptop displays never clip
	margin := scale(28)
	if workW > 0 {
		capW := max(480, workW-margin)
		if maxPW > 0 && maxPW > capW {
			maxPW = capW
		}
		if minPW > capW {
			minPW = capW
		}
		if w > capW {
			w = capW
		}
	}
	if workH > 0 {
		capH := max(360, workH-margin)
		if maxPH > 0 && maxPH > capH {
			maxPH = capH
		}
		if minPH > capH {
			minPH = capH
		}
		if h > capH {
			h = capH
		}
	}
	if maxPW > 0 && minPW > maxPW {
		minPW = maxPW
	}
	if maxPH > 0 && minPH > maxPH {
		minPH = maxPH
	}
	if w < minPW {
		w = minPW
	}
	if h < minPH {
		h = minPH
	}
	if maxPW > 0 && w > maxPW {
		w = maxPW
	}
	if maxPH > 0 && h > maxPH {
		h = maxPH
	}
	return w, h, minPW, minPH, maxPW, maxPH
}

// ComputeWindowBounds converts 96-DPI logical dimensions (default/min/max) into physical pixels
// for hwnd's current monitor DPI, safely clamped to that monitor's work area.
func ComputeWindowBounds(hwnd uintptr, defW, defH, minW, minH, maxW, maxH int) (w, h, minPW, minPH, maxPW, maxPH int) {
	dpi := GetWindowDPI(hwnd)
	workW, workH := 0, 0
	if hwnd != 0 {
		hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNear)
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			workW = int(mi.RcWork.Right - mi.RcWork.Left)
			workH = int(mi.RcWork.Bottom - mi.RcWork.Top)
		}
	}
	return computeScaledBounds(dpi, workW, workH, defW, defH, minW, minH, maxW, maxH)
}

// CenterAndResizeWindow resizes hwnd to physical width×height and centers it inside its monitor's work area.
func CenterAndResizeWindow(hwnd uintptr, width, height int) {
	if hwnd == 0 || width <= 0 || height <= 0 {
		return
	}
	hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNear)
	var mi monitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		procSetWindowPos.Call(hwnd, 0, 0, 0, uintptr(width), uintptr(height),
			swpNoMove|swpNoZOrder|swpNoActivate|swpFrameChanged)
		return
	}
	workW := int(mi.RcWork.Right - mi.RcWork.Left)
	workH := int(mi.RcWork.Bottom - mi.RcWork.Top)
	x := int(mi.RcWork.Left) + max(0, (workW-width)/2)
	y := int(mi.RcWork.Top) + max(0, (workH-height)/2)
	procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(width), uintptr(height),
		swpNoZOrder|swpNoActivate|swpFrameChanged)
}

// SetWindowMaximizable enables or disables the titlebar Maximize button, double-click maximize,
// and Windows Aero Snap fullscreen while preserving normal edge/corner resizing.
func SetWindowMaximizable(hwnd uintptr, allow bool) {
	if hwnd == 0 {
		return
	}
	style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle)
	if allow {
		style |= wsMaximizeBox
	} else {
		style &^= wsMaximizeBox
	}
	procSetWindowLongPtrW.Call(hwnd, gwlStyle, style)
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
}
