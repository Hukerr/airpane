//go:build windows

package updater

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/qsbridge"
	"airpane/internal/winapi"
)

// CheckState is a snapshot for the dashboard. Reading it never invokes Node
// or samples jitter. A zero NextCheck means there is no automatic timer.
type CheckState struct {
	Revision    uint64 `json:"revision"`
	Choice      string `json:"choice"`
	Default     string `json:"default"`
	IntervalMs  int64  `json:"interval_ms"`
	Enabled     bool   `json:"enabled"`
	Online      bool   `json:"online"`
	Invalid     bool   `json:"invalid"`
	Checking    bool   `json:"checking"`
	Failures    uint32 `json:"failures"`
	LastCheck   int64  `json:"last_checked_at,omitempty"`
	LastSuccess int64  `json:"last_success_at,omitempty"`
	NextCheck   int64  `json:"next_check_at,omitempty"`
}

type intervalRequest struct {
	choice string
	done   chan error
}

func (m *Manager) Checks() CheckState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.checks
}

func (m *Manager) SetCheckInterval(ctx context.Context, choice string) error {
	if !autoEnabled() || m.Checks().Revision == 0 {
		return errors.New("当前实例的检查设置尚不可用")
	}
	req := intervalRequest{choice, make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case m.setInterval <- req:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-req.done:
		return err
	}
}

type appClock struct {
	plan       func(context.Context, uint32, string) (qsbridge.CheckPlan, error)
	save       func(context.Context, string) (qsbridge.CheckPlan, error)
	preference func() (qsbridge.PreferenceStamp, error)
	legacy     func() (string, error)
	links      func() (string, error)
}

func nativeClock() appClock {
	return appClock{qsbridge.PlanChecks, qsbridge.SetCheckInterval, qsbridge.Preference, importedInterval, linkAddresses}
}

// RC4 itself had no user interval. Accept an older hours/seconds preference
// in AirPane's own UI backup only if no per-identity checks.json exists.
func importedInterval() (string, error) {
	var choice string
	err := winapi.AsOrdinary(func() error {
		p := protocol.LoadUIPrefs()
		switch {
		case p.AutoCheckUpdates != nil && !*p.AutoCheckUpdates:
			choice = "off"
		case p.CheckSeconds != nil:
			choice = strconv.FormatInt(*p.CheckSeconds, 10) + "s"
		case p.CheckHours != nil:
			choice = strconv.FormatInt(*p.CheckHours, 10) + "h"
		}
		return nil
	})
	return choice, err
}

// Local interface changes are hints, never a reason to contact a third party.
func linkAddresses() (string, error) {
	rows, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	var addrs []string
	for _, row := range rows {
		if ip, ok := row.(*net.IPNet); ok && !ip.IP.IsLoopback() && !ip.IP.IsUnspecified() {
			addrs = append(addrs, ip.IP.String())
		}
	}
	sort.Strings(addrs)
	return strings.Join(addrs, ","), nil
}

