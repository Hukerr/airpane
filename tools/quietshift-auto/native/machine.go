package quietshift

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// MachineAdapter integrates a preinstalled worker/service manager. Prepare may
// install an inactive slot but must never select it or start services. Restore
// receives the previously confirmed generation and is retryable after a crash.
type MachineAdapter interface {
	Prepare(context.Context, ProtectedPayload) error
	Activate(context.Context, Generation) error
	Probe(context.Context, Generation) ([]MachineReceipt, error)
	Restore(context.Context, Generation) error
}

// MachineReceipt is an observation of a live protected role, not a command.
// The application adapter must authenticate the observer and derive actual
// versions and executable hashes from the protected installation and SCM.
type MachineReceipt struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Healthy bool   `json:"healthy"`
}

func hasMachine(g Generation) bool { return g.Set != nil && g.Set.catalog != "" }
func probeMachine(ctx context.Context, a MachineAdapter, g Generation) error {
	actual, e := a.Probe(ctx, g)
	if e != nil {
		return e
	}
	if g.Set == nil {
		// The adapter must check the original installation for a legacy restore.
		if len(actual) != 0 {
			return ErrHealth
		}
		return nil
	}
	return g.Set.VerifyReceipts(actual)
}

// VerifyReceipts rejects omitted, extra, stale and unhealthy protected roles.
func (s *ComponentSet) VerifyReceipts(actual []MachineReceipt) error {
	if s == nil || s.revision == 0 {
		return ErrManifest
	}
	byID := map[string]MachineReceipt{}
	for _, r := range actual {
		if _, ok := byID[r.ID]; ok || !r.Healthy {
			return ErrHealth
		}
		byID[r.ID] = r
	}
	for _, c := range s.components {
		if c.Scope != "machine" {
			continue
		}
		r, ok := byID[c.ID]
		if !ok || r.Version != c.Version || r.Role != c.Role || r.SHA256 != s.files[c.Files[0]].SHA256 {
			return ErrHealth
		}
		delete(byID, c.ID)
	}
	if len(byID) != 0 {
		return ErrHealth
	}
	return nil
}

// ProtectedPayload has no installer, target or command-line arguments.
// A receiver must reverify the authorization with its own pinned public key.
type ProtectedPayload struct {
	set    *ComponentSet
	blocks string
}

func (p ProtectedPayload) Set() *ComponentSet { return p.set }
func (p ProtectedPayload) Send(w io.Writer) error {
	if p.set == nil || len(p.set.packet) == 0 {
		return ErrAuthorization
	}
	if e := binary.Write(w, binary.BigEndian, uint32(len(p.set.packet))); e != nil {
		return e
	}
	if n, e := w.Write(p.set.packet); e != nil || n != len(p.set.packet) {
		return io.ErrShortWrite
	}
	for _, c := range p.set.components {
		if c.Scope == "machine" {
			for _, name := range c.Files {
				if e := p.set.assemble(name, p.blocks, w); e != nil {
					return e
				}
			}
		}
	}
	return nil
}

// FixedGate is configured by the trusted installation, never by the feed.
// CheckACL checks the named path including its parents. CheckPublisher enforces
// the platform's additional signer policy and any application-specific pins.
type FixedGate struct {
	Root, SHA256   string
	CheckACL       func(path string) error
	CheckPublisher func(path string) error
}

func (g FixedGate) fixed() (string, error) {
	if !componentDigest.MatchString(g.SHA256) || g.CheckACL == nil || g.CheckPublisher == nil || directory(g.Root) != nil || g.CheckACL(g.Root) != nil {
		return "", ErrAuthorization
	}
	name := "qs-gate"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(g.Root, name)
	if h, e := whole(bin); e != nil || h != g.SHA256 || g.CheckACL(bin) != nil || g.CheckPublisher(bin) != nil {
		return "", ErrAuthorization
	}
	return bin, nil
}

