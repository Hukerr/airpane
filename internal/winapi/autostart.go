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

// A confirmed installation replaces the current or a verified older AirPane
// tray entry. Leave unknown commands and custom startup arguments alone.
func ReplaceOrdinaryLogin(older func(string) bool, start func() error) error {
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
	if kind != registry.SZ || (!matchesRunEntry(exe, value) && !older(value)) {
		return errors.New("无法确认普通登录启动项的来源，已保留原设置")
	}
	if check, typ, err := k.GetStringValue(runRegValue); err != nil || typ != kind || value != check {
		return errors.New("登录启动项有变化，请重新确认")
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
