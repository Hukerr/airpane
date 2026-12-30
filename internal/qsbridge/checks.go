//go:build windows

package qsbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"airpane"
	"airpane/internal/winapi"
)

// CheckPlan is returned by the installed, immutable bootstrap. Only a
// plan (never a save reply) can supply a deadline for the native timer.
type CheckPlan struct {
	Choice          string `json:"choice"`
	DefaultInterval string `json:"defaultInterval"`
	Enabled         bool   `json:"enabled"`
	IntervalMs      int64  `json:"intervalMs"`
	DelayMs         *int64 `json:"delayMs"`
}

func duration(value string) (int64, bool) {
	if value == "off" {
		return 0, true
	}
	if len(value) < 2 || len(value) > 7 {
		return 0, false
	}
	digits := value[:len(value)-1]
	n, err := strconv.ParseInt(digits, 10, 32)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != digits {
		return 0, false
	}
	switch value[len(value)-1] {
	case 'h':
		n *= 3600
	case 'm':
		n *= 60
	case 's':
	default:
		return 0, false
	}
	return n * 1000, n <= 168*3600
}

func (p CheckPlan) valid(plan bool) bool {
	ms, ok := duration(p.DefaultInterval)
	if !ok {
		return false
	}
	if p.Choice != "default" {
		ms, ok = duration(p.Choice)
	}
	return ok && p.IntervalMs == ms && p.Enabled == (ms > 0) && (p.Enabled && plan) == (p.DelayMs != nil) &&
		(p.DelayMs == nil || *p.DelayMs >= 0 && *p.DelayMs <= 2147483647)
}

func SetCheckInterval(ctx context.Context, choice string) (CheckPlan, error) {
	if _, ok := duration(choice); !ok && choice != "default" {
		return CheckPlan{}, ErrConflict
	}
	var p CheckPlan
	if err := invoke(ctx, []string{"checks", choice}, nil, &p); err != nil {
		return CheckPlan{}, err
	}
	if !p.valid(false) || p.Choice != choice {
		return CheckPlan{}, ErrConflict
	}
	return p, nil
}

func PlanChecks(ctx context.Context, failures uint32, event string) (CheckPlan, error) {
	if event != "startup" && event != "normal" && event != "online" {
		return CheckPlan{}, ErrConflict
	}
	var p CheckPlan
	if err := invoke(ctx, []string{"checks", "plan", strconv.FormatUint(uint64(min(failures, 999999999)), 10), event}, nil, &p); err != nil {
		return CheckPlan{}, err
	}
	if !p.valid(true) {
		return CheckPlan{}, ErrConflict
	}
	return p, nil
}

// Match diagnostics/journal.cjs. The stamp detects external changes (CLI or
// a backup restore); only the bridge parses the user's actual preference.
var preferenceNamespace = sync.OnceValues(func() (string, error) {
	var cfg struct{ ID, PublicKey, Target string }
	if err := json.Unmarshal([]byte(airpane.QuietShiftConfig), &cfg); err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(cfg.PublicKey + cfg.Target))
	return "app-" + cfg.ID + "-" + hex.EncodeToString(key[:6]), nil
})

func preferencePath() (string, error) {
	name, err := preferenceNamespace()
	if err != nil {
		return "", err
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "QuietShift", "Auto", name, "checks.json"), nil
}

type PreferenceStamp struct {
	Exists   bool
	Modified time.Time
	Size     int64
}

func Preference() (PreferenceStamp, error) {
	var stamp PreferenceStamp
	err := winapi.AsOrdinary(func() error {
		path, err := preferencePath()
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		stamp = PreferenceStamp{true, info.ModTime(), info.Size()}
		return nil
	})
	return stamp, err
}
