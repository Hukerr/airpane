package quietshift

// Native transactions run in a trusted, ordinary-user supervisor. The updater
// never starts a downloaded command, takes an IPC path, or elevates the host.
import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrBusy     = errors.New("application busy or file in use")
	ErrDeclined = errors.New("authorization needs an explicit retry")
	ErrBlocked  = errors.New("quarantined QuietShift release")
	ErrHealth   = errors.New("component health check failed")
	ErrRecovery = errors.New("incomplete transaction needs recovery")
)

// Generation describes the currently installed file or a signed candidate.
// Set is nil only at a pre-components baseline.
type Generation struct {
	Version uint64
	Digest  string
	Set     *ComponentSet
}

// Host hooks run synchronously under an exclusive per-installation lock.
// Verify checks additional application policy (PE signer, embedded resources).
// Stop and Restore must be safe after a crash at any point, including before Start.
type Hooks struct {
	Verify    func(context.Context, string, *ComponentSet) error
	CanSwitch func() bool
	Backup    func(context.Context, Generation) error
	Start     func(context.Context, Generation) error
	Health    func(context.Context, Generation) error
	Stop      func(context.Context, Generation) error
	Restore   func(context.Context, Generation) error
}

// Portable updates one ordinary-user file. Other user entries must be
// verified by VerifyEmbedded inside the EXE. Use openComponents for disk trees.
type Portable struct {
	Trust           Trust
	Home, Entry     string
	Baseline        Generation
	Required        map[string]Requirement
	Hooks           Hooks
	VerifyEmbedded  func(context.Context, string, *ComponentSet) error
	Machine         MachineAdapter
	RecoveryTimeout time.Duration
}

type journal struct {
	ID        string
	Base      string
	High      string
	Active    string
	Previous  string
	Trial     string
	Reverting bool
	Declined  bool
	Blocked   uint64
}
type session struct {
	p     *Portable
	state journal
	live  Generation
	high  *ComponentSet
	lock  *os.File
}

