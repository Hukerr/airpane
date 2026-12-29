//go:build windows

package winapi

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Distinguish an account with UAC disabled from a failed token lookup.
// An unsplit account retains its original as-invoker behaviour only. It
// cannot opt in to a managed login with elevated input.
var unsplitAccount = sync.OnceValue(func() bool {
	const elevationTypeDefault = 1
	var kind, size uint32
	err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), windows.TokenElevationType,
		(*byte)(unsafe.Pointer(&kind)), 4, &size)
	return err == nil && size == 4 && kind == elevationTypeDefault
})

// Use the signed-in user's ordinary token for the dashboard, media and files.
func ordinaryToken() (windows.Token, error) {
	// The primary integrity of a running host is stable. The common case
	// should not need a process-token query on every filesystem request.
	level := ownIntegrity()
	switch {
	case level == 0:
		return 0, errors.New("无法核实本机进程权限")
	case level < 0x3000 || unsplitAccount():
		return 0, nil
	}
	primary, err := windows.GetCurrentProcessToken().GetLinkedToken()
	if err != nil {
		return 0, errors.New("无法取得当前用户的普通权限，请开启 Windows 用户账户控制后重新登录")
	}
	user, userErr := primary.GetTokenUser()
	self, selfErr := windows.GetCurrentProcessToken().GetTokenUser()
	if userErr != nil || selfErr != nil || !self.User.Sid.Equals(user.User.Sid) ||
		primary.IsElevated() || tokenIntegrity(primary) != 0x2000 {
		primary.Close()
		return 0, errors.New("无法确认同一账户的普通 Windows 权限")
	}
	return primary, nil
}

// Use the split token only around process creation. Go duplicates the
// handles needed by the child, so no process-lifetime token is necessary.
func StartOrdinary(cmd *exec.Cmd) error {
	token, err := ordinaryToken()
	if err != nil {
		return err
	}
	if token != 0 {
		defer token.Close()
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Token = syscall.Token(token)
		defer func() { cmd.SysProcAttr.Token = 0 }()
	}
	return cmd.Start()
}

func CheckOrdinaryAccess() error {
	if ownIntegrity() < 0x3000 || unsplitAccount() {
		return errors.New("管理员窗口控制需要当前 Windows 管理员账户已启用用户账户控制 (UAC)")
	}
	t, err := ordinaryToken()
	if t != 0 {
		t.Close()
	}
	return err
}

// The callback runs synchronously on a pinned thread. Do not dispatch
// filesystem work to another goroutine from inside this scope.
func AsOrdinary(fn func() error) error {
	token, err := ordinaryToken()
	if err != nil {
		return err
	}
	if token == 0 {
		return fn()
	}
	defer token.Close()
	var imp windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &imp); err != nil {
		return err
	}
	defer imp.Close()
	runtime.LockOSThread()
	if err := windows.SetThreadToken(nil, imp); err != nil {
		runtime.UnlockOSThread()
		return err
	}
	defer func() {
		if windows.RevertToSelf() != nil {
			// Never recycle a thread if its token could not be reset.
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
