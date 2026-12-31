//go:build windows && quietshift

package qsbridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"airpane"
	"airpane/internal/protocol"
)

// Check the release payload without starting any runtime. Works on elevated
// build runners where the user-session bridge is intentionally unavailable.
func TestQuietShiftBundle(t *testing.T) {
	b, err := embedded()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := b.install(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := b.verify(dir); err != nil {
		t.Fatal(err)
	}
	content := func(name string) []byte {
		t.Helper()
		data, e := os.ReadFile(name)
		if e != nil {
			t.Fatal(e)
		}
		return data
	}
	var want, actual map[string]any
	if json.Unmarshal([]byte(airpane.QuietShiftConfig), &want) != nil ||
		json.Unmarshal(content(filepath.Join(dir, "quietshift.auto.json")), &actual) != nil ||
		!reflect.DeepEqual(want, actual) || actual["sdk"] != "compatible" || actual["checkInterval"] != "15m" {
		t.Fatal("application and installed trust policy differ")
	}
	// Runtime templates can advance through the signed tools channel. Only
	// the fixed authority and AirPane adapter must match the source tree.
	for _, name := range []string{"quietshift-auto/bootstrap/trust.json", "component-check.cjs"} {
		from := filepath.Join("..", "..", "tools", name)
		to := filepath.Join(dir, strings.TrimPrefix(name, "quietshift-auto/"))
		if string(content(to)) != string(content(from)) {
			t.Fatal("fixed input changed", name)
		}
	}
	for _, name := range []string{"quietshift.tools.json", "native", "tools", "publish.cjs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("build input in client", name)
		}
	}
	var meta struct{ Version string }
	if json.Unmarshal(content(filepath.Join(dir, "package.json")), &meta) != nil || meta.Version != bundled {
		t.Fatal("unexpected bundled SDK version", meta.Version)
	}
}

// Integration test for the archive actually embedded in a release. Never use
// the developer's active SDK store; tests can be run with the network offline.
func TestInstalledBridge(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("NODE_OPTIONS", "--invalid-option-must-not-be-inherited")
	root, err := installed()
	if err != nil {
		t.Fatal(err)
	}
	t.Log("installed", root)
	if err := Probe(ctx, "app.hukerr.airpane"); err != nil {
		t.Fatal("installed components", err)
	}
	var info struct {
		Enabled         bool
		Policy, Bundled string
	}
	if err = invoke(context.Background(), []string{"sdk"}, nil, &info); err != nil || !info.Enabled || info.Policy != "compatible" || info.Bundled != bundled {
		t.Fatal(info, err)
	}
	assertSDKPlan := func() {
		t.Helper()
		var p sdkPlan
		if err := invoke(ctx, []string{"native", "--sdk-plan"}, nil, &p); err != nil {
			t.Fatal(err)
		}
		if interval, err := p.interval(); err != nil || interval != time.Hour {
			t.Fatal("installed developer plan:", interval, err)
		}
		t.Log("installed SDK plan", p.Format, "enabled", *p.Enabled, "milliseconds", *p.IntervalMs)
	}
	assertSDKPlan()
	for _, file := range []string{"start.cjs", "bootstrap/sdk-clock.cjs", "components/manifest.cjs", "component-check.cjs"} {
		if err = os.WriteFile(filepath.Join(root, file), []byte("throw Error('damaged')"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assertSDKPlan()
	t.Run("check-intervals", func(t *testing.T) {
		assertPlan := func(choice string, ms int64, failures uint32, event string) {
			t.Helper()
			p, err := PlanChecks(ctx, failures, event)
			if err != nil || p.Choice != choice || p.DefaultInterval != "15m" || p.IntervalMs != ms || p.Enabled != (ms > 0) {
				t.Fatal(event, p, err)
			}
			if ms == 0 {
				if p.DelayMs != nil {
					t.Fatal("manual-only plan has a deadline")
				}
				return
			}
			low, high := int64(0), int64(2000)
			if event == "normal" {
				low = min(ms<<min(failures, 17), max(ms, 86400000))
				high = low + min(low/10, 60000)
			}
			if p.DelayMs == nil || *p.DelayMs < low || *p.DelayMs > high {
				t.Fatal("bad plan", p)
			}
			t.Logf("%s %s %d ms, delay %d ms", choice, event, ms, *p.DelayMs)
		}
		assertPlan("default", 900000, 0, "startup")
		for _, tc := range []struct {
			choice string
			ms     int64
		}{
			{"1m", 60000}, {"5m", 300000}, {"15m", 900000}, {"30m", 1800000}, {"1h", 3600000}, {"6h", 21600000}, {"24h", 86400000}, {"2h", 7200000}, {"off", 0}, {"default", 900000},
		} {
			saved, err := SetCheckInterval(ctx, tc.choice)
			if err != nil || saved.DelayMs != nil || saved.IntervalMs != tc.ms {
				t.Fatal(saved, err)
			}
			assertPlan(tc.choice, tc.ms, 0, "normal")
			if tc.choice == "1m" {
				assertPlan(tc.choice, tc.ms, 1, "normal")
				assertPlan(tc.choice, tc.ms, 5, "online")
			}
		}
		path, e := preferencePath()
		if e != nil || !strings.HasPrefix(path, home+string(os.PathSeparator)) {
			t.Fatal(path, e)
		}
		stamp, e := Preference()
		if e != nil || !stamp.Exists {
			t.Fatal("preference not found in isolated namespace", stamp, e)
		}
		for _, bad := range []string{"", "status", "plan", "0h", "-5m", "1", "1.5m", "1h ", "01m", "169h", "604801s"} {
			if _, err := SetCheckInterval(ctx, bad); err == nil {
				t.Fatalf("accepted %q", bad)
			}
		}
		assertPlan("default", 900000, 0, "normal")
		if e = os.WriteFile(path, []byte("bad"), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e = PlanChecks(ctx, 0, "startup"); e == nil {
			t.Fatal("corrupt preference accepted")
		}
		if _, e = SetCheckInterval(ctx, "off"); e != nil {
			t.Fatal(e)
		}
		assertPlan("off", 0, 0, "startup")
	})
	// Re-read the production plan after disabling application checks.
	assertSDKPlan()
	// Even when the app feed is offline, the bundled verifier must refuse
	// a bogus signature before requesting any update or accepting native data.
	if _, err := InspectCached(context.Background(), "app.hukerr.airpane", "v"+protocol.Version, []byte("not a signed manifest")); !errors.Is(err, ErrConflict) {
		t.Fatal("bad manifest treated as runtime unavailability:", err)
	}
	if os.Getenv("AIRPANE_TEST_SDK_ONLINE") == "yes" {
		s, err := RefreshSDK(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("official SDK %+v", s)
	}
}
