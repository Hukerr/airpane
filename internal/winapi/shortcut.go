//go:build windows

package winapi

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modOle32                 = windows.NewLazySystemDLL("ole32.dll")
	procSHGetKnownFolderPath = modShell32.NewProc("SHGetKnownFolderPath")
	procCoTaskMemFree        = modOle32.NewProc("CoTaskMemFree")
	procCoInitializeEx       = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize       = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance     = modOle32.NewProc("CoCreateInstance")
)

var (
	clsidShellLink = windows.GUID{Data1: 0x00021401, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW = windows.GUID{Data1: 0x000214F9, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidPersistFile = windows.GUID{Data1: 0x0000010B, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

var (
	folderIDDesktop   = windows.GUID{Data1: 0xB4BFCC3A, Data2: 0xDB2C, Data3: 0x424C, Data4: [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41}}
	folderIDDownloads = windows.GUID{Data1: 0x374DE290, Data2: 0x123F, Data3: 0x4565, Data4: [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}}
	folderIDDocuments = windows.GUID{Data1: 0xFDD39AD0, Data2: 0x238F, Data3: 0x46AF, Data4: [8]byte{0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7}}
	folderIDPrograms  = windows.GUID{Data1: 0xA77F5D77, Data2: 0x2E2B, Data3: 0x44C3, Data4: [8]byte{0xA6, 0xA2, 0xAB, 0xA6, 0x01, 0x05, 0x4A, 0x51}}
)

func knownFolderPath(id windows.GUID, fallback string) string {
	var ptr *uint16
	hr, _, _ := procSHGetKnownFolderPath.Call(
		uintptr(unsafe.Pointer(&id)),
		0, 0,
		uintptr(unsafe.Pointer(&ptr)),
	)
	if hr == 0 && ptr != nil {
		defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
		if s := windows.UTF16PtrToString(ptr); s != "" {
			return s
		}
	}
	return fallback
}

// KnownUserFolders returns accurate Windows user directories (including OneDrive-redirected Desktop/Documents).
type KnownUserFolders struct {
	Home      string `json:"home"`
	Desktop   string `json:"desktop"`
	Downloads string `json:"downloads"`
	Documents string `json:"documents"`
}

func GetKnownUserFolders() KnownUserFolders {
	home, _ := os.UserHomeDir()
	return KnownUserFolders{
		Home:      home,
		Desktop:   knownFolderPath(folderIDDesktop, filepath.Join(home, "Desktop")),
		Downloads: knownFolderPath(folderIDDownloads, filepath.Join(home, "Downloads")),
		Documents: knownFolderPath(folderIDDocuments, filepath.Join(home, "Documents")),
	}
}

// AppInstallStatus describes whether AirPane is installed in LocalAppData and has Start Menu / Desktop shortcuts.
type AppInstallStatus struct {
	InstalledInLocalAppData bool   `json:"installed_in_local_appdata"`
	InstalledExePath        string `json:"installed_exe_path"`
	CurrentExePath          string `json:"current_exe_path"`
	HasDesktopShortcut      bool   `json:"has_desktop_shortcut"`
	HasStartMenuShortcut    bool   `json:"has_start_menu_shortcut"`
}

func shortcutPaths() (localExe, desktopLnk, startMenuLnk string) {
	localApp := os.Getenv("LOCALAPPDATA")
	if localApp == "" {
		home, _ := os.UserHomeDir()
		localApp = filepath.Join(home, "AppData", "Local")
	}
	localExe = filepath.Join(localApp, "AirPane", "AirPane.exe")
	kf := GetKnownUserFolders()
	desktopLnk = filepath.Join(kf.Desktop, "AirPane.lnk")
	programs := knownFolderPath(folderIDPrograms, filepath.Join(os.Getenv("APPDATA"), "Microsoft", "Windows", "Start Menu", "Programs"))
	startMenuLnk = filepath.Join(programs, "AirPane.lnk")
	return
}

func GetAppInstallStatus() AppInstallStatus {
	cur, _ := os.Executable()
	localExe, deskLnk, startLnk := shortcutPaths()
	_, errLocal := os.Stat(localExe)
	_, errDesk := os.Stat(deskLnk)
	_, errStart := os.Stat(startLnk)
	return AppInstallStatus{
		InstalledInLocalAppData: errLocal == nil,
		InstalledExePath:        localExe,
		CurrentExePath:          cur,
		HasDesktopShortcut:      errDesk == nil,
		HasStartMenuShortcut:    errStart == nil,
	}
}

func copyFileAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	closeErr := out.Close()
	if cpErr != nil {
		_ = os.Remove(tmp)
		return cpErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	// Replace destination (Windows allows renaming a running exe on the same volume!)
	if err := os.Rename(tmp, dst); err != nil {
		old := fmt.Sprintf("%s.%d.old", dst, os.Getpid())
		_ = os.Remove(old)
		if renErr := os.Rename(dst, old); renErr == nil {
			if err2 := os.Rename(tmp, dst); err2 != nil {
				_ = os.Rename(old, dst)
				_ = os.Remove(tmp)
				return err2
			}
			_ = os.Remove(old)
		} else {
			_ = os.Remove(dst)
			if err2 := os.Rename(tmp, dst); err2 != nil {
				_ = os.Remove(tmp)
				return err2
			}
		}
	}
	return nil
}

// createWindowsShortcut creates a native Windows .lnk shortcut using pure COM
// (CLSID_ShellLink -> IShellLinkW + IPersistFile), spawning zero subprocesses.
func createWindowsShortcut(lnkPath, targetExe, workDir, desc string) error {
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		errCh <- createWindowsShortcutCOM(lnkPath, targetExe, workDir, desc)
	}()
	return <-errCh
}

func createWindowsShortcutCOM(lnkPath, targetExe, workDir, desc string) error {
	const (
		coinitApartmentThreaded = 0x2
		rpcEChangedMode         = 0x80010106
		clsctxInprocServer      = 0x1
	)
	hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	needUninit := false
	switch uint32(hr) {
	case 0, 1:
		needUninit = true
	case rpcEChangedMode:
		needUninit = false
	default:
		return fmt.Errorf("CoInitializeEx failed: 0x%08x", uint32(hr))
	}
	if needUninit {
		defer procCoUninitialize.Call()
	}

	var slPtr uintptr
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&slPtr)),
	)
	if int32(hr) < 0 || slPtr == 0 {
		return fmt.Errorf("CoCreateInstance(ShellLink) failed: 0x%08x", uint32(hr))
	}
	defer comRelease(slPtr)

	slVtbl := *(**[24]uintptr)(unsafe.Pointer(slPtr))

	pTarget, err := windows.UTF16PtrFromString(targetExe)
	if err != nil {
		return err
	}
	if hr, _, _ = syscall.SyscallN(slVtbl[20], slPtr, uintptr(unsafe.Pointer(pTarget))); int32(hr) < 0 {
		return fmt.Errorf("IShellLinkW::SetPath failed: 0x%08x", uint32(hr))
	}
	if workDir != "" {
		if pDir, err := windows.UTF16PtrFromString(workDir); err == nil {
			_, _, _ = syscall.SyscallN(slVtbl[9], slPtr, uintptr(unsafe.Pointer(pDir)))
		}
	}
	if desc != "" {
		if pDesc, err := windows.UTF16PtrFromString(desc); err == nil {
			_, _, _ = syscall.SyscallN(slVtbl[7], slPtr, uintptr(unsafe.Pointer(pDesc)))
		}
	}
	// Explicitly bind embedded icon index 0 from target executable
	_, _, _ = syscall.SyscallN(slVtbl[17], slPtr, uintptr(unsafe.Pointer(pTarget)), 0)

	var pfPtr uintptr
	if hr, _, _ = syscall.SyscallN(slVtbl[0], slPtr, uintptr(unsafe.Pointer(&iidPersistFile)), uintptr(unsafe.Pointer(&pfPtr))); int32(hr) < 0 || pfPtr == 0 {
		return fmt.Errorf("QueryInterface(IPersistFile) failed: 0x%08x", uint32(hr))
	}
	defer comRelease(pfPtr)

	pLnk, err := windows.UTF16PtrFromString(lnkPath)
	if err != nil {
		return err
	}
	pfVtbl := *(**[10]uintptr)(unsafe.Pointer(pfPtr))
	if hr, _, _ = syscall.SyscallN(pfVtbl[6], pfPtr, uintptr(unsafe.Pointer(pLnk)), 1); int32(hr) < 0 {
		return fmt.Errorf("IPersistFile::Save failed: 0x%08x", uint32(hr))
	}
	return nil
}

