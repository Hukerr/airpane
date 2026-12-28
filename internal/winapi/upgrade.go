//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// AppVersion reads the embedded version resource without loading the executable.
func AppVersion(path string) (product, version string) {
	n, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || n == 0 || n > 1<<20 {
		return "", ""
	}
	buf := make([]byte, n)
	ptr := unsafe.Pointer(&buf[0])
	if windows.GetFileVersionInfo(path, 0, n, ptr) != nil {
		return "", ""
	}
	var trans *uint16
	var length uint32
	if windows.VerQueryValue(ptr, `\VarFileInfo\Translation`, unsafe.Pointer(&trans), &length) != nil || length < 4 || length > 512 || trans == nil {
		return "", ""
	}
	ids := unsafe.Slice(trans, length/2)
	for i := 0; i+1 < len(ids); i += 2 {
		field := func(name string) string {
			var value *uint16
			var size uint32
			key := fmt.Sprintf(`\StringFileInfo\%04x%04x\%s`, ids[i], ids[i+1], name)
			if windows.VerQueryValue(ptr, key, unsafe.Pointer(&value), &size) != nil || value == nil || size == 0 || size > 1024 {
				return ""
			}
			return windows.UTF16ToString(unsafe.Slice(value, size))
		}
		product, version = field("ProductName"), field("FileVersion")
		if product != "" && version != "" {
			break
		}
	}
	runtime.KeepAlive(buf)
	return product, version
}

// AskUpgrade runs before either version has acquired the desktop window.
func AskUpgrade(message string) bool {
	return upgradeMessage(message, windows.MB_YESNO|windows.MB_DEFBUTTON2) == 6 // IDYES
}

func UpgradeNotice(message string) { upgradeMessage(message, windows.MB_OK) }

func ApproveAdminRestart() bool {
	return appMessage("AirPane · 管理员权限", "确定以管理员身份重启本机 AirPane 吗？\n\n所有获准操控本机的设备都能操作任务管理器等管理员窗口。仅在信任这些设备时允许。\n\n当前远控和文件传输会中断。此操作不会更改开机自启。", windows.MB_YESNO|windows.MB_DEFBUTTON2) == 6
}

func AdminRestartNotice(message string) {
	appMessage("AirPane · 管理员权限", message, windows.MB_OK)
}

func upgradeMessage(message string, style uint32) int32 {
	return appMessage("AirPane · 版本更新", message, style)
}

func appMessage(caption, message string, style uint32) int32 {
	title, _ := windows.UTF16PtrFromString(caption)
	body, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return 0
	}
	result, _ := windows.MessageBox(0, body, title, style|windows.MB_ICONWARNING|windows.MB_SETFOREGROUND|windows.MB_TOPMOST)
	return result
}

// Only examine the two shortcuts AirPane creates. IShellLink::GetPath with
// SLGP_RAWPATH avoids following shell links, searching for files or running code.
func AppShortcuts() []string {
	_, desktop, menu := shortcutPaths()
	return []string{desktop, menu}
}

func withShellApartment(fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	if int32(hr) < 0 {
		return fmt.Errorf("无法初始化 Windows 外壳 (0x%x)", uint32(hr))
	}
	defer procCoUninitialize.Call()
	return fn()
}

func ShortcutTarget(path string) (target string) {
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	_ = withShellApartment(func() error {
		var link, persist uintptr
		hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellLink)), 0, 1, uintptr(unsafe.Pointer(&iidIShellLinkW)), uintptr(unsafe.Pointer(&link)))
		if int32(hr) < 0 || link == 0 {
			return nil
		}
		defer comRelease(link)
		sl := *(**[21]uintptr)(unsafe.Pointer(link))
		hr, _, _ = syscall.SyscallN(sl[0], link, uintptr(unsafe.Pointer(&iidPersistFile)), uintptr(unsafe.Pointer(&persist)))
		if int32(hr) < 0 || persist == 0 {
			return nil
		}
		defer comRelease(persist)
		pf := *(**[7]uintptr)(unsafe.Pointer(persist))
		p, _ := windows.UTF16PtrFromString(path)
		if hr, _, _ = syscall.SyscallN(pf[5], persist, uintptr(unsafe.Pointer(p)), 0); int32(hr) < 0 {
			return nil
		}
		buf := make([]uint16, 32768)
		if hr, _, _ = syscall.SyscallN(sl[3], link, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 4); int32(hr) >= 0 {
			target = windows.UTF16ToString(buf)
		}
		return nil
	})
	return target
}

func RetargetAppShortcut(link, old, exe string) error {
	if old == "" || !strings.EqualFold(ShortcutTarget(link), old) {
		return errors.New("快捷方式已变化")
	}
	return createWindowsShortcut(link, exe, filepath.Dir(exe), "AirPane 局域网远程桌面")
}

// Use the Windows 10+ recycle operation. Never fall back to os.Remove if
// the shell is unavailable, the item is locked or recycling is refused.
func RecycleAppFile(path string) error {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return errors.New("不支持的文件")
	}
	return withShellApartment(func() error {
		clsid, _ := windows.GUIDFromString("{3ad05575-8857-4850-9277-11b85bdb8e09}")
		iid, _ := windows.GUIDFromString("{947aab5f-0a5c-4c13-b4d6-4bf7836fc9f8}")
		itemID, _ := windows.GUIDFromString("{43826d1e-e718-42ee-bc55-a1e261c37bfe}")
		var op, item uintptr
		hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&op)))
		if int32(hr) < 0 || op == 0 {
			return errors.New("无法打开系统回收站")
		}
		defer comRelease(op)
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		hr, _, _ = modShell32.NewProc("SHCreateItemFromParsingName").Call(uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&itemID)), uintptr(unsafe.Pointer(&item)))
		if int32(hr) < 0 || item == 0 {
			return errors.New("无法访问旧版程序")
		}
		defer comRelease(item)
		// IFileOperation: SetOperationFlags, DeleteItem, PerformOperations, GetAnyOperationsAborted.
		vt := *(**[23]uintptr)(unsafe.Pointer(op))
		const flags = 0x80000 | 0x40 | 0x4000 | 0x4 | 0x10 | 0x400 // RECYCLEONDELETE, ALLOWUNDO, WANTNUKEWARNING, silent
		var aborted int32
		for _, call := range [][]uintptr{{5, flags}, {18, item, 0}, {21}, {22, uintptr(unsafe.Pointer(&aborted))}} {
			hr, _, _ = syscall.SyscallN(vt[call[0]], append([]uintptr{op}, call[1:]...)...)
			if int32(hr) < 0 || aborted != 0 {
				return fmt.Errorf("回收旧版程序失败 (0x%x)", uint32(hr))
			}
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return errors.New("旧版文件仍在使用")
		}
		return nil
	})
}
