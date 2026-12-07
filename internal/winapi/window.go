//go:build windows

package winapi

import (
	"math"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modDwmapi                      = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmSetWindowAttr           = modDwmapi.NewProc("DwmSetWindowAttribute")
	procDwmExtendFrameIntoClient   = modDwmapi.NewProc("DwmExtendFrameIntoClientArea")
	procSendMessageW               = modUser32.NewProc("SendMessageW")
	procGetForegroundWindow        = modUser32.NewProc("GetForegroundWindow")
	procGetAncestor                = modUser32.NewProc("GetAncestor")
	procGetWindowLongPtrW          = modUser32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW          = modUser32.NewProc("SetWindowLongPtrW")
	procGetWindowPlacement         = modUser32.NewProc("GetWindowPlacement")
	procSetWindowPlacement         = modUser32.NewProc("SetWindowPlacement")
	procMonitorFromWindow          = modUser32.NewProc("MonitorFromWindow")
	procSetWindowPos               = modUser32.NewProc("SetWindowPos")
	procGetDpiForWindow            = modUser32.NewProc("GetDpiForWindow")
	procIsZoomed                   = modUser32.NewProc("IsZoomed")
	procReleaseCapture             = modUser32.NewProc("ReleaseCapture")
	procGetSystemMetricsForDpi     = modUser32.NewProc("GetSystemMetricsForDpi")
)

const (
	gaRoot                      = 2
	gwlStyle                    = ^uintptr(15) // -16
	wsOverlappedWindow          = 0x00CF0000
	wsMaximizeBox               = 0x00010000
	wsMaximize                  = 0x01000000
	monitorDefaultToNear        = 2
	swpNoZOrder                 = 0x0004
	swpNoOwnerZOrder            = 0x0200
	swpFrameChanged             = 0x0020
	hwndTop                     = 0
	wmSize                      = 0x0005
	wmSetIcon                   = 0x0080
	wmNcDestroy                 = 0x0082
	wmNcCalcSize                = 0x0083
	wmNcLButtonDown             = 0x00A1
	iconSmall                   = 0
	iconBig                     = 1
	dwmwaUseImmersiveDarkMode   = 20
	dwmwaWindowCornerPreference = 33
	dwmwcpDoNotRound            = 1
	dwmwcpRound                 = 2
	htCaption                   = 2
	htLeft                      = 10
	htRight                     = 11
	htTop                       = 12
	htTopLeft                   = 13
	htTopRight                  = 14
	htBottom                    = 15
	htBottomLeft                = 16
	htBottomRight               = 17
	swMaximize                  = 3
	swMinimize                  = 6
	sizeMinimized               = 1
	smCyFrame                   = 33
	smCxPaddedBorder            = 92
	vkLButton                   = 0x01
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
	isFullscreen atomic.Bool
	savedStyle   uintptr
	savedPlace   windowPlacement
}

// IsFullscreen reports whether the managed window is currently in borderless fullscreen.
// It is lock-free so synchronous Win32 callbacks (WM_NCCALCSIZE / WM_SIZE) during Toggle never deadlock.
func (f *FullscreenController) IsFullscreen() bool {
	if f == nil {
		return false
	}
	return f.isFullscreen.Load()
}

func (f *FullscreenController) Toggle(hwnd uintptr) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if hwnd == 0 {
		return false
	}
	if !f.isFullscreen.Load() {
		style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle)
		f.savedStyle = style
		f.savedPlace.Length = uint32(unsafe.Sizeof(f.savedPlace))
		procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&f.savedPlace)))

		hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNear)
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			f.isFullscreen.Store(true)
			setWindowCornerPref(hwnd, dwmwcpDoNotRound)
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
		}
	} else {
		f.isFullscreen.Store(false)
		setWindowCornerPref(hwnd, dwmwcpRound)
		procSetWindowLongPtrW.Call(hwnd, gwlStyle, f.savedStyle)
		procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&f.savedPlace)))
		procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, swpNoSize|swpNoMove|swpNoZOrder|swpNoOwnerZOrder|swpFrameChanged)
	}
	return f.isFullscreen.Load()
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

type dwmMargins struct {
	Left, Right, Top, Bottom int32
}

type ncCalcSizeParams struct {
	Rgrc  [3]rect
	Lppos uintptr
}

type framelessState struct {
	origProc  uintptr
	fsCtrl    *FullscreenController
	lastMax   bool
	onMaxDiff func(maximized bool)
}

var (
	framelessMu     sync.RWMutex
	framelessMap    = map[uintptr]*framelessState{}
	framelessCBOnce sync.Once
	framelessCB     uintptr
)

func setWindowCornerPref(hwnd uintptr, pref int32) {
	if hwnd == 0 || procDwmSetWindowAttr.Find() != nil {
		return
	}
	procDwmSetWindowAttr.Call(hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&pref)), unsafe.Sizeof(pref))
}

func getResizeFrameY(hwnd uintptr) int32 {
	dpi := GetWindowDPI(hwnd)
	if procGetSystemMetricsForDpi.Find() == nil {
		cy, _, _ := procGetSystemMetricsForDpi.Call(smCyFrame, uintptr(dpi))
		pad, _, _ := procGetSystemMetricsForDpi.Call(smCxPaddedBorder, uintptr(dpi))
		if total := int32(cy + pad); total > 0 {
			return total
		}
	}
	cy, _, _ := procGetSystemMetrics.Call(smCyFrame)
	pad, _, _ := procGetSystemMetrics.Call(smCxPaddedBorder)
	return int32(cy + pad)
}

func computeFramelessTop(origTop int32, maximized bool, frameY int32) int32 {
	if maximized {
		return origTop + frameY
	}
	return origTop
}

