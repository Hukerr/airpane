//go:build windows

package winapi

import (
	"context"
	"sync"
	"time"
	"unsafe"
)

var (
	procGetCursorInfo = modUser32.NewProc("GetCursorInfo")
	procLoadCursorW   = modUser32.NewProc("LoadCursorW")
)

const (
	cursorShowing = 0x00000001

	idcArrow       = 32512
	idcIBeam       = 32513
	idcWait        = 32514
	idcCross       = 32515
	idcUpArrow     = 32516
	idcSizeNWSE    = 32642
	idcSizeNESW    = 32643
	idcSizeWE      = 32644
	idcSizeNS      = 32645
	idcSizeAll     = 32646
	idcNo          = 32648
	idcHand        = 32649
	idcAppStarting = 32650
	idcHelp        = 32651
)

// Exact 24-byte Windows amd64 CURSORINFO structure.
type cursorInfo struct {
	CbSize  uint32
	Flags   uint32
	HCursor uintptr
	PtX     int32
	PtY     int32
}

var (
	stockCursorsOnce sync.Once
	stockCursors     map[uintptr]string
)

func initStockCursors() {
	stockCursorsOnce.Do(func() {
		stockCursors = make(map[uintptr]string, 14)
		defs := []struct {
			id  uintptr
			css string
		}{
			{idcArrow, "default"},
			{idcIBeam, "text"},
			{idcWait, "wait"},
			{idcCross, "crosshair"},
			{idcUpArrow, "n-resize"},
			{idcSizeNWSE, "nwse-resize"},
			{idcSizeNESW, "nesw-resize"},
			{idcSizeWE, "ew-resize"},
			{idcSizeNS, "ns-resize"},
			{idcSizeAll, "move"},
			{idcNo, "not-allowed"},
			{idcHand, "pointer"},
			{idcAppStarting, "progress"},
			{idcHelp, "help"},
		}
		for _, d := range defs {
			h, _, _ := procLoadCursorW.Call(0, d.id)
			if h != 0 {
				stockCursors[h] = d.css
			}
		}
	})
}

// GetCurrentCursorCSS returns the CSS cursor keyword matching the host's current Windows cursor
// (or "none" if the cursor is currently hidden, e.g. inside a fullscreen game).
func GetCurrentCursorCSS() string {
	initStockCursors()
	var ci cursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if r == 0 {
		return "default"
	}
	if (ci.Flags & cursorShowing) == 0 {
		return "none"
	}
	if css, ok := stockCursors[ci.HCursor]; ok {
		return css
	}
	return "default"
}

// WatchCursorShape polls the host's Win32 cursor handle lightly (every 30ms) and invokes
// onChange ONLY when the cursor shape actually transitions (arrow -> text -> pointer -> resize...).
func WatchCursorShape(ctx context.Context, onChange func(css string)) {
	if onChange == nil {
		return
	}
	last := GetCurrentCursorCSS()
	onChange(last)

	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cur := GetCurrentCursorCSS()
			if cur != last {
				last = cur
				onChange(cur)
			}
		}
	}
}
