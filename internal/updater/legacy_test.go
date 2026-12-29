//go:build windows

package updater

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestControlLoginUpdateCopies(t *testing.T) {
	const exe = "test directory/AirPane (2).exe"
	const dest = "managed/AirPane.exe"
	for _, tt := range []struct {
		backup, installed, product string
		want                       bool
	}{
		{"1.4.0", "1.4.0", "AirPane", true},
		{"1.4.0", "", "AirPane", false},
		{"", "1.4.0", "AirPane", false},
		{"1.3.2", "1.4.0", "AirPane", false},
		{"1.4.0", "1.4.1", "AirPane", false},
		{"1.4.0", "1.4.0", "other", false},
	} {
		read := func(path string) (string, string) {
			switch path {
			case exe + ".42.old":
				return "AirPane", tt.backup
			case dest:
				return tt.product, tt.installed
			default:
				return "", ""
			}
		}
		if retryControlCopy(exe, 42, dest, read) != tt.want || retryControlCopy(exe, 43, dest, read) {
			t.Fatalf("wrong recovery offer: %+v", tt)
		}
	}
}

func TestLegacyRecognition(t *testing.T) {
	for _, name := range []string{"AirPane.exe", "AirPane(2).exe", "AirPane (1).exe", "AirPane-v0.5.12-beta.exe", "AirPane-v1.1.0 (1).exe", "SaveMMHost.exe", "savemm-host.exe", "SaveMM-client.exe"} {
		if !appName.MatchString(name) {
			t.Errorf("missed %s", name)
		}
	}
	for _, name := range []string{"AirPaneRelay.exe", "AirPaneStandby.exe", "airpane-old-backup.exe", "SaveMM.doc", "AirPane.exe.bak", "AirPane.exe.old", "my-AirPane.exe", "other.exe"} {
		if appName.MatchString(name) {
			t.Errorf("unsafe candidate %s", name)
		}
	}
	for _, c := range []struct {
		path, module, product, version string
		old                            bool
	}{
		{"savemm/cmd/savemm-host", "savemm", "", "", true},
		{"savemm/cmd/savemm-client", "savemm", "", "", true},
		{"savemm/cmd/savemm-host", "other", "", "", false},
		{"airpane/cmd/airpane", "airpane", "AirPane", "0.3.4-beta", true},
		{"airpane/cmd/airpane", "airpane", "AirPane", "1.1.0", true},
		{"airpane/cmd/airpane", "airpane", "AirPane", "1.2.0", false},
		{"airpane/cmd/airpane", "airpane", "AirPane", "1.10.0", false},
		{"airpane/cmd/airpane", "airpane", "AirPane", "unknown", false},
		{"airpane/cmd/airpane", "airpane", "Unrelated", "1.0.0", false},
		{"other", "other", "AirPane", "1.0.0", false},
	} {
		if (oldLabel(c.path, c.module, c.product, c.version, "1.2.0") != "") != c.old {
			t.Errorf("unexpected decision %+v", c)
		}
	}
}

func TestControlLoginRejectUnverifiedEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "AirPane.exe")
	if err := os.WriteFile(path, []byte("not an executable"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		`"` + path + `" --tray`, `"` + path + `" --tray --other`,
		`"AirPane.exe" --tray`, `"other.exe" --tray`, "",
	} {
		if IsOlderAirPaneLogin(command) {
			t.Fatalf("unverified start entry %q", command)
		}
	}
}

