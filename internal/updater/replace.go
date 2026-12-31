//go:build windows

package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The backup is a separate file, synced and verified before the transaction
// starts. A mapped program must keep its name even if power fails during an
// update. Never rename the original out of the way as a fallback.
func backupImage(src, dest, digest string) error {
	old, err := os.Open(src)
	if err != nil {
		return err
	}
	defer old.Close()
	f, err := os.CreateTemp(filepath.Dir(dest), ".previous-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(h, f), io.LimitReader(old, maxImage+1))
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if n > maxImage || hex.EncodeToString(h.Sum(nil)) != digest {
		return errIntegrity
	}
	if err = os.Rename(f.Name(), dest); err != nil {
		return err
	}
	if sum, e := fileHash(dest); e != nil || sum != digest {
		return errIntegrity
	}
	return nil
}

// Use the NTFS atomic rename mode for a mapped executable. Existing handles
// keep seeing the old image; fresh opens see either complete generation.
// Do not override a denying share lock or fall back to a two-rename swap.
func canReplace(dst string) bool {
	p, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(p, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	windows.CloseHandle(h)
	return true
}
func replaceReleased(src, dst string) error {
	var err error
	for i := 0; i < 50; i++ {
		if err = replaceImage(src, dst); err == nil {
			return nil
		}
		if err != windows.ERROR_SHARING_VIOLATION && err != windows.ERROR_ACCESS_DENIED {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}
func replaceImage(src, dst string) error {
	if !localFile(src) || !localFile(dst) {
		return errIntegrity
	}
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16FromString(dst)
	if err != nil {
		return err
	}
	target, err := windows.CreateFile(&to[0], windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(target)
	h, err := windows.CreateFile(from, windows.DELETE, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	type renameInfo struct {
		Flags    uint32
		Root     windows.Handle
		Length   uint32
		FileName [1]uint16
	}
	size := int(unsafe.Offsetof(renameInfo{}.FileName)) + 2*len(to)
	b := make([]byte, size)
	ri := (*renameInfo)(unsafe.Pointer(&b[0]))
	ri.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	ri.Length = uint32(2 * (len(to) - 1))
	copy(unsafe.Slice(&ri.FileName[0], len(to)), to)
	return windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, &b[0], uint32(size))
}