// InstallAppShortcuts installs AirPane to %LOCALAPPDATA%\AirPane\AirPane.exe (optional)
// and creates native Windows .lnk shortcuts on Desktop and Start Menu via COM without UAC or PowerShell.
func InstallAppShortcuts(copyToLocalAppData bool) (AppInstallStatus, error) {
	curExe, err := os.Executable()
	if err != nil {
		return GetAppInstallStatus(), err
	}
	localExe, deskLnk, startLnk := shortcutPaths()
	targetExe := curExe

	if copyToLocalAppData {
		if !strings.EqualFold(filepath.Clean(curExe), filepath.Clean(localExe)) {
			if err := copyFileAtomic(curExe, localExe); err != nil {
				return GetAppInstallStatus(), fmt.Errorf("复制到应用目录失败: %w", err)
			}
		}
		targetExe = localExe
	}

	workDir := filepath.Dir(targetExe)
	const desc = "AirPane 局域网超低延迟远程桌面"
	for _, lnk := range []string{deskLnk, startLnk} {
		if err := createWindowsShortcut(lnk, targetExe, workDir, desc); err != nil {
			return GetAppInstallStatus(), fmt.Errorf("创建快捷方式失败: %w", err)
		}
	}
	return GetAppInstallStatus(), nil
}

// UninstallAppShortcuts removes the Desktop and Start Menu shortcuts cleanly.
func UninstallAppShortcuts() (AppInstallStatus, error) {
	_, deskLnk, startLnk := shortcutPaths()
	_ = os.Remove(deskLnk)
	_ = os.Remove(startLnk)
	return GetAppInstallStatus(), nil
}
