//go:build windows

package winapi

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"airpane/internal/qsnative"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

func TestQuietShiftRejectUserServiceGate(t *testing.T) {
	// No SCM writes or elevation. Even an exact service filename in an
	// ordinary, user-writable cache cannot be an authorized entry point.
	if IsCurrentProcessElevated() {
		t.Skip("requires an ordinary user-owned temporary directory")
	}
	path := filepath.Join(t.TempDir(), standbyBinary)
	if err := os.WriteFile(path, []byte("untrusted"), 0600); err != nil {
		t.Fatal(err)
	}
	if qsnative.CheckACL(path) == nil || qsnative.CheckService(standbyName, path) == nil {
		t.Fatal("user-writable installation passed the protected gate")
	}
}

func TestQuietShiftServiceIdentity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Program Files", "AirPane Standby")
	legacy := filepath.Join(filepath.Dir(root), "AirPane", standbyBinary)
	slot := filepath.Join(root, strings.Repeat("b", 64), standbyBinary)
	const flag = "--standby-service"
	cfg := mgr.Config{ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, ServiceStartName: `NT AUTHORITY\LocalService`}
	for _, p := range []string{slot, legacy} {
		cfg.BinaryPathName = windows.ComposeCommandLine([]string{p, flag})
		if got, ok := serviceCommand(root, cfg); !ok || got != p {
			t.Fatal(got, ok)
		}
	}
	for _, args := range [][]string{
		{slot}, {slot, "--tray"}, {slot, flag, "--other"}, {filepath.Join(root, "..", "Downloads", standbyBinary), flag},
		{filepath.Join(root, "01", standbyBinary), flag}, {filepath.Join(root, strings.Repeat("a", 64), "other.exe"), flag},
	} {
		cfg.BinaryPathName = windows.ComposeCommandLine(args)
		if _, ok := serviceCommand(root, cfg); ok {
			t.Fatal("untrusted command", args)
		}
	}
	cfg.BinaryPathName = windows.ComposeCommandLine([]string{slot, flag})
	cfg.ServiceStartName = "LocalSystem"
	if _, ok := serviceCommand(root, cfg); ok {
		t.Fatal("wrong account")
	}
	cfg.ServiceStartName = `NT AUTHORITY\LocalService`
	cfg.ServiceType = windows.SERVICE_WIN32_SHARE_PROCESS
	if _, ok := serviceCommand(root, cfg); ok {
		t.Fatal("wrong type")
	}
}

// Simulate only the SCM I/O, using the transition and recovery code shipped
// in the service worker. Never request elevation or touch a real service.
func TestQuietShiftServiceRollback(t *testing.T) {
	for _, tc := range []struct {
		fail string
		want []string
	}{
		{"", []string{"stop", "select-next", "check-next"}},
		{"stop", []string{"stop"}},
		{"select-next", []string{"stop", "select-next", "check-old"}},
		{"check-next", []string{"stop", "select-next", "check-next", "stop", "select-old", "check-old"}},
	} {
		var calls []string
		active := "old"
		fault := errors.New("injected failure")
		step := func(op string) error {
			calls = append(calls, op)
			if op == tc.fail {
				return fault
			}
			return nil
		}
		err := switchStandby("old", "next", func() error { return step("stop") }, func(p string) error {
			if e := step("select-" + p); e != nil {
				return e
			}
			active = p
			return nil
		}, func(p string) error {
			if active != p {
				t.Fatal("checked wrong image", active, p)
			}
			return step("check-" + p)
		})
		if !slices.Equal(tc.want, calls) || (tc.fail == "" && (err != nil || active != "next")) ||
			(tc.fail != "" && (!errors.Is(err, fault) || active != "old")) {
			t.Fatalf("failed at %q: %v, %v, %v", tc.fail, calls, err, active)
		}
	}
}
