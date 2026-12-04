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
	procCreateFontW             = modGdi32.NewProc("CreateFontW")
	procSelectObject            = modGdi32.NewProc("SelectObject")
	procDeleteObject            = modGdi32.NewProc("DeleteObject")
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
	wmUserKeepTop         = 0x0400 + 77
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
			if f := getPrivacyFont(); f != 0 {
				oldFont, _, _ := procSelectObject.Call(hdc, f)
				defer procSelectObject.Call(hdc, oldFont)
			}
			label := windows.StringToUTF16("AirPane 隐私屏已开启 · 远控断开后自动恢复")
			rc.Right -= 24
			rc.Bottom -= 20
			procDrawTextW.Call(
				hdc,
				uintptr(unsafe.Pointer(&label[0])),
				uintptr(len(label)-1),
				uintptr(unsafe.Pointer(&rc)),
				dtRight|dtBottom|dtSingleLine,
			)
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
	mu      sync.Mutex
	active  atomic.Bool
	tid     uint32
	stopCh  chan struct{}
	doneCh  chan struct{}
}

func NewPrivacyScreen() *PrivacyScreen {
	return &PrivacyScreen{}
}

func (p *PrivacyScreen) Enabled() bool {
	return p.active.Load()
}

func (p *PrivacyScreen) SetEnabled(enable bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !enable {
		p.stopLocked()
		return nil
	}
	if p.active.Load() {
		return nil
	}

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

		for _, r := range rects {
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
				readyCh <- fmt.Errorf("创建隐私屏遮罩失败: %w", err)
				return
			}
			// CRITICAL: Apply WDA_EXCLUDEFROMCAPTURE BEFORE showing the window so capture never sees black!
			okAff, _, affErr := procSetWindowDisplayAffinity.Call(hwnd, wdaExcludeFromCapture)
			if okAff == 0 {
				procDestroyWindow.Call(hwnd)
				destroyAll()
				readyCh <- fmt.Errorf("当前 Windows 版本不支持免采集隐私屏 (需 Win10 2004+ / Win11): %v", affErr)
				return
			}
			procSetLayeredWindowAttrs.Call(hwnd, 0, 255, lwaAlpha)
			procSetWindowPos.Call(hwnd, hwndTopMost, uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h), swpNoActivate|swpShowWindow)
			procShowWindow.Call(hwnd, swShowNoActivate)
			hwnds = append(hwnds, hwnd)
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

		var m winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			if m.Message == wmUserKeepTop {
				for _, h := range hwnds {
					procSetWindowPos.Call(h, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
				}
				continue
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		destroyAll()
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
	return nil
}

func (p *PrivacyScreen) stopLocked() {
	if !p.active.Swap(false) {
		return
	}
	if p.stopCh != nil {
		close(p.stopCh)
		p.stopCh = nil
	}
	if p.tid != 0 {
		procPostThreadMessageW.Call(uintptr(p.tid), wmQuit, 0, 0)
		p.tid = 0
	}
	if p.doneCh != nil {
		select {
		case <-p.doneCh:
		case <-time.After(1500 * time.Millisecond):
		}
		p.doneCh = nil
	}
}

func (p *PrivacyScreen) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
}
