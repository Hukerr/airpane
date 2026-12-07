//go:build windows

package winapi

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procCreateMutexW             = modKernel32.NewProc("CreateMutexW")
	procSetThreadExecutionState  = modKernel32.NewProc("SetThreadExecutionState")
	procCreateJobObjectW         = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modKernel32.NewProc("AssignProcessToJobObject")
	procOpenProcess              = modKernel32.NewProc("OpenProcess")
	procEnumWindows              = modUser32.NewProc("EnumWindows")
	procGetWindowThreadProcessId = modUser32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible          = modUser32.NewProc("IsWindowVisible")
	procGetWindowTextW           = modUser32.NewProc("GetWindowTextW")
	procAllowSetForegroundWindow = modUser32.NewProc("AllowSetForegroundWindow")
	procGetExitCodeProcess       = modKernel32.NewProc("GetExitCodeProcess")
	procShellExecuteExW          = modShell32.NewProc("ShellExecuteExW")
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001

	jobObjectExtendedLimitInfo = 9
	jobObjectLimitKillOnClose  = 0x00002000

	processSetQuota         = 0x0100
	processTerminate        = 0x0001
	processQueryLimitedInfo = 0x1000
	stillActiveExitCode     = 259

	seeMaskNoCloseProcess = 0x00000040
	errUserCancelled      = 1223
)

// SingleInstanceGuard holds a Win32 named mutex to guarantee only one Host daemon runs.
type SingleInstanceGuard struct {
	handle windows.Handle
}

// AcquireSingleInstance creates a named Win32 mutex. Returns (guard, true, nil) if this
// process is the sole instance, or (nil, false, nil) if another instance is already running.
func AcquireSingleInstance(name string) (*SingleInstanceGuard, bool, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	h, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(p)))
	if h == 0 {
		return nil, false, lastErr
	}
	if lastErr == windows.ERROR_ALREADY_EXISTS {
		_ = windows.CloseHandle(windows.Handle(h))
		return nil, false, nil
	}
	return &SingleInstanceGuard{handle: windows.Handle(h)}, true, nil
}

func (g *SingleInstanceGuard) Release() {
	if g != nil && g.handle != 0 {
		_ = windows.CloseHandle(g.handle)
		g.handle = 0
	}
}

// Dedicated locked OS thread for SetThreadExecutionState because ES_CONTINUOUS is per-thread in Windows!
var (
	sleepOnce sync.Once
	sleepCh   chan bool
)

// SetPreventSystemSleep keeps the PC awake 24/7 on a dedicated locked OS thread so
// ES_CONTINUOUS is never lost across Go goroutine thread hops, while still allowing displays to sleep.
func SetPreventSystemSleep(prevent bool) {
	if procSetThreadExecutionState.Find() != nil {
		return
	}
	sleepOnce.Do(func() {
		sleepCh = make(chan bool, 4)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			for on := range sleepCh {
				flags := uintptr(esContinuous)
				if on {
					flags |= esSystemRequired
				}
				_, _, _ = procSetThreadExecutionState.Call(flags)
			}
		}()
	})
	select {
	case sleepCh <- prevent:
	default:
		// Replace queued value with latest state
		select {
		case <-sleepCh:
		default:
		}
		sleepCh <- prevent
	}
}

// AllowAnyForegroundWindow grants background daemon permission to raise its panel window
// when a second user-launched instance delegates activation to the already-running host.
func AllowAnyForegroundWindow() {
	if procAllowSetForegroundWindow.Find() == nil {
		const asfwAny = ^uintptr(0) // (DWORD)-1
		_, _, _ = procAllowSetForegroundWindow.Call(asfwAny)
	}
}

var (
	focusWinMu        sync.Mutex
	focusWinOnce      sync.Once
	focusWinCB        uintptr
	focusWinTargetPID int
	focusWinFound     uintptr
)

func enumFocusWindowProc(hwnd uintptr, lParam uintptr) uintptr {
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	var winPID uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&winPID)))
	if int(winPID) == focusWinTargetPID {
		focusWinFound = hwnd
		return 0 // stop enumeration
	}
	return 1
}

// FocusWindowByPID finds the top-level visible window belonging to pid and brings it to foreground.
// Uses a single static syscall.NewCallback to prevent Go runtime callback table exhaustion.
func FocusWindowByPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	focusWinOnce.Do(func() {
		focusWinCB = syscall.NewCallback(enumFocusWindowProc)
	})
	focusWinMu.Lock()
	focusWinTargetPID = pid
	focusWinFound = 0
	procEnumWindows.Call(focusWinCB, 0)
	found := focusWinFound
	focusWinTargetPID = 0
	focusWinFound = 0
	focusWinMu.Unlock()

	if found != 0 {
		ShowAndFocusWindow(found)
		return true
	}
	return false
}