func packScreenPointLParam(x, y int32) uintptr {
	return uintptr(uint16(int16(x))) | (uintptr(uint16(int16(y))) << 16)
}

func resizeHitTestFromEdge(edge string) uintptr {
	switch edge {
	case "top":
		return htTop
	case "top-left":
		return htTopLeft
	case "top-right":
		return htTopRight
	case "left":
		return htLeft
	case "right":
		return htRight
	case "bottom":
		return htBottom
	case "bottom-left":
		return htBottomLeft
	case "bottom-right":
		return htBottomRight
	default:
		return 0
	}
}

func framelessWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	framelessMu.RLock()
	st := framelessMap[hwnd]
	framelessMu.RUnlock()
	if st == nil || st.origProc == 0 {
		return 0
	}

	switch msg {
	case wmNcCalcSize:
		if wParam != 0 && lParam != 0 {
			if st.fsCtrl != nil && st.fsCtrl.IsFullscreen() {
				return 0
			}
			params := (*ncCalcSizeParams)(unsafe.Pointer(lParam))
			origTop := params.Rgrc[0].Top
			// Let default handling keep native invisible left/right/bottom DWM resize borders.
			procCallWindowProcW.Call(st.origProc, hwnd, msg, wParam, lParam)
			zoomed := IsWindowMaximized(hwnd)
			params.Rgrc[0].Top = computeFramelessTop(origTop, zoomed, getResizeFrameY(hwnd))
			return 0
		}
	case wmSize:
		ret, _, _ := procCallWindowProcW.Call(st.origProc, hwnd, msg, wParam, lParam)
		if wParam != sizeMinimized && st.onMaxDiff != nil {
			zoomed := IsWindowMaximized(hwnd)
			if zoomed != st.lastMax {
				st.lastMax = zoomed
				st.onMaxDiff(zoomed)
			}
		}
		return ret
	case wmNcDestroy:
		orig := st.origProc
		procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, orig)
		framelessMu.Lock()
		delete(framelessMap, hwnd)
		framelessMu.Unlock()
		ret, _, _ := procCallWindowProcW.Call(orig, hwnd, msg, wParam, lParam)
		return ret
	}

	ret, _, _ := procCallWindowProcW.Call(st.origProc, hwnd, msg, wParam, lParam)
	return ret
}

// EnableFramelessChrome removes the native titlebar caption while keeping WS_OVERLAPPEDWINDOW
// so Windows 10/11 rounded corners, drop shadow, Aero Snap, and left/right/bottom resize grips remain intact.
func EnableFramelessChrome(hwnd uintptr, fsCtrl *FullscreenController, onMaximizeChange func(maximized bool)) {
	if hwnd == 0 {
		return
	}
	framelessCBOnce.Do(func() {
		framelessCB = windows.NewCallback(framelessWndProc)
	})
	framelessMu.Lock()
	if _, exists := framelessMap[hwnd]; exists {
		framelessMu.Unlock()
		return
	}
	st := &framelessState{
		fsCtrl:    fsCtrl,
		lastMax:   IsWindowMaximized(hwnd),
		onMaxDiff: onMaximizeChange,
	}
	framelessMap[hwnd] = st
	orig, _, _ := procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, framelessCB)
	st.origProc = orig
	framelessMu.Unlock()

	if procDwmExtendFrameIntoClient.Find() == nil {
		m := dwmMargins{Top: 1}
		procDwmExtendFrameIntoClient.Call(hwnd, uintptr(unsafe.Pointer(&m)))
	}
	setWindowCornerPref(hwnd, dwmwcpRound)
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
}

// IsWindowMaximized reports whether hwnd is currently maximized (zoomed).
func IsWindowMaximized(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := procIsZoomed.Call(hwnd)
	return r != 0
}

// MinimizeWindow minimizes hwnd to the taskbar.
func MinimizeWindow(hwnd uintptr) {
	if hwnd != 0 {
		procShowWindow.Call(hwnd, swMinimize)
	}
}

// ToggleMaximizeWindow switches hwnd between maximized and restored states, returning the new maximized state.
func ToggleMaximizeWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	if IsWindowMaximized(hwnd) {
		procShowWindow.Call(hwnd, swRestore)
		return false
	}
	procShowWindow.Call(hwnd, swMaximize)
	return true
}

func isLeftMouseButtonDown() bool {
	if procGetAsyncKeyState.Find() != nil {
		return true
	}
	state, _, _ := procGetAsyncKeyState.Call(vkLButton)
	return (state & 0x8000) != 0
}

// StartWindowDrag hands off an active left-button press on a custom titlebar to Win32 native dragging
// (supporting Windows Aero Snap and tear-off from maximized state) via PostMessage to avoid COM re-entrancy.
func StartWindowDrag(hwnd uintptr) {
	if hwnd == 0 || !isLeftMouseButtonDown() {
		return
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procReleaseCapture.Call()
	procPostMessageW.Call(hwnd, wmNcLButtonDown, htCaption, packScreenPointLParam(pt.X, pt.Y))
}

// StartWindowResize starts native Win32 border resizing for the named edge ("top", "top-left", "top-right", etc.).
func StartWindowResize(hwnd uintptr, edge string) {
	if hwnd == 0 || IsWindowMaximized(hwnd) || !isLeftMouseButtonDown() {
		return
	}
	ht := resizeHitTestFromEdge(edge)
	if ht == 0 {
		return
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procReleaseCapture.Call()
	procPostMessageW.Call(hwnd, wmNcLButtonDown, ht, packScreenPointLParam(pt.X, pt.Y))
}
