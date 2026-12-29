//go:build windows

package winapi

import (
	"math"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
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

// Track only events accepted by Windows. A failed release must survive until
// we can send the matching up event again. Never queue blocked presses.
type InputInjector struct {
	mu           sync.Mutex
	heldKeys     map[uint16]keybdInput
	heldButtons  map[int]mouseInput
	retryKeys    map[uint16]bool
	retryButtons map[int]bool
	writeKeys    func([]winKeybdInput) int
	writeMouse   func(mouseInput) bool
	lastFailure  atomic.Int64
}

func NewInputInjector() *InputInjector {
	return &InputInjector{
		heldKeys:     make(map[uint16]keybdInput),
		heldButtons:  make(map[int]mouseInput),
		retryKeys:    make(map[uint16]bool),
		retryButtons: make(map[int]bool),
		writeKeys:    sendKeyboardInputs,
		writeMouse:   sendMouseInputRaw,
	}
}

func (inj *InputInjector) result(ok bool) bool {
	if !ok {
		inj.lastFailure.Store(time.Now().UnixMilli())
	} else if inj.lastFailure.Load() != 0 {
		inj.lastFailure.Store(0)
	}
	return ok
}

func (inj *InputInjector) sendMouse(mi mouseInput) bool {
	ok := inj.writeMouse(mi)
	if ok && mi.DwFlags&mouseEventfMove != 0 && mi.DwFlags & ^uint32(mouseEventfMove|mouseEventfAbsolute|mouseEventfVirtualDesk) == 0 {
		// A move alone doesn't prove that a blocked click or key now works.
		return true
	}
	return inj.result(ok)
}

func getSystemMetrics(idx int) int {
	// Keep the four virtual desktop metrics live without a heap object
	// for the variadic LazyProc.Call arguments on every mouse event.
	r, _, _ := syscall.SyscallN(procGetSystemMetrics.Addr(), uintptr(idx))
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

func sendMouseInputRaw(mi mouseInput) bool {
	in := winMouseInput{Type: inputMouse, Mi: mi}
	n, _, _ := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	return n == 1
}

func sendKeyboardInputs(inputs []winKeybdInput) int {
	n, _, _ := procSendInput.Call(uintptr(len(inputs)), uintptr(unsafe.Pointer(&inputs[0])), unsafe.Sizeof(inputs[0]))
	return int(n)
}

// MoveMouseAbsolute moves the cursor to normalized (nx, ny) within the given monitor.
func (inj *InputInjector) MoveMouseAbsolute(disp protocol.DisplayInfo, nx, ny float64) {
	absX, absY := mapDisplayNormToVirtual(disp, nx, ny)
	inj.sendMouse(mouseInput{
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
	inj.sendMouse(mouseInput{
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
	defer inj.mu.Unlock()
	if !inj.sendMouse(mi) {
		if _, held := inj.heldButtons[button]; held && !down {
			inj.retryButtons[button] = true
		}
		return
	}
	delete(inj.retryButtons, button)
	if down {
		// All five DOWN flags are immediately followed by their UP bit.
		inj.heldButtons[button] = mouseInput{MouseData: data, DwFlags: flags << 1}
	} else {
		delete(inj.heldButtons, button)
	}
}

// MouseWheel injects vertical (dy) and/or horizontal (dx) mouse wheel deltas.
func (inj *InputInjector) MouseWheel(dx, dy int32) {
	if dy != 0 {
		inj.sendMouse(mouseInput{
			MouseData: uint32(dy),
			DwFlags:   mouseEventfWheel,
		})
	}
	if dx != 0 {
		inj.sendMouse(mouseInput{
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

func keyInput(vk, scan uint16, down, extended bool) winKeybdInput {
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

	return winKeybdInput{Type: inputKeyboard, Ki: keybdInput{WVk: vk, WScan: scan, DwFlags: flags}}
}

// SendInput returns the number of accepted records. Retain the exact scan code
// and extended flag so a partially accepted shortcut can also be released.
func (inj *InputInjector) keyboard(inputs []winKeybdInput) bool {
	inj.mu.Lock()
	defer inj.mu.Unlock()
	n := inj.writeKeys(inputs)
	for _, in := range inputs[:n] {
		ki := in.Ki
		if ki.WVk == 0 {
			continue
		}
		delete(inj.retryKeys, ki.WVk)
		if ki.DwFlags&keyEventfKeyUp != 0 {
			delete(inj.heldKeys, ki.WVk)
		} else {
			ki.DwFlags |= keyEventfKeyUp
			inj.heldKeys[ki.WVk] = ki
		}
	}
	for _, in := range inputs[n:] {
		vk := in.Ki.WVk
		if _, held := inj.heldKeys[vk]; held && in.Ki.DwFlags&keyEventfKeyUp != 0 {
			inj.retryKeys[vk] = true
		}
	}
	return inj.result(n == len(inputs))
}

func (inj *InputInjector) KeyEvent(vk, scan uint16, down, extended bool) {
	if vk != 0 || scan != 0 {
		inj.keyboard([]winKeybdInput{keyInput(vk, scan, down, extended)})
	}
}

// Combo submits both halves in one Windows input batch. Ctrl+Shift+Esc
// can otherwise transfer focus to Task Manager before the modifiers go up.
func (inj *InputInjector) Combo(keys ...uint16) bool {
	if len(keys) == 0 {
		return false
	}
	inputs := make([]winKeybdInput, 2*len(keys))
	for i, vk := range keys {
		key := keyInput(vk, 0, true, false)
		inputs[i] = key
		key.Ki.DwFlags |= keyEventfKeyUp
		inputs[len(inputs)-1-i] = key
	}
	return inj.keyboard(inputs)
}

// Stop on the first failure instead of typing the remainder into a different
// window if the local user changes focus.
func (inj *InputInjector) SendUnicodeText(text string) {
	sendCode := func(code uint16) bool {
		return inj.keyboard([]winKeybdInput{
			{Type: inputKeyboard, Ki: keybdInput{WScan: code, DwFlags: keyEventfUnicode}},
			{Type: inputKeyboard, Ki: keybdInput{WScan: code, DwFlags: keyEventfUnicode | keyEventfKeyUp}},
		})
	}
	for _, r := range text {
		switch {
		case r == '\r':
			continue
		case r == '\n':
			if !inj.Combo(0x0D) {
				return
			}
		case r <= 0xFFFF:
			if !sendCode(uint16(r)) {
				return
			}
		default:
			r -= 0x10000
			if !sendCode(uint16(0xD800+(r>>10))) || !sendCode(uint16(0xDC00+(r&0x3FF))) {
				return
			}
		}
	}
}

func (inj *InputInjector) ReleaseAll() {
	inj.release(false)
}

// Retry only failed releases. A new press of the same key cancels any old
// retry, so resuming cannot tear down a new drag or a new shortcut.
func (inj *InputInjector) release(retryOnly bool) {
	inj.mu.Lock()
	defer inj.mu.Unlock()
	for vk, up := range inj.heldKeys {
		if retryOnly && !inj.retryKeys[vk] {
			continue
		}
		if inj.writeKeys([]winKeybdInput{{Type: inputKeyboard, Ki: up}}) == 1 {
			delete(inj.heldKeys, vk)
			delete(inj.retryKeys, vk)
		} else {
			inj.retryKeys[vk] = true
			inj.result(false)
		}
	}
	for btn, up := range inj.heldButtons {
		if retryOnly && !inj.retryButtons[btn] {
			continue
		}
		if inj.writeMouse(up) {
			delete(inj.heldButtons, btn)
			delete(inj.retryButtons, btn)
		} else {
			inj.retryButtons[btn] = true
			inj.result(false)
		}
	}
}
