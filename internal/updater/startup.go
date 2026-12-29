//go:build windows

package updater

import (
	"encoding/xml"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

type startupEntry struct {
	Name, Path, Value string
}

func runTarget(value string) string {
	args, err := windows.DecomposeCommandLine(value)
	if err != nil || len(args) != 2 || args[1] != "--tray" || !filepath.IsAbs(args[0]) {
		return ""
	}
	return filepath.Clean(args[0])
}

// Only accept a regular, older unified AirPane launch. Read the binary
// metadata with the ordinary user's access. Never execute registry data.
func IsOlderAirPaneLogin(value string) bool {
	path := runTarget(value)
	if path == "" {
		return false
	}
	var match bool
	err := winapi.AsOrdinary(func() error {
		app, ok := inspectOld(path, protocol.Version, nil)
		match = ok && app.unified
		return nil
	})
	return err == nil && match
}

func oldRunEntries(p *upgradePlan) []startupEntry {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer key.Close()
	var out []startupEntry
	for _, name := range []string{"AirPaneHost", "SaveMMHost"} {
		value, kind, err := key.GetStringValue(name)
		if err != nil || kind != registry.SZ {
			continue
		}
		path := runTarget(value)
		if p.add(path) {
			out = append(out, startupEntry{name, path, value})
		}
	}
	return out
}

func currentUser(account string) bool {
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || account == "" {
		return false
	}
	if strings.EqualFold(me.User.Sid.String(), account) {
		return true
	}
	sid, _, _, err := windows.LookupSID("", account)
	return err == nil && me.User.Sid.Equals(sid)
}

func taskTarget(doc string) string {
	var task struct {
		Principal []struct {
			User  string `xml:"UserId"`
			Logon string `xml:"LogonType"`
		} `xml:"Principals>Principal"`
		Actions []struct {
			XMLName   xml.Name
			Command   string
			Arguments string
		} `xml:"Actions>Exec"`
		Other []struct {
			XMLName xml.Name `xml:""`
		} `xml:"Actions>ComHandler"`
	}
	// Task Scheduler COM already converted the XML BSTR from UTF-16 to UTF-8.
	d := xml.NewDecoder(strings.NewReader(doc))
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	if d.Decode(&task) != nil || len(task.Principal) != 1 || len(task.Actions) != 1 || len(task.Other) != 0 {
		return ""
	}
	principal, a := task.Principal[0], task.Actions[0]
	if principal.Logon != "InteractiveToken" || !currentUser(principal.User) || strings.TrimSpace(a.Arguments) != "--tray" {
		return ""
	}
	return strings.Trim(strings.TrimSpace(a.Command), `"`)
}

func oldTasks(p *upgradePlan) []startupEntry {
	var out []startupEntry
	for _, name := range []string{"AirPaneHostResident", "SaveMMHostResident"} {
		doc := winapi.AppTaskXML(name)
		if doc == "" {
			continue
		}
		if path := taskTarget(doc); p.add(path) {
			out = append(out, startupEntry{name, path, doc})
		}
	}
	return out
}

func removeTask(task startupEntry) error {
	if task.Name != "AirPaneHostResident" && task.Name != "SaveMMHostResident" {
		return errors.New("未知启动项")
	}
	if task.Path == "" || taskTarget(task.Value) != task.Path {
		return errors.New("启动项已变化")
	}
	if _, ok := inspectOld(task.Path, protocol.Version, nil); !ok {
		return errors.New("无法确认启动项的版本")
	}
	return winapi.RemoveAppTask(task.Name, task.Value)
}

func sameStartup(old, now []startupEntry) bool { return slices.Equal(old, now) }

// A legacy administrator-level watchdog is never silently redirected to a
// downloaded executable. Preserve login startup at the ordinary user level.
func migrateStartup(p *upgradePlan) error {
	if len(p.tasks)+len(p.runs) == 0 {
		return nil
	}
	if !sameStartup(p.runs, oldRunEntries(p)) {
		return errors.New("登录启动项已变化")
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	current, _, e := k.GetStringValue("AirPaneHost")
	replace := slices.ContainsFunc(p.runs, func(s startupEntry) bool { return s.Name == "AirPaneHost" && s.Value == current })
	if e != nil && !errors.Is(e, registry.ErrNotExist) {
		return e
	}
	if e == nil && !replace && !strings.EqualFold(runTarget(current), p.exe) {
		return errors.New("已有其他 AirPane 登录项，已保留原设置")
	}
	if e != nil || replace {
		if err := k.SetStringValue("AirPaneHost", `"`+p.exe+`" --tray`); err != nil {
			return err
		}
	}
	for _, run := range p.runs {
		if run.Name == "SaveMMHost" {
			current, _, err = k.GetStringValue(run.Name)
			if err != nil || current != run.Value {
				return errors.New("SaveMM 登录项已变化")
			}
			return k.DeleteValue(run.Name)
		}
	}
	return nil
}
