//go:build windows

package host

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airpane/internal/peer"
	"airpane/internal/winapi"
)

func TestControlLoginBoundary(t *testing.T) {
	s := &Server{sessions: map[string]*Session{"viewer": {}}}
	if s.BeginLoginChange() {
		t.Fatal("existing viewer can grant permission")
	}
	delete(s.sessions, "viewer")
	s.loginGate.RLock()
	if s.BeginLoginChange() {
		t.Fatal("permission prompt during handshake")
	}
	s.loginGate.RUnlock()
	if !s.BeginLoginChange() || s.BeginLoginChange() {
		t.Fatal("expected a single exclusive login change")
	}
	// Deliberately malformed. Even after cancellation, this can never
	// instantiate a peer or open a network socket.
	offer := func() int {
		w := httptest.NewRecorder()
		s.handleOffer(w, httptest.NewRequest(http.MethodPost, "/api/signal/offer", strings.NewReader("{")))
		return w.Code
	}
	if n := offer(); n != http.StatusServiceUnavailable {
		t.Fatalf("handshake during confirmation: %d", n)
	}
	s.EndLoginChange()
	if n := offer(); n != http.StatusBadRequest {
		t.Fatalf("cancel did not restore the normal handler: %d", n)
	}
	s.stopping.Store(true)
	if s.BeginLoginChange() {
		t.Fatal("exit must win over a new change")
	}
}

func TestControlLoginCached(t *testing.T) {
	state := winapi.LoginState{Installed: true, Enabled: true}
	s := &Server{cachedTask: state, cachedTaskAt: time.Now()}
	if n := testing.AllocsPerRun(1000, func() {
		if s.getElevatedTaskCached(false) != state {
			t.Fatal("cache lost")
		}
	}); n != 0 {
		t.Fatalf("allocations per cached lookup: %.1f", n)
	}
	s.InvalidateTaskCache()
	if !s.cachedTaskAt.IsZero() {
		t.Fatal("failed to invalidate cache")
	}
}

func TestControlLoginShortcutStatusCache(t *testing.T) {
	stale := winapi.AppInstallStatus{CurrentExePath: "cached-only"}
	s := &Server{cachedInstall: stale, cachedInstallAt: time.Now()}
	if n := testing.AllocsPerRun(1000, func() {
		if s.installStatus(false) != stale {
			t.Fatal("heartbeat discarded a fresh display-only snapshot")
		}
	}); n != 0 {
		t.Fatalf("unexpected shortcut allocations: %v", n)
	}
	if s.installStatus(true) == stale {
		t.Fatal("explicit refresh must bypass the cache")
	}
	s.cachedInstall, s.cachedInstallAt = stale, time.Now().Add(-16*time.Second)
	if s.installStatus(false) == stale {
		t.Fatal("did not expire shortcut snapshot")
	}
}

func TestControlLoginChoice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.json")
	store := LoadConfigStore(path)
	before := store.Get()
	if before.ControlPrompted {
		t.Fatal("new host marked as prompted")
	}
	if err := store.RememberControlChoice("wrong"); err == nil || store.Get() != before {
		t.Fatal("malformed token changed host settings")
	}
	if err := store.RememberControlChoice(""); err != nil {
		t.Fatal(err)
	}
	before.ControlPrompted = true
	if LoadConfigStore(path).Get() != before {
		t.Fatal("dismissal changed host permissions or PIN")
	}
	before.SharedNetwork = strings.Repeat("a", 64)
	if err := store.RememberControlChoice(before.SharedNetwork); err != nil {
		t.Fatal(err)
	}
	if err := store.RememberControlChoice(""); err != nil {
		t.Fatal(err)
	}
	if LoadConfigStore(path).Get() != before {
		t.Fatal("saved network lost, or an unrelated setting changed")
	}
}

func TestControlLoginPairingSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "host.json")
	first := LoadConfigStore(path)
	if err := first.SetDeviceName("Office"); err != nil {
		t.Fatal(err)
	}
	if err := first.Update(func(c *Config) { c.SharedNetwork = "fixture" }); err != nil {
		t.Fatal(err)
	}
	id, err := peer.Open(IdentityDir(path))
	if err != nil {
		t.Fatal(err)
	}
	g := peer.Grant{ID: strings.Repeat("b", 64), Name: "viewer"}
	if err := id.Authorize(g, id.Invite()); err != nil {
		t.Fatal(err)
	}
	again, err := peer.Open(IdentityDir(path))
	if err != nil || again.ID != id.ID || !again.Allowed(g.ID) || again.Allowed(strings.Repeat("c", 64)) || LoadConfigStore(path).Get() != first.Get() {
		t.Fatalf("host or grant changed on reopen: %v", err)
	}
	if err := again.Revoke(g.ID); err != nil {
		t.Fatal(err)
	}
	last, err := peer.Open(IdentityDir(path))
	if err != nil || last.Allowed(g.ID) {
		t.Fatal("revoked grant reappeared")
	}
}

func TestControlLoginSavedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.json")
	checkError := func(want error) {
		t.Helper()
		network, ports, err := readLANGrant(path, winapi.AsOrdinary)
		if !errors.Is(err, want) || network != "" || ports != (winapi.LANPorts{}) || strings.Contains(err.Error(), path) {
			t.Fatalf("bad config failure: %v", err)
		}
	}
	checkError(winapi.ErrControlConfig)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed read created a new host")
	}
	store := LoadConfigStore(path)
	current := strings.Repeat("f", 64)
	if err := store.RememberControlChoice(current); err != nil {
		t.Fatal(err)
	}
	cfg := store.Get()
	read := func() {
		network, ports, err := readLANGrant(path, winapi.AsOrdinary)
		if err != nil || network != current || ports != (winapi.LANPorts{TCP: cfg.Port, Discovery: cfg.DiscoverPort, Media: 9479}) {
			t.Fatalf("could not read the saved network and ports: %v", err)
		}
	}
	read()
	// The former implementation returned zero ports for this unrelated error.
	calls := 0
	_, _, err := readLANGrant(path, func(func() error) error {
		calls++
		return winapi.ErrOrdinaryAccess
	})
	if calls != 1 || !errors.Is(err, winapi.ErrOrdinaryAccess) || errors.Is(err, winapi.ErrControlPorts) {
		t.Fatalf("unexpected permission retry or error: %v", err)
	}
	read()
	if err := store.Update(func(c *Config) { c.AllowControl = false }); err != nil {
		t.Fatal(err)
	}
	checkError(winapi.ErrControlDisabled)
	for _, bad := range []struct {
		input string
		want  error
	}{
		{`{"port":`, winapi.ErrControlFormat},
		{`{"port":9477,"discover_port":9478,"pin":false}`, winapi.ErrControlFormat},
		{`{"port":0,"discover_port":9478}`, winapi.ErrControlPorts},
		{`{"port":9477,"discover_port":9479}`, winapi.ErrControlPorts},
		{`{"port":9477,"discover_port":65536}`, winapi.ErrControlPorts},
	} {
		if err := os.WriteFile(path, []byte(bad.input), 0600); err != nil {
			t.Fatal(err)
		}
		checkError(bad.want)
		if b, err := os.ReadFile(path); err != nil || string(b) != bad.input {
			t.Fatal("invalid configuration rewritten")
		}
	}
}

func BenchmarkControlLoginCache(b *testing.B) {
	s := &Server{cachedTaskAt: time.Now(), cachedTask: winapi.LoginState{Installed: true, Enabled: true}}
	b.ReportAllocs()
	for b.Loop() {
		s.getElevatedTaskCached(false)
	}
}