func TestLegacyStartupValidation(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	path := `C:\Users\测试 用户\Downloads\savemm-host.exe`
	sid := user.User.Sid.String()
	task := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?><Task xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task"><Principals><Principal><UserId>%s</UserId><LogonType>InteractiveToken</LogonType></Principal></Principals><Actions><Exec><Command>%s</Command><Arguments>--tray</Arguments></Exec></Actions></Task>`, sid, path)
	if got := taskTarget(task); got != path {
		t.Fatalf("target %q", got)
	}
	for _, other := range []string{strings.Replace(task, sid, "S-1-5-18", 1), strings.Replace(task, "InteractiveToken", "Password", 1), strings.Replace(task, "--tray", "--tray --config test", 1), strings.Replace(task, "</Actions>", "<Exec><Command>other.exe</Command></Exec></Actions>", 1), strings.Replace(task, "</Actions>", "<ComHandler/></Actions>", 1)} {
		if taskTarget(other) != "" {
			t.Error("accepted non-app task")
		}
	}
	if runTarget(`"`+path+`" --tray`) != path {
		t.Error("quoted path rejected")
	}
	for _, cmd := range []string{"app.exe --tray", `"` + path + `" --tray --other`, `"` + path + `" /other`, ""} {
		if runTarget(cmd) != "" {
			t.Error(cmd)
		}
	}
	if (retirement{}).digest() == (retirement{Processes: []oldProcess{{PID: 111}}}).digest() {
		t.Fatal("process changes must invalidate approval")
	}
	if err := RetireElevated("bad"); err == nil {
		t.Fatal("accepted invalid approval")
	}
}

// Build a harmless, local-only sleep fixture. The only process this test can
// ever act on is the test's own child, matched independently by its PID.
func TestLegacyTakeoverAndChangedFiles(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "SaveMM-host.exe")
	for name, body := range map[string]string{
		"go.mod":                  "module savemm\n\ngo 1.24\n",
		"cmd/savemm-host/main.go": "package main\nimport \"time\"\nfunc main(){time.Sleep(60*time.Second)}\n",
		"AirPane.exe.123.old":     "user file", "SaveMM-client.exe": "not an app", "host.json": "settings", "AirPane.exe.notes.old": "notes", "archive/savemm-host.exe": "nested",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.Command("go", "build", "-o", app, "./cmd/savemm-host")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &upgradePlan{exe: testExe, files: map[string]oldApp{}}
	p.scanDirectories([]string{dir, dir})
	if len(p.files) != 1 || p.prompt() != "" {
		t.Fatalf("idle scan: %d", len(p.files))
	}
	if ok, err := p.confirm(func(string) bool { t.Fatal("idle cleanup must be automatic"); return false }, nil); err != nil || !ok {
		t.Fatal("idle confirmation", err)
	}
	original := p.files[strings.ToLower(app)]
	if !original.unchanged() {
		t.Fatal("failed to validate fixture")
	}
	cmd := exec.Command(app)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	found, err := runningOldApps(&upgradePlan{files: map[string]oldApp{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, proc := range found {
		if int(proc.PID) == cmd.Process.Pid && strings.EqualFold(proc.Path, app) {
			p.processes = append(p.processes, proc)
		}
	}
	if len(p.processes) != 1 || !strings.Contains(p.prompt(), "文件传输") {
		t.Fatal("background takeover needs a warning")
	}
	proc := p.processes[0]
	asked := false
	ok, err := p.confirm(func(msg string) bool {
		asked = true
		return false
	}, func(int) bool { t.Fatal("quit without approval"); return false })
	if ok || err != nil || !asked || !proc.alive() || !original.unchanged() {
		t.Fatal("declined upgrade changed running version")
	}
	if err := p.clean(func(string) error { t.Fatal("attempted to recycle a running image"); return nil }); err == nil {
		t.Fatal("unavailable running image not reported")
	}
	stale := proc
	stale.Created++
	if stale.stop() == nil || !proc.alive() {
		t.Fatal("stale PID should be refused")
	}
	if err := proc.stop(); err != nil {
		t.Fatal(err)
	}
	if proc.alive() {
		t.Fatal("fixture not stopped")
	}
	var count int
	if err := p.clean(func(path string) error {
		count++
		if !strings.EqualFold(path, app) {
			t.Fatal(path)
		}
		return nil
	}); err != nil || count != 1 {
		t.Fatalf("cleanup: %d %v", count, err)
	}
	if err := os.WriteFile(app, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.clean(func(string) error { t.Fatal("removed replacement"); return nil }); err == nil {
		t.Fatal("replacement not reported")
	}
	cleanupArtifacts(filepath.Join(dir, "AirPane.exe"))
	for _, name := range []string{"AirPane.exe.123.old", "SaveMM-client.exe", "host.json", "AirPane.exe.notes.old", "archive/savemm-host.exe"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}