// CloseWindowByPID posts WM_CLOSE to the visible top-level window belonging to pid so
// WebView2 child windows shut down cleanly and release their profile locks before exiting.
func CloseWindowByPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	focusWinOnce.Do(func() {
		focusWinCB = syscall.NewCallback(enumFocusWindowProc)
	})
	focusWinMu.Lock()
	focusWinTargetPID = pid
	focusWinFound = 0
	procEnumWindows.Call(focusWinCB, 0)
	found := focusWinFound
	focusWinTargetPID = 0
	focusWinFound = 0
	focusWinMu.Unlock()

	if found != 0 {
		_, _, _ = procPostMessageW.Call(found, wmClose, 0, 0)
		return true
	}
	return false
}

var (
	titleWinMu     sync.Mutex
	titleWinOnce   sync.Once
	titleWinCB     uintptr
	titleWinNeedle string
	titleWinFound  uintptr
)

func enumTitleWindowProc(hwnd uintptr, lParam uintptr) uintptr {
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	var buf [256]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return 1
	}
	title := strings.ToLower(windows.UTF16ToString(buf[:n]))
	if strings.Contains(title, titleWinNeedle) {
		titleWinFound = hwnd
		return 0
	}
	return 1
}

// FocusWindowByTitleSubstring finds a visible top-level window whose title contains substr (case-insensitive)
// and brings it to the foreground. Used as a fallback when a duplicate child process hits its named mutex.
func FocusWindowByTitleSubstring(substr string) bool {
	needle := strings.ToLower(strings.TrimSpace(substr))
	if needle == "" {
		return false
	}
	titleWinOnce.Do(func() {
		titleWinCB = syscall.NewCallback(enumTitleWindowProc)
	})
	titleWinMu.Lock()
	titleWinNeedle = needle
	titleWinFound = 0
	procEnumWindows.Call(titleWinCB, 0)
	found := titleWinFound
	titleWinNeedle = ""
	titleWinFound = 0
	titleWinMu.Unlock()

	if found != 0 {
		AllowAnyForegroundWindow()
		ShowAndFocusWindow(found)
		return true
	}
	return false
}

// SanitizeMutexKey hashes an arbitrary target identifier (e.g. host:port) into a short safe hex token
// suitable for Win32 named mutexes.
func SanitizeMutexKey(raw string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(raw))))
	return fmt.Sprintf("%016x", h.Sum64())
}

// IsProcessAlive reports whether a Windows process with the given PID is still running.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, _, _ := procOpenProcess.Call(processQueryLimitedInfo, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer windows.CloseHandle(windows.Handle(h))
	var code uint32
	r, _, _ := procGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&code)))
	return r != 0 && code == stillActiveExitCode
}

// WaitForProcessExit blocks until the process with the given PID terminates or timeout elapses.
// Used during pure-Go self-update handoff so the new AirPane.exe starts cleanly after the old
// instance releases its singleton mutex and listening ports.
func WaitForProcessExit(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err == nil && h != 0 {
		defer windows.CloseHandle(h)
		_, _ = windows.WaitForSingleObject(h, uint32(timeout.Milliseconds()))
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !IsProcessAlive(pid) {
			return
		}
		time.Sleep(120 * time.Millisecond)
	}
}

// RemoveDirWithRetry removes a directory with retries so Edge WebView2 child processes have time
// to release profile file locks after window teardown, preventing %TEMP%\AirPane disk bloat.
func RemoveDirWithRetry(dir string, attempts int, delay time.Duration) {
	if dir == "" {
		return
	}
	if attempts < 1 {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return
		}
		time.Sleep(delay)
	}
}

// CleanupStaleWebViewDirs scans baseDir (e.g. %TEMP%\AirPane) and removes orphaned per-PID
// WebView2 user-data folders (wv2-sess-<pid>, wv2-files-<pid>) whose owning process has exited.
func CleanupStaleWebViewDirs(baseDir string) int {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		var pidStr string
		switch {
		case strings.HasPrefix(name, "wv2-sess-"):
			pidStr = strings.TrimPrefix(name, "wv2-sess-")
		case strings.HasPrefix(name, "wv2-files-"):
			pidStr = strings.TrimPrefix(name, "wv2-files-")
		default:
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid <= 0 {
			continue
		}
		if !IsProcessAlive(pid) {
			full := filepath.Join(baseDir, name)
			if os.RemoveAll(full) == nil {
				removed++
			}
		}
	}
	return removed
}

