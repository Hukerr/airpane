//go:build windows

package winapi

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	procSetWindowsHookExW   = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = modUser32.NewProc("CallNextHookEx")
	procGetMessageW         = modUser32.NewProc("GetMessageW")
	procPeekMessageW        = modUser32.NewProc("PeekMessageW")
	procPostThreadMessageW  = modUser32.NewProc("PostThreadMessageW")
	procGetAsyncKeyState    = modUser32.NewProc("GetAsyncKeyState")
	procGetCurrentThreadId  = modKernel32.NewProc("GetCurrentThreadId")
)

const (
	whKeyboardLL = 13
	pmNoRemove   = 0x0000
	wmQuit       = 0x0012
	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105

	llkhfExtended = 0x01
	llkhfAltDown  = 0x20

	vkTab      = 0x09
	vkControl  = 0x11
	vkMenu     = 0x12
	vkEscape   = 0x1B
	vkSnapshot = 0x2C
	vk1        = 0x31
	vk9        = 0x39
	vkG        = 0x47
	vkS        = 0x53
	vkT        = 0x54
	vkLWin     = 0x5B
	vkRWin     = 0x5C
	vkF4       = 0x73
)

type kbdLLHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	PtX     int32
	PtY     int32
}

// InterceptedKey represents a system hotkey captured by WH_KEYBOARD_LL.
type InterceptedKey struct {
	VK       uint16
	Scan     uint16
	Down     bool
	Extended bool
}

// HookCallbacks handles intercepted system keys and local AirPane hotkeys.
type HookCallbacks struct {
	OnKey           func(InterceptedKey)
	OnToggleGame    func()
	OnToggleStats   func()
	OnQuickText     func()
	OnSwitchDisplay func(displayID int)
}

// HotkeyHook runs a dedicated low-level Win32 keyboard hook that intercepts Windows
// system hotkeys (Win, Alt+Tab, Alt+F4, Ctrl+Esc, Alt+Esc, PrintScreen) while the
// client window has focus, plus local shortcuts:
//   - Ctrl+Alt+G: Toggle Game Mode
//   - Ctrl+Alt+S: Toggle Performance Stats Overlay
//   - Ctrl+Alt+1..9: Switch Monitor 1..9
type HotkeyHook struct {
	targetHWND      atomic.Uintptr
	connected       atomic.Bool
	enabled         atomic.Bool
	gameMode        atomic.Bool
	localInput      atomic.Bool
	cbs             HookCallbacks
	threadID        atomic.Uint32
	eventCh         chan func()
	heldLocal       map[uint16]bool
	heldIntercepted map[uint16]bool
	stopOnce        sync.Once
	done            chan struct{}
}

var (
	activeHookMu sync.RWMutex
	activeHook   *HotkeyHook
	hookCBOnce   sync.Once
	hookCB       uintptr
)

func isKeyDown(vk int) bool {
	r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return (uint16(r) & 0x8000) != 0
}

// StartHotkeyHook installs the WH_KEYBOARD_LL hook on a dedicated OS thread with a FIFO
// event worker so rapid intercepted key down/up events can never arrive out of order.
func StartHotkeyHook(targetHWND uintptr, cbs HookCallbacks) *HotkeyHook {
	hookCBOnce.Do(func() {
		hookCB = syscall.NewCallback(llKeyboardProc)
	})
	h := &HotkeyHook{
		cbs:             cbs,
		eventCh:         make(chan func(), 128),
		heldLocal:       make(map[uint16]bool),
		heldIntercepted: make(map[uint16]bool),
		done:            make(chan struct{}),
	}
	h.targetHWND.Store(targetHWND)

	activeHookMu.Lock()
	activeHook = h
	activeHookMu.Unlock()

	// Dedicated FIFO dispatcher preserves strict KeyDown -> KeyUp ordering off the hook thread
	go func() {
		for fn := range h.eventCh {
			fn()
		}
	}()

	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(h.done)

		tid, _, _ := procGetCurrentThreadId.Call()
		h.threadID.Store(uint32(tid))

		var m winMsg
		// Force Win32 thread message queue creation BEFORE signaling ready so Stop() can never race!
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmNoRemove)

		hhook, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, hookCB, 0, 0)
		close(ready)
		if hhook == 0 {
			return
		}
		defer procUnhookWindowsHookEx.Call(hhook)

		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
		}
	}()

	<-ready
	return h
}

func (h *HotkeyHook) enqueue(fn func()) {
	select {
	case h.eventCh <- fn:
	default:
	}
}

func (h *HotkeyHook) SetTargetHWND(hwnd uintptr) {
	h.targetHWND.Store(hwnd)
}

func (h *HotkeyHook) SetConnected(connected bool) {
	h.connected.Store(connected)
}

func (h *HotkeyHook) SetEnabled(enabled bool) {
	h.enabled.Store(enabled)
}

func (h *HotkeyHook) SetGameMode(on bool) {
	h.gameMode.Store(on)
}

