//go:build windows

package winapi

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/registry"
)

const (
	runRegPath  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runRegValue = "AirPaneHost"
)

// IsAutostartEnabled returns true if AirPaneHost is registered for Windows login autostart.
func IsAutostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue(runRegValue)
	return err == nil && val != ""
}

// SetAutostart registers or unregisters airpane-host.exe --tray in HKCU Run.
func SetAutostart(enable bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enable {
		err := k.DeleteValue(runRegValue)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(runRegValue, fmt.Sprintf(`"%s" --tray`, exePath))
}
