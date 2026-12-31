//go:build windows

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"golang.org/x/sys/windows"
)

// Standby is optional, machine-wide and has no RPC with the desktop. It
// never implements input or privileged desktop commands. Only refresh an
// existing instance and only *after* the desktop passed its probation.
const maintenanceArg = "--quietshift-standby-owner="
const maintDeclined = "standby-pending.json"

var ErrStandbyLocation = errors.New("请从本机安装目录打开 AirPane，再更新待机服务。旧服务保持可用。")

func (m *Manager) StandbyPending() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.standbyPending
}
func (m *Manager) StandbyAutomatic() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.standbyAuto
}

// Finish an already authorized local transaction, even with app checks off.
// Older native/1 updaters left no signed group. In that case do nothing until
// the next user-authorized application check. Never use the SDK transport.
func (m *Manager) resumeStandby(ctx context.Context, c channel, exe string) {
	if !winapi.StandbyInstalled() || !localFile(exe) {
		return
	}
	dir := exe + ".quietshift"
	head, group := filepath.Join(dir, "highest.qsu"), filepath.Join(dir, "highest.components.qsu")
	if !localFile(head) || !localFile(group) {
		return
	}
	raw, err := readSmall(head, maxManifest)
	if err != nil {
		return
	}
	img, err := c.decode(raw)
	if err != nil || img.serial != releaseNumber(protocol.Version) {
		return
	}
	local := func(_ context.Context, name string, _ []byte) ([]byte, error) {
		if name != componentFile {
			return nil, errIdentity
		}
		return readSmall(group, maxManifest)
	}
	m.stageMu.Lock()
	defer m.stageMu.Unlock()
	m.checkStandby(ctx, c, local, exe, raw, img)
}

// second signature during an authorized app check, never on the SDK clock.
func (m *Manager) checkStandby(ctx context.Context, c channel, src sourceFunc, exe string, raw []byte, img imageSpec) {
	if !m.maintenance || m.standbyChecked || !winapi.StandbyInstalled() {
		return
	}
	old, gate, err := winapi.InstalledStandby()
	if err != nil {
		return
	}
	_, v := winapi.AppVersion(old)
	if releaseNumber(v) == 0 || img.serial <= releaseNumber(v) {
		m.standbyChecked = true
		return
	}
	u := &Upgrade{exe: exe, dir: exe + ".quietshift", img: img, raw: raw}
	if winapi.CheckUpdateLocation(exe) != nil || !localFile(exe) || validateImage(exe, img) != nil ||
		safeDir(u.dir) != nil || u.resolveSet(ctx, c, src) != nil || u.set.checkEmbedded(exe) != nil {
		recordDiagnostic("standby", "", "VERIFY", 0, "kept")
		return
	}
	m.standbyChecked = true
	_, err = os.Lstat(filepath.Join(u.dir, maintDeclined))
	automatic := os.IsNotExist(err) && (gate || winapi.IsCurrentProcessElevated())
	m.mu.Lock()
	m.standbyPending = true
	m.standbyAuto = automatic
	m.mu.Unlock()
	if automatic {
		select {
		case m.staged <- struct{}{}:
		default:
		}
	}
}

// A decline/timeout or power loss must never cause a prompt loop, including
// across future versions. Only the explicit local settings action can retry.
func permitMaintenance(dir string, retry bool) error {
	path := filepath.Join(dir, maintDeclined)
	if !retry {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return errRejected
		}
	}
	return commitFile(path, []byte("{\"pending\":true}\n"))
}

func (m *Manager) UpdateStandby(retry bool) error {
	if !autoEnabled() || !m.StandbyPending() || (!retry && !m.StandbyAutomatic()) || !m.stageMu.TryLock() {
		return errBusy
	}
	defer m.stageMu.Unlock()
	if m.Ready() != nil {
		return errBusy
	}
	m.mu.Lock()
	m.standbyAuto = false
	m.mu.Unlock()
	if err := m.maintain(retry); err != nil {
		recordDiagnostic("standby", "", "PENDING", 0, "kept")
		return err
	}
	m.mu.Lock()
	m.standbyPending = false
	m.mu.Unlock()
	return nil
}

func (m *Manager) maintain(retry bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := exe + ".quietshift"
	// A later failed download may have superseded the two high-water
	// records since this item became pending. Recheck before any prompt.
	img, e := installedImage(exe)
	if e != nil || img.serial != releaseNumber(protocol.Version) {
		return errIdentity
	}
	if err = permitMaintenance(dir, retry); err != nil {
		return err
	}
	gate, protected, err := winapi.InstalledStandby()
	if err != nil {
		return err
	}
	switch {
	case winapi.IsCurrentProcessElevated():
		if winapi.CheckUpdateLocation(exe) != nil {
			return os.ErrPermission
		}
		err = applyStandby(exe)
	case protected:
		err = winapi.ShellExecuteRunAs(gate, maintenanceArg+strconv.Itoa(os.Getpid()), true)
	default:
		// Old releases have no fixed authorization program. Do not elevate
		// Downloads, the block cache or a candidate. A local install action
		// using the original installer is required for that first transition.
		if !retry {
			return errRejected
		}
		err = legacyStandbyInstall(exe)
	}
	if err != nil {
		return err
	}
	path, ok, err := winapi.InstalledStandby()
	if err != nil || !ok {
		return errHealth
	}
	sum, err := fileHash(exe)
	if err != nil || sum != filepath.Base(filepath.Dir(path)) {
		return errIntegrity
	}
	_ = os.Remove(filepath.Join(dir, maintDeclined))
	return nil
}

