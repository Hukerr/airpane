//go:build windows

package winapi

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

// Reuse the existing per-login tray task. Never run an arbitrary task by
// name or accept an executable, account, arguments or XML from the UI.
type loginTask struct {
	XMLName    xml.Name `xml:"Task"`
	Principals []struct {
		User  string `xml:"UserId"`
		Logon string `xml:"LogonType"`
		Level string `xml:"RunLevel"`
	} `xml:"Principals>Principal"`
	Triggers struct {
		Items []struct {
			XMLName xml.Name
			User    string `xml:"UserId"`
			Enabled *bool
		} `xml:",any"`
	} `xml:"Triggers"`
	Actions struct {
		Items []struct {
			XMLName                              xml.Name
			Command, Arguments, WorkingDirectory string
		} `xml:",any"`
	} `xml:"Actions"`
	Enabled *bool `xml:"Settings>Enabled"`
}

func matchesLoginTask(doc, exe string, isMe func(string) bool) (owned, enabled bool) {
	if doc == "" || exe == "" {
		return false, false
	}
	var t loginTask
	d := xml.NewDecoder(strings.NewReader(doc))
	// Schedule.Service has already converted the UTF-16 BSTR.
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	if d.Decode(&t) != nil || len(t.Principals) != 1 || len(t.Triggers.Items) != 1 || len(t.Actions.Items) != 1 {
		return false, false
	}
	p, l, a := t.Principals[0], t.Triggers.Items[0], t.Actions.Items[0]
	if l.XMLName.Local != "LogonTrigger" || a.XMLName.Local != "Exec" || strings.TrimSpace(a.Arguments) != "--tray" ||
		!strings.EqualFold(strings.Trim(a.Command, "\""), exe) ||
		!strings.EqualFold(filepath.Clean(a.WorkingDirectory), filepath.Dir(exe)) ||
		p.Logon != "InteractiveToken" || p.Level != "HighestAvailable" || !isMe(p.User) || !isMe(l.User) {
		return false, false
	}
	return true, (l.Enabled == nil || *l.Enabled) && (t.Enabled == nil || *t.Enabled)
}

func loginSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

func ownLoginTask(doc, exe string) (bool, bool) {
	sid, err := loginSID()
	if err != nil {
		return false, false
	}
	return matchesLoginTask(doc, exe, func(s string) bool {
		if s == sid {
			return true
		}
		if s == "" || strings.HasPrefix(s, "S-") {
			return false
		}
		id, _, _, err := windows.LookupSID("", s)
		return err == nil && id.String() == sid
	})
}

// Only the exact executable of this account can report automatic operation.
// A disabled task is still owned and removable.
type LoginState struct {
	Installed bool
	Enabled   bool
}

func ReadLoginState() LoginState {
	exe, err := os.Executable()
	if err != nil {
		return LoginState{}
	}
	doc := AppTaskXML(scheduledTaskName)
	owned, active := ownLoginTask(doc, exe)
	if !owned && doc != "" {
		if installed, err := ManagedHostPath(); err == nil {
			owned, active = ownLoginTask(doc, installed)
		}
	}
	return LoginState{Installed: owned, Enabled: active}
}

func removeLoginTask(exe string) error {
	doc := AppTaskXML(scheduledTaskName)
	if owned, _ := ownLoginTask(doc, exe); !owned {
		return errors.New("无法确认当前账户的 AirPane 登录任务，未移除任何任务")
	}
	return RemoveAppTask(scheduledTaskName, doc)
}