func (g FixedGate) verifySlot(s *ComponentSet) (string, error) {
	if s == nil || s.catalog == "" || g.CheckACL == nil || g.CheckPublisher == nil {
		return "", ErrAuthorization
	}
	root := filepath.Join(g.Root, "component-machine", s.catalog)
	if directory(root) != nil || g.CheckACL(root) != nil {
		return "", ErrAuthorization
	}
	files := map[string]bool{}
	for _, c := range s.components {
		if c.Scope != "machine" {
			continue
		}
		for _, name := range c.Files {
			file := filepath.Join(root, filepath.FromSlash(name))
			files[file] = true
			for dir := filepath.Dir(file); dir != root; dir = filepath.Dir(dir) {
				if dir == filepath.Dir(dir) {
					return "", ErrIntegrity
				}
				files[dir] = false
			}
		}
	}
	e := filepath.WalkDir(root, func(file string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if file == root {
			return nil
		}
		plain, ok := files[file]
		if !ok || d.Type()&os.ModeSymlink != 0 || plain == d.IsDir() || g.CheckACL(file) != nil {
			return ErrAuthorization
		}
		delete(files, file)
		if !plain {
			return directory(file)
		}
		name, e := filepath.Rel(root, file)
		if e != nil {
			return e
		}
		f, e := regular(file)
		if e != nil {
			return e
		}
		defer f.Close()
		key := filepath.ToSlash(name)
		if e = s.VerifyFile(key, f); e != nil {
			return e
		}
		if s.files[key].Executable {
			return g.CheckPublisher(file)
		}
		return nil
	})
	if e != nil || len(files) != 0 {
		return "", ErrIntegrity
	}
	return root, nil
}

// Resolve looks up only a compiled-in role and component ID. It never
// resolves paths from the caller's IPC request or the ordinary user's cache.
func (g FixedGate) Resolve(s *ComponentSet, id, role, minimum string) (string, error) {
	min, e := Serial(minimum)
	if e != nil || role != "service" && role != "admin" {
		return "", ErrAuthorization
	}
	if _, e = g.fixed(); e != nil {
		return "", e
	}
	root, e := g.verifySlot(s)
	if e != nil {
		return "", e
	}
	for _, c := range s.components {
		if c.ID == id && c.Role == role && c.Scope == "machine" {
			n, _ := Serial(c.Version)
			if n >= min {
				return filepath.Join(root, filepath.FromSlash(c.Files[0])), nil
			}
		}
	}
	return "", ErrDependency
}

// Prepare uses the original qs-gate protocol. It must only be called by an
// ordinary-user supervisor. The gate independently verifies protected/1.
func (g FixedGate) Prepare(ctx context.Context, p ProtectedPayload) error {
	if p.set == nil {
		return ErrAuthorization
	}
	if p.set.catalog == "" {
		return nil
	}
	bin, e := g.fixed()
	if e != nil {
		return e
	}
	slot := filepath.Join(g.Root, "component-machine", p.set.catalog)
	if _, e = os.Lstat(slot); !errors.Is(e, os.ErrNotExist) {
		_, e = g.verifySlot(p.set)
		return e
	}
	var random [32]byte
	if _, e = rand.Read(random[:]); e != nil {
		return e
	}
	nonce := hex.EncodeToString(random[:])
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return e
	}
	defer l.Close()
	_, port, e := net.SplitHostPort(l.Addr().String())
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--authorize", port, nonce)
	cmd.Dir = g.Root
	configureProcess(cmd)
	cmd.Env = []string{}
	for _, key := range []string{"SystemRoot", "SystemDrive", "WINDIR", "TEMP", "TMP", "LANG", "DISPLAY", "XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	if e = cmd.Start(); e != nil {
		return e
	}
	done := make(chan error, 1)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				done <- err
				return
			}
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			token := make([]byte, 64)
			if _, err = io.ReadFull(conn, token); err != nil || string(token) != nonce {
				conn.Close()
				continue
			}
			deadline, _ := ctx.Deadline()
			conn.SetDeadline(deadline)
			err = p.Send(conn)
			conn.Close()
			done <- err
			return
		}
	}()
	e = cmd.Wait()
	l.Close()
	sendErr := <-done
	if cmd.ProcessState.ExitCode() == 2 {
		return ErrDeclined
	}
	if e != nil || sendErr != nil {
		return ErrAuthorization
	}
	_, e = g.verifySlot(p.set)
	return e
}

// ProbeJSON serializes observations for the read-only Doctor. It does not
// synthesize observations from the manifest or assert that the OS was tested.
// Include the live application, launch roles and all protected components.
func (s *ComponentSet) ProbeJSON(observed []MachineReceipt) ([]byte, error) {
	if s == nil || s.digest == "" || len(observed) > 64 {
		return nil, ErrManifest
	}
	return json.Marshal(struct {
		Format   string           `json:"format"`
		ID       string           `json:"id"`
		Target   string           `json:"target"`
		Digest   string           `json:"digest"`
		Observed []MachineReceipt `json:"observed"`
	}{"quietshift/native-probe/1", s.trust.id, s.trust.target, s.digest, observed})
}
