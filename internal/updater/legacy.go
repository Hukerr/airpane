//go:build windows

package updater

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"golang.org/x/sys/windows"
)

var (
	appName        = regexp.MustCompile(`(?i)^(airpane|savemm)([-_ ]?(host|client))?([-_ ]v?[0-9]+(\.[0-9]+){0,3}(-(alpha|beta|rc)(\.?[0-9]+)?)?)?( ?\([0-9]+\))?\.exe$`)
	releaseVersion = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-(alpha|beta|rc)(\.?[0-9]+)?)?$`)
)

type oldApp struct {
	path, label string
	info        os.FileInfo
	unified     bool
}

func localFile(path string) bool {
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || strings.Contains(path[2:], ":") {
		return false
	}
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(path) + `\`)
	if err != nil || windows.GetDriveType(root) != windows.DRIVE_FIXED {
		return false
	}
	// A redirected directory must not turn this targeted cleanup into a traversal.
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		s, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return false
		}
		attr, err := windows.GetFileAttributes(s)
		if err != nil || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return false
		}
		if filepath.Dir(p) == p {
			return true
		}
	}
}

func oldLabel(program, module, product, version, current string) string {
	switch program {
	case "savemm/cmd/savemm-host", "savemm/cmd/savemm-client":
		if module == "savemm" {
			return "SaveMM"
		}
	case "airpane/cmd/airpane-host", "airpane/cmd/airpane-client":
		if module == "airpane" {
			return "AirPane 分体版"
		}
	case "airpane/cmd/airpane":
		if module == "airpane" && product == "AirPane" && releaseVersion.MatchString(version) && CompareVersions(current, version) > 0 {
			return "AirPane v" + version
		}
	}
	return ""
}

// RetryControlAfterUpdate recognizes a possible unfinished v1.4.0 setup
// before CleanupOldBinary removes this particular updater backup. This is
// only a UI hint. Neither a leftover file nor a flag authorizes a change.
func RetryControlAfterUpdate(oldPID int) bool {
	if oldPID <= 0 {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	managed, err := winapi.ManagedHostPath()
	if err != nil || strings.EqualFold(exe, managed) {
		return false
	}
	return retryControlCopy(exe, oldPID, managed, func(path string) (string, string) {
		if !localFile(path) {
			return "", ""
		}
		return winapi.AppVersion(path)
	})
}

func retryControlCopy(exe string, oldPID int, managed string, version func(string) (string, string)) bool {
	for _, path := range []string{fmt.Sprintf("%s.%d.old", exe, oldPID), managed} {
		if product, v := version(path); product != "AirPane" || v != "1.4.0" {
			return false
		}
	}
	return true
}

func cleanupArtifacts(exe string) {
	dir, base := filepath.Dir(exe), filepath.Base(exe)
	pattern := regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(base) + `(\.[0-9]{1,10})?\.(old|update\.tmp)$`)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !pattern.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if !localFile(path) || !entry.Type().IsRegular() {
			continue
		}
		bi, err := buildinfo.ReadFile(path)
		if err != nil || bi.Path != "airpane/cmd/airpane" || bi.Main.Path != "airpane" {
			continue
		}
		product, version := winapi.AppVersion(path)
		if product != "AirPane" || !releaseVersion.MatchString(version) || CompareVersions(version, protocol.Version) > 0 {
			continue
		}
		for attempt := 0; attempt < 4; attempt++ {
			if err := os.Remove(path); err == nil || os.IsNotExist(err) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
}

// Never infer age from the filename, timestamp, or a stale Git module version.
func inspectOld(path, current string, self os.FileInfo) (oldApp, bool) {
	if !appName.MatchString(filepath.Base(path)) || !localFile(path) {
		return oldApp{}, false
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() < 1<<20 || fi.Size() > 256<<20 || (self != nil && os.SameFile(fi, self)) {
		return oldApp{}, false
	}
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return oldApp{}, false
	}
	product, version := winapi.AppVersion(path)
	label := oldLabel(bi.Path, bi.Main.Path, product, version, current)
	return oldApp{path: path, label: label, info: fi, unified: bi.Path == "airpane/cmd/airpane"}, label != ""
}

func (a oldApp) unchanged() bool {
	b, ok := inspectOld(a.path, protocol.Version, nil)
	return ok && a.label == b.label && os.SameFile(a.info, b.info) && a.info.ModTime() == b.info.ModTime() && a.info.Size() == b.info.Size()
}

type upgradePlan struct {
	exe       string
	self      os.FileInfo
	files     map[string]oldApp
	links     map[string]string
	runs      []startupEntry
	tasks     []startupEntry
	processes []oldProcess
}

func (p *upgradePlan) add(path string) bool {
	if path == "" {
		return false
	}
	path = filepath.Clean(path)
	key := strings.ToLower(path)
	if _, ok := p.files[key]; ok {
		return true
	}
	a, ok := inspectOld(path, protocol.Version, p.self)
	if ok {
		p.files[key] = a
	}
	return ok
}

func (p *upgradePlan) scanDirectories(dirs []string) {
	seen := map[string]bool{}
	for _, dir := range dirs {
		key := strings.ToLower(filepath.Clean(dir))
		if seen[key] || !localFile(dir) {
			continue
		}
		seen[key] = true
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if !entry.IsDir() && appName.MatchString(entry.Name()) {
				p.add(filepath.Join(dir, entry.Name()))
			}
		}
	}
}

func inspectUpgrade(exe string) (*upgradePlan, error) {
	info, err := os.Stat(exe)
	if err != nil {
		return nil, err
	}
	p := &upgradePlan{exe: exe, self: info, files: map[string]oldApp{}, links: map[string]string{}}
	p.processes, err = runningOldApps(p)
	if err != nil {
		return nil, err
	}
	p.runs = oldRunEntries(p)
	p.tasks = oldTasks(p)
	for _, link := range winapi.AppShortcuts() {
		if target := winapi.ShortcutTarget(link); p.add(target) {
			p.links[link] = target
		}
	}
	user := winapi.GetKnownUserFolders()
	dirs := []string{filepath.Dir(exe), user.Desktop, user.Downloads}
	if root, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0); err == nil {
		dirs = append(dirs, filepath.Join(root, "AirPane"), filepath.Join(root, "SaveMM"))
	}
	// A split SaveMM release may have its client next to the running host.
	for _, a := range p.files {
		if a.label == "SaveMM" {
			dirs = append(dirs, filepath.Dir(a.path))
		}
	}
	p.scanDirectories(dirs)
	return p, nil
}

func (p *upgradePlan) prompt() string {
	if len(p.processes)+len(p.tasks)+len(p.runs) == 0 {
		return ""
	}
	names := map[string]bool{}
	for _, a := range p.files {
		names[a.label] = true
	}
	var labels []string
	for label := range names {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	msg := fmt.Sprintf("切换到 AirPane v%s 并清理旧版吗？\n\n检测到 %s。", protocol.Version, strings.Join(labels, "、"))
	if len(p.processes) > 0 {
		msg += fmt.Sprintf("\n有 %d 个旧版进程正在运行。继续将退出旧版，结束远控和文件传输。无法正常退出的旧进程将被强制关闭。", len(p.processes))
	}
	if len(p.runs)+len(p.tasks) > 0 {
		msg += "\n旧版自启将改为新版的普通托盘自启。"
		if len(p.tasks) > 0 {
			msg += "将移除旧版高权限常驻任务，Windows 可能会要求管理员确认。"
		}
	}
	msg += fmt.Sprintf("\n\n将 %d 个旧版程序移入回收站，保留设置、配对记录和接收的文件。\n保留当前程序：%s\n\n选“否”可暂不切换。", len(p.files), p.exe)
	return msg
}

// A running image can be renamed into the recycle bin on Windows. Test for
// a write handle without modifying the file, including when the process
// belongs to a different session and cannot be queried or stopped by us.
func (a oldApp) idle() bool {
	name, err := windows.UTF16PtrFromString(a.path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	windows.CloseHandle(h)
	return true
}

func (p *upgradePlan) clean(recycle func(string) error) error {
	for link, old := range p.links {
		if err := winapi.RetargetAppShortcut(link, old, p.exe); err != nil {
			return err
		}
	}
	var failed []string
	for _, a := range p.files {
		if _, err := os.Stat(a.path); os.IsNotExist(err) {
			continue
		}
		if !a.unchanged() || !a.idle() || recycle(a.path) != nil {
			failed = append(failed, filepath.Base(a.path))
		}
	}
	if len(failed) > 0 {
		sort.Strings(failed)
		return fmt.Errorf("以下文件已变化或仍被占用，已跳过：%s", strings.Join(failed, "、"))
	}
	return nil
}

// PrepareUpgrade runs only for the interactive daemon or an explicit updater
// restart. A separate short-lived mutex serializes two clicks before takeover.
func PrepareUpgrade(quit func(int) bool) (*upgradePlan, bool) {
	exe, err := os.Executable()
	if err != nil {
		return nil, true
	}
	product, version := winapi.AppVersion(exe)
	if product != "AirPane" || version != protocol.Version {
		return nil, true
	}
	p, err := inspectUpgrade(exe)
	if err != nil {
		winapi.UpgradeNotice("未能检查旧版本，本次跳过清理。\n" + err.Error())
		return nil, true
	}
	if len(p.files) == 0 {
		return nil, true
	}
	approved, err := p.confirm(winapi.AskUpgrade, quit)
	if err != nil {
		winapi.UpgradeNotice("旧版清理未完成，已保留程序文件。请确认旧版已退出，再打开新版。\n\n" + err.Error())
	}
	if !approved || err != nil {
		return nil, false
	}
	return p, true
}

func (p *upgradePlan) confirm(ask func(string) bool, quit func(int) bool) (bool, error) {
	msg := p.prompt()
	if msg == "" {
		return true, nil
	}
	if !ask(msg) {
		return false, nil
	}
	return true, p.retire(quit)
}

// Finish is called only after the new daemon has acquired its singleton and
// its listeners are ready. Nothing runs on a declined upgrade.
func (p *upgradePlan) Finish() {
	if p == nil {
		return
	}
	if err := p.clean(winapi.RecycleAppFile); err != nil {
		winapi.UpgradeNotice("新版已启动，部分旧版文件未能清理。\n" + err.Error())
	}
}

func (p *upgradePlan) retire(quit func(int) bool) error {
	for _, a := range p.files {
		if !a.unchanged() {
			return errors.New("程序文件已变化，请重试")
		}
	}
	if !sameStartup(p.runs, oldRunEntries(p)) || !sameStartup(p.tasks, oldTasks(p)) {
		return errors.New("启动项已变化，请重试")
	}
	// Give the authenticated daemon time to release sessions and restore privacy.
	for _, proc := range p.processes {
		if proc.Label != "SaveMM" && proc.alive() && quit(int(proc.PID)) {
			winapi.WaitForProcessExit(int(proc.PID), 4500*time.Millisecond)
			break
		}
	}
	if err := p.stopRemaining(); err != nil {
		return err
	}
	return migrateStartup(p)
}