func (s *session) save(next journal) error {
	raw, e := json.Marshal(next)
	if e != nil {
		return e
	}
	if e = persist(filepath.Join(s.p.Home, "transaction.json"), raw); e == nil {
		s.state = next
	}
	return e
}
func (s *session) load(hash string) (Generation, error) {
	if hash == "" {
		return s.p.Baseline, nil
	}
	if !componentDigest.MatchString(hash) {
		return Generation{}, ErrIntegrity
	}
	data, e := readLocal(filepath.Join(s.p.Home, hash+".qsu"), 16<<20)
	if e != nil || sum(data) != hash {
		return Generation{}, ErrIntegrity
	}
	set, e := s.p.Trust.VerifyComponents(data)
	if e != nil {
		return Generation{}, e
	}
	if set.versionBelow(s.p.Baseline) || set.launch != "app" || set.entry != filepath.Base(s.p.Entry) {
		return Generation{}, ErrRevision
	}
	return Generation{set.revision, set.files[set.entry].SHA256, set}, nil
}
func (s *ComponentSet) versionBelow(base Generation) bool {
	return s.revision < base.Version || s.revision == base.Version && s.files[s.entry].SHA256 != base.Digest
}
func (p *Portable) open() (*session, error) {
	h := p.Hooks
	if len(p.Trust.key) == 0 || p.Baseline.Version == 0 || p.Baseline.Version > maxRevision || !componentDigest.MatchString(p.Baseline.Digest) ||
		!filepath.IsAbs(p.Entry) || filepath.Clean(p.Entry) != p.Entry || !filepath.IsAbs(p.Home) || filepath.Clean(p.Home) != p.Home ||
		h.Verify == nil || h.CanSwitch == nil || h.Start == nil || h.Health == nil || h.Stop == nil || h.Restore == nil {
		return nil, ErrManifest
	}
	if b := p.Baseline.Set; b != nil {
		if _, e := p.Trust.VerifyComponents(b.raw); e != nil || b.revision != p.Baseline.Version || b.files[b.entry].SHA256 != p.Baseline.Digest || b.entry != filepath.Base(p.Entry) || b.launch != "app" {
			return nil, ErrManifest
		}
	}
	if e := os.MkdirAll(p.Home, 0700); e != nil {
		return nil, e
	}
	if directory(p.Home) != nil || directory(filepath.Dir(p.Entry)) != nil || filepath.Dir(p.Entry) == p.Home {
		return nil, ErrIntegrity
	}
	lock, e := lockFile(filepath.Join(p.Home, "update.lock"))
	if e != nil {
		return nil, e
	}
	s := &session{p: p, lock: lock, live: p.Baseline, high: p.Baseline.Set}
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()
	raw, e := readLocal(filepath.Join(p.Home, "transaction.json"), 4096)
	if errors.Is(e, os.ErrNotExist) {
		s.state = journal{ID: p.Trust.id, Base: p.Baseline.Digest}
	} else if e != nil || json.Unmarshal(raw, &s.state) != nil || s.state.ID != p.Trust.id || s.state.Base != p.Baseline.Digest {
		return nil, ErrRecovery
	}
	state := s.state
	if s.live, e = s.load(state.Active); e != nil {
		return nil, e
	}
	if state.High != "" {
		highest, e := s.load(state.High)
		if e != nil || highest.Version < s.live.Version || highest.Version < state.Blocked || state.Trial != "" && state.Trial != state.High && !state.Reverting {
			return nil, ErrRecovery
		}
		s.high = highest.Set
	} else if state.Active != "" || state.Trial != "" || state.Blocked != 0 {
		return nil, ErrRecovery
	}
	if state.Reverting && state.Trial == "" {
		return nil, ErrRecovery
	}
	ok = true
	return s, nil
}
func (p *Portable) rollbackContext() (context.Context, context.CancelFunc) {
	d := p.RecoveryTimeout
	if d <= 0 {
		d = 60 * time.Second
	}
	return context.WithTimeout(context.Background(), d)
}
func (s *session) restore(quarantine bool) error {
	j := s.state
	if j.Trial == "" {
		return nil
	}
	p := s.p
	ctx, cancel := p.rollbackContext()
	defer cancel()
	next, e := s.load(j.Trial)
	if e != nil {
		return e
	}
	old := s.live
	if j.Reverting {
		if old.Set == nil || j.Active != j.Trial {
			return ErrRecovery
		}
		old, e = s.load(j.Previous)
		if e != nil || old.Version > next.Version {
			return ErrRecovery
		}
	}
	if e = p.Hooks.Stop(ctx, next); e != nil {
		return e
	}
	live, e := whole(p.Entry)
	if e != nil {
		return e
	}
	if live != old.Digest {
		if live != next.Digest {
			return ErrIntegrity
		}
		if !replaceable(p.Entry) {
			return ErrBusy
		}
		if e = copyVerified(s.backup(old), p.Entry, old.Digest); e != nil {
			return e
		}
	}
	if hasMachine(old) || hasMachine(next) {
		if p.Machine == nil {
			return ErrAuthorization
		}
		if e = p.Machine.Restore(ctx, old); e != nil {
			return e
		}
		if e = probeMachine(ctx, p.Machine, old); e != nil {
			return e
		}
	}
	if e = p.Hooks.Restore(ctx, old); e != nil {
		return e
	}
	if j.Reverting {
		j.Active, j.Previous = j.Previous, ""
	}
	j.Trial, j.Reverting = "", false
	if quarantine && j.Blocked < next.Version {
		j.Blocked = next.Version
	}
	if e = s.save(j); e != nil {
		return e
	}
	s.live = old
	return nil
}

func (s *session) backup(old Generation) string {
	return filepath.Join(s.p.Home, "backup-"+old.Digest+".bin")
}

// Only retire signed receipts that were referenced by the previous journal.
// Never scan for unrelated files or remove an image still needed for rollback.
// Cleanup is best-effort and always happens after a durable state transition.
func (s *session) retire(hash string, replacedPrevious bool) {
	j := s.state
	if hash == "" || hash == j.Active || hash == j.Previous || hash == j.High || hash == j.Trial {
		return
	}
	old, e := s.load(hash)
	if e != nil {
		return
	}
	if replacedPrevious && old.Digest != s.p.Baseline.Digest && old.Digest != s.live.Digest {
		file := s.backup(old)
		if got, e := whole(file); e == nil && got == old.Digest {
			_ = os.Remove(file)
		}
	}
	_ = os.Remove(filepath.Join(s.p.Home, hash+".qsu"))
}

func (s *session) ready() error {
	if e := s.restore(true); e != nil {
		return errors.Join(ErrRecovery, e)
	}
	if hash, e := whole(s.p.Entry); e != nil || hash != s.live.Digest {
		return ErrIntegrity
	}
	return nil
}

