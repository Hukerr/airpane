//go:build windows

package updater

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
	"golang.org/x/sys/windows"
)

// DashboardState is the entire handoff contract. It travels only over an
// inherited anonymous pipe. No raw form values, URLs, credentials or commands.
type DashboardState struct {
	Tray     bool   `json:"tray"`
	View     string `json:"view"`
	Tab      string `json:"tab"`
	Selected string `json:"selected"`
	Scroll   int    `json:"scroll"`
}

func (s DashboardState) Valid() bool {
	if s.Tray {
		return s == (DashboardState{Tray: true})
	}
	return (s.View == "device" || s.View == "settings") && (s.Tab == "general" || s.Tab == "security" || s.Tab == "about") &&
		len(s.Selected) <= 512 && !strings.ContainsAny(s.Selected, "\r\n\x00") && s.Scroll >= 0 && s.Scroll <= 1000000
}

type Trial struct {
	Dashboard DashboardState
	Version   string
	Rollback  bool
}

const trialArg = "--quietshift-handoff"

// Invoked before startup's optional legacy cleanup. No path, executable,
// PID, update URL or access token can be supplied by a handoff.
func Incoming() (*Trial, error) {
	if len(os.Args) != 2 || os.Args[1] != trialArg {
		return nil, nil
	}
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		if kind, e := windows.GetFileType(windows.Handle(f.Fd())); e != nil || kind != windows.FILE_TYPE_PIPE {
			return nil, errIdentity
		}
	}
	var t Trial
	b, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadBytes('\n')
	if err != nil || json.Unmarshal(b, &t) != nil || t.Version != protocol.Version || !autoEnabled() || !t.Dashboard.Valid() {
		return nil, errIdentity
	}
	return &t, nil
}

// Confirm is called only after the host, IPC and, if requested, the actual
// embedded dashboard have started. The old process observes a second pulse.
func (t *Trial) Confirm(healthy func() bool) error {
	if t == nil || t.Rollback {
		return nil
	}
	if !healthy() {
		return errHealth
	}
	if _, err := fmt.Fprintln(os.Stdout, "ready", protocol.Version); err != nil {
		return err
	}
	r := bufio.NewReaderSize(os.Stdin, 64)
	for _, want := range []string{"probe", "commit"} {
		msg, err := r.ReadString('\n')
		if err != nil || msg != want+"\n" || (want == "probe" && !healthy()) {
			return errHealth
		}
		if want == "probe" {
			if _, err = fmt.Fprintln(os.Stdout, "healthy", protocol.Version); err != nil {
				return err
			}
		}
	}
	return nil
}

type transaction struct {
	From, To         string
	OldHash, NewHash string
}

type Activation struct {
	u     *Upgrade
	mark  transaction
	state DashboardState
	lock  *winapi.SingleInstanceGuard
}

const shiftMutex = `Local\AirPaneQuietShiftInstall`

func (u *Upgrade) previous() string { return filepath.Join(u.dir, "previous.exe") }
func (u *Upgrade) journal() string  { return filepath.Join(u.dir, "trial.json") }

func (m *Manager) Activate(s DashboardState) (*Activation, error) {
	if !s.Valid() || !m.stageMu.TryLock() {
		return nil, errBusy
	}
	u := m.Ready()
	if u == nil {
		m.stageMu.Unlock()
		return nil, errBusy
	}
	// Never cancel an SDK trial to switch EXEs. Wait for its child to
	// release the cache and prevent a new one until this process exits.
	if !m.sdkCycle.TryLock() {
		m.stageMu.Unlock()
		return nil, errBusy
	}
	guard, ok, err := winapi.AcquireSingleInstance(shiftMutex)
	if err != nil || !ok {
		m.sdkCycle.Unlock()
		m.stageMu.Unlock()
		return nil, errBusy
	}
	a := &Activation{u: u, state: s, lock: guard}
	if err = a.swap(); err != nil {
		guard.Release()
		m.sdkCycle.Unlock()
		m.discard(u, err)
		m.stageMu.Unlock()
		return nil, err
	}
	// Keep the staging lock until exit. Never start a second download while
	// the old process is supervising the new executable.
	m.setProgress(ProgressState{Stage: "restarting", Percent: 100, Message: "正在切换到已验签版本"})
	return a, nil
}