// The existing service installation is the only non-interactive UAC target.
// Re-derive its path from SCM, validate its protected directory and identity,
// then read the ordinary caller's records without administrator file access.
func RunStandbyMaintenance() (bool, error) {
	if len(os.Args) != 2 || !strings.HasPrefix(os.Args[1], maintenanceArg) {
		return false, nil
	}
	if !autoEnabled() || !winapi.IsCurrentProcessElevated() {
		return true, os.ErrPermission
	}
	me, err := os.Executable()
	if err != nil {
		return true, err
	}
	gate, ok, err := winapi.InstalledStandby()
	if err != nil || !ok || !strings.EqualFold(me, gate) {
		return true, errIdentity
	}
	pid, err := strconv.ParseUint(strings.TrimPrefix(os.Args[1], maintenanceArg), 10, 32)
	if err != nil || pid == 0 || pid == uint64(os.Getpid()) {
		return true, errIdentity
	}
	h, err := windows.OpenProcess(inspectProcess, false, uint32(pid))
	if err != nil {
		return true, err
	}
	defer windows.CloseHandle(h)
	caller, ok := processImage(h, uint32(pid))
	if !ok {
		return true, errIdentity
	}
	return true, applyStandby(caller.Path)
}

// Verify the protected/1 authorization independently of the invoking app.
// Do not trust a command, a node response, a path in a manifest or a digest
// supplied by IPC. Only signed bytes are ever committed to the service slot.
func installedImage(exe string) (imageSpec, error) {
	c, err := trustedChannel()
	if err != nil {
		return imageSpec{}, err
	}
	dir := exe + ".quietshift"
	file := filepath.Join(dir, "highest.qsu")
	group := filepath.Join(dir, "highest.components.qsu")
	if !localFile(exe) || !localFile(file) || !localFile(group) {
		return imageSpec{}, errIdentity
	}
	raw, err := readSmall(file, maxManifest)
	if err != nil {
		return imageSpec{}, err
	}
	img, err := c.decode(raw)
	if err != nil {
		return imageSpec{}, err
	}
	manifest, err := readSmall(group, maxManifest)
	if err != nil {
		return imageSpec{}, err
	}
	set, err := c.decodeSet(manifest, raw, img)
	if err != nil {
		return imageSpec{}, err
	}
	if err = validateImage(exe, img); err != nil {
		return imageSpec{}, err
	}
	if err = set.checkEmbedded(exe); err != nil {
		return imageSpec{}, err
	}
	return img, nil
}

func applyStandby(exe string) error {
	var img imageSpec
	var src *os.File
	err := winapi.AsOrdinary(func() error {
		var err error
		img, err = installedImage(exe)
		if err != nil {
			return err
		}
		// Keep the ordinary handle. Never reopen an untrusted path as admin.
		src, err = os.Open(exe)
		return err
	})
	if err != nil {
		return err
	}
	defer src.Close()
	return winapi.UpdateStandby(src, img.hash, CompareVersions)
}

// One-time migration of installations predating the fixed gate. This is a
// user-initiated setup action, never a background update. Only the actual
// installed desktop EXE may act as its own installer, never temporary data.
func legacyStandbyInstall(exe string) error {
	if !appName.MatchString(filepath.Base(exe)) || !localFile(exe) {
		return ErrStandbyLocation
	}
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_LocalAppData, windows.FOLDERID_RoamingAppData, windows.FOLDERID_Downloads, windows.FOLDERID_InternetCache} {
		base, err := windows.KnownFolderPath(id, 0)
		if err != nil || withinFolder(exe, base) {
			return ErrStandbyLocation
		}
	}
	if withinFolder(exe, os.TempDir()) || strings.Contains(strings.ToLower(exe), ".quietshift\\") {
		return ErrStandbyLocation
	}
	// Pin each ancestor against renames and the file against replacement
	// throughout the local Windows consent dialogue.
	for p := exe; p != filepath.Dir(p); p = filepath.Dir(p) {
		name, e := windows.UTF16PtrFromString(p)
		if e != nil {
			return e
		}
		share := uint32(windows.FILE_SHARE_READ)
		if p != exe {
			share |= windows.FILE_SHARE_WRITE
		}
		h, e := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if e != nil {
			return ErrStandbyLocation
		}
		defer windows.CloseHandle(h)
	}
	// Recheck the signed image with all pinned handles still open.
	img, e := installedImage(exe)
	if e != nil || img.serial != releaseNumber(protocol.Version) {
		return errIdentity
	}
	return winapi.ShellExecuteRunAs(exe, "--configure-standby=upgrade --standby-owner="+strconv.Itoa(os.Getpid()), true)
}

func withinFolder(exe, dir string) bool {
	rel, err := filepath.Rel(dir, exe)
	return err == nil && filepath.IsLocal(rel)
}

func InstallLegacyStandby(pid int) error {
	if !autoEnabled() || !winapi.IsCurrentProcessElevated() || !SameAppProcess(pid) {
		return errIdentity
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	_, gate, err := winapi.InstalledStandby()
	if err != nil || gate {
		return errIdentity
	}
	if !winapi.AskUpgrade("将已安装的 AirPane 待机服务更新到当前版本？只调整登录前的唤醒服务，不更改登录方式或远程权限。") {
		return errRejected
	}
	return applyStandby(exe)
}
