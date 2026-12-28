//go:build windows

package winapi

import (
	"sync"

	"golang.org/x/sys/windows"
)

var (
	comctl32         = windows.NewLazySystemDLL("comctl32.dll")
	setSubclass      = comctl32.NewProc("SetWindowSubclass")
	removeSubclass   = comctl32.NewProc("RemoveWindowSubclass")
	defSubclass      = comctl32.NewProc("DefSubclassProc")
	isIconic         = modUser32.NewProc("IsIconic")
	minimizeCallback = sync.OnceValue(func() uintptr { return windows.NewCallback(minimizeWndProc) })
	windowObservers  sync.Map
)

type minimizeObserver struct {
	minimized bool
	change    func(bool)
}

func IsMinimized(hwnd uintptr) bool {
	v, _, _ := isIconic.Call(hwnd)
	return v != 0
}

// ObserveMinimized must be registered on the owning UI thread. WebView2
// can stay "visible" in a minimized top-level HWND, so document.hidden
// alone isn't a reliable signal. This adds no polling or focus tracking.
func ObserveMinimized(hwnd uintptr, change func(bool)) {
	if hwnd == 0 || change == nil || setSubclass.Find() != nil {
		return
	}
	windowObservers.Store(hwnd, &minimizeObserver{IsMinimized(hwnd), change})
	if ok, _, _ := setSubclass.Call(hwnd, minimizeCallback(), 1, minimizeCallback()); ok == 0 {
		windowObservers.Delete(hwnd)
	}
}

func minimizeWndProc(hwnd, msg, wp, lp, id, ref uintptr) uintptr {
	switch msg {
	case wmSize:
		if v, ok := windowObservers.Load(hwnd); ok {
			w := v.(*minimizeObserver)
			if minimized := wp == sizeMinimized; minimized != w.minimized {
				w.minimized = minimized
				w.change(minimized)
			}
		}
	case wmNcDestroy:
		windowObservers.Delete(hwnd)
		removeSubclass.Call(hwnd, ref, id)
	}
	result, _, _ := defSubclass.Call(hwnd, msg, wp, lp)
	return result
}
