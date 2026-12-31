//go:build windows

package winapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"airpane/internal/qsnative"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Only LocalService needs extra read/execute access. A pre-existing folder
// must have this exact protected DACL, not merely a familiar path.
const standbyPolicy = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)(A;OICI;0x1200a9;;;LS)"
const standbyBinary = "AirPaneStandby.exe"

var errStandby = errors.New("待机服务路径、版本或运行状态不符合预期，已停止操作")

func serviceRoot() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "AirPane Standby"), nil
}

func serviceCommand(root string, cfg mgr.Config) (string, bool) {
	args, err := windows.DecomposeCommandLine(cfg.BinaryPathName)
	if err != nil || len(args) != 2 || args[1] != "--standby-service" ||
		cfg.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS ||
		!strings.EqualFold(cfg.ServiceStartName, `NT AUTHORITY\LocalService`) {
		return "", false
	}
	old := filepath.Join(filepath.Dir(root), "AirPane", standbyBinary)
	if strings.EqualFold(args[0], old) {
		return old, true
	}
	slot := filepath.Base(filepath.Dir(args[0]))
	b, err := hex.DecodeString(slot)
	if err != nil || len(b) != sha256.Size || slot != strings.ToLower(slot) {
		return "", false
	}
	path := filepath.Join(root, slot, standbyBinary)
	return path, strings.EqualFold(args[0], path)
}

func standbyDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, 256<<20+1))
	if err != nil || n < 1<<20 || n > 256<<20 {
		return "", errStandby
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func standbyPath(root string, cfg mgr.Config) (string, error) {
	path, ok := serviceCommand(root, cfg)
	if !ok {
		return "", errStandby
	}
	for p := path; !strings.EqualFold(p, filepath.Dir(root)); p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || (p == path && !info.Mode().IsRegular()) || (p != path && !info.IsDir()) || filepath.Dir(p) == p {
			return "", errStandby
		}
		name, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return "", errStandby
		}
		attr, err := windows.GetFileAttributes(name)
		if err != nil || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return "", errStandby
		}
	}
	if product, v := AppVersion(path); product != "AirPane" || v == "" {
		return "", errStandby
	}
	return path, nil
}

// Use read-only SCM handles in the ordinary tray. Never infer ownership by
// service name alone. Registry values and command arguments cannot pick a gate.
func InstalledStandby() (path string, gate bool, err error) {
	root, err := serviceRoot()
	if err != nil {
		return "", false, err
	}
	db, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return "", false, err
	}
	defer windows.CloseServiceHandle(db)
	name, _ := windows.UTF16PtrFromString(standbyName)
	h, err := windows.OpenService(db, name, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return "", false, err
	}
	s := &mgr.Service{Handle: h, Name: standbyName}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil {
		return "", false, err
	}
	path, err = standbyPath(root, cfg)
	if err != nil || !strings.EqualFold(filepath.Dir(filepath.Dir(path)), root) {
		return path, false, err
	}
	if qsnative.CheckACL(path) != nil || checkDirectoryPolicy(root, standbyPolicy) != nil || checkDirectoryPolicy(filepath.Dir(path), standbyPolicy) != nil {
		return "", false, errStandby
	}
	sum, err := standbyDigest(path)
	if err != nil || sum != filepath.Base(filepath.Dir(path)) {
		return "", false, errStandby
	}
	return path, true, nil
}

// Build an immutable, content-addressed slot on the protected volume. The
// digest is rechecked on the *copied* image before passing it to SCM.
func prepareStandby(root string, src io.Reader, digest string) (string, error) {
	if !IsCurrentProcessElevated() {
		return "", windows.ERROR_ACCESS_DENIED
	}
	raw, err := hex.DecodeString(digest)
	if err != nil || len(raw) != sha256.Size || digest != strings.ToLower(digest) {
		return "", errStandby
	}
	slot := filepath.Join(root, digest)
	for _, p := range []string{root, slot} {
		if err = ensureHostDirectory(p, standbyPolicy); err != nil {
			return "", err
		}
	}
	dest := filepath.Join(slot, standbyBinary)
	if _, err = os.Lstat(dest); os.IsNotExist(err) {
		f := src
		out, err := os.CreateTemp(slot, ".new-*.tmp")
		if err != nil {
			return "", err
		}
		defer os.Remove(out.Name())
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, h), io.LimitReader(f, 256<<20+1))
		if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
			return "", err
		}
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return "", errStandby
		}
		if err = os.Rename(out.Name(), dest); err != nil {
			return "", err
		}
	}
	if i, err := os.Lstat(dest); err != nil || !i.Mode().IsRegular() {
		return "", errStandby
	}
	if actual, err := standbyDigest(dest); err != nil || actual != digest {
		return "", errStandby
	}
	if p, v := AppVersion(dest); p != "AirPane" || v == "" || qsnative.CheckACL(dest) != nil {
		return "", errStandby
	}
	return dest, nil
}

