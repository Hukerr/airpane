//go:build windows

package updater

import (
	"context"
	"errors"

	"airpane/internal/protocol"
	"airpane/internal/qsbridge"
)

// The SDK clock follows the daemon, even with app checks disabled or a
// pending upgrade. A failed refresh must reach the native reconnect logic.
func (m *Manager) watchSDK(ctx context.Context) {
	links, stop := sdkNetwork(ctx)
	defer stop()
	err := qsbridge.WatchSDK(ctx, links, func(ctx context.Context) error {
		_, err := m.refreshSDK(ctx)
		return err
	})
	if err != nil && ctx.Err() == nil {
		recordDiagnostic("sdk", "", "SDK_PLAN_UNAVAILABLE", 0, "kept")
	}
}

func (m *Manager) refreshSDK(ctx context.Context) (qsbridge.SDKStatus, error) {
	// Activate holds this lock across the handoff. Don't start a new trial
	// while another process is taking ownership of the cache.
	if !m.sdkCycle.TryLock() {
		return qsbridge.SDKStatus{}, errBusy
	}
	defer m.sdkCycle.Unlock()
	status, err := qsbridge.RefreshSDK(ctx)
	if err != nil && ctx.Err() == nil {
		recordDiagnostic("sdk", "", "SDK_UNAVAILABLE", 0, "kept")
	}
	return status, err
}

func agree(raw []byte, img imageSpec, current int64, o qsbridge.Offer) error {
	status := "unchanged"
	if img.serial > current {
		status = "available"
	}
	if o.ID != application || o.Format != "quietshift/offer/1" || o.Digest != sha(raw) || o.Tag != "v"+versionName(img.serial) ||
		o.Version != img.serial || o.Status != status || o.Entry != TargetAsset || o.Resources != 1 || o.Size != img.size ||
		o.SHA256 != img.hash || o.SDK == "" {
		return qsbridge.ErrConflict
	}
	return nil
}

func (m *Manager) inspect(ctx context.Context, raw []byte, img imageSpec) error {
	o, err := qsbridge.InspectCached(ctx, application, "v"+protocol.Version, raw)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		err = agree(raw, img, releaseNumber(protocol.Version), o)
	}
	if errors.Is(err, qsbridge.ErrUnavailable) {
		// No runtime: retain every original native check, including PE identity.
		return nil
	}
	return err
}
