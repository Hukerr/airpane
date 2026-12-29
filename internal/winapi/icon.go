//go:build windows

package winapi

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDPIChanged = 0x02E0
	imageIcon    = 1
	smCxIcon     = 11
	smCxSmIcon   = 49
)

var (
	procLoadImageW = modUser32.NewProc("LoadImageW")
	iconCallback   = sync.OnceValue(func() uintptr { return windows.NewCallback(iconWndProc) })

	// Windows retains WM_SETICON handles. Share them for the process lifetime,
	// keyed by pixel size, so moving between monitors reuses the right image.
	iconMu sync.Mutex
	icons  = make(map[int]uintptr)
)

func iconSize(dpi int, small bool) int {
	base, metric := 32, smCxIcon
	if small {
		base, metric = 16, smCxSmIcon
	}
	if dpi < 96 || dpi > 480 {
		dpi = 96
	}
	if procGetSystemMetricsForDpi.Find() == nil {
		if px, _, _ := procGetSystemMetricsForDpi.Call(uintptr(metric), uintptr(dpi)); px != 0 {
			return int(px)
		}
	}
	return (base*dpi + 48) / 96
}

// Read the same multi-resolution RT_GROUP_ICON used by Explorer. LR_SHARED
// can return a previously loaded handle of a different size.
func appIcon(dpi int, small bool) uintptr {
	size := iconSize(dpi, small)
	iconMu.Lock()
	defer iconMu.Unlock()
	if icon := icons[size]; icon != 0 {
		return icon
	}
	module, _, _ := procGetModuleHandleW.Call(0)
	name, _ := windows.UTF16PtrFromString("APP")
	icon, _, _ := procLoadImageW.Call(module, uintptr(unsafe.Pointer(name)), imageIcon, uintptr(size), uintptr(size), 0)
	if icon == 0 {
		icon, _, _ = procLoadIconW.Call(0, idiApplication)
	}
	icons[size] = icon
	return icon
}

// SetWindowAppIcon runs on the window's UI thread.
func SetWindowAppIcon(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	setIconsForDPI(hwnd, GetWindowDPI(hwnd))
	if setSubclass.Find() == nil {
		cb := iconCallback()
		setSubclass.Call(hwnd, cb, 1, cb)
	}
}

func setIconsForDPI(hwnd uintptr, dpi int) {
	procSendMessageW.Call(hwnd, wmSetIcon, iconBig, appIcon(dpi, false))
	procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, appIcon(dpi, true))
}

func iconWndProc(hwnd, msg, wp, lp, id, ref uintptr) uintptr {
	switch msg {
	case wmDPIChanged:
		setIconsForDPI(hwnd, int(wp&0xffff))
	case wmNcDestroy:
		removeSubclass.Call(hwnd, ref, id)
	}
	result, _, _ := defSubclass.Call(hwnd, msg, wp, lp)
	return result
}
