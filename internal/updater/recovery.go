//go:build windows

package updater

import (
	"encoding/json"
	"os"
	"path/filepath"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"golang.org/x/sys/windows"
)

func SwitchBusy() bool {
	name, _ := windows.UTF16PtrFromString(shiftMutex)
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if err == nil {
		windows.CloseHandle(h)
		return true
	}
	return err == windows.ERROR_ACCESS_DENIED
}

// If both the child and its supervisor lost power, the next normal launch
// sees an uncommitted trial. No state from disk is ever used as a command.
func RecoverInterrupted(tray bool, release func()) bool {
	if !autoEnabled() {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	u := &Upgrade{exe: exe, dir: exe + ".quietshift"}
	b, err := readSmall(u.journal(), 1024)
	if err != nil {
		return false
	}
	var t transaction
	if json.Unmarshal(b, &t) != nil || t.To != protocol.Version || !validDigest(t.OldHash) ||
		releaseNumber(t.From) == 0 || releaseNumber(t.From) >= releaseNumber(t.To) ||
		winapi.CheckUpdateLocation(exe) != nil || !localFile(u.journal()) || !localFile(u.previous()) {
		return false
	}
	c, err := trustedChannel()
	if err != nil {
		return false
	}
	raw, err := readSmall(filepath.Join(u.dir, "highest.qsu"), maxManifest)
	if err != nil {
		return false
	}
	img, err := c.decode(raw)
	if err != nil || img.hash != t.NewHash || img.serial != releaseNumber(t.To) || validateImage(exe, img) != nil {
		return false
	}
	u.img = img
	lock, ok, err := winapi.AcquireSingleInstance(shiftMutex)
	if err != nil || !ok {
		return false
	}
	defer lock.Release()
	state := DashboardState{Tray: true}
	if !tray {
		state = DashboardState{View: "device", Tab: "general"}
	}
	a := Activation{u: u, mark: t, state: state}
	failed := filepath.Join(u.dir, "interrupted.tmp")
	if old, err := fileHash(u.previous()); err != nil || old != t.OldHash {
		return false
	}
	if err = os.Rename(exe, failed); err != nil {
		return false
	}
	if err = restoreSlot(u, t); err != nil {
		_ = os.Rename(failed, exe)
		return false
	}
	release()
	_ = a.restartPrevious()
	return true
}