// SetLocalInput keeps Win+H and other shortcuts on the controlling computer
// while the local draft editor is open, independent of remote hook preferences.
func (h *HotkeyHook) SetLocalInput(active bool) {
	h.localInput.Store(active)
}

func (h *HotkeyHook) Stop() {
	h.stopOnce.Do(func() {
		activeHookMu.Lock()
		if activeHook == h {
			activeHook = nil
		}
		activeHookMu.Unlock()
		if tid := h.threadID.Load(); tid != 0 {
			for i := 0; i < 10; i++ {
				procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
				select {
				case <-h.done:
					close(h.eventCh)
					return
				case <-time.After(120 * time.Millisecond):
				}
			}
		}
		select {
		case <-h.done:
		case <-time.After(500 * time.Millisecond):
		}
		close(h.eventCh)
	})
}

func llKeyboardProc(nCode int32, wParam uintptr, lParam uintptr) uintptr {
	if nCode < 0 {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	activeHookMu.RLock()
	h := activeHook
	activeHookMu.RUnlock()
	if h == nil {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	info := (*kbdLLHookStruct)(unsafe.Pointer(lParam))
	down := wParam == wmKeyDown || wParam == wmSysKeyDown
	up := wParam == wmKeyUp || wParam == wmSysKeyUp
	if !down && !up {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	vk := uint16(info.VkCode)
	hwnd := h.targetHWND.Load()
	fg := hwnd != 0 && IsWindowForeground(hwnd)

	// Always release previously intercepted keys on key-up even if focus, Alt/Ctrl, or enabled toggled,
	// preventing stuck LWin/Tab/F4/Esc keys on the remote PC or unintended local Start Menu pops!
	if up && h.heldIntercepted[vk] {
		delete(h.heldIntercepted, vk)
		if h.connected.Load() && h.cbs.OnKey != nil {
			k := InterceptedKey{
				VK:       vk,
				Scan:     uint16(info.ScanCode),
				Down:     false,
				Extended: (info.Flags & llkhfExtended) != 0,
			}
			cb := h.cbs.OnKey
			h.enqueue(func() { cb(k) })
		}
		return 1
	}

	if !fg || h.localInput.Load() {
		// Clear local shortcut latch on focus loss so future normal typing of 's'/'g'/'t' never loses KeyUp!
		if len(h.heldLocal) > 0 {
			clear(h.heldLocal)
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	altDown := (info.Flags&llkhfAltDown) != 0 || isKeyDown(vkMenu)
	ctrlDown := isKeyDown(vkControl)

	// Only intercept AirPane shortcuts & remote system hotkeys when an active session is connected
	if !h.connected.Load() {
		if len(h.heldLocal) > 0 {
			clear(h.heldLocal)
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	// Clear rising-edge debounce state whenever a local shortcut key is released
	if up && h.heldLocal[vk] {
		delete(h.heldLocal, vk)
		return 1
	}

	// Local AirPane shortcuts (Ctrl + Alt + ...) — edge-triggered so key-repeat cannot double-toggle!
	if ctrlDown && altDown {
		isLocal := vk == vkG || vk == vkS || vk == vkT || (vk >= vk1 && vk <= vk9)
		if isLocal {
			if down && !h.heldLocal[vk] {
				h.heldLocal[vk] = true
				switch {
				case vk == vkG:
					if h.cbs.OnToggleGame != nil {
						h.enqueue(h.cbs.OnToggleGame)
					}
				case vk == vkS:
					if h.cbs.OnToggleStats != nil {
						h.enqueue(h.cbs.OnToggleStats)
					}
				case vk == vkT:
					if h.cbs.OnQuickText != nil {
						h.enqueue(h.cbs.OnQuickText)
					}
				case vk >= vk1 && vk <= vk9:
					if h.cbs.OnSwitchDisplay != nil {
						dispID := int(vk-vk1) + 1
						cb := h.cbs.OnSwitchDisplay
						h.enqueue(func() { cb(dispID) })
					}
				}
			}
			return 1
		}
	}

	if !h.enabled.Load() && !h.gameMode.Load() {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	}

	shouldIntercept := false
	switch vk {
	case vkLWin, vkRWin, vkSnapshot:
		shouldIntercept = true
	case vkTab:
		if altDown {
			shouldIntercept = true
		}
	case vkF4:
		if altDown {
			shouldIntercept = true
		}
	case vkEscape:
		if ctrlDown || altDown {
			shouldIntercept = true
		}
	}

	if shouldIntercept {
		if down {
			h.heldIntercepted[vk] = true
		}
		if h.cbs.OnKey != nil {
			k := InterceptedKey{
				VK:       vk,
				Scan:     uint16(info.ScanCode),
				Down:     down,
				Extended: (info.Flags & llkhfExtended) != 0,
			}
			cb := h.cbs.OnKey
			h.enqueue(func() { cb(k) })
		}
		return 1
	}

	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}
