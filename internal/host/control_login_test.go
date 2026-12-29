//go:build windows

package host

import (
	"net/http"
	"net/http/httptest"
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

func BenchmarkControlLoginCache(b *testing.B) {
	s := &Server{cachedTaskAt: time.Now(), cachedTask: winapi.LoginState{Installed: true, Enabled: true}}
	b.ReportAllocs()
	for b.Loop() {
		s.getElevatedTaskCached(false)
	}
}
