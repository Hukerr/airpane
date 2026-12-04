//go:build windows

package winapi

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modShell32 = windows.NewLazySystemDLL("shell32.dll")

	procShellNotifyIconW    = modShell32.NewProc("Shell_NotifyIconW")
	procRegisterClassExW    = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW     = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow       = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW      = modUser32.NewProc("DefWindowProcW")
	procCallWindowProcW     = modUser32.NewProc("CallWindowProcW")
	procTranslateMessage    = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW    = modUser32.NewProc("DispatchMessageW")
	procPostMessageW        = modUser32.NewProc("PostMessageW")
	procPostQuitMessage     = modUser32.NewProc("PostQuitMessage")
	procRegisterWindowMsgW  = modUser32.NewProc("RegisterWindowMessageW")
	procShowWindow          = modUser32.NewProc("ShowWindow")
	procSetForegroundWindow = modUser32.NewProc("SetForegroundWindow")
	procLoadIconW           = modUser32.NewProc("LoadIconW")
	procCreateIcon          = modUser32.NewProc("CreateIcon")
	procDestroyIcon         = modUser32.NewProc("DestroyIcon")
	procCreatePopupMenu     = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW         = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu      = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu         = modUser32.NewProc("DestroyMenu")
	procGetCursorPos        = modUser32.NewProc("GetCursorPos")
	procGetModuleHandleW    = modKernel32.NewProc("GetModuleHandleW")
)

const (
	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	wmApp           = 0x8000
	wmTrayCallback  = wmApp + 11
	wmClose         = 0x0010
	wmCancelMode    = 0x001F
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205

	swHide    = 0
	swShow    = 5
	swRestore = 9

	gwlpWndProc = ^uintptr(3) // -4

	mfString    = 0x00000000
	mfSeparator = 0x00000800

	tpmReturnCmd   = 0x0100
	tpmRightButton = 0x0002

	menuCmdOpen = 1001
	menuCmdCopy = 1002
	menuCmdQuit = 1003

	idiApplication = 32512
)

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type notifyIconDataW struct {
	CbSize           uint32
	_pad0            uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	_pad1            uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

// ShowAndFocusWindow restores and brings a native Win32 window to the foreground.
func ShowAndFocusWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	procShowWindow.Call(hwnd, swShow)
	procShowWindow.Call(hwnd, swRestore)
	procSetForegroundWindow.Call(hwnd)
}

// HideWindow hides a native Win32 window without destroying it.
func HideWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	procShowWindow.Call(hwnd, swHide)
}

var (
	closeSubMu      sync.Mutex
	closeSubOnce    sync.Once
	closeSubCB      uintptr
	closeSubOrig    uintptr
	closeSubAllow   *atomic.Bool
	closeSubOnHide  func()
)

// InstallCloseToTray subclasses hwnd so clicking the window X button hides it to the tray
// unless allowQuit is true.
func InstallCloseToTray(hwnd uintptr, allowQuit *atomic.Bool, onHide func()) {
	if hwnd == 0 {
		return
	}
	closeSubOnce.Do(func() {
		closeSubCB = syscall.NewCallback(closeToTrayWndProc)
	})
	closeSubMu.Lock()
	closeSubAllow = allowQuit
	closeSubOnHide = onHide
	orig, _, _ := procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, closeSubCB)
	closeSubOrig = orig
	closeSubMu.Unlock()
}

func closeToTrayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmClose {
		if closeSubAllow == nil || !closeSubAllow.Load() {
			HideWindow(hwnd)
			if closeSubOnHide != nil {
				go closeSubOnHide()
			}
			return 0
		}
	}
	r, _, _ := procCallWindowProcW.Call(closeSubOrig, hwnd, uintptr(msg), wParam, lParam)
	return r
}

