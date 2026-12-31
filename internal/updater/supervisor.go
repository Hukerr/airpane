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

const superviseArg = "--quietshift-supervisor"

func (u *Upgrade) pending() string { return filepath.Join(u.dir, "pending.exe") }
func (u *Upgrade) rescue() string  { return filepath.Join(u.dir, "recovery.exe") }

// The only executable we run to perform the switch is a verified copy of
// our own current image, never the incoming download. For a managed login
// the copy and its parent must both be in the protected installation.
func (a *Activation) arm(recovering bool) error {
	u := a.u
	path, digest := u.previous(), a.mark.OldHash
	if recovering {
		path, digest = u.rescue(), a.mark.NewHash
		if err := backupImage(u.exe, path, digest); err != nil {
			return err
		}
	}
	if !localFile(path) || winapi.CheckUpdateLocation(u.exe) != nil {
		return os.ErrPermission
	}
	if sum, err := fileHash(path); err != nil || sum != digest {
		return errIntegrity
	}
	cmd := exec.Command(path, superviseArg)
	cmd.Dir = u.dir
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	defer out.Close()
	if err = cmd.Start(); err != nil {
		in.Close()
		return err
	}
	armed := false
	defer func() {
		if !armed {
			in.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if err = json.NewEncoder(in).Encode(a.state); err != nil {
		return err
	}
	result := make(chan bool, 1)
	go func() {
		s, err := bufio.NewReader(io.LimitReader(out, 64)).ReadString('\n')
		result <- err == nil && s == "armed\n"
	}()
	select {
	case ok := <-result:
		if !ok {
			return errHealth
		}
	case <-time.After(12 * time.Second):
		return errHealth
	}
	armed = true
	a.in = in
	return cmd.Process.Release()
}

// Supervise transfers ownership only after the old dashboard, daemon and
// listeners have shut down. A closed pipe without an explicit go is a veto.
func (a *Activation) Supervise() error {
	defer a.lock.Release()
	defer a.in.Close()
	_, err := io.WriteString(a.in, "switch\n")
	return err
}

// RunSupervisor must run before flag processing or any ordinary startup.
// Derive every path locally. No command, PID or version comes from IPC.
func RunSupervisor() (bool, error) {
	if len(os.Args) != 2 || os.Args[1] != superviseArg {
		return false, nil
	}
	return true, supervise()
}
func supervise() error {
	self, err := os.Executable()
	if err != nil || !autoEnabled() || !localFile(self) {
		return errIdentity
	}
	dir := filepath.Dir(self)
	exe, ok := strings.CutSuffix(dir, ".quietshift")
	if !ok || !localFile(exe) || winapi.CheckUpdateLocation(exe) != nil {
		return errIdentity
	}
	u := &Upgrade{exe: exe, dir: dir}
	recovering := self == u.rescue()
	if !recovering && self != u.previous() {
		return errIdentity
	}
	pid := uint32(os.Getppid())
	parent, err := windows.OpenProcess(inspectProcess, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	owner, ok := processImage(parent, pid)
	if !ok || !strings.EqualFold(owner.Path, exe) {
		return errIdentity
	}
	// Retain the named switch lock from before the parent's last dashboard
	// confirmation through trial health and the child commit.
	name, _ := windows.UTF16PtrFromString(shiftMutex)
	lock, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(lock)
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		if kind, e := windows.GetFileType(windows.Handle(f.Fd())); e != nil || kind != windows.FILE_TYPE_PIPE {
			return errIdentity
		}
	}
	input := bufio.NewReader(io.LimitReader(os.Stdin, 4096))
	data, err := input.ReadBytes('\n')
	a := &Activation{u: u}
	if err != nil || !strictJSON(data, &a.state) || !a.state.Valid() {
		return errIdentity
	}
	c, err := trustedChannel()
	if err != nil {
		return err
	}
	journal, err := readSmall(u.journal(), 1024)
	if err != nil || !strictJSON(journal, &a.mark) {
		return errIdentity
	}
	t := a.mark
	if !validDigest(t.OldHash) || releaseNumber(t.From) == 0 || releaseNumber(t.From) >= releaseNumber(t.To) {
		return errIdentity
	}
	raw, err := readSmall(filepath.Join(dir, "highest.qsu"), maxManifest)
	if err != nil {
		return err
	}
	u.img, err = c.decode(raw)
	if err != nil || u.img.hash != t.NewHash || u.img.serial != releaseNumber(t.To) {
		return errSignature
	}
	want, version := t.OldHash, t.From
	if recovering {
		want, version = t.NewHash, t.To
	} else {
		u.candidate = u.pending()
		group, err := readSmall(filepath.Join(dir, "highest.components.qsu"), maxManifest)
		if err != nil {
			return err
		}
		u.set, err = c.decodeSet(group, raw, u.img)
		if err != nil {
			return err
		}
		if !localFile(u.candidate) || validateImage(u.candidate, u.img) != nil {
			return errIntegrity
		}
	}
	if version != protocol.Version {
		return errIdentity
	}
	for _, file := range []string{self, exe} {
		if digest, e := fileHash(file); e != nil || digest != want {
			return errIntegrity
		}
	}
	if digest, e := fileHash(u.previous()); e != nil || digest != t.OldHash {
		return errIntegrity
	}
	if _, err = fmt.Fprintln(os.Stdout, "armed"); err != nil {
		return err
	}
	if word, e := input.ReadString('\n'); e != nil || word != "switch\n" {
		return errIdentity
	}
	if state, e := windows.WaitForSingleObject(parent, 30000); e != nil || state != windows.WAIT_OBJECT_0 {
		return errBusy
	}
	if recovering {
		return a.rollback()
	}
	if digest, e := fileHash(exe); e != nil || digest != t.OldHash {
		return errIntegrity
	}
	if validateImage(u.candidate, u.img) != nil {
		return a.reopen(errIntegrity)
	}
	if err := replaceReleased(u.candidate, exe); err != nil {
		return a.reopen(err)
	}
	return a.trial()
}

// A sharing violation after the parent has quit leaves the original in
// place. Bring it back without treating a transient lock as a bad release.
func (a *Activation) reopen(cause error) error {
	u := a.u
	if sum, e := fileHash(u.exe); e != nil || sum != a.mark.OldHash {
		return errIntegrity
	}
	_ = os.Remove(u.journal())
	recordDiagnostic("activation", a.mark.To, "LOCK", 0, "kept")
	cmd, in, out, err := launchTrial(u.exe, Trial{Dashboard: a.state, Version: a.mark.From, Rollback: true})
	if err != nil {
		return errors.Join(cause, err)
	}
	in.Close()
	out.Close()
	return cmd.Process.Release()
}
