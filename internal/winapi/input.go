//go:build windows

package winapi

import (
	"math"
	"sync"
	"unsafe"

	"airpane/internal/protocol"
)

var (
	procSendInput        = modUser32.NewProc("SendInput")
	procGetSystemMetrics = modUser32.NewProc("GetSystemMetrics")
	procMapVirtualKeyW   = modUser32.NewProc("MapVirtualKeyW")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseEventfMove        = 0x0001
	mouseEventfLeftDown    = 0x0002
	mouseEventfLeftUp      = 0x0004
	mouseEventfRightDown   = 0x0008
	mouseEventfRightUp     = 0x0010
	mouseEventfMiddleDown  = 0x0020
	mouseEventfMiddleUp    = 0x0040
	mouseEventfXDown       = 0x0080
	mouseEventfXUp         = 0x0100
	mouseEventfWheel       = 0x0800
	mouseEventfHWheel      = 0x01000
	mouseEventfVirtualDesk = 0x4000
	mouseEventfAbsolute    = 0x8000

	xButton1 = 0x0001
	xButton2 = 0x0002

	keyEventfExtendedKey = 0x0001
	keyEventfKeyUp       = 0x0002
	keyEventfUnicode     = 0x0004

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	mapvkVKToVSC = 0
)

// Exact 40-byte Windows amd64 INPUT structures.
type mouseInput struct {
	Dx          int32
	Dy          int32
	MouseData   uint32
	DwFlags     uint32
	Time        uint32
	_pad        uint32
	DwExtraInfo uintptr
}

type keybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	_pad        uint32
	DwExtraInfo uintptr
	_pad2       [8]byte
}

type winMouseInput struct {
	Type uint32
	_pad uint32
	Mi   mouseInput
}

type winKeybdInput struct {
	Type uint32
	_pad uint32
	Ki   keybdInput
}

// InputInjector safely injects mouse and keyboard events into Windows and tracks
// held keys/buttons so ReleaseAll guarantees zero stuck keys on disconnect.
type InputInjector struct {
	mu          sync.Mutex
	heldKeys    map[uint16]bool
	heldButtons map[int]bool
}

func NewInputInjector() *InputInjector {
	return &InputInjector{
		heldKeys:    make(map[uint16]bool),
		heldButtons: make(map[int]bool),
	}
}

func getSystemMetrics(idx int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(idx))
	return int(int32(r))
}

func mapDisplayNormToVirtual(disp protocol.DisplayInfo, nx, ny float64) (int32, int32) {
	if nx < 0 {
		nx = 0
	} else if nx > 1 {
		nx = 1
	}
	if ny < 0 {
		ny = 0
	} else if ny > 1 {
		ny = 1
	}

	px := math.Round(float64(disp.X) + nx*float64(disp.Width-1))
	py := math.Round(float64(disp.Y) + ny*float64(disp.Height-1))

	vx := float64(getSystemMetrics(smXVirtualScreen))
	vy := float64(getSystemMetrics(smYVirtualScreen))
	vw := float64(getSystemMetrics(smCXVirtualScreen))
	vh := float64(getSystemMetrics(smCYVirtualScreen))
	if vw <= 1 {
		vw = float64(disp.Width)
	}
	if vh <= 1 {
		vh = float64(disp.Height)
	}

	// Exact inverse of Windows win32k's floor(Dx * vw / 65536) formula:
	// aim at exact integer pixel center (px - vx + 0.5) so every single pixel across all 5 monitors
	// maps with 0-pixel rounding drift (never off-by-1 at boundaries).
	absX := int32(math.Round((px - vx + 0.5) * 65536.0 / vw))
	absY := int32(math.Round((py - vy + 0.5) * 65536.0 / vh))
	if absX < 0 {
		absX = 0
	} else if absX > 65535 {
		absX = 65535
	}
	if absY < 0 {
		absY = 0
	} else if absY > 65535 {
		absY = 65535
	}
	return absX, absY
}

