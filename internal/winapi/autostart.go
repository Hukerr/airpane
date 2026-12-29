//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runRegPath  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runRegValue = "AirPaneHost"
)

// ReplaceOrdinaryLogin removes only the current executable's --tray
// entry after registration. Restore it if the handoff cannot be launched.
func ReplaceOrdinaryLogin(start func() error) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return start()
	}
	if err != nil {
		return err
	}
	defer k.Close()
	value, kind, err := k.GetStringValue(runRegValue)
	if errors.Is(err, registry.ErrNotExist) {
		return start()
	}
	if err != nil {
		return err
	}
	if kind != registry.SZ || !matchesRunEntry(exe, value) {
		return errors.New("已有其他版本的普通自启项，请先在原程序中关闭普通自启")
	}
	if err := k.DeleteValue(runRegValue); err != nil {
		return err
	}
	if err := start(); err != nil {
		return errors.Join(err, k.SetStringValue(runRegValue, value))
	}
	return nil
}

func matchesRunEntry(exe, value string) bool {
	args, err := windows.DecomposeCommandLine(value)
	return err == nil && len(args) == 2 && args[1] == "--tray" && strings.EqualFold(args[0], exe)
}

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

// SetAutostart registers or unregisters AirPane.exe --tray in HKCU Run.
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
