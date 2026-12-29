//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"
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
	SetPreventSystemSleep(true)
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
	if mode != "install" && mode != "remove" {
		return errors.New("无效的待机服务选项")
	}
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return err
	}
	target := filepath.Join(root, "AirPane", "AirPaneStandby.exe")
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
		if mode == "install" {
			return nil
		}
		state, err := service.Query()
		if err != nil {
			return err
		}
		if state.State != svc.Stopped {
			if _, err = service.Control(svc.Stop); err != nil {
				return err
			}
			deadline := time.Now().Add(6 * time.Second)
			for state.State != svc.Stopped {
				if time.Now().After(deadline) {
					return errors.New("待机服务停止超时")
				}
				time.Sleep(100 * time.Millisecond)
				if state, err = service.Query(); err != nil {
					return err
				}
			}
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
	if err := copyFileAtomic(exe, target); err != nil {
		return err
	}
	service, err = manager.CreateService(standbyName, target, mgr.Config{
		StartType: mgr.StartAutomatic, ServiceStartName: `NT AUTHORITY\LocalService`,
		DisplayName: "AirPane 登录前保持唤醒", Description: "开机后等待 Windows 登录期间保持电脑唤醒。",
	}, "--standby-service")
	if err != nil {
		_ = os.Remove(target)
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