// Win32 JOBOBJECT_EXTENDED_LIMIT_INFORMATION (amd64 exact layout: 144 bytes)
type jobObjectBasicLimitInfo struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	_pad0                   uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	_pad1                   uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInfoStruct struct {
	BasicLimitInformation jobObjectBasicLimitInfo
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// ProcessJob wraps a Win32 Job Object configured with KILL_ON_JOB_CLOSE so no child
// ffmpeg.exe process can ever survive as an orphan if the Host exits or crashes.
type ProcessJob struct {
	handle windows.Handle
}

func NewKillOnCloseJob() *ProcessJob {
	h, _, _ := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil
	}
	var info jobObjectExtendedLimitInfoStruct
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnClose
	r, _, _ := procSetInformationJobObject.Call(
		h,
		jobObjectExtendedLimitInfo,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		_ = windows.CloseHandle(windows.Handle(h))
		return nil
	}
	return &ProcessJob{handle: windows.Handle(h)}
}

func (j *ProcessJob) AssignPID(pid int) {
	if j == nil || j.handle == 0 || pid <= 0 {
		return
	}
	ph, _, _ := procOpenProcess.Call(processSetQuota|processTerminate, 0, uintptr(pid))
	if ph == 0 {
		return
	}
	defer windows.CloseHandle(windows.Handle(ph))
	_, _, _ = procAssignProcessToJobObject.Call(uintptr(j.handle), ph)
}

func (j *ProcessJob) Close() {
	if j != nil && j.handle != 0 {
		_ = windows.CloseHandle(j.handle)
		j.handle = 0
	}
}

// Win32 SHELLEXECUTEINFOW (amd64 exact layout: 112 bytes)
type shellExecuteInfoW struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	_pad0          uint32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	_pad1          uint32
	hIconOrMonitor uintptr
	hProcess       uintptr
}

// IsCurrentProcessElevated reports whether the current process holds an elevated administrator token.
func IsCurrentProcessElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// ShellExecuteRunAs launches an executable with native Windows UAC elevation ("runas")
// via shell32!ShellExecuteExW — completely avoiding PowerShell or cmd.exe wrappers.
func ShellExecuteRunAs(exe, params string, wait bool) error {
	verbPtr, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	var paramPtr *uint16
	if params != "" {
		paramPtr, err = windows.UTF16PtrFromString(params)
		if err != nil {
			return err
		}
	}
	var dirPtr *uint16
	if filepath.IsAbs(exe) {
		dirPtr, _ = windows.UTF16PtrFromString(filepath.Dir(exe))
	}

	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramPtr,
		lpDirectory:  dirPtr,
		nShow:        swHide,
	}
	r, _, lastErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r == 0 {
		if lastErr == windows.Errno(errUserCancelled) {
			return fmt.Errorf("已取消管理员授权 (UAC)")
		}
		return fmt.Errorf("管理员授权启动失败: %w", lastErr)
	}
	if sei.hProcess != 0 {
		hProc := windows.Handle(sei.hProcess)
		defer windows.CloseHandle(hProc)
		if wait {
			_, _ = windows.WaitForSingleObject(hProc, 30000)
			var exitCode uint32
			if err := windows.GetExitCodeProcess(hProc, &exitCode); err == nil && exitCode != 0 {
				return fmt.Errorf("提权操作返回异常退出码 (%d)", exitCode)
			}
		}
	}
	return nil
}

func formatUniquePorts(ports []int) string {
	seen := make(map[int]bool, len(ports))
	var out []string
	for _, p := range ports {
		if p < 1 || p > 65535 || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, strconv.Itoa(p))
	}
	return strings.Join(out, ",")
}