func (a *Activation) swap() error {
	u := a.u
	if !localFile(u.exe) || !localFile(u.candidate) || winapi.CheckUpdateLocation(u.exe) != nil {
		return os.ErrPermission
	}
	c, err := trustedChannel()
	if err != nil {
		return err
	}
	raw, err := readSmall(filepath.Join(u.dir, "highest.qsu"), maxManifest)
	if err != nil {
		return err
	}
	img, err := c.decode(raw)
	if err != nil || img.hash != u.img.hash || sha(raw) != sha(u.raw) || img.serial <= releaseNumber(protocol.Version) {
		return errIntegrity
	}
	if err = validateImage(u.candidate, img); err != nil {
		return err
	}
	if _, err = os.Lstat(u.rejection()); !os.IsNotExist(err) {
		return errRejected
	}
	oldHash, err := fileHash(u.exe)
	if err != nil {
		return err
	}
	product, v := winapi.AppVersion(u.exe)
	if product != "AirPane" || v != protocol.Version {
		return errIdentity
	}
	a.mark = transaction{protocol.Version, versionName(img.serial), oldHash, img.hash}
	marker, _ := json.Marshal(a.mark)
	if err = commitFile(u.journal(), marker); err != nil {
		return err
	}
	// Windows permits renaming the mapped EXE, but won't overwrite it in
	// place. Everything stays on the same volume, including the rollback slot.
	if err = os.Rename(u.exe, u.previous()); err != nil {
		os.Remove(u.journal())
		return errBusy
	}
	if err = os.Rename(u.candidate, u.exe); err != nil {
		if recoverErr := restoreSlot(u, a.mark); recoverErr != nil {
			return recoverErr
		}
		os.Remove(u.journal())
		return errBusy
	}
	return nil
}

func restoreSlot(u *Upgrade, t transaction) error {
	sum, err := fileHash(u.previous())
	if err != nil || sum != t.OldHash {
		return errIntegrity
	}
	if product, v := winapi.AppVersion(u.previous()); product != "AirPane" || v != t.From {
		return errIdentity
	}
	if sum, e := fileHash(u.exe); !os.IsNotExist(e) && (e != nil || sum != t.NewHash) {
		return errIntegrity
	}
	for i := 0; i < 40; i++ {
		if err = os.Rename(u.previous(), u.exe); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// Supervise runs in the original process after all old handles, including
// the daemon singleton, are released. The child is a normal AirPane instance.
func (a *Activation) Supervise() error {
	defer a.lock.Release()
	// On Windows GetFileVersionInfo may resolve this process's still-mapped
	// image under the old path after a rename. We already checked the new
	// PE resource on its distinct staging path. Verify the *same bytes* at
	// the final path and require the child to report the expected version.
	if sum, err := fileHash(a.u.exe); err == nil && sum == a.mark.NewHash {
		if err := a.observe(); err == nil {
			recordDiagnostic("activation", a.mark.To, "OK", 0, "installed")
			return nil
		}
	}
	return a.rollback()
}

func launchTrial(exe string, t Trial) (*exec.Cmd, io.WriteCloser, io.ReadCloser, error) {
	cmd := exec.Command(exe, trialArg)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return nil, nil, nil, err
	}
	if err = cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		return nil, nil, nil, err
	}
	if err = json.NewEncoder(stdin).Encode(t); err != nil {
		stdin.Close()
		stdout.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, nil, nil, err
	}
	return cmd, stdin, stdout, nil
}

func (a *Activation) observe() error {
	cmd, in, out, err := launchTrial(a.u.exe, Trial{Dashboard: a.state, Version: a.mark.To})
	if err != nil {
		return err
	}
	defer in.Close()
	defer out.Close()
	good := false
	defer func() {
		if good {
			_ = cmd.Process.Release()
			return
		}
		// Only our own uncommitted child. Work admission remains closed until commit.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	reader := bufio.NewReader(io.LimitReader(out, 256))
	expect := func(word string, timeout time.Duration) bool {
		result := make(chan bool, 1)
		go func() { s, e := reader.ReadString('\n'); result <- e == nil && s == word+" "+a.mark.To+"\n" }()
		select {
		case ok := <-result:
			return ok
		case <-time.After(timeout):
			return false
		}
	}
	if !expect("ready", 30*time.Second) {
		return errHealth
	}
	time.Sleep(10 * time.Second)
	if _, err = io.WriteString(in, "probe\n"); err != nil || !expect("healthy", 5*time.Second) {
		return errHealth
	}
	if err = os.Remove(a.u.journal()); err != nil {
		return err
	}
	if _, err = io.WriteString(in, "commit\n"); err != nil {
		return err
	}
	good = true
	return nil
}

func (a *Activation) rollback() error {
	u := a.u
	if err := restoreSlot(u, a.mark); err != nil {
		return err
	}
	return a.restartPrevious()
}
func (a *Activation) restartPrevious() error {
	u := a.u
	// A valid higher release is still eligible. Retrying the same failing
	// version in a tight restart loop is never allowed.
	quarantineErr := commitFile(u.rejection(), []byte("{\"reason\":\"health\"}\n"))
	os.Remove(u.journal())
	recordDiagnostic("activation", a.mark.To, "HEALTH", 0, "rolled_back")
	cmd, in, out, err := launchTrial(u.exe, Trial{Dashboard: a.state, Version: a.mark.From, Rollback: true})
	if err != nil {
		return errors.Join(err, quarantineErr)
	}
	in.Close()
	out.Close()
	return cmd.Process.Release()
}