func RemoveHostLogin() error {
	if !IsCurrentProcessElevated() {
		return windows.ERROR_ACCESS_DENIED
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if ok, _ := ownLoginTask(AppTaskXML(scheduledTaskName), exe); ok {
		return removeLoginTask(exe)
	}
	path, err := ManagedHostPath()
	if err != nil {
		return err
	}
	return removeLoginTask(path)
}

func RegisterHostLogin() error {
	if !IsCurrentProcessElevated() {
		return windows.ERROR_ACCESS_DENIED
	}
	path, err := ManagedHostPath()
	if err != nil {
		return err
	}
	sid, err := loginSID()
	if err != nil {
		return err
	}
	doc := scheduledTaskXML(path, filepath.Dir(path), sid)
	err = withTaskRoot(func(root *ole.IDispatch) error {
		// TASK_CREATE (not UPDATE) refuses a stale or unrelated namesake.
		const create, interactive int32 = 2, 3
		task, err := oleutil.CallMethod(root, "RegisterTask", scheduledTaskName, doc, create, sid, nil, interactive, nil)
		if err != nil {
			return fmt.Errorf("无法创建 AirPane 登录任务，请检查已有同名任务或系统策略: %w", err)
		}
		defer task.Clear()
		return nil
	})
	if err != nil {
		return err
	}
	if _, active := ownLoginTask(AppTaskXML(scheduledTaskName), path); !active {
		_ = removeLoginTask(path)
		return errors.New("无法确认 AirPane 登录任务已生效")
	}
	return nil
}

// Keep an elevated login target out of user-writable Downloads/Desktop.
// Separate accounts never replace one another's host binaries.
func ManagedHostPath() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	sid, err := loginSID()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "AirPane Host-"+sid, "AirPane.exe"), nil
}

const hostFolderPolicy = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"

// CheckUpdateLocation keeps a privileged update and its rollback image
// inside the same protected folder as the installed tray process.
func CheckUpdateLocation(exe string) error {
	if !IsCurrentProcessElevated() {
		return nil
	}
	target, err := ManagedHostPath()
	if err != nil || !strings.EqualFold(exe, target) {
		return windows.ERROR_ACCESS_DENIED
	}
	if err := checkHostDirectory(filepath.Dir(exe)); err != nil {
		return err
	}
	return checkHostDirectory(exe + ".quietshift")
}

func checkHostDirectory(dir string) error {
	return ensureHostDirectory(dir, hostFolderPolicy)
}

func ensureHostDirectory(dir, policy string) error {
	// Use a fresh protected ACL even if a machine has customized directory
	// inheritance. A pre-existing directory must have the same owner and ACL.
	want, err := windows.SecurityDescriptorFromString(policy)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: want}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(p, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return checkDirectoryPolicy(dir, policy)
}

func checkDirectoryPolicy(dir, policy string) error {
	want, err := windows.SecurityDescriptorFromString(policy)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	attr, err := windows.GetFileAttributes(p)
	if err != nil {
		return err
	}
	if attr&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != windows.FILE_ATTRIBUTE_DIRECTORY {
		return errors.New("安装目录必须是本机的普通文件夹")
	}
	actual, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	// NTFS can mark a protected, explicitly supplied DACL as having
	// completed auto-inheritance. Keep the protection bit and every ACE.
	if err := actual.SetControl(windows.SE_DACL_AUTO_INHERITED, 0); err != nil {
		return err
	}
	if want.String() == "" || actual.String() != want.String() {
		return errors.New("安装目录权限不符合要求，已停止安装")
	}
	return nil
}

// Read from the current image only. Never import a sibling executable or
// configuration, follow a directory junction or truncate an existing file.
func InstallHostImage(version string, compare func(string, string) int) (string, error) {
	if !IsCurrentProcessElevated() {
		return "", windows.ERROR_ACCESS_DENIED
	}
	src, err := os.Executable()
	if err != nil {
		return "", err
	}
	dest, err := ManagedHostPath()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(dest)
	if err := checkHostDirectory(dir); err != nil {
		return "", err
	}
	product, v := AppVersion(src)
	if product != "AirPane" || v != version {
		return "", errors.New("无法核对当前 AirPane 版本")
	}
	if fi, err := os.Lstat(dest); err == nil {
		if !fi.Mode().IsRegular() {
			return "", errors.New("安装位置不是常规文件，已保留原文件")
		}
		if strings.EqualFold(src, dest) {
			return dest, nil
		}
		product, old := AppVersion(dest)
		if product != "AirPane" || old == "" || compare(old, version) > 0 {
			return "", errors.New("安装位置已有其他程序或更新版本，已保留原文件")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(dir, "host-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	_, copyErr := io.Copy(out, in)
	if err := out.Close(); err != nil {
		return "", err
	}
	if copyErr != nil {
		return "", copyErr
	}
	if err := os.Rename(out.Name(), dest); err != nil {
		return "", err
	}
	return dest, nil
}
