//go:build windows

package winapi

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modOle32                 = windows.NewLazySystemDLL("ole32.dll")
	procSHGetKnownFolderPath = modShell32.NewProc("SHGetKnownFolderPath")
	procCoTaskMemFree        = modOle32.NewProc("CoTaskMemFree")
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
	// Replace destination (fallback if locked by another AirPane instance)
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(dst)
		if err2 := os.Rename(tmp, dst); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}

// InstallAppShortcuts installs AirPane to %LOCALAPPDATA%\AirPane\AirPane.exe (optional)
// and creates native Windows .lnk shortcuts on Desktop and Start Menu without UAC.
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

	esc := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	ps := fmt.Sprintf(
		`$ws = New-Object -ComObject WScript.Shell; `+
			`foreach ($lnk in @('%s', '%s')) { `+
			`  $dir = Split-Path -Parent $lnk; `+
			`  if ($dir -and -not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }; `+
			`  $s = $ws.CreateShortcut($lnk); `+
			`  $s.TargetPath = '%s'; `+
			`  $s.WorkingDirectory = '%s'; `+
			`  $s.Description = 'AirPane 局域网超低延迟远程桌面'; `+
			`  $s.Save() `+
			`}`,
		esc(deskLnk), esc(startLnk), esc(targetExe), esc(filepath.Dir(targetExe)),
	)
	encoded := EncodePowerShellUTF16Base64(ps)
	cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-EncodedCommand", encoded)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if out, err := cmd.CombinedOutput(); err != nil {
		return GetAppInstallStatus(), fmt.Errorf("创建快捷方式失败: %v (%s)", err, strings.TrimSpace(string(out)))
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
