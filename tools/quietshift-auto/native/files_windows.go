package quietshift

import (
	"os"
	"syscall"
	"unsafe"
)

func singleLink(f *os.File, _ os.FileInfo) bool {
	var info syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1 && info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
func lockFile(path string) (*os.File, error) {
	name, e := syscall.UTF16PtrFromString(path)
	if e != nil {
		return nil, e
	}
	h, e := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if e != nil {
		return nil, ErrBusy
	}
	f := os.NewFile(uintptr(h), path)
	if !singleLink(f, nil) {
		f.Close()
		return nil, ErrIntegrity
	}
	return f, nil
}
func replaceable(path string) bool {
	name, e := syscall.UTF16PtrFromString(path)
	if e != nil {
		return false
	}
	h, e := syscall.CreateFile(name, 0x10000, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if e != nil {
		return false
	}
	syscall.CloseHandle(h)
	return true
}

var moveFile = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

func renameFile(from, to string) error {
	src, e := syscall.UTF16PtrFromString(from)
	if e != nil {
		return e
	}
	dst, e := syscall.UTF16PtrFromString(to)
	if e != nil {
		return e
	}
	// Same directory, replace existing, write through. Never unlink the old EXE first.
	ok, _, err := moveFile.Call(uintptr(unsafe.Pointer(src)), uintptr(unsafe.Pointer(dst)), 0x1|0x8)
	if ok == 0 {
		return err
	}
	return nil
}
