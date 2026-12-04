//go:build windows

package winapi

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modGdi32                    = windows.NewLazySystemDLL("gdi32.dll")
	procSetWindowDisplayAffinity = modUser32.NewProc("SetWindowDisplayAffinity")
	procSetLayeredWindowAttrs   = modUser32.NewProc("SetLayeredWindowAttributes")
	procBeginPaint              = modUser32.NewProc("BeginPaint")
	procEndPaint                = modUser32.NewProc("EndPaint")
	procFillRect                = modUser32.NewProc("FillRect")
	procDrawTextW               = modUser32.NewProc("DrawTextW")
	procGetClientRect           = modUser32.NewProc("GetClientRect")
	procGetStockObject          = modGdi32.NewProc("GetStockObject")
	procSetBkMode               = modGdi32.NewProc("SetBkMode")
	procSetTextColor            = modGdi32.NewProc("SetTextColor")
	procCreateFontW              = modGdi32.NewProc("CreateFontW")
	procSelectObject             = modGdi32.NewProc("SelectObject")
	procDeleteObject             = modGdi32.NewProc("DeleteObject")
	procRegisterHotKey           = modUser32.NewProc("RegisterHotKey")
	procUnregisterHotKey         = modUser32.NewProc("UnregisterHotKey")
)

const (
	wdaExcludeFromCapture = 0x00000011 // Win10 2004+ / Win11: physically visible, excluded from DXGI/DWM capture
	wsPopup               = 0x80000000
	wsExTopMost           = 0x00000008
	wsExTransparent       = 0x00000020
	wsExToolWindow        = 0x00000080
	wsExLayered           = 0x00080000
	wsExNoActivate        = 0x08000000
	lwaAlpha              = 0x00000002
	swShowNoActivate      = 4
	hwndTopMost           = ^uintptr(0) // (HWND)-1
	swpNoSize             = 0x0001
	swpNoMove             = 0x0002
	swpNoActivate         = 0x0010
	swpShowWindow         = 0x0040
	wmPaint               = 0x000F
	wmEraseBkgnd          = 0x0014
	wmDisplayChange       = 0x007E
	wmHotKey              = 0x0312
	wmUserKeepTop         = 0x0400 + 77
	wmUserRebuild         = 0x0400 + 78
	modAlt                = 0x0001
	modControl            = 0x0002
	modShift              = 0x0004
	modNoRepeat           = 0x4000
	vkP                   = 0x50
	privacyEscapeHotkeyID = 0xA19E
	blackBrush            = 4
	transparentBk         = 1
	dtRight               = 0x00000002
	dtBottom              = 0x00000008
	dtSingleLine          = 0x00000020
)

type paintStruct struct {
	HDC        uintptr
	FErase     int32
	RcPaint    rect
	FRestore   int32
	FIncUpdate int32
	RgbReserve [32]byte
}

var (
	privacyWndProcOnce sync.Once
	privacyWndProcPtr  uintptr
	privacyClassOnce   sync.Once
	privacyFontOnce    sync.Once
	privacyFontHandle  uintptr
)

func getPrivacyFont() uintptr {
	privacyFontOnce.Do(func() {
		face, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
		h, _, _ := procCreateFontW.Call(
			uintptr(^uint32(15)+1), // -15px
			0, 0, 0,
			400, // normal weight
			0, 0, 0,
			1, // DEFAULT_CHARSET
			0, 0,
			5, // CLEARTYPE_QUALITY
			0,
			uintptr(unsafe.Pointer(face)),
		)
		privacyFontHandle = h
	})
	return privacyFontHandle
}

func privacyWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmEraseBkgnd:
		return 1
	case wmDisplayChange:
		curTid, _, _ := procGetCurrentThreadId.Call()
		if curTid != 0 {
			procPostThreadMessageW.Call(curTid, wmUserRebuild, 0, 0)
		}
		return 0
	case wmPaint:
		var ps paintStruct
		hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 {
			var rc rect
			procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			brush, _, _ := procGetStockObject.Call(blackBrush)
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)

			// Subtle dimmed privacy indicator in bottom-right corner
			procSetBkMode.Call(hdc, transparentBk)
			procSetTextColor.Call(hdc, 0x00343438) // subtle dark gray (BGR)
			var oldFont uintptr
			if f := getPrivacyFont(); f != 0 {
				oldFont, _, _ = procSelectObject.Call(hdc, f)
			}
			label := windows.StringToUTF16("AirPane 隐私屏已开启 · 按 Ctrl+Alt+Shift+P 可本机随时退出")
			rc.Right -= 24
			rc.Bottom -= 20
			procDrawTextW.Call(
				hdc,
				uintptr(unsafe.Pointer(&label[0])),
				uintptr(len(label)-1),
				uintptr(unsafe.Pointer(&rc)),
				dtRight|dtBottom|dtSingleLine,
			)
			if oldFont != 0 {
				procSelectObject.Call(hdc, oldFont)
			}
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func ensurePrivacyWindowClass() (uintptr, error) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	privacyWndProcOnce.Do(func() {
		privacyWndProcPtr = syscall.NewCallback(privacyWndProc)
	})
	var regErr error
	privacyClassOnce.Do(func() {
		className, _ := windows.UTF16PtrFromString("AirPanePrivacyCurtainClass")
		brush, _, _ := procGetStockObject.Call(blackBrush)
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   privacyWndProcPtr,
			HInstance:     hInst,
			HbrBackground: brush,
			LpszClassName: className,
		}
		atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			regErr = err
		}
	})
	return hInst, regErr
}