func sendMouseInputRaw(mi mouseInput) {
	in := winMouseInput{Type: inputMouse, Mi: mi}
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKeybdInputRaw(ki keybdInput) {
	in := winKeybdInput{Type: inputKeyboard, Ki: ki}
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

// StartVoiceTyping invokes Windows' own Win+H shortcut only for the local
// editor. No microphone stream or audio permission is needed by AirPane.
func (h *HotkeyHook) StartVoiceTyping() bool {
	if !h.connected.Load() || !h.localInput.Load() || !IsWindowForeground(h.targetHWND.Load()) {
		return false
	}
	const vkH = 0x48
	for _, key := range []int{vkControl, vkMenu, 0x10, vkLWin, vkRWin, vkH} {
		if isKeyDown(key) {
			return false
		}
	}
	keys := [...]winKeybdInput{
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkLWin, DwFlags: keyEventfExtendedKey}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkH}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkH, DwFlags: keyEventfKeyUp}},
		{Type: inputKeyboard, Ki: keybdInput{WVk: vkLWin, DwFlags: keyEventfExtendedKey | keyEventfKeyUp}},
	}
	n, _, _ := procSendInput.Call(uintptr(len(keys)), uintptr(unsafe.Pointer(&keys[0])), unsafe.Sizeof(keys[0]))
	if n == 2 {
		sendKeybdInputRaw(keys[2].Ki)
	}
	if n > 0 && n < uintptr(len(keys)) {
		sendKeybdInputRaw(keys[3].Ki)
	}
	return n == uintptr(len(keys))
}

// MoveMouseAbsolute moves the cursor to normalized (nx, ny) within the given monitor.
func (inj *InputInjector) MoveMouseAbsolute(disp protocol.DisplayInfo, nx, ny float64) {
	absX, absY := mapDisplayNormToVirtual(disp, nx, ny)
	sendMouseInputRaw(mouseInput{
		Dx:      absX,
		Dy:      absY,
		DwFlags: mouseEventfMove | mouseEventfAbsolute | mouseEventfVirtualDesk,
	})
}

// MoveMouseRelative injects raw relative delta mouse movement (Game Mode / FPS).
func (inj *InputInjector) MoveMouseRelative(dx, dy int32) {
	if dx == 0 && dy == 0 {
		return
	}
	sendMouseInputRaw(mouseInput{
		Dx:      dx,
		Dy:      dy,
		DwFlags: mouseEventfMove,
	})
}

// MouseButton injects a mouse button press or release, optionally moving to (nx, ny) first.
func (inj *InputInjector) MouseButton(disp protocol.DisplayInfo, button int, down bool, hasPos bool, nx, ny float64) {
	var flags uint32
	var data uint32

	switch button {
	case 0:
		if down {
			flags = mouseEventfLeftDown
		} else {
			flags = mouseEventfLeftUp
		}
	case 1:
		if down {
			flags = mouseEventfMiddleDown
		} else {
			flags = mouseEventfMiddleUp
		}
	case 2:
		if down {
			flags = mouseEventfRightDown
		} else {
			flags = mouseEventfRightUp
		}
	case 3:
		data = xButton1
		if down {
			flags = mouseEventfXDown
		} else {
			flags = mouseEventfXUp
		}
	case 4:
		data = xButton2
		if down {
			flags = mouseEventfXDown
		} else {
			flags = mouseEventfXUp
		}
	default:
		return
	}

	mi := mouseInput{MouseData: data, DwFlags: flags}
	if hasPos {
		absX, absY := mapDisplayNormToVirtual(disp, nx, ny)
		mi.Dx = absX
		mi.Dy = absY
		mi.DwFlags |= mouseEventfMove | mouseEventfAbsolute | mouseEventfVirtualDesk
	}

	inj.mu.Lock()
	if down {
		inj.heldButtons[button] = true
	} else {
		delete(inj.heldButtons, button)
	}
	inj.mu.Unlock()

	sendMouseInputRaw(mi)
}

