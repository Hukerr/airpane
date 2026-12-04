//go:build windows

package winapi

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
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

// EncodePowerShellUTF16Base64 encodes a PowerShell script for -EncodedCommand so it is
// 100% immune to quote escaping, variable expansion ($var), spaces, and Chinese file paths.
func EncodePowerShellUTF16Base64(script string) string {
	u16 := utf16.Encode([]rune(script))
	raw := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(raw[i*2:i*2+2], v)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// RunElevatedPowerShell launches an elevated PowerShell command via UAC using -EncodedCommand.
func RunElevatedPowerShell(script string) error {
	encoded := EncodePowerShellUTF16Base64(script)
	launch := fmt.Sprintf(
		`Start-Process powershell -Verb RunAs -WindowStyle Hidden -ArgumentList '-NoProfile','-ExecutionPolicy','Bypass','-EncodedCommand','%s'`,
		encoded,
	)
	cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", launch)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

const scheduledTaskName = "AirPaneHostResident"

// IsElevatedTaskInstalled checks whether the high-privilege Windows Scheduled Task watchdog exists.
func IsElevatedTaskInstalled() bool {
	cmd := exec.Command("schtasks", "/Query", "/TN", scheduledTaskName)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	return cmd.Run() == nil
}

// RequestInstallElevatedTask registers or removes the high-privilege Windows Scheduled Task
// that boots AirPane.exe --tray with Admin privileges (zero UAC on every login) + 1-min crash restart.
func RequestInstallElevatedTask(enable bool) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	var ps string
	if enable {
		safeExe := strings.ReplaceAll(exePath, "'", "''")
		safeDir := strings.ReplaceAll(filepath.Dir(exePath), "'", "''")
		// Clean redundant HKCU Run entry ONLY inside the elevated script AFTER task registration succeeds
		ps = fmt.Sprintf(
			`$user = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name; `+
				`$act = New-ScheduledTaskAction -Execute '%s' -Argument '--tray' -WorkingDirectory '%s'; `+
				`$trig = New-ScheduledTaskTrigger -AtLogOn -User $user; `+
				`$set = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew; `+
				`$prin = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Highest; `+
				`Register-ScheduledTask -TaskName '%s' -Action $act -Trigger $trig -Settings $set -Principal $prin -Force | Out-Null; `+
				`Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name 'AirPaneHost' -ErrorAction SilentlyContinue`,
			safeExe, safeDir, scheduledTaskName,
		)
	} else {
		ps = fmt.Sprintf(`Unregister-ScheduledTask -TaskName '%s' -Confirm:$false -ErrorAction SilentlyContinue`, scheduledTaskName)
	}
	return RunElevatedPowerShell(ps)
}