// Hold a machine-wide writer lock. SCM's single ImagePath value is the
// commit point, so even a power cut cannot leave a partially written EXE.
// Never uninstall, change the service account or rewrite startup preferences.
func UpdateStandby(src io.Reader, digest string, compare func(string, string) int) error {
	if !IsCurrentProcessElevated() {
		return windows.ERROR_ACCESS_DENIED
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
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(standbyName)
	if err != nil {
		return err
	}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil {
		return err
	}
	old, err := standbyPath(root, cfg)
	if err != nil {
		return err
	}
	oldHash, err := standbyDigest(old)
	if err != nil {
		return err
	}
	if oldHash == digest {
		return nil
	}
	// Do not read PE metadata on the incoming path before copying the verified bytes.
	dest, err := prepareStandby(root, src, digest)
	if err != nil {
		return err
	}
	_, from := AppVersion(old)
	_, to := AppVersion(dest)
	if compare(to, from) <= 0 {
		return errStandby
	}
	st, err := s.Query()
	if err != nil || (st.State != svc.Running && st.State != svc.Stopped) ||
		(st.State == svc.Running && cfg.StartType == mgr.StartDisabled) {
		return errStandby
	}
	change := func(path string) error {
		cmd, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{path, "--standby-service"}))
		if err != nil {
			return err
		}
		const keep = windows.SERVICE_NO_CHANGE
		return windows.ChangeServiceConfig(s.Handle, keep, keep, keep, cmd, nil, nil, nil, nil, nil, nil)
	}
	health := func(path string) error {
		now, err := s.Config()
		if err != nil {
			return err
		}
		actual, err := standbyPath(root, now)
		if err != nil || actual != path || now.StartType != cfg.StartType {
			return errStandby
		}
		if st.State == svc.Stopped {
			return nil
		}
		if err = s.Start(); err != nil {
			return err
		}
		if err = serviceState(s, svc.Running); err != nil {
			return err
		}
		time.Sleep(400 * time.Millisecond)
		info, err := s.Query()
		if err != nil || info.State != svc.Running || info.ProcessId == 0 {
			return errStandby
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, info.ProcessId)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(h)
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil || !strings.EqualFold(windows.UTF16ToString(buf[:n]), path) {
			return errStandby
		}
		// The generated helper reopens SCM read-only and checks the PID again.
		// Legacy installations keep their original recovery path.
		if path == dest {
			return qsnative.CheckService(standbyName, dest)
		}
		return nil
	}
	return switchStandby(old, dest, func() error { return stopStandby(s) }, change, health)
}

func switchStandby(old, next string, stop func() error, selectPath, check func(string) error) error {
	if err := stop(); err != nil {
		return err
	}
	if err := selectPath(next); err != nil {
		return errors.Join(err, check(old))
	}
	if err := check(next); err != nil {
		stopped := stop()
		if back := selectPath(old); back != nil {
			return errors.Join(err, stopped, back)
		}
		return errors.Join(err, stopped, check(old))
	}
	return nil
}

func serviceState(s *mgr.Service, want svc.State) error {
	deadline := time.Now().Add(6 * time.Second)
	for {
		state, err := s.Query()
		if err != nil {
			return err
		}
		if state.State == want {
			return nil
		}
		if time.Now().After(deadline) || (want == svc.Running && state.State == svc.Stopped) {
			return errStandby
		}
		time.Sleep(100 * time.Millisecond)
	}
}
func stopStandby(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if st.State != svc.StopPending {
		if _, err = s.Control(svc.Stop); err != nil {
			return err
		}
	}
	return serviceState(s, svc.Stopped)
}

// A service refreshed after login must not acquire a new pre-login wake lock.
func interactiveUserPresent() bool {
	var sessions *windows.WTS_SESSION_INFO
	var n uint32
	if windows.WTSEnumerateSessions(0, 0, 1, &sessions, &n) != nil {
		return false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	for _, s := range unsafe.Slice(sessions, n) {
		if s.SessionID != 0 && s.State == windows.WTSActive {
			var user *uint16
			var count uint32
			ok, _, _ := querySessionInfo.Call(0, uintptr(s.SessionID), 5, uintptr(unsafe.Pointer(&user)), uintptr(unsafe.Pointer(&count)))
			if ok != 0 {
				present := user != nil && count > 2 && *user != 0
				windows.WTSFreeMemory(uintptr(unsafe.Pointer(user)))
				if present {
					return true
				}
			}
		}
	}
	return false
}