// createAirPaneTrayIcon builds a crisp 16x16 blue accent icon in memory (zero external .ico file).
func createAirPaneTrayIcon() uintptr {
	const w, h = 16, 16
	// 1bpp AND mask (all 0 = opaque) and 32bpp BGRA XOR mask
	andMask := make([]byte, h*2) // 16 bits per row = 2 bytes, 4-byte aligned? CreateIcon uses WORD aligned (2 bytes)
	xorMask := make([]byte, w*h*4)

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 4
			// Rounded blue square with white monitor glyph inside
			border := (x == 0 || x == w-1) && (y == 0 || y == h-1)
			if border {
				// Transparent corner
				andMask[y*2+(x/8)] |= byte(1 << (7 - (x % 8)))
				continue
			}
			isGlyph := (y >= 3 && y <= 10 && (x == 3 || x == 12)) ||
				((y == 3 || y == 10) && x >= 3 && x <= 12) ||
				(y == 12 && x >= 5 && x <= 10) ||
				(y == 11 && (x == 7 || x == 8))
			if isGlyph {
				xorMask[off+0] = 0xFF // B
				xorMask[off+1] = 0xFF // G
				xorMask[off+2] = 0xFF // R
				xorMask[off+3] = 0xFF // A
			} else {
				xorMask[off+0] = 0xFF // B (accent #4f8cff)
				xorMask[off+1] = 0x8C // G
				xorMask[off+2] = 0x4F // R
				xorMask[off+3] = 0xFF // A
			}
		}
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	icon, _, _ := procCreateIcon.Call(
		hInst,
		w, h,
		1,  // planes
		32, // bpp
		uintptr(unsafe.Pointer(&andMask[0])),
		uintptr(unsafe.Pointer(&xorMask[0])),
	)
	if icon == 0 {
		icon, _, _ = procLoadIconW.Call(0, idiApplication)
	}
	return icon
}

// TrayCallbacks defines actions invoked from the Windows system tray icon.
type TrayCallbacks struct {
	Tooltip string
	OnOpen  func()
	OnCopy  func()
	OnQuit  func()
}

// SystemTray manages a pure-Go Windows notification area icon on a dedicated OS thread,
// automatically re-registering itself if explorer.exe restarts (TaskbarCreated).
type SystemTray struct {
	cbs              TrayCallbacks
	hwnd             atomic.Uintptr
	threadID         atomic.Uint32
	taskbarCreatedId uint32
	nidMu            sync.Mutex
	nid              notifyIconDataW
	stopOnce         sync.Once
	done             chan struct{}
}

var (
	activeTrayMu   sync.RWMutex
	activeTray     *SystemTray
	trayWndProcOnce sync.Once
	trayWndProcCB  uintptr
)

func StartSystemTray(cbs TrayCallbacks) *SystemTray {
	t := &SystemTray{
		cbs:  cbs,
		done: make(chan struct{}),
	}
	activeTrayMu.Lock()
	activeTray = t
	activeTrayMu.Unlock()

	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(t.done)

		tid, _, _ := procGetCurrentThreadId.Call()
		t.threadID.Store(uint32(tid))

		hInst, _, _ := procGetModuleHandleW.Call(0)
		className, _ := windows.UTF16PtrFromString("AirPaneHostTrayClass")

		trayWndProcOnce.Do(func() {
			trayWndProcCB = syscall.NewCallback(trayWndProc)
		})
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   trayWndProcCB,
			HInstance:     hInst,
			LpszClassName: className,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(className)),
			0, 0, 0, 0, 0, 0, 0, hInst, 0,
		)
		t.hwnd.Store(hwnd)
		if hwnd == 0 {
			close(ready)
			return
		}
		defer procDestroyWindow.Call(hwnd)

		icon := createAirPaneTrayIcon()
		defer func() {
			if icon != 0 {
				procDestroyIcon.Call(icon)
			}
		}()

		tbMsgStr, _ := windows.UTF16PtrFromString("TaskbarCreated")
		tbMsg, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(tbMsgStr)))
		t.taskbarCreatedId = uint32(tbMsg)

		var nid notifyIconDataW
		nid.CbSize = uint32(unsafe.Sizeof(nid))
		nid.HWnd = hwnd
		nid.UID = 1
		nid.UFlags = nifMessage | nifIcon | nifTip
		nid.UCallbackMessage = wmTrayCallback
		nid.HIcon = icon
		tip := cbs.Tooltip
		if tip == "" {
			tip = "AirPane · 局域网远控后台运行中"
		}
		tipU16, _ := windows.UTF16FromString(tip)
		copy(nid.SzTip[:len(nid.SzTip)-1], tipU16)
		t.nidMu.Lock()
		t.nid = nid
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid)))
		t.nidMu.Unlock()
		defer func() {
			t.nidMu.Lock()
			procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&t.nid)))
			t.nidMu.Unlock()
		}()

		close(ready)

		var m winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()

	<-ready
	return t
}

