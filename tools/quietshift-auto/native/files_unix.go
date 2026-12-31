//go:build linux || darwin

package quietshift

import (
	"os"
	"path/filepath"
	"syscall"
)

func singleLink(_ *os.File, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
func lockFile(path string) (*os.File, error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || !singleLink(f, st) {
		f.Close()
		return nil, ErrIntegrity
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, ErrBusy
	}
	return f, nil
}

// POSIX permits replacing open files. The host still decides when it is idle.
func replaceable(_ string) bool { return true }
func renameFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	// The rename is already visible. A directory flush must not undo a commit.
	if parent, err := os.Open(filepath.Dir(to)); err == nil {
		_ = parent.Sync()
		parent.Close()
	}
	return nil
}
