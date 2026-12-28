//go:build windows

package winapi

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Use a unique namespace and simulated sequence numbers. Never touch the
// real clipboard or interfere with a running AirPane session.
func TestClipboardDraftIME(t *testing.T) {
	scope := fmt.Sprintf(`Local\AirPane.TestDraft.%d.%d`, os.Getpid(), time.Now().UnixNano())
	var a, b ClipboardDraft
	defer a.Close()
	defer b.Close()
	set := func(d *ClipboardDraft, active bool, seq uint32) {
		t.Helper()
		if err := d.setActive(scope, active, seq); err != nil {
			t.Fatal(err)
		}
	}
	check := func(seq uint32, want bool) {
		t.Helper()
		if got := privateClipboard(scope, seq); got != want {
			t.Fatalf("seq %d private=%v, want %v", seq, got, want)
		}
	}
	check(10, false)
	set(&a, true, 10)
	check(11, true)
	set(&b, true, 11)
	set(&a, false, 12)
	check(13, true)
	set(&b, false, 14)
	check(14, true) // IME paste followed by immediate cancellation.
	check(15, false)
	set(&b, true, 14)
	set(&b, false, 14)
	check(14, true)
	set(&b, true, 15)
	set(&b, false, 16)
	check(14, false)
	check(16, true)
	check(17, false)
	b.Close()
	check(16, false)
}

// A window station has its own clipboard. Switch only a short-lived child
// process to a private, noninteractive station and verify it before any I/O.
func TestClipboardSessionText(t *testing.T) {
	if os.Getenv("AIRPANE_TEST_CLIPBOARD_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestClipboardSessionText$", "-test.v")
		cmd.Env = append(os.Environ(), "AIRPANE_TEST_CLIPBOARD_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated clipboard: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "--- SKIP:") {
			t.Skip(string(out))
		}
		if !strings.Contains(string(out), "--- PASS: TestClipboardSessionText") {
			t.Fatal(string(out))
		}
		return
	}
	runtime.LockOSThread()
	// On exit the OS releases the private desktop and window station.
	name := fmt.Sprintf("AirPaneTest-%d-%d", os.Getpid(), time.Now().UnixNano())
	ptr, _ := windows.UTF16PtrFromString(name)
	station, _, err := modUser32.NewProc("CreateWindowStationW").Call(uintptr(unsafe.Pointer(ptr)), 0, windows.MAXIMUM_ALLOWED, 0)
	if station == 0 {
		t.Skipf("cannot create isolated station: %v", err)
	}
	if ok, _, err := modUser32.NewProc("SetProcessWindowStation").Call(station); ok == 0 {
		t.Skipf("cannot use isolated station: %v", err)
	}
	desk, _ := windows.UTF16PtrFromString("Private")
	desktop, _, err := modUser32.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(desk)), 0, 0, 0, windows.MAXIMUM_ALLOWED, 0)
	if desktop == 0 {
		t.Skipf("cannot create test desktop: %v", err)
	}
	if ok, _, err := modUser32.NewProc("SetThreadDesktop").Call(desktop); ok == 0 {
		t.Skipf("cannot use test desktop: %v", err)
	}
	active, _, _ := modUser32.NewProc("GetProcessWindowStation").Call()
	var actual [128]uint16
	ok, _, _ := modUser32.NewProc("GetUserObjectInformationW").Call(active, 2, uintptr(unsafe.Pointer(&actual[0])), unsafe.Sizeof(actual), 0)
	if ok == 0 || windows.UTF16ToString(actual[:]) != name {
		t.Fatal("not on isolated station")
	}

	const draft = "听写，保留换行\r\n📋 Codex"
	cs := NewClipboardSync()
	for i := 0; i < 2; i++ {
		if err := cs.CopyForSession(draft); err != nil {
			t.Fatal(err)
		}
		if got, ok := ReadClipboardText(); !ok || got != draft {
			t.Fatal("pasted text mismatch")
		}
		if _, ok := readClipboardText(true); ok {
			t.Fatal("another window could forward the draft")
		}
		if err := WriteClipboardText("ordinary"); err != nil {
			t.Fatal(err)
		}
		if got, ok := readClipboardText(true); !ok || got != "ordinary" {
			t.Fatal("suppressed later ordinary text")
		}
	}
}
