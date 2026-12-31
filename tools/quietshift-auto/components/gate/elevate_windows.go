package main

import (
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

type shellInfo struct {
	Size, Mask            uint32
	Owner                 syscall.Handle
	Verb, File, Args, Dir *uint16
	Show                  int32
	Instance              syscall.Handle
	IDList                uintptr
	Class                 *uint16
	ClassKey              syscall.Handle
	HotKey                uint32
	Icon, Process         syscall.Handle
}

func elevated() bool {
	var token syscall.Token
	h, err := syscall.GetCurrentProcess()
	if err != nil || syscall.OpenProcessToken(h, syscall.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	var value, size uint32
	return syscall.GetTokenInformation(token, syscall.TokenElevation, (*byte)(unsafe.Pointer(&value)), 4, &size) == nil && value != 0
}

func elevate(exe string, args []string) error {
	// No free-form command line. Only the current installed executable and a
	// validated decimal port plus a 64-hex rendezvous nonce can be forwarded.
	call := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteExW")
	command, _ := syscall.UTF16PtrFromString("--apply " + args[0] + " " + args[1])
	file, _ := syscall.UTF16PtrFromString(exe)
	dir, _ := syscall.UTF16PtrFromString(filepath.Dir(exe))
	verb, _ := syscall.UTF16PtrFromString("runas")
	info := shellInfo{Mask: 0x40 | 0x100, Verb: verb, File: file, Args: command, Dir: dir, Show: 1}
	info.Size = uint32(unsafe.Sizeof(info))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ok, _, err := call.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		if err == syscall.Errno(1223) {
			return cancelled
		}
		return err
	}
	if info.Process == 0 {
		return invalid
	}
	defer syscall.CloseHandle(info.Process)
	status, err := syscall.WaitForSingleObject(info.Process, 210000)
	if err != nil || status != syscall.WAIT_OBJECT_0 {
		return invalid
	}
	var code uint32
	if syscall.GetExitCodeProcess(info.Process, &code) != nil || code != 0 {
		return invalid
	}
	return nil
}