// PrivacyScreen blacks out all physical monitors on the host while remaining invisible
// to DXGI Desktop Duplication / DWM capture via WDA_EXCLUDEFROMCAPTURE (Win10 2004+ / Win11),
// so the remote controller sees the real desktop and clicks straight through to real windows.
type PrivacyScreen struct {
	mu           sync.Mutex
	active       atomic.Bool
	tid          uint32
	stopCh       chan struct{}
	doneCh       chan struct{}
	autoOffTimer *time.Timer
	onEscape     func()
}

func NewPrivacyScreen() *PrivacyScreen {
	return &PrivacyScreen{}
}

// SetOnEscape registers a callback invoked when the local user dismisses the privacy curtain
// via the emergency Ctrl+Alt+Shift+P hotkey or when a timed preview auto-expires.
func (p *PrivacyScreen) SetOnEscape(fn func()) {
	p.mu.Lock()
	p.onEscape = fn
	p.mu.Unlock()
}

func (p *PrivacyScreen) Enabled() bool {
	return p.active.Load()
}

func collectPrivacyRects() []rect {
	displays, _ := EnumDisplays()
	var rects []rect
	for _, d := range displays {
		if d.Width > 0 && d.Height > 0 {
			rects = append(rects, rect{
				Left:   int32(d.X),
				Top:    int32(d.Y),
				Right:  int32(d.X + d.Width),
				Bottom: int32(d.Y + d.Height),
			})
		}
	}
	if len(rects) == 0 {
		vx := getSystemMetrics(smXVirtualScreen)
		vy := getSystemMetrics(smYVirtualScreen)
		vw := getSystemMetrics(smCXVirtualScreen)
		vh := getSystemMetrics(smCYVirtualScreen)
		if vw <= 0 || vh <= 0 {
			vw, vh = 1920, 1080
		}
		rects = append(rects, rect{Left: int32(vx), Top: int32(vy), Right: int32(vx + vw), Bottom: int32(vy + vh)})
	}
	return rects
}

func (p *PrivacyScreen) SetEnabled(enable bool) error {
	return p.SetEnabledFor(enable, 0)
}

