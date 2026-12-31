//go:build windows

package qsbridge

// The ordinary-token bridge owns the plan request and one cancellable clock.
// Keep the developer's plan separate from the application check preferences.
import (
	"context"
	"errors"
	"time"
)

type sdkPlan struct {
	Format     string `json:"format"`
	Enabled    *bool  `json:"enabled"`
	IntervalMs *int64 `json:"intervalMs"`
}

func (p sdkPlan) interval() (time.Duration, error) {
	if p.Format != "quietshift/sdk-plan/1" || p.Enabled == nil || p.IntervalMs == nil ||
		*p.Enabled != (*p.IntervalMs > 0) || *p.IntervalMs < 0 || *p.IntervalMs > 604800000 ||
		(*p.Enabled && *p.IntervalMs < 1000) {
		return 0, ErrConflict
	}
	return time.Duration(*p.IntervalMs) * time.Millisecond, nil
}

// WatchSDK runs on one background worker. Send OS network transitions on link
// independently of application checks. Cancel ctx to stop. All invocations
// use the same serial gate as InspectCached. The callback reports failures.
// No long-lived Node process, UI controls or application preferences are used.
func WatchSDK(ctx context.Context, link <-chan bool, refresh func(context.Context) error) error {
	var plan sdkPlan
	if err := invoke(ctx, []string{"native", "--sdk-plan"}, nil, &plan); err != nil {
		return err
	}
	interval, err := plan.interval()
	if err != nil {
		return err
	}
	if interval == 0 {
		return nil
	}
	if refresh == nil {
		return errors.New("missing SDK refresh")
	}
	return watchSDK(ctx, interval, link, refresh)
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
