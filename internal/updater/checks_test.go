//go:build windows

package updater

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/qsbridge"
)

type clockFixture struct {
	choice, link, legacy string
	stamp                qsbridge.PreferenceStamp
	broken, readOnly     bool
	events               []string
	calls, fail          int
	gate                 chan struct{}
}

func (f *clockFixture) change(choice string) {
	f.choice = choice
	f.stamp.Exists = true
	f.stamp.Modified = time.Now()
	f.stamp.Size++
}

func (f *clockFixture) start(ctx context.Context) *Manager {
	m := NewManager()
	api := appClock{
		preference: func() (qsbridge.PreferenceStamp, error) { return f.stamp, nil },
		legacy:     func() (string, error) { return f.legacy, nil },
		links:      func() (string, error) { return f.link, nil },
		save: func(_ context.Context, s string) (qsbridge.CheckPlan, error) {
			if f.readOnly {
				return qsbridge.CheckPlan{}, os.ErrPermission
			}
			f.broken = false
			f.change(s)
			return qsbridge.CheckPlan{Choice: s}, nil // a save reply has no deadline
		},
		plan: func(_ context.Context, failures uint32, event string) (qsbridge.CheckPlan, error) {
			if f.broken {
				return qsbridge.CheckPlan{}, errors.New("unreadable")
			}
			f.events = append(f.events, event)
			val := f.choice
			if val == "" {
				val = "default"
			}
			if val == "off" {
				return qsbridge.CheckPlan{DefaultInterval: "15m", Choice: val}, nil
			}
			d := 15 * time.Minute
			if val != "default" {
				d, _ = time.ParseDuration(val)
			}
			var ms int64
			if event == "normal" {
				ms = d.Milliseconds() << failures
			}
			return qsbridge.CheckPlan{DefaultInterval: "15m", Choice: val, Enabled: true, IntervalMs: d.Milliseconds(), DelayMs: &ms}, nil
		},
	}
	go m.schedule(ctx, api, func() bool {
		f.calls++
		if f.gate != nil {
			select {
			case <-ctx.Done():
				return false
			case <-f.gate:
			}
		}
		m.setProgress(ProgressState{Stage: "idle"})
		return f.calls > f.fail
	})
	synctest.Wait()
	return m
}

