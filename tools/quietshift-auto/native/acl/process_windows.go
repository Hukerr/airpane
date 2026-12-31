package acl

import (
	"errors"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CheckProcess is a read-only installation check. expected must be resolved by
// FixedGate.Resolve in the trusted supervisor, never supplied by an IPC peer.
// Always authenticate the worker and measure protocol version/health separately.
func CheckProcess(pid uint32, expected string) error {
	if pid == 0 || Check(expected) != nil {
		return ErrUnsafe
	}
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if e = windows.QueryFullProcessImageName(h, 0, &buf[0], &n); e != nil {
		return e
	}
	actual := windows.UTF16ToString(buf[:n])
	state, e := windows.WaitForSingleObject(h, 0)
	if e != nil || state != uint32(windows.WAIT_TIMEOUT) || !strings.EqualFold(actual, expected) ||
		filepath.Clean(actual) != actual || Check(actual) != nil {
		return ErrUnsafe
	}
	return nil
}

func running(service windows.Handle) (uint32, error) {
	var s windows.SERVICE_STATUS_PROCESS
	var size uint32
	err := windows.QueryServiceStatusEx(service, windows.SC_STATUS_PROCESS_INFO,
		(*byte)(unsafe.Pointer(&s)), uint32(unsafe.Sizeof(s)), &size)
	if err != nil {
		return 0, err
	}
	if s.CurrentState != windows.SERVICE_RUNNING || s.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS || s.ProcessId == 0 {
		return 0, errors.New("expected a running dedicated service process")
	}
	return s.ProcessId, nil
}

// CheckService opens only local SCM query handles. It never installs, starts,
// reconfigures, elevates or stops a service. Reject shared-host services and
// PID changes during observation. name comes from installation policy.
func CheckService(name, expected string) error {
	if name == "" || Check(expected) != nil {
		return ErrUnsafe
	}
	serviceName, e := windows.UTF16PtrFromString(name)
	if e != nil {
		return e
	}
	scm, e := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if e != nil {
		return e
	}
	defer windows.CloseServiceHandle(scm)
	service, e := windows.OpenService(scm, serviceName, windows.SERVICE_QUERY_STATUS)
	if e != nil {
		return e
	}
	defer windows.CloseServiceHandle(service)
	pid, e := running(service)
	if e != nil {
		return e
	}
	if e = CheckProcess(pid, expected); e != nil {
		return e
	}
	end, e := running(service)
	if e != nil || pid != end {
		return ErrUnsafe
	}
	return nil
}
