//go:build windows

package winapi

import (
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modComdlg32          = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileNameW = modComdlg32.NewProc("GetOpenFileNameW")
	modOle32Dlg          = syscall.NewLazyDLL("ole32.dll")
	procCoInitExDlg      = modOle32Dlg.NewProc("CoInitializeEx")
	procCoUninitDlg      = modOle32Dlg.NewProc("CoUninitialize")
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
)

const (
	ofnPathMustExist = 0x00000800
	ofnFileMustExist = 0x00001000
	ofnNoChangeDir   = 0x00000008
	ofnExplorer      = 0x00080000
)

// Win32 OPENFILENAMEW (amd64 exact layout)
type openFileNameW struct {
	lStructSize       uint32
	_pad0             uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	_pad1             uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	_pad2             uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

// PickZipFile opens the native Windows file chooser filtered to .zip archives.
// Returns ("", nil) when the user cancels the dialog.
func PickZipFile(ownerHWND uintptr, title string) (string, error) {
	if err := procGetOpenFileNameW.Find(); err != nil {
		return "", err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitExDlg.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
	if hr == 0 || hr == 1 {
		defer procCoUninitDlg.Call()
	}
	if strings.TrimSpace(title) == "" {
		title = "选择 EasyTier 官方 Windows 压缩包 (.zip)"
	}
	// Double-NUL terminated filter list: "EasyTier 压缩包 (*.zip)\0*.zip\0所有文件 (*.*)\0*.*\0\0"
	filterStr := "EasyTier 压缩包 (*.zip)\x00*.zip\x00所有文件 (*.*)\x00*.*\x00\x00"
	filterU16 := utf16.Encode([]rune(filterStr))
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return "", err
	}
	defExtPtr, _ := windows.UTF16PtrFromString("zip")

	fileBuf := make([]uint16, 4096)
	ofn := openFileNameW{
		lStructSize:  uint32(unsafe.Sizeof(openFileNameW{})),
		hwndOwner:    ownerHWND,
		lpstrFilter:  &filterU16[0],
		nFilterIndex: 1,
		lpstrFile:    &fileBuf[0],
		nMaxFile:     uint32(len(fileBuf)),
		lpstrTitle:   titlePtr,
		flags:        ofnExplorer | ofnPathMustExist | ofnFileMustExist | ofnNoChangeDir,
		lpstrDefExt:  defExtPtr,
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", nil
	}
	chosen := strings.TrimSpace(windows.UTF16ToString(fileBuf))
	if chosen == "" {
		return "", nil
	}
	return filepath.Clean(chosen), nil
}
