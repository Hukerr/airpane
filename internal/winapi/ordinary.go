//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Distinguish an account with UAC disabled from a failed token lookup.
// An unsplit account retains its original as-invoker behaviour only. It
// cannot opt in to a managed login with elevated input.
var unsplitAccount = sync.OnceValue(func() bool {
	const elevationTypeDefault = 1
	kind, err := tokenValue(windows.GetCurrentProcessToken(), windows.TokenElevationType)
	return err == nil && kind == elevationTypeDefault
})

// Children always use a verified ordinary primary token in managed mode.
func StartOrdinary(cmd *exec.Cmd) error {
	access, err := getOrdinaryAccess()
	if err != nil {
		return err
	}
	if access.process != 0 {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Token = syscall.Token(access.process)
		defer func() { cmd.SysProcAttr.Token = 0 }()
	}
	return cmd.Start()
}

func CheckOrdinaryAccess() error {
	if ownIntegrity() < 0x3000 || unsplitAccount() {
		return errors.New("管理员窗口控制需要当前 Windows 管理员账户已启用用户账户控制 (UAC)")
	}
	// Actually switch the thread, not just query the linked account.
	return AsOrdinary(func() error {
		if tokenIntegrity(windows.GetCurrentThreadEffectiveToken()) != 0x2000 {
			return ErrOrdinaryAccess
		}
		return nil
	})
}

// At login the shell can appear shortly after the scheduled tray. Only
// this startup path waits, and only for a missing interactive desktop.
func WaitForOrdinaryDesktop() error {
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := CheckOrdinaryAccess()
		if !errors.Is(err, errDesktopStarting) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// The callback runs synchronously on a pinned thread. Do not dispatch
// filesystem work to another goroutine from inside this scope.
func AsOrdinary(fn func() error) error {
	access, err := getOrdinaryAccess()
	if err != nil {
		return err
	}
	if access.thread == 0 {
		return fn()
	}
	return withOrdinaryThread(access.thread, fn)
}

func withOrdinaryThread(imp windows.Token, fn func() error) error {
	runtime.LockOSThread()
	var previous windows.Token
	err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, true, &previous)
	if err != nil && !errors.Is(err, windows.ERROR_NO_TOKEN) {
		runtime.UnlockOSThread()
		return fmt.Errorf("%w（%w）", ErrOrdinaryAccess, err)
	}
	if previous != 0 {
		defer previous.Close()
	}
	if err := windows.SetThreadToken(nil, imp); err != nil {
		runtime.UnlockOSThread()
		return fmt.Errorf("%w（%w）", ErrOrdinaryAccess, err)
	}
	defer func() {
		// A nested write must return to its caller's ordinary identity.
		// Never return a thread to the runtime with a stale identity.
		if windows.SetThreadToken(nil, previous) != nil {
			runtime.Goexit()
		}
		runtime.UnlockOSThread()
	}()
	return fn()
}

// State shared by a regular dashboard and a privileged tray belongs to
// the signed-in user. Never open a predictable .tmp path for truncation.
func WriteUserData(path string, data []byte) error {
	return AsOrdinary(func() error {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		f, err := os.CreateTemp(dir, ".airpane-*.tmp")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		_, writeErr := f.Write(data)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return err
		}
		return os.Rename(f.Name(), path)
	})
}

func OrdinaryFiles(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := AsOrdinary(func() error { next(w, r); return nil }); err != nil {
			http.Error(w, "无法以普通用户权限访问文件", http.StatusForbidden)
		}
	}
}
