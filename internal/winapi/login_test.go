//go:build windows

package winapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-ole/go-ole/oleutil"
)

func TestControlLoginOwnership(t *testing.T) {
	const user = "S-1-5-21-1000-1001-1002-1003"
	exe := "C:\\Program Files\\测试 & 校验\\AirPane.exe"
	doc := scheduledTaskXML(exe, filepath.Dir(exe), user)
	validate := func(text string) (bool, bool) {
		return matchesLoginTask(text, exe, func(s string) bool { return s == user })
	}
	if mine, on := validate(doc); !mine || !on {
		t.Fatal("original login task rejected")
	}
	for _, test := range [][2]string{
		{user, "S-1-5-18"}, {"InteractiveToken", "Password"}, {"HighestAvailable", "LeastPrivilege"},
		{"AirPane.exe", "other.exe"}, {"--tray", "--tray --port 9999"}, {"</Actions>", "<Exec/></Actions>"},
		{"</Triggers>", "<BootTrigger/></Triggers>"}, {"</Principals>", "<Principal/></Principals>"},
		{"<WorkingDirectory>", "<WorkingDirectory>wrong"}, {"LogonTrigger", "BootTrigger"},
	} {
		modified := strings.ReplaceAll(doc, test[0], test[1])
		if owned, active := validate(modified); owned || active {
			t.Fatalf("accepted unrelated task after changing %s", test[0])
		}
	}
	for _, disabled := range []string{
		strings.Replace(doc, "<Enabled>true", "<Enabled>false", 1),
		strings.Replace(doc, "</RestartOnFailure>\n    <Enabled>true", "</RestartOnFailure>\n    <Enabled>false", 1),
	} {
		if mine, on := validate(disabled); !mine || on {
			t.Fatal("a disabled login task must be removable but not active")
		}
	}
	run := `"` + exe + `" --tray`
	if !matchesRunEntry(exe, run) || matchesRunEntry(exe, run+" --hub") || matchesRunEntry(exe, run+" --config other") || matchesRunEntry(exe+"2", run) {
		t.Fatal("ordinary login ownership error")
	}
}

// Round trip a detached ITaskDefinition. No registration, password, task
// creation, process launch, or changes to the user's Windows settings.
func TestControlLoginDefinition(t *testing.T) {
	sid, err := loginSID()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := ManagedHostPath()
	if err != nil {
		t.Fatal(err)
	}
	doc := scheduledTaskXML(exe, filepath.Dir(exe), sid)
	err = withNetworkCOM(func() error {
		service, err := createDispatch("Schedule.Service")
		if err != nil {
			return err
		}
		defer service.Release()
		result, err := oleutil.CallMethod(service, "Connect")
		if err != nil {
			return err
		}
		defer result.Clear()
		task, err := oleutil.CallMethod(service, "NewTask", int32(0))
		if err != nil {
			return err
		}
		defer task.Clear()
		obj := task.ToIDispatch()
		v, err := obj.PutProperty("XmlText", doc)
		if err != nil {
			return fmt.Errorf("task XML rejected: %w", err)
		}
		defer v.Clear()
		got, err := oleutil.GetProperty(obj, "XmlText")
		if err != nil {
			return err
		}
		defer got.Clear()
		s := got.ToString()
		if owned, on := ownLoginTask(s, exe); !owned || !on {
			return fmt.Errorf("Windows normalized the task into a form we do not recognize: %s", strings.ReplaceAll(s, sid, "<SID>"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestControlLoginDirectory(t *testing.T) {
	// Exercise CreateDirectory + NTFS readback in this test's temp
	// directory, substituting the current owner for Administrators.
	sid, err := loginSID()
	if err != nil {
		t.Fatal(err)
	}
	policy := strings.Replace(hostFolderPolicy, "O:BA", "O:"+sid, 1)
	policy = strings.Replace(policy, "FA;;;BA", "FA;;;"+sid, 1)
	dir := filepath.Join(t.TempDir(), "app")
	for range 2 {
		if err := ensureHostDirectory(dir, policy); err != nil {
			t.Fatal(err)
		}
	}
	if err := ensureHostDirectory(dir, strings.Replace(policy, "0x1200a9", "FA", 1)); err == nil {
		t.Fatal("foreign ACL accepted")
	}
	if err := ensureHostDirectory(dir, policy); err != nil {
		t.Fatal("changed unexpected ACL")
	}
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ensureHostDirectory(blocked, policy); err == nil {
		t.Fatal("regular file accepted")
	}
	if data, err := os.ReadFile(blocked); err != nil || string(data) != "unchanged" {
		t.Fatal("unexpected file changed")
	}
}