// SetEnabledFor toggles the privacy curtain and optionally schedules a daemon-side auto-off timer
// (used by "测试 5 秒" so closing the Hub window can NEVER leave the screen permanently black!).
func (p *PrivacyScreen) SetEnabledFor(enable bool, autoOff time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.autoOffTimer != nil {
		p.autoOffTimer.Stop()
		p.autoOffTimer = nil
	}

	if !enable {
		p.stopLocked()
		return nil
	}
	if p.active.Load() {
		if autoOff > 0 {
			p.scheduleAutoOffLocked(autoOff)
		}
		return nil
	}

	rects := collectPrivacyRects()

	readyCh := make(chan error, 1)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	var tid atomic.Uint32

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		curTid, _, _ := procGetCurrentThreadId.Call()
		tid.Store(uint32(curTid))

		hInst, err := ensurePrivacyWindowClass()
		if err != nil {
			readyCh <- fmt.Errorf("注册隐私屏窗口类失败: %w", err)
			return
		}
		className, _ := windows.UTF16PtrFromString("AirPanePrivacyCurtainClass")
		title, _ := windows.UTF16PtrFromString("AirPane Privacy Curtain")

		var hwnds []uintptr
		destroyAll := func() {
			for _, h := range hwnds {
				if h != 0 {
					procDestroyWindow.Call(h)
				}
			}
			hwnds = nil
		}

		createCurtains := func(rs []rect) error {
			destroyAll()
			for _, r := range rs {
				w := int(r.Right - r.Left)
				h := int(r.Bottom - r.Top)
				hwnd, _, err := procCreateWindowExW.Call(
					wsExTopMost|wsExToolWindow|wsExTransparent|wsExNoActivate|wsExLayered,
					uintptr(unsafe.Pointer(className)),
					uintptr(unsafe.Pointer(title)),
					wsPopup,
					uintptr(r.Left),
					uintptr(r.Top),
					uintptr(w),
					uintptr(h),
					0, 0, hInst, 0,
				)
				if hwnd == 0 {
					destroyAll()
					return fmt.Errorf("创建隐私屏遮罩失败: %w", err)
				}
				// CRITICAL: Apply WDA_EXCLUDEFROMCAPTURE BEFORE showing the window so capture never sees black!
				okAff, _, affErr := procSetWindowDisplayAffinity.Call(hwnd, wdaExcludeFromCapture)
				if okAff == 0 {
					procDestroyWindow.Call(hwnd)
					destroyAll()
					return fmt.Errorf("当前 Windows 版本不支持免采集隐私屏 (需 Win10 2004+ / Win11): %v", affErr)
				}
				procSetLayeredWindowAttrs.Call(hwnd, 0, 255, lwaAlpha)
				procSetWindowPos.Call(hwnd, hwndTopMost, uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h), swpNoActivate|swpShowWindow)
				procShowWindow.Call(hwnd, swShowNoActivate)
				hwnds = append(hwnds, hwnd)
			}
			return nil
		}

		if err := createCurtains(rects); err != nil {
			readyCh <- err
			return
		}

		// Local emergency escape hotkey: Ctrl+Alt+Shift+P ALWAYS dismisses the black curtain!
		hotkeyOK, _, _ := procRegisterHotKey.Call(0, privacyEscapeHotkeyID, modControl|modAlt|modShift|modNoRepeat, vkP)
		if hotkeyOK != 0 {
			defer procUnregisterHotKey.Call(0, privacyEscapeHotkeyID)
		}

		// Periodically re-assert topmost without stealing focus so taskbar/new popups never peek over curtain
		go func() {
			tk := time.NewTicker(1500 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stopCh:
					return
				case <-tk.C:
					if id := tid.Load(); id != 0 {
						procPostThreadMessageW.Call(uintptr(id), wmUserKeepTop, 0, 0)
					}
				}
			}
		}()

		readyCh <- nil

		escaped := false
		var m winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			switch m.Message {
			case wmHotKey:
				if m.WParam == privacyEscapeHotkeyID {
					escaped = true
					destroyAll()
					goto doneLoop
				}
			case wmUserKeepTop:
				for _, h := range hwnds {
					procSetWindowPos.Call(h, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
				}
				continue
			case wmUserRebuild:
				_ = createCurtains(collectPrivacyRects())
				continue
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	doneLoop:
		destroyAll()
		if escaped {
			p.mu.Lock()
			p.active.Store(false)
			if p.autoOffTimer != nil {
				p.autoOffTimer.Stop()
				p.autoOffTimer = nil
			}
			if p.stopCh == stopCh {
				close(p.stopCh)
				p.stopCh = nil
			}
			p.tid = 0
			p.doneCh = nil
			cb := p.onEscape
			p.mu.Unlock()
			if cb != nil {
				go cb()
			}
		}
	}()

	if err := <-readyCh; err != nil {
		close(stopCh)
		<-doneCh
		return err
	}
	p.tid = tid.Load()
	p.stopCh = stopCh
	p.doneCh = doneCh
	p.active.Store(true)
	if autoOff > 0 {
		p.scheduleAutoOffLocked(autoOff)
	}
	return nil
}

func (p *PrivacyScreen) scheduleAutoOffLocked(d time.Duration) {
	p.autoOffTimer = time.AfterFunc(d, func() {
		p.mu.Lock()
		p.autoOffTimer = nil
		wasActive := p.active.Load()
		p.stopLocked()
		cb := p.onEscape
		p.mu.Unlock()
		if wasActive && cb != nil {
			cb()
		}
	})
}

func (p *PrivacyScreen) stopLocked() {
	if p.autoOffTimer != nil {
		p.autoOffTimer.Stop()
		p.autoOffTimer = nil
	}
	if !p.active.Load() {
		return
	}
	if p.stopCh != nil {
		close(p.stopCh)
		p.stopCh = nil
	}
	if p.tid != 0 {
		for i := 0; i < 4; i++ {
			r, _, _ := procPostThreadMessageW.Call(uintptr(p.tid), wmQuit, 0, 0)
			if r != 0 {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	if p.doneCh != nil {
		select {
		case <-p.doneCh:
			p.active.Store(false)
			p.tid = 0
			p.doneCh = nil
		case <-time.After(2500 * time.Millisecond):
			// Retry once more; keep active=true if the curtain thread still refused to tear down
			if p.tid != 0 {
				procPostThreadMessageW.Call(uintptr(p.tid), wmQuit, 0, 0)
			}
		}
	} else {
		p.active.Store(false)
		p.tid = 0
	}
}

func (p *PrivacyScreen) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
}
