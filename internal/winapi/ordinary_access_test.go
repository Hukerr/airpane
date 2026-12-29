//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestControlLoginResult(t *testing.T) {
	reasons := []error{ErrOrdinaryAccess, ErrControlConfig, ErrControlFormat, ErrControlDisabled, ErrControlPorts, ErrControlChanged, ErrNetworkChanged, ErrRuleConflict, ErrControlRollback, ErrControlRestart}
	seen := map[int]bool{}
	for _, reason := range reasons {
		code := ControlFailureExit(fmt.Errorf("private details: %w", reason))
		if seen[code] || code == 1 || code == ControlDeclined {
			t.Fatalf("ambiguous exit %d for %v", code, reason)
		}
		seen[code] = true
		if got := controlLoginResult(helperExitError(code)); got != reason {
			t.Fatalf("%v mapped to %v", reason, got)
		}
	}
	if controlLoginResult(nil) != nil || ControlFailureExit(errors.New("unknown")) != 1 ||
		!strings.Contains(controlLoginResult(helperExitError(ControlDeclined)).Error(), "取消") {
		t.Fatal("success, user decline and unexpected failure must remain distinct")
	}
}

func TestControlLoginAccessFallback(t *testing.T) {
	want := ordinaryIdentity{"same user", windows.LUID{LowPart: 3}, 7}
	for _, tt := range []struct {
		name                                  string
		identifyErr, duplicateErr, desktopErr error
		dup, desktop                          int
		wantErr                               error
	}{
		{"linked", nil, nil, nil, 1, 0, nil},
		{"query only", nil, windows.ERROR_ACCESS_DENIED, nil, 1, 1, nil},
		{"identification", nil, windows.ERROR_BAD_IMPERSONATION_LEVEL, nil, 1, 1, nil},
		{"unknown user", windows.ERROR_ACCESS_DENIED, nil, nil, 0, 0, windows.ERROR_ACCESS_DENIED},
		{"wrong desktop", nil, windows.ERROR_ACCESS_DENIED, windows.ERROR_NO_SUCH_LOGON_SESSION, 1, 1, windows.ERROR_NO_SUCH_LOGON_SESSION},
		{"desktop starting", nil, windows.ERROR_ACCESS_DENIED, errDesktopStarting, 1, 1, errDesktopStarting},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var dup, desktop int
			identify := func(windows.Token) (ordinaryIdentity, error) { return want, tt.identifyErr }
			result := func(err error) (ordinaryAccess, error) {
				if err != nil {
					return ordinaryAccess{}, err
				}
				return ordinaryAccess{process: 2, thread: 3}, nil
			}
			a, err := resolveOrdinary(1, identify, func(windows.Token) (ordinaryAccess, error) {
				dup++
				return result(tt.duplicateErr)
			}, func(got ordinaryIdentity) (ordinaryAccess, error) {
				if got != want {
					t.Fatal("changed identity")
				}
				desktop++
				return result(tt.desktopErr)
			})
			if !errors.Is(err, tt.wantErr) || dup != tt.dup || desktop != tt.desktop || (a == (ordinaryAccess{})) != (tt.wantErr != nil) {
				t.Fatalf("got %v, duplicate %d, desktop %d", err, dup, desktop)
			}
		})
	}
}

// Use only this non-elevated test process. No access to another process,
// launches, task registration or writes outside a temporary directory.
func TestControlLoginOrdinaryRead(t *testing.T) {
	if ownIntegrity() != 0x2000 || IsCurrentProcessElevated() {
		t.Skip("requires a non-elevated test process")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "host.json")
	if err := os.WriteFile(path, []byte("ordinary user"), 0600); err != nil {
		t.Fatal(err)
	}
	var real windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &real); err != nil {
		t.Fatal(err)
	}
	defer real.Close()
	var limited windows.Token
	if err := windows.DuplicateTokenEx(real, windows.TOKEN_QUERY, nil, windows.SecurityIdentification, windows.TokenImpersonation, &limited); err != nil {
		t.Fatal(err)
	}
	defer limited.Close()
	if a, err := duplicateOrdinary(limited); err == nil {
		a.process.Close()
		a.thread.Close()
		t.Fatal("query-only handle was usable")
	}
	// Replicate the old file-read path as well as the primary-token check.
	var old windows.Token
	if err := windows.DuplicateTokenEx(limited, windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &old); err == nil {
		old.Close()
		t.Fatal("query-only identity unexpectedly writable")
	}
	if kind, err := tokenValue(real, windows.TokenElevationType); err == nil && kind == 3 {
		identity, err := limitedIdentity(real)
		if err != nil {
			t.Fatalf("ordinary user: %v", err)
		}
		if copy, err := limitedIdentity(limited); err != nil || copy != identity {
			t.Fatalf("unusable identification-only half: %v", err)
		}
	}
	// The test's own ordinary token stands in for the same desktop.
	a, err := resolveOrdinary(limited, func(windows.Token) (ordinaryIdentity, error) {
		return ordinaryIdentity{user: "test"}, nil
	}, duplicateOrdinary, func(id ordinaryIdentity) (ordinaryAccess, error) {
		if id.user != "test" {
			t.Fatal("switched identity")
		}
		return duplicateOrdinary(real)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.process.Close()
	defer a.thread.Close()
	if kind, err := tokenValue(a.process, windows.TokenType); err != nil || kind != windows.TokenPrimary || a.process.IsElevated() {
		t.Fatalf("invalid ordinary primary %d %v", kind, err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	threadLevel := func() uint32 { return tokenIntegrity(windows.GetCurrentThreadToken()) }
	before := threadLevel()
	stop := errors.New("stop")
	err = withOrdinaryThread(a.thread, func() error {
		if threadLevel() != 0x2000 || tokenIntegrity(windows.GetCurrentThreadEffectiveToken()) != 0x2000 {
			t.Fatal("missing ordinary token")
		}
		err := withOrdinaryThread(a.thread, func() error {
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "ordinary user" {
				t.Fatalf("config read: %v", err)
			}
			return stop
		})
		if threadLevel() != 0x2000 {
			t.Fatal("nested read lost the outer token")
		}
		return err
	})
	if err != stop || threadLevel() != before {
		t.Fatalf("identity not restored or read retried: %v", err)
	}
}
