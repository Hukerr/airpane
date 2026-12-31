// Package acl provides a conservative read-only FixedGate.CheckACL policy.
// It never grants permissions, requests UAC, or starts the target.
package acl

import (
	"errors"
	"golang.org/x/sys/windows"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"
)

var ErrUnsafe = errors.New("untrusted protected installation ACL or path")

func trusted(s *windows.SID) bool {
	return s != nil && s.IsValid() && (s.IsWellKnown(windows.WinLocalSystemSid) || s.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		s.String() == "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464") // TrustedInstaller
}
func descriptor(sd *windows.SECURITY_DESCRIPTOR, drive bool) error {
	defer runtime.KeepAlive(sd)
	if sd == nil || !sd.IsValid() {
		return ErrUnsafe
	}
	owner, _, e := sd.Owner()
	if e != nil || !trusted(owner) {
		return ErrUnsafe
	}
	acl, _, e := sd.DACL()
	if e != nil || acl == nil || acl.AceCount == 0 {
		return ErrUnsafe
	}
	const deleteChild = 0x40
	mask := windows.ACCESS_MASK(windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL | deleteChild | windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA)
	if !drive {
		mask |= windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace == nil {
			return ErrUnsafe
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		// Unknown or conditional grants require the installer to supply its own policy.
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return ErrUnsafe
		}
		if ace.Mask&mask != 0 && !trusted((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			return ErrUnsafe
		}
	}
	return nil
}

// Check rejects user-owned paths, network/removable volumes and reparse points.
// Use a fixed ACL-protected local installation, e.g. beneath Program Files.
func Check(path string) error {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.Contains(path[2:], ":") {
		return ErrUnsafe
	}
	drive := volume + `\`
	v, e := windows.UTF16PtrFromString(drive)
	if e != nil || windows.GetDriveType(v) != windows.DRIVE_FIXED {
		return ErrUnsafe
	}
	for p := path; ; p = filepath.Dir(p) {
		name, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return ErrUnsafe
		}
		attrs, err := windows.GetFileAttributes(name)
		if err != nil || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return ErrUnsafe
		}
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil || descriptor(sd, p == drive) != nil {
			return ErrUnsafe
		}
		if p == drive {
			return nil
		}
		if p == filepath.Dir(p) {
			return ErrUnsafe
		}
	}
}