func (s *session) liveHealth(ctx context.Context) error {
	if !hasMachine(s.live) {
		return nil
	}
	if s.p.Machine == nil {
		return ErrAuthorization
	}
	return probeMachine(ctx, s.p.Machine, s.live)
}

// Recover is idempotent. Invoke it before normal startup. On a failed
// protected probe the returned generation identifies the signed receipt for
// FailedBoot. Do not start this generation until the probe has succeeded.
func (p *Portable) Recover() (Generation, error) {
	s, e := p.open()
	if e != nil {
		return Generation{}, e
	}
	defer s.lock.Close()
	if e = s.ready(); e != nil {
		return Generation{}, e
	}
	ctx, cancel := p.rollbackContext()
	defer cancel()
	return s.live, s.liveHealth(ctx)
}

// FailedBoot reverts a previously confirmed version. Caller identifies the
// failed receipt, so a stale process cannot roll back a later upgrade.
func (p *Portable) FailedBoot(digest string) error {
	s, e := p.open()
	if e != nil {
		return e
	}
	defer s.lock.Close()
	j := s.state
	if j.Trial != "" || j.Active == "" || j.Active != digest {
		return ErrRecovery
	}
	if e = s.ready(); e != nil {
		return e
	}
	j.Reverting, j.Trial = true, j.Active
	if e = s.save(j); e != nil {
		return e
	}
	return s.restore(true)
}

func (s *session) stage(ctx context.Context, src Source, next *ComponentSet, stats *TransferStats) (string, error) {
	p := s.p
	dir := filepath.Join(p.Home, "blocks")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return "", e
	}
	if directory(dir) != nil {
		return "", ErrIntegrity
	}
	need := map[string]int{}
	var list []Block
	var verify []string
	for _, c := range next.components {
		if c.Role == "migration" {
			return "", ErrManifest
		}
		for _, name := range c.Files {
			if name != next.entry && c.Scope == "user" {
				if p.VerifyEmbedded == nil {
					return "", ErrManifest
				}
				continue
			}
			verify = append(verify, name)
			for _, b := range next.files[name].Blocks {
				if _, ok := need[b.SHA256]; !ok {
					list = append(list, b)
				}
				need[b.SHA256] = b.Size
			}
		}
	}
	// Only our own content-addressed cache is collected. Backups are independent.
	entries, e := os.ReadDir(dir)
	if e != nil {
		return "", e
	}
	for _, item := range entries {
		id := strings.TrimSuffix(item.Name(), ".qsb")
		if strings.HasSuffix(item.Name(), ".qsb.part") {
			id = strings.TrimSuffix(item.Name(), ".qsb.part")
		}
		if item.Type().IsRegular() && componentDigest.MatchString(id) && need[id] == 0 && id != item.Name() {
			_ = os.Remove(filepath.Join(dir, item.Name()))
		}
	}
	if e = seed(ctx, p.Entry, dir, need); e != nil {
		return "", e
	}
	for _, b := range list {
		if e = ctx.Err(); e != nil {
			return "", e
		}
		if e = receiveBlock(ctx, dir, b, src, stats); e != nil {
			return "", e
		}
	}
	candidate := filepath.Join(p.Home, "candidate.exe")
	if e = atomicFile(candidate, 0700, func(out *os.File) error { return next.assemble(next.entry, dir, out) }); e != nil {
		return "", e
	}
	for _, name := range verify {
		if name != next.entry && next.files[name].SHA256 != next.files[next.entry].SHA256 {
			if e = next.assemble(name, dir, io.Discard); e != nil {
				return "", e
			}
		}
	}
	if e = p.Hooks.Verify(ctx, candidate, next); e != nil {
		return "", e
	}
	if p.VerifyEmbedded != nil {
		if e = p.VerifyEmbedded(ctx, candidate, next); e != nil {
			return "", e
		}
	}
	if hash, e := whole(candidate); e != nil || hash != next.files[next.entry].SHA256 {
		return "", ErrIntegrity
	}
	return candidate, nil
}

