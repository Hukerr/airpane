//go:build windows

package hub

import "airpane/internal/updater"

// DashboardLaunch is an ephemeral presentation hint. It never changes a
// saved preference, installs anything or requests administrator rights.
type DashboardLaunch string

const (
	LaunchHome          DashboardLaunch = ""
	LaunchTray          DashboardLaunch = "tray"
	LaunchUpdate        DashboardLaunch = "updated"
	LaunchRetryControl  DashboardLaunch = "updated-retry"
	LaunchControlSwitch DashboardLaunch = "control-switch"
)

func DashboardStart(tray, switching bool, updatePID int) DashboardLaunch {
	if switching {
		return LaunchControlSwitch
	}
	if updatePID > 0 {
		if updater.RetryControlAfterUpdate(updatePID) {
			return LaunchRetryControl
		}
		return LaunchUpdate
	}
	if tray {
		return LaunchTray
	}
	return LaunchHome
}

func (d *daemonController) takeDashboardLaunch() DashboardLaunch {
	d.hubMu.Lock()
	defer d.hubMu.Unlock()
	first := d.startup
	d.startup = LaunchHome
	return first
}