// UpdateTooltip dynamically updates the tray icon hover text (e.g. after DHCP assigns LAN IP).
func (t *SystemTray) UpdateTooltip(tip string) {
	if t == nil || t.hwnd.Load() == 0 || tip == "" {
		return
	}
	tipU16, err := windows.UTF16FromString(tip)
	if err != nil {
		return
	}
	t.nidMu.Lock()
	clear(t.nid.SzTip[:])
	copy(t.nid.SzTip[:len(t.nid.SzTip)-1], tipU16)
	t.nid.UFlags = nifMessage | nifIcon | nifTip
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&t.nid)))
	t.nidMu.Unlock()
}

func (t *SystemTray) Stop() {
	t.stopOnce.Do(func() {
		activeTrayMu.Lock()
		if activeTray == t {
			activeTray = nil
		}
		activeTrayMu.Unlock()
		// Cancel any open modal TrackPopupMenu first so WM_CLOSE / WM_QUIT is never dropped!
		if hwnd := t.hwnd.Load(); hwnd != 0 {
			procPostMessageW.Call(hwnd, wmCancelMode, 0, 0)
			procPostMessageW.Call(hwnd, wmClose, 0, 0)
		}
		if tid := t.threadID.Load(); tid != 0 {
			procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
		}
		select {
		case <-t.done:
		case <-time.After(2 * time.Second):
		}
	})
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeTrayMu.RLock()
	t := activeTray
	activeTrayMu.RUnlock()

	if msg == wmClose {
		procPostQuitMessage.Call(0)
		return 0
	}

	if t != nil && t.taskbarCreatedId != 0 && msg == t.taskbarCreatedId {
		// Re-add system tray icon automatically after explorer.exe restarts!
		t.nidMu.Lock()
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid)))
		t.nidMu.Unlock()
		return 0
	}

	if msg == wmTrayCallback {
		if t != nil {
			switch uint32(lParam) {
			case wmLButtonUp:
				if t.cbs.OnOpen != nil {
					go t.cbs.OnOpen()
				}
			case wmRButtonUp:
				showTrayMenu(hwnd, t)
			}
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func showTrayMenu(hwnd uintptr, t *SystemTray) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	openLbl, _ := windows.UTF16PtrFromString("打开 AirPane 主窗口")
	copyLbl, _ := windows.UTF16PtrFromString("复制局域网连接地址")
	quitLbl, _ := windows.UTF16PtrFromString("彻底退出后台服务")

	procAppendMenuW.Call(menu, mfString, menuCmdOpen, uintptr(unsafe.Pointer(openLbl)))
	procAppendMenuW.Call(menu, mfString, menuCmdCopy, uintptr(unsafe.Pointer(copyLbl)))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	procAppendMenuW.Call(menu, mfString, menuCmdQuit, uintptr(unsafe.Pointer(quitLbl)))

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmReturnCmd|tpmRightButton,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	procPostMessageW.Call(hwnd, 0, 0, 0)

	switch cmd {
	case menuCmdOpen:
		if t.cbs.OnOpen != nil {
			go t.cbs.OnOpen()
		}
	case menuCmdCopy:
		if t.cbs.OnCopy != nil {
			go t.cbs.OnCopy()
		}
	case menuCmdQuit:
		if t.cbs.OnQuit != nil {
			go t.cbs.OnQuit()
		}
	}
}