// Update is serialized per installation. Both signatures are required even
// when migrating from a legacy EXE on the same tag. Retry is an explicit
// local choice, never set by the network or a background timer.
func (p *Portable) Update(ctx context.Context, src Source, retry bool) (result Generation, stats TransferStats, err error) {
	s, e := p.open()
	if e != nil {
		return result, stats, e
	}
	defer s.lock.Close()
	if e = s.ready(); e != nil {
		return result, stats, e
	}
	result = s.live
	next, e := p.Trust.OfferComponents(ctx, src, true)
	if e != nil {
		return result, stats, e
	}
	if next.entry != filepath.Base(p.Entry) || next.versionBelow(s.live) {
		return result, stats, ErrRevision
	}
	for _, old := range []*ComponentSet{s.high, s.live.Set} {
		if old != nil {
			if _, e = CompareComponents(old, next); e != nil {
				return result, stats, e
			}
		}
	}
	if e = next.Require(p.Required); e != nil {
		return result, stats, e
	}
	if next.digest == s.state.Active || s.live.Set != nil && next.digest == s.live.Set.digest {
		return result, stats, s.liveHealth(ctx)
	}
	if next.revision == s.state.Blocked {
		return result, stats, ErrBlocked
	}
	candidate := Generation{next.revision, next.files[next.entry].SHA256, next}
	machine := hasMachine(s.live) || hasMachine(candidate)
	if machine && p.Machine == nil {
		return result, stats, ErrAuthorization
	}
	if machine && s.state.Declined && !retry {
		return result, stats, ErrDeclined
	}
	if e = persist(filepath.Join(p.Home, next.digest+".qsu"), next.raw); e != nil {
		return result, stats, e
	}
	j := s.state
	priorHigh := j.High
	j.High = next.digest
	if e = s.save(j); e != nil {
		return result, stats, e
	}
	s.retire(priorHigh, false)
	file, e := s.stage(ctx, src, next, &stats)
	if e != nil {
		return result, stats, e
	}
	defer os.Remove(file)
	h := p.Hooks
	idle := func() bool { return h.CanSwitch() && replaceable(p.Entry) }
	if e = ctx.Err(); e != nil {
		return result, stats, e
	}
	if !idle() {
		return result, stats, ErrBusy
	}
	// Preparation may install an inactive, digest-addressed protected slot,
	// never activate it. Persist refusal before any possible system prompt.
	if machine {
		j.Declined = true
		if e = s.save(j); e != nil {
			return result, stats, e
		}
		payload := ProtectedPayload{next, filepath.Join(p.Home, "blocks")}
		if e = p.Machine.Prepare(ctx, payload); e != nil {
			return result, stats, e
		}
		j.Declined = false
		if e = s.save(j); e != nil {
			return result, stats, e
		}
		if !idle() {
			return result, stats, ErrBusy
		}
	}
	if e = copyVerified(p.Entry, s.backup(s.live), s.live.Digest); e != nil {
		return result, stats, e
	}
	j.Trial = next.digest
	if e = s.save(j); e != nil {
		return result, stats, e
	}
	// From this point all failures, including a process exit, have a durable
	// recovery intent. Rollback hooks receive a fresh, bounded context.
	defer func() {
		if s.state.Trial != "" {
			if r := s.restore(!errors.Is(err, ErrBusy)); r != nil {
				err = errors.Join(err, ErrRecovery, r)
			}
		}
	}()
	if h.Backup != nil {
		if e = h.Backup(ctx, s.live); e != nil {
			return result, stats, e
		}
	}
	if e = ctx.Err(); e != nil {
		return result, stats, e
	}
	if !idle() {
		return result, stats, ErrBusy
	}
	if current, e := whole(p.Entry); e != nil || current != s.live.Digest {
		return result, stats, ErrIntegrity
	}
	if e = copyVerified(file, p.Entry, candidate.Digest); e != nil {
		return result, stats, e
	}
	if machine {
		if e = p.Machine.Activate(ctx, candidate); e != nil {
			return result, stats, e
		}
		// A stale service may accept incompatible operations. Check the real
		// machine roles before exposing the new UI and again before commit.
		if e = probeMachine(ctx, p.Machine, candidate); e != nil {
			return result, stats, e
		}
	}
	if e = h.Start(ctx, candidate); e != nil {
		return result, stats, e
	}
	if e = h.Health(ctx, candidate); e != nil {
		return result, stats, errors.Join(ErrHealth, e)
	}
	if machine {
		if e = probeMachine(ctx, p.Machine, candidate); e != nil {
			return result, stats, e
		}
	}
	if current, e := whole(p.Entry); e != nil || current != candidate.Digest {
		return result, stats, ErrIntegrity
	}
	if e = ctx.Err(); e != nil {
		return result, stats, e
	}
	priorBackup := j.Previous
	j.Previous, j.Active, j.Trial, j.Blocked = j.Active, j.Trial, "", 0
	if e = s.save(j); e != nil {
		return result, stats, e
	}
	s.retire(priorBackup, true)
	return candidate, stats, nil
}