// One owner for automatic deadlines, manual requests and live changes. Stage
// can be slow, so keep processing settings while a download is in progress.
// All bridge commands (including the SDK clock) share qsbridge's serial gate.
func (m *Manager) schedule(ctx context.Context, clock appClock, check func() bool) {
	var state CheckState
	emit := func() {
		state.Revision++
		m.mu.Lock()
		m.checks = state
		m.mu.Unlock()
	}
	var timer *time.Timer
	var due <-chan time.Time
	cancel := func() {
		if timer != nil {
			timer.Stop()
		}
		due = nil
		state.NextCheck = 0
	}
	defer cancel()

	var finished time.Time
	var changedOnline bool
	addresses, err := clock.links()
	state.Online = err != nil || addresses != ""
	stamp, stampErr := clock.preference()
	var migrationErr error
	if stampErr == nil && !stamp.Exists {
		choice, e := clock.legacy()
		if e == nil && choice != "" {
			_, e = clock.save(ctx, choice)
			stamp, stampErr = clock.preference()
		}
		migrationErr = e
	}

	// A bad preference is never equivalent to the 15-minute default.
	pause := func() {
		cancel()
		state.Invalid = true
		state.Enabled = false
		emit()
	}
	plan := func(event string) {
		cancel()
		if stampErr != nil || (migrationErr != nil && !stamp.Exists) {
			pause()
			return
		}
		p, err := clock.plan(ctx, state.Failures, event)
		if err != nil {
			pause()
			return
		}
		state.Invalid = false
		state.Choice, state.Default, state.IntervalMs, state.Enabled = p.Choice, p.DefaultInterval, p.IntervalMs, p.Enabled
		if state.Online && !state.Checking && p.DelayMs != nil {
			delay := time.Duration(*p.DelayMs) * time.Millisecond
			if event == "normal" && !finished.IsZero() {
				delay = max(0, delay-time.Since(finished))
			}
			state.NextCheck = time.Now().Add(delay).UnixMilli()
			if timer == nil {
				timer = time.NewTimer(delay)
			} else {
				timer.Reset(delay)
			}
			due = timer.C
		}
		emit()
	}
	changed := func() {
		event := "startup"
		if state.Enabled && !finished.IsZero() {
			event = "normal"
		}
		plan(event)
	}
	plan("startup")

	// Only stat the preference on the cheap path. Never re-run the bridge on
	// dashboard refresh. Also check at the deadline to catch an external 'off'.
	reload := func() bool {
		next, e := clock.preference()
		if next == stamp && (e == nil) == (stampErr == nil) {
			return false
		}
		stamp, stampErr = next, e
		if stamp.Exists {
			migrationErr = nil
		}
		changed()
		return true
	}
	prefs := time.NewTicker(500 * time.Millisecond)
	defer prefs.Stop()
	network := time.NewTicker(10 * time.Second)
	defer network.Stop()
	done := make(chan bool, 1)
	begin := func() {
		if state.Checking {
			return
		}
		cancel()
		state.Checking = true
		changedOnline = false
		// Consume any manual click which raced the timer before publishing the
		// in-flight state. A later click observes Checking under this same lock.
		m.mu.Lock()
		select {
		case <-m.wake:
		default:
		}
		state.Revision++
		m.checks = state
		m.progress = ProgressState{Stage: "checking", Message: "正在核对签名清单"}
		m.mu.Unlock()
		go func() { done <- check() }()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-m.setInterval:
			if _, err := clock.save(ctx, req.choice); err != nil {
				req.done <- errors.New("未能保存检查间隔，请检查本机目录权限后重试")
				continue
			}
			migrationErr = nil
			stamp, stampErr = clock.preference()
			changed()
			if state.Invalid {
				req.done <- errors.New("间隔已保存，但无法读取计划，自动检查已暂停")
			} else {
				req.done <- nil
			}
		case <-prefs.C:
			reload()
		case <-network.C:
			next, e := clock.links()
			if e != nil || next == addresses {
				continue
			}
			wasOnline := state.Online
			addresses = next
			state.Online = next != ""
			if !state.Online {
				cancel()
				emit()
			} else if !wasOnline || state.Failures > 0 {
				if state.Checking {
					changedOnline = true
					emit()
				} else if state.Enabled {
					plan("online")
				} else {
					emit()
				}
			}
		case <-m.wake:
			begin()
		case <-due:
			if !reload() {
				begin()
			}
		case success := <-done:
			finished = time.Now()
			state.LastCheck = finished.UnixMilli()
			state.Checking = false
			if success {
				state.LastSuccess = state.LastCheck
				state.Failures = 0
			} else {
				state.Failures = min(state.Failures+1, 999999999)
			}
			emit()
			if changedOnline && !success {
				plan("online")
			} else {
				plan("normal")
			}
		}
	}
}
