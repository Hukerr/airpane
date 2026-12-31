//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const standbyName = "AirPaneStandby"

// The service owns only the boot-time power request. User-session capture,
// input and device keys remain in the interactive user's AirPane process.
type standbyService struct{}

func (standbyService) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange}
	SetPreventSystemSleep(!interactiveUserPresent())
	defer SetPreventSystemSleep(false)
	changes <- running
	for request := range requests {
		switch request.Cmd {
		case svc.Interrogate:
			changes <- running
		case svc.SessionChange:
			switch request.EventType {
			case windows.WTS_SESSION_LOGON:
				SetPreventSystemSleep(false)
			case windows.WTS_SESSION_LOGOFF:
				SetPreventSystemSleep(true)
			}
		case svc.Stop, svc.Shutdown:
			changes <- svc.Status{State: svc.StopPending}
			return false, 0
		}
	}
	return false, 0
}

func RunStandby() error { return svc.Run(standbyName, standbyService{}) }

func StandbyInstalled() bool {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+standbyName, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	key.Close()
	return true
}

func RequestStandby(enable bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mode := "remove"
	if enable {
		mode = "install"
	}
	if IsCurrentProcessElevated() {
		return ConfigureStandby(mode)
	}
	return ShellExecuteRunAs(exe, "--configure-standby="+mode, true)
}

func ConfigureStandby(mode string) error {
	if !IsCurrentProcessElevated() || (mode != "install" && mode != "remove") {
		return errors.New("无效的待机服务选项")
	}
	guard, first, err := AcquireSingleInstance(`Global\AirPaneStandbyChange`)
	if err != nil || !first {
		return errStandby
	}
	defer guard.Release()
	root, err := serviceRoot()
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(standbyName)
	if err != nil && !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return err
	}
	if service != nil {
		defer service.Close()
		cfg, err := service.Config()
		if err != nil {
			return err
		}
		target, err := standbyPath(root, cfg)
		if err != nil {
			return err
		}
		if mode == "install" {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			a, e1 := standbyDigest(exe)
			b, e2 := standbyDigest(target)
			if e1 != nil || e2 != nil || a != b {
				return errors.New("旧版待机服务需要更新，请使用“更新待机服务”")
			}
			return nil
		}
		if err = stopStandby(service); err != nil {
			return err
		}
		if err := service.Delete(); err != nil {
			return err
		}
		err = os.Remove(target)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if mode == "remove" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	digest, err := standbyDigest(exe)
	if err != nil {
		return err
	}
	in, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer in.Close()
	target, err := prepareStandby(root, in, digest)
	if err != nil {
		return err
	}
	service, err = manager.CreateService(standbyName, target, mgr.Config{
		StartType: mgr.StartAutomatic, ServiceStartName: `NT AUTHORITY\LocalService`,
		DisplayName: "AirPane 登录前保持唤醒", Description: "开机后等待 Windows 登录期间保持电脑唤醒。",
	}, "--standby-service")
	if err != nil {
		return err
	}
	return service.Close()
}

var querySessionInfo = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

func SessionLocked() bool {
	var sessionID, size uint32
	if windows.ProcessIdToSessionId(uint32(os.Getpid()), &sessionID) != nil {
		return false
	}
	// WTSINFOEXW on Windows x64: DWORD Level, padding, then Level1 data.
	var info *struct {
		Level, Padding, SessionID, State, Flags uint32
	}
	const sessionInfoEx = 25
	ok, _, _ := querySessionInfo.Call(0, uintptr(sessionID), sessionInfoEx, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || info == nil {
		return false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
	return size >= uint32(unsafe.Sizeof(*info)) && info.Level == 1 && info.SessionID == sessionID && info.Flags == 0
}

// Windows itself handles interactive logon and all credentials.
func OpenWindowsLogin(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return errors.New("请选择可直接访问的电脑地址")
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(dir, "mstsc.exe"), "/prompt", "/public", "/v:"+net.JoinHostPort(ip.String(), "3389"))
	if err := StartOrdinary(cmd); err != nil {
		return fmt.Errorf("无法打开 Windows 远程桌面: %w", err)
	}
	go cmd.Wait()
	return nil
}