// MouseWheel injects vertical (dy) and/or horizontal (dx) mouse wheel deltas.
func (inj *InputInjector) MouseWheel(dx, dy int32) {
	if dy != 0 {
		sendMouseInputRaw(mouseInput{
			MouseData: uint32(dy),
			DwFlags:   mouseEventfWheel,
		})
	}
	if dx != 0 {
		sendMouseInputRaw(mouseInput{
			MouseData: uint32(dx),
			DwFlags:   mouseEventfHWheel,
		})
	}
}

func isExtendedVK(vk uint16) bool {
	switch vk {
	case 0x21, 0x22, 0x23, 0x24, // PgUp, PgDn, End, Home
		0x25, 0x26, 0x27, 0x28, // Arrows
		0x2C, 0x2D, 0x2E, // PrtSc, Insert, Delete
		0x5B, 0x5C, 0x5D, // LWin, RWin, Apps
		0x6F,       // Numpad Divide
		0x90,       // NumLock
		0xA3, 0xA5: // RControl, RMenu
		return true
	}
	return false
}

// KeyEvent injects a keyboard press or release with both VK and ScanCode for game compatibility.
func (inj *InputInjector) KeyEvent(vk, scan uint16, down, extended bool) {
	if vk == 0 && scan == 0 {
		return
	}
	if scan == 0 && vk != 0 {
		r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVKToVSC)
		scan = uint16(r)
	}
	var flags uint32
	if !down {
		flags |= keyEventfKeyUp
	}
	if extended || isExtendedVK(vk) {
		flags |= keyEventfExtendedKey
	}

	inj.mu.Lock()
	if vk != 0 {
		if down {
			inj.heldKeys[vk] = true
		} else {
			delete(inj.heldKeys, vk)
		}
	}
	inj.mu.Unlock()

	sendKeybdInputRaw(keybdInput{
		WVk:     vk,
		WScan:   scan,
		DwFlags: flags,
	})
}

// SendUnicodeText types arbitrary Unicode text (e.g. Chinese characters from upstairs IME)
// directly into the focused downstairs Windows control without IME state conflicts.
func (inj *InputInjector) SendUnicodeText(text string) {
	if text == "" {
		return
	}
	sendCode := func(code uint16) {
		sendKeybdInputRaw(keybdInput{WScan: code, DwFlags: keyEventfUnicode})
		sendKeybdInputRaw(keybdInput{WScan: code, DwFlags: keyEventfUnicode | keyEventfKeyUp})
	}
	for _, r := range text {
		if r == '\r' {
			continue
		}
		if r == '\n' {
			inj.KeyEvent(0x0D, 0, true, false)
			inj.KeyEvent(0x0D, 0, false, false)
			continue
		}
		if r <= 0xFFFF {
			sendCode(uint16(r))
		} else {
			r -= 0x10000
			sendCode(uint16(0xD800 + (r >> 10)))
			sendCode(uint16(0xDC00 + (r & 0x3FF)))
		}
	}
}

// ReleaseAll releases every currently pressed key and mouse button.
func (inj *InputInjector) ReleaseAll() {
	inj.mu.Lock()
	keys := make([]uint16, 0, len(inj.heldKeys))
	for vk := range inj.heldKeys {
		keys = append(keys, vk)
	}
	buttons := make([]int, 0, len(inj.heldButtons))
	for btn := range inj.heldButtons {
		buttons = append(buttons, btn)
	}
	inj.heldKeys = make(map[uint16]bool)
	inj.heldButtons = make(map[int]bool)
	inj.mu.Unlock()

	for _, vk := range keys {
		r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVKToVSC)
		flags := uint32(keyEventfKeyUp)
		if isExtendedVK(vk) {
			flags |= keyEventfExtendedKey
		}
		sendKeybdInputRaw(keybdInput{WVk: vk, WScan: uint16(r), DwFlags: flags})
	}
	for _, btn := range buttons {
		inj.MouseButton(protocol.DisplayInfo{}, btn, false, false, 0, 0)
	}
}
