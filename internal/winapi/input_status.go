//go:build windows

package winapi

import (
	"sync"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

// SendInput does not report whether UIPI caused a failure. Compare integrity
// levels independently. No title, executable path or process ID leaves the PC.
func tokenIntegrity(token windows.Token) uint32 {
	var info struct {
		label windows.Tokenmandatorylabel
		sid   [68]byte // SECURITY_MAX_SID_SIZE
	}
	var n uint32
	if windows.GetTokenInformation(token, windows.TokenIntegrityLevel,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), &n) != nil {
		return 0
	}
	sid := info.label.Label.Sid
	if sid == nil || !sid.IsValid() || sid.SubAuthorityCount() != 1 {
		return 0
	}
	return sid.SubAuthority(0)
}

var ownIntegrity = sync.OnceValue(func() uint32 {
	return tokenIntegrity(windows.GetCurrentProcessToken())
})

func processIntegrity(pid uint32) uint32 {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token) != nil {
		return 0
	}
	defer token.Close()
	return tokenIntegrity(token)
}

// InputMonitor is owned by one active video loop. A stationary foreground
// window only needs a cheap handle/PID check, never one token open per event.
type InputMonitor struct {
	hwnd   uintptr
	pid    uint32
	higher bool
}

func (m *InputMonitor) Status(inj *InputInjector) string {
	hwnd, _, _ := procGetForegroundWindow.Call()
	var pid uint32
	if hwnd != 0 {
		procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	}
	return m.observe(inj, hwnd, pid, func(pid uint32) bool {
		self := ownIntegrity()
		return self != 0 && processIntegrity(pid) > self
	})
}

func (m *InputMonitor) observe(inj *InputInjector, hwnd uintptr, pid uint32, higher func(uint32) bool) string {
	// Focus can be temporarily empty between two windows. Don't drop a
	// warning or retry a release until Windows has a target again.
	if hwnd != 0 && pid != 0 && (hwnd != m.hwnd || pid != m.pid) {
		previousHigher := m.higher
		m.hwnd, m.pid = hwnd, pid
		m.higher = higher(pid)
		if previousHigher && !m.higher {
			// A failure belonging to the old window should not leave a second
			// warning after the user has already switched back to the desktop.
			inj.lastFailure.Store(0)
		}
	}
	if !m.higher && hwnd != 0 && pid != 0 {
		inj.release(true)
	}
	return inputStatus(m.higher, inj.lastFailure.Load(), time.Now().UnixMilli())
}

func inputStatus(higher bool, lastFailure, now int64) string {
	switch {
	case higher:
		return "higher"
	case lastFailure > 0 && now >= lastFailure && now-lastFailure < 4000:
		return "blocked"
	default:
		return ""
	}
}

// ShowDesktop requests the standard Explorer action for a user click. This
// does not operate a protected window, send keystrokes or request elevation.
func ShowDesktop() error {
	return withShellApartment(func() error {
		shell, err := createDispatch("Shell.Application")
		if err != nil {
			return err
		}
		defer shell.Release()
		result, err := oleutil.CallMethod(shell, "MinimizeAll")
		if result != nil {
			result.Clear()
		}
		return err
	})
}
