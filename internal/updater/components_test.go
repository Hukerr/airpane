//go:build windows

package updater

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestQuietShiftMaintenanceConsent(t *testing.T) {
	dir := t.TempDir()
	if err := permitMaintenance(dir, false); err != nil {
		t.Fatal(err)
	}
	// Re-open with no in-memory manager state as happens on startup.
	if err := permitMaintenance(dir, false); !errors.Is(err, errRejected) {
		t.Fatal("prompt repeated", err)
	}
	if err := permitMaintenance(dir, true); err != nil {
		t.Fatal("explicit local retry", err)
	}
	if err := permitMaintenance(dir, false); !errors.Is(err, errRejected) {
		t.Fatal("retry must still suppress prompts", err)
	}
	if !withinFolder(filepath.Join(dir, "temp", "cache.exe"), dir) ||
		withinFolder(filepath.Join(dir+"-sibling", "clean.exe"), dir) {
		t.Fatal("invalid installation path boundary")
	}
}

func TestQuietShiftWindowsFileInUse(t *testing.T) {
	dir := t.TempDir()
	target, next, old := filepath.Join(dir, TargetAsset), filepath.Join(dir, "pending.exe"), filepath.Join(dir, "previous.exe")
	put := func(name, data string) {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name, want string) {
		data, err := os.ReadFile(name)
		if string(data) != want || err != nil {
			t.Fatal(name, string(data), err)
		}
	}
	put(target, "live")
	put(next, "next")
	if err := backupImage(target, old, sha([]byte("live"))); err != nil {
		t.Fatal(err)
	}
	if err := backupImage(next, old, sha([]byte("bad"))); !errors.Is(err, errIntegrity) {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(target)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := canReplace(target), replaceImage(next, target)
	windows.CloseHandle(h)
	if ready || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatal("did not honor Windows share lock", ready, err)
	}
	read(target, "live")
	read(old, "live")
	read(next, "next")
	if !canReplace(target) {
		t.Fatal("released lock not detected")
	}
	if err := replaceImage(next, target); err != nil {
		t.Fatal(err)
	}
	read(target, "next")
	read(old, "live")
}

func TestQuietShiftExactComponentBytes(t *testing.T) {
	v := []byte("quietshift")
	spec := imageSpec{hash: sha(v), size: int64(len(v)), blocks: []part{{size: 5, hash: sha(v[:5])}, {size: 5, hash: sha(v[5:])}}}
	for _, raw := range []string{"quietshift", "Quietshift", "quietshif", "quietshiftX"} {
		e := verifyContent(bytes.NewBufferString(raw), spec, make([]byte, 5))
		if (e == nil) != (raw == "quietshift") {
			t.Fatal(raw, e)
		}
	}
	if tagNumber("1.0.0") != 0 || tagNumber("v1.0.0-rc.6") != 0 || tagNumber("v1.0.0") != releaseNumber("1.0.0") {
		t.Fatal("noncanonical component version")
	}
}