func TestQuietShiftCheckClock(t *testing.T) {
	old := releaseBuild
	releaseBuild = protocol.Version
	defer func() { releaseBuild = old }()
	run := func(name string, f clockFixture, test func(*testing.T, *Manager, *clockFixture, func(string))) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				m := f.start(ctx)
				test(t, m, &f, func(choice string) {
					t.Helper()
					if err := m.SetCheckInterval(ctx, choice); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				})
			})
		})
	}
	advance := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
	run("due-reset-manual", clockFixture{link: "wifi"}, func(t *testing.T, m *Manager, f *clockFixture, set func(string)) {
		first := m.Checks()
		if first.Choice != "default" || first.IntervalMs != 900000 || f.calls != 1 {
			t.Fatal(first, f.calls)
		}
		advance(65 * time.Second)
		set("5m")
		if m.Checks().NextCheck != first.LastCheck+300000 {
			t.Fatal(m.Checks())
		}
		set("1m")
		if f.calls != 2 {
			t.Fatal("overdue change did not start immediately", m.Checks())
		}
		set("24h")
		advance(6 * time.Minute)
		if f.calls != 2 {
			t.Fatal("obsolete timer fired")
		}
		set("off")
		if m.Checks().NextCheck != 0 {
			t.Fatal(m.Checks())
		}
		if err := m.Request(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		advance(time.Minute)
		if f.calls != 3 || m.Checks().NextCheck != 0 {
			t.Fatal("manual rearmed the clock")
		}
		set("default")
		if f.calls != 4 || m.Checks().IntervalMs != 900000 {
			t.Fatal(m.Checks())
		}
	})
	run("offline-backoff-reconnect", clockFixture{choice: "1m", fail: 2}, func(t *testing.T, m *Manager, f *clockFixture, set func(string)) {
		if f.calls != 0 || m.Checks().Online {
			t.Fatal("startup not paused")
		}
		f.link = "wifi"
		advance(10 * time.Second)
		if f.calls != 1 || m.Checks().NextCheck-m.Checks().LastCheck != 120000 {
			t.Fatal(m.Checks())
		}
		advance(120 * time.Second)
		if f.calls != 2 || m.Checks().NextCheck-m.Checks().LastCheck != 240000 {
			t.Fatal(m.Checks())
		}
		f.link = ""
		advance(6 * time.Minute)
		if f.calls != 2 || m.Checks().NextCheck != 0 {
			t.Fatal(m.Checks())
		}
		f.link = "ethernet"
		advance(10 * time.Second)
		if f.calls != 3 || m.Checks().Failures != 0 || m.Checks().NextCheck-m.Checks().LastSuccess != 60000 {
			t.Fatal(m.Checks())
		}
		set("off")
		f.link = ""
		advance(15 * time.Second)
		f.link = "wifi"
		advance(15 * time.Second)
		if f.calls != 3 {
			t.Fatal("revived a disabled schedule")
		}
	})
	run("in-flight", clockFixture{link: "wifi"}, func(t *testing.T, m *Manager, f *clockFixture, set func(string)) {
		f.gate = make(chan struct{})
		set("1m")
		advance(time.Minute)
		if !m.Checks().Checking {
			t.Fatal(m.Checks())
		}
		for range 4 {
			if err := m.Request(); err != nil {
				t.Fatal(err)
			}
		}
		set("6h")
		set("off")
		advance(3 * time.Minute)
		if f.calls != 2 || !m.Checks().Checking {
			t.Fatal("lost or duplicated the download")
		}
		close(f.gate)
		synctest.Wait()
		advance(3 * time.Minute)
		if f.calls != 2 || m.Checks().NextCheck != 0 || m.Checks().Checking {
			t.Fatal(m.Checks())
		}
	})
	run("legacy-default-and-restore", clockFixture{link: "wifi", legacy: "24h"}, func(t *testing.T, m *Manager, f *clockFixture, set func(string)) {
		if f.choice != "24h" || m.Checks().IntervalMs != 86400000 {
			t.Fatal(m.Checks())
		}
		f.change("2h")
		advance(time.Second)
		before := m.Checks()
		f.readOnly = true
		if m.SetCheckInterval(t.Context(), "off") == nil || before != m.Checks() || before.Choice != "2h" {
			t.Fatal(m.Checks())
		}
		f.readOnly = false
		f.broken = true
		f.change("bad")
		advance(time.Second)
		if !m.Checks().Invalid || m.Checks().NextCheck != 0 {
			t.Fatal(m.Checks())
		}
		set("default")
		if m.Checks().Invalid || f.calls != 2 {
			t.Fatal(m.Checks())
		}
	})
	run("explicit-disabled-wins", clockFixture{link: "wifi", legacy: "24h", choice: "off", stamp: qsbridge.PreferenceStamp{Exists: true}}, func(t *testing.T, m *Manager, f *clockFixture, set func(string)) {
		advance(time.Minute)
		if f.calls != 0 || m.Checks().Choice != "off" {
			t.Fatal(m.Checks())
		}
	})
	run("failed-migration-stays-paused", clockFixture{link: "wifi", legacy: "off", readOnly: true}, func(t *testing.T, m *Manager, f *clockFixture, set func(string)) {
		advance(time.Minute)
		if f.calls != 0 || !m.Checks().Invalid {
			t.Fatal(m.Checks())
		}
	})
}

func TestQuietShiftLegacyPreference(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	path := filepath.Join(dir, "AirPane")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	for data, want := range map[string]string{
		`{}`:                                 "",
		`{"update_check_interval_hours":24}`: "24h",
		`{"update_check_interval_hours":2}`:  "2h",
		`{"auto_check_updates":false,"update_check_interval_hours":24}`:         "off",
		`{"update_check_interval_hours":24,"update_check_interval_seconds":60}`: "60s",
	} {
		if err := os.WriteFile(filepath.Join(path, "ui_prefs.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := protocol.PatchUIPrefs(map[string]any{"accent": "pink"}); err != nil {
			t.Fatal(err)
		}
		if got, err := importedInterval(); err != nil || got != want {
			t.Fatal(data, got, err)
		}
	}
}

type etagTransport func(*http.Request) (*http.Response, error)

func (fn etagTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func testNotModified(t *testing.T, c channel, raw []byte) {
	t.Helper()
	c.base = "https://example.invalid/"
	calls := 0
	feed := c.httpSource(&http.Client{Transport: etagTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		h := make(http.Header)
		h.Set("ETag", `"signed"`)
		status, body := http.StatusOK, raw
		if calls == 2 {
			if r.Header.Get("If-None-Match") != h.Get("ETag") {
				t.Fatal(r.Header)
			}
			status, body = http.StatusNotModified, nil
		}
		return &http.Response{Header: h, StatusCode: status, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
	})})
	for range 2 {
		got, err := feed(t.Context(), "latest.qsu", maxManifest)
		if err != nil || !bytes.Equal(raw, got) {
			t.Fatal(err)
		}
		if _, err := c.decode(got); err != nil {
			t.Fatal(err)
		}
	}
}
