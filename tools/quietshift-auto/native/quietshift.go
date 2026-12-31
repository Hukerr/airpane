// Package quietshift wraps the optional Auto bridge. Use on a background
// thread under the signed-in user, never inside an elevated service.
package quietshift

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

var configureProcess = func(*exec.Cmd) {}

// Offer identifies the same signed application manifest the caller supplied.
// The host still validates the manifest, binary signer and application policy.
type Offer struct {
	Format  string `json:"format"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	Tag     string `json:"tag"`
	Version uint64 `json:"version"`
	Digest  string `json:"digest"`
	SDK     string `json:"sdk"`
}

// SDKStatus is the result of a check independent of the application feed.
type SDKStatus struct {
	Enabled bool   `json:"enabled"`
	Policy  string `json:"policy"`
	Active  string `json:"active"`
	Bundled string `json:"bundled"`
}

func invoke(ctx context.Context, dir string, args []string, manifest []byte, out any) error {
	if !filepath.IsAbs(dir) {
		return errors.New("invalid bridge directory")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	exe := "node"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "runtime", exe), append([]string{filepath.Join(dir, "start.cjs")}, args...)...)
	cmd.Dir = dir
	configureProcess(cmd)
	cmd.Env = []string{}
	for _, name := range []string{"SystemRoot", "SystemDrive", "USERPROFILE", "LOCALAPPDATA", "TEMP", "TMP", "HOME", "LANG"} {
		if v, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	cmd.Stdin = bytes.NewReader(manifest)
	cmd.WaitDelay = time.Second
	reply, err := cmd.Output()
	if err != nil || len(reply) > 8192 || json.Unmarshal(reply, out) != nil {
		return errors.New("QuietShift bridge unavailable")
	}
	return nil
}

// RefreshSDK works even when the application feed is offline or returns 304.
// Schedule it from a single background worker, never from a UI callback.
func RefreshSDK(ctx context.Context, dir string) (SDKStatus, error) {
	var out SDKStatus
	if err := invoke(ctx, dir, []string{"sdk", "check"}, nil, &out); err != nil {
		return SDKStatus{}, err
	}
	if out.Policy == "" || out.Active == "" || out.Bundled == "" {
		return SDKStatus{}, errors.New("invalid SDK status")
	}
	return out, nil
}

func Inspect(ctx context.Context, dir, appID, current string, manifest []byte) (Offer, error) {
	return inspectUsing(ctx, dir, appID, []string{"native", current, "--stdin"}, manifest)
}

// InspectCached verifies the manifest without polling the independent SDK
// source. Use this if RefreshSDK already has its own timer.
func InspectCached(ctx context.Context, dir, appID, current string, manifest []byte) (Offer, error) {
	return inspectUsing(ctx, dir, appID, []string{"native", current, "--stdin", "--cached-sdk"}, manifest)
}

func inspectUsing(ctx context.Context, dir, appID string, args []string, manifest []byte) (Offer, error) {
	var out Offer
	if len(manifest) == 0 || len(manifest) > 16<<20 {
		return out, errors.New("invalid bridge arguments")
	}
	if err := invoke(ctx, dir, args, manifest, &out); err != nil {
		return Offer{}, err
	}
	digest := sha256.Sum256(manifest)
	if out.Format != "quietshift/offer/1" || out.ID != appID || out.Digest != hex.EncodeToString(digest[:]) ||
		out.SDK == "" || out.Version == 0 || (out.Status != "available" && out.Status != "unchanged") {
		return Offer{}, errors.New("invalid QuietShift response")
	}
	return out, nil
}

// CheckPlan controls the application clock only. DelayMs is nil in manual mode.
type CheckPlan struct {
	Choice          string `json:"choice"`
	DefaultInterval string `json:"defaultInterval"`
	Enabled         bool   `json:"enabled"`
	IntervalMs      uint64 `json:"intervalMs"`
	DelayMs         *int64 `json:"delayMs"`
}

func checkPlan(ctx context.Context, dir string, args []string, plan bool) (CheckPlan, error) {
	var out CheckPlan
	if err := invoke(ctx, dir, args, nil, &out); err != nil {
		return CheckPlan{}, err
	}
	if out.Choice == "" || out.DefaultInterval == "" || out.Enabled != (out.IntervalMs > 0) ||
		out.IntervalMs > 604800000 || (out.Enabled && out.IntervalMs < 1000) ||
		(plan && out.Enabled) != (out.DelayMs != nil) ||
		(out.DelayMs != nil && (*out.DelayMs < 0 || *out.DelayMs > 2147483647)) {
		return CheckPlan{}, errors.New("invalid QuietShift check plan")
	}
	return out, nil
}

// SetCheckInterval persists "5m", "1h", "off" or "default" for this installation.
// Replan the running timer immediately after a successful change.
func SetCheckInterval(ctx context.Context, dir, choice string) (CheckPlan, error) {
	if choice == "status" || choice == "plan" {
		return CheckPlan{}, errors.New("expected an interval")
	}
	return checkPlan(ctx, dir, []string{"checks", choice}, false)
}

// PlanChecks accepts startup, online or normal. Count consecutive failed
// application requests, resetting to zero on success (including HTTP 304).
func PlanChecks(ctx context.Context, dir string, failures uint32, event string) (CheckPlan, error) {
	return checkPlan(ctx, dir, []string{"checks", "plan", strconv.FormatUint(uint64(failures), 10), event}, true)
}

// WatchSDK runs on one background worker. Send OS network transitions on link
// independently of application checks. Cancel ctx to stop. The callback owns
// serialization with InspectCached and reports an error on a failed refresh.
// No long-lived Node process, UI controls or application preferences are used.
func WatchSDK(ctx context.Context, dir string, link <-chan bool, refresh func(context.Context) error) error {
	var plan struct {
		Format     string `json:"format"`
		Enabled    *bool  `json:"enabled"`
		IntervalMs *int64 `json:"intervalMs"`
	}
	if err := invoke(ctx, dir, []string{"native", "--sdk-plan"}, nil, &plan); err != nil {
		return err
	}
	if plan.Format != "quietshift/sdk-plan/1" || plan.Enabled == nil || plan.IntervalMs == nil ||
		*plan.Enabled != (*plan.IntervalMs > 0) || *plan.IntervalMs < 0 || *plan.IntervalMs > 604800000 ||
		(*plan.Enabled && *plan.IntervalMs < 1000) {
		return errors.New("invalid SDK schedule")
	}
	if !*plan.Enabled {
		return nil
	}
	if refresh == nil {
		return errors.New("missing SDK refresh")
	}
	return watchSDK(ctx, time.Duration(*plan.IntervalMs)*time.Millisecond, link, refresh)
}

func watchSDK(ctx context.Context, interval time.Duration, link <-chan bool, refresh func(context.Context) error) error {
	online, absorb := true, false
	var next time.Time
	update := func(value bool) {
		if value && !online && !absorb {
			next = time.Time{}
		}
		online = value
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Drain transitions queued during refresh. A successful request already
		// covers a concurrent reconnect. A failure gets one catch-up attempt.
		select {
		case value, ok := <-link:
			if !ok {
				return nil
			}
			update(value)
			continue
		default:
		}
		absorb = false
		var timer *time.Timer
		var tick <-chan time.Time
		if online {
			delay := time.Until(next)
			if delay <= 0 {
				absorb = refresh(ctx) == nil
				next = time.Now().Add(interval)
				continue
			}
			timer = time.NewTimer(delay)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
		case value, ok := <-link:
			if !ok {
				if timer != nil {
					timer.Stop()
				}
				return nil
			}
			update(value)
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}