func parsePortList(csv string) ([]int, error) {
	var out []int
	seen := make(map[int]bool)
	for _, part := range strings.Split(csv, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		p, err := strconv.Atoi(s)
		if err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("无效端口号: %q", s)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// RequestConfigureFirewall prompts once for native UAC elevation on AirPane.exe itself
// and applies inbound TCP/UDP/program firewall rules via netsh.exe (zero PowerShell).
func RequestConfigureFirewall(tcpPorts, udpPorts []int) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	tcpCSV := formatUniquePorts(tcpPorts)
	udpCSV := formatUniquePorts(udpPorts)
	if tcpCSV == "" && udpCSV == "" {
		return fmt.Errorf("没有可放行的有效端口")
	}
	args := fmt.Sprintf("--apply-firewall-tcp=%s --apply-firewall-udp=%s", tcpCSV, udpCSV)
	return ShellExecuteRunAs(exePath, args, true)
}

// ApplyFirewallRulesLocal runs inside the UAC-elevated AirPane.exe helper to configure
// Windows Defender Firewall rules directly via netsh.exe for AirPane itself.
func ApplyFirewallRulesLocal(tcpPortsCSV, udpPortsCSV string) error {
	tcpPorts, err := parsePortList(tcpPortsCSV)
	if err != nil {
		return err
	}
	udpPorts, err := parsePortList(udpPortsCSV)
	if err != nil {
		return err
	}
	exePath, err := os.Executable()
	if err != nil {
		return err
	}

	runNetsh := func(args ...string) error {
		cmd := exec.Command("netsh.exe", args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("netsh %v failed: %w (%s)", args, err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	for _, oldRule := range []string{"AirPane Host TCP", "AirPane Host UDP Discover", "AirPane Host WebRTC", "AirPane Host"} {
		_ = runNetsh("advfirewall", "firewall", "delete", "rule", "name="+oldRule)
	}
	if tcpStr := formatUniquePorts(tcpPorts); tcpStr != "" {
		if err := runNetsh("advfirewall", "firewall", "add", "rule",
			"name=AirPane Host TCP", "dir=in", "action=allow", "protocol=TCP",
			"localport="+tcpStr, "profile=any"); err != nil {
			return err
		}
	}
	if udpStr := formatUniquePorts(udpPorts); udpStr != "" {
		if err := runNetsh("advfirewall", "firewall", "add", "rule",
			"name=AirPane Host UDP Discover", "dir=in", "action=allow", "protocol=UDP",
			"localport="+udpStr, "profile=any"); err != nil {
			return err
		}
	}
	return runNetsh("advfirewall", "firewall", "add", "rule",
		"name=AirPane Host WebRTC", "dir=in", "action=allow",
		"program="+exePath, "profile=any")
}

const scheduledTaskName = "AirPaneHostResident"

// IsElevatedTaskInstalled checks whether the high-privilege Windows Scheduled Task watchdog exists.
func IsElevatedTaskInstalled() bool {
	cmd := exec.Command("schtasks.exe", "/Query", "/TN", scheduledTaskName)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	return cmd.Run() == nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// buildScheduledTaskXML builds a UTF-16LE (with BOM) Windows Task Scheduler 1.2 XML definition
// supporting Chinese paths, battery operation, unlimited runtime, and 1-minute crash auto-restart.
func buildScheduledTaskXML(exePath, workDir, userID string) []byte {
	doc := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%s</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>--tray</Arguments>
      <WorkingDirectory>%s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(userID), xmlEscape(userID), xmlEscape(exePath), xmlEscape(workDir))

	u16 := utf16.Encode([]rune(doc))
	raw := make([]byte, 2+len(u16)*2)
	raw[0], raw[1] = 0xFF, 0xFE // UTF-16LE BOM
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(raw[2+i*2:2+i*2+2], v)
	}
	return raw
}

// RequestInstallElevatedTask registers or removes the high-privilege Windows Scheduled Task
// natively via ShellExecuteExW("runas", "schtasks.exe", ...) without any PowerShell script.
func RequestInstallElevatedTask(enable bool) error {
	if !enable {
		if !IsElevatedTaskInstalled() {
			return nil
		}
		return ShellExecuteRunAs("schtasks.exe", fmt.Sprintf(`/Delete /TN "%s" /F`, scheduledTaskName), true)
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	u, err := user.Current()
	if err != nil || strings.TrimSpace(u.Username) == "" {
		return fmt.Errorf("无法获取当前 Windows 用户名: %w", err)
	}

	tmpDir := filepath.Join(os.TempDir(), "AirPane")
	_ = os.MkdirAll(tmpDir, 0o755)
	xmlPath := filepath.Join(tmpDir, fmt.Sprintf("task_register_%d.xml", os.Getpid()))
	if err := os.WriteFile(xmlPath, buildScheduledTaskXML(exePath, filepath.Dir(exePath), u.Username), 0o600); err != nil {
		return err
	}
	defer os.Remove(xmlPath)

	if err := ShellExecuteRunAs("schtasks.exe", fmt.Sprintf(`/Create /TN "%s" /XML "%s" /F`, scheduledTaskName, xmlPath), true); err != nil {
		return err
	}
	// Clean redundant HKCU Run entry natively via Windows registry ONLY after elevated task succeeded
	_ = SetAutostart(false)
	return nil
}
