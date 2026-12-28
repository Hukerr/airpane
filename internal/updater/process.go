//go:build windows

package updater

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unsafe"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"golang.org/x/sys/windows"
)

// The name is just a prefilter. Pin the user, session, creation time, program
// image and version, then recheck using the very handle used to stop it.
type oldProcess struct {
	PID         uint32
	Created     int64
	Path, Label string
}

func processImage(h windows.Handle, pid uint32) (oldProcess, bool) {
	var own, other uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &own) != nil ||
		windows.ProcessIdToSessionId(pid, &other) != nil || other != own {
		return oldProcess{}, false
	}
	var token windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token) != nil {
		return oldProcess{}, false
	}
	defer token.Close()
	u, err := token.GetTokenUser()
	me, e := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || e != nil || !me.User.Sid.Equals(u.User.Sid) {
		return oldProcess{}, false
	}
	var birth, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &birth, &exit, &kernel, &user) != nil {
		return oldProcess{}, false
	}
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil {
		return oldProcess{}, false
	}
	path := windows.UTF16ToString(buf[:size])
	return oldProcess{PID: pid, Created: birth.Nanoseconds(), Path: filepath.Clean(path)}, true
}

const inspectProcess = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE

// SameAppProcess validates the local handoff to an administrator instance.
// processImage also checks the Windows user and interactive login session.
func SameAppProcess(pid int) bool {
	if pid <= 0 || pid == os.Getpid() || int(uint32(pid)) != pid {
		return false
	}
	h, err := windows.OpenProcess(inspectProcess, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	app, ok := processImage(h, uint32(pid))
	exe, err := os.Executable()
	return ok && err == nil && strings.EqualFold(app.Path, filepath.Clean(exe))
}

func runningOldApps(p *upgradePlan) ([]oldProcess, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	var out []oldProcess
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		pid := entry.ProcessID
		if pid == windows.GetCurrentProcessId() || !appName.MatchString(windows.UTF16ToString(entry.ExeFile[:])) {
			continue
		}
		h, e := windows.OpenProcess(inspectProcess, false, pid)
		if e != nil {
			continue
		}
		proc, ok := processImage(h, pid)
		windows.CloseHandle(h)
		if ok && p.add(proc.Path) {
			proc.Label = p.files[strings.ToLower(proc.Path)].label
			out = append(out, proc)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

func (p oldProcess) open(access uint32) (windows.Handle, error) {
	h, err := windows.OpenProcess(inspectProcess|access, false, p.PID)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	closeHandle := func(err error) (windows.Handle, error) { windows.CloseHandle(h); return 0, err }
	if state, err := windows.WaitForSingleObject(h, 0); err != nil || state == windows.WAIT_OBJECT_0 {
		return closeHandle(err)
	}
	live, ok := processImage(h, p.PID)
	if !ok || live.Created != p.Created || !strings.EqualFold(live.Path, p.Path) {
		return closeHandle(errors.New("进程已变化，请重新检查"))
	}
	file, ok := inspectOld(live.Path, protocol.Version, nil)
	if !ok || file.label != p.Label {
		return closeHandle(errors.New("旧版程序身份已变化"))
	}
	return h, nil
}

func (p oldProcess) alive() bool {
	h, err := p.open(0)
	if h != 0 {
		windows.CloseHandle(h)
	}
	return err == nil && h != 0
}

type retirement struct {
	Processes []oldProcess
	Tasks     []startupEntry
}

func (r retirement) digest() string {
	data, _ := json.Marshal(r)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (p *upgradePlan) stopRemaining() error {
	active, err := runningOldApps(p)
	if err != nil {
		return err
	}
	admin := len(p.tasks) != 0
	for _, proc := range active {
		if !slices.Contains(p.processes, proc) {
			return errors.New("检测到新启动的旧版本，请重试")
		}
		h, e := proc.open(windows.PROCESS_TERMINATE)
		if errors.Is(e, windows.ERROR_ACCESS_DENIED) {
			admin = true
			continue
		}
		if e != nil {
			return e
		}
		if h != 0 {
			windows.CloseHandle(h)
		}
	}
	approved := retirement{active, p.tasks}
	if admin && !winapi.IsCurrentProcessElevated() {
		if err := winapi.ShellExecuteRunAs(p.exe, "--retire-legacy="+approved.digest(), true); err != nil {
			return err
		}
	} else if err := approved.apply(); err != nil {
		return err
	}
	remain, err := runningOldApps(p)
	if err != nil || len(remain) != 0 || len(oldTasks(p)) != 0 {
		return errors.New("旧版仍在运行或自启动任务未移除")
	}
	return nil
}

// The elevated role accepts no process IDs, filenames or command lines from
// the caller. Reconstruct the narrow list locally and reject a changed plan.
func RetireElevated(digest string) error {
	if !winapi.IsCurrentProcessElevated() || len(digest) != 64 {
		return errors.New("需要管理员确认")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	self, err := os.Stat(exe)
	if err != nil {
		return err
	}
	p := &upgradePlan{exe: exe, self: self, files: map[string]oldApp{}}
	processes, err := runningOldApps(p)
	if err != nil {
		return err
	}
	r := retirement{processes, oldTasks(p)}
	if r.digest() != digest {
		return errors.New("后台进程或启动项已变化")
	}
	return r.apply()
}

func (r retirement) apply() error {
	for _, task := range r.Tasks {
		if err := removeTask(task); err != nil {
			return err
		}
	}
	for _, proc := range r.Processes {
		if err := proc.stop(); err != nil {
			return err
		}
	}
	return nil
}

func (p oldProcess) stop() error {
	h, err := p.open(windows.PROCESS_TERMINATE)
	if err != nil || h == 0 {
		return err
	}
	defer windows.CloseHandle(h)
	if err = windows.TerminateProcess(h, 0); err != nil {
		if state, _ := windows.WaitForSingleObject(h, 100); state != windows.WAIT_OBJECT_0 {
			return err
		}
	}
	if state, e := windows.WaitForSingleObject(h, 3000); e != nil || state != windows.WAIT_OBJECT_0 {
		return errors.New("等待旧版退出超时")
	}
	return nil
}
