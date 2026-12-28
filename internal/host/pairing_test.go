//go:build windows

package host

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"airpane/internal/peer"
)

func TestPairingPolicyAndRevocation(t *testing.T) {
	store := LoadConfigStore(filepath.Join(t.TempDir(), "host.json"))
	identity, err := peer.Open(IdentityDir(store.path))
	if err != nil {
		t.Fatal(err)
	}
	laptop, err := peer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfgStore: store, identity: identity, pinRates: make(map[string]*pinAttemptState)}
	clientCert := laptop.ServerTLS().Certificates[0].Leaf
	request := func(path string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{"name":"Laptop"}`))
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{clientCert}}
		r.RemoteAddr = "192.168.1.23:56322"
		r.Header.Set("X-AirPane-PIN", store.Get().PIN)
		return r
	}
	check := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.withPIN(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})(w, request("/api/files/list"))
		if w.Code != want {
			t.Fatalf("got status %d, want %d", w.Code, want)
		}
	}
	check(http.StatusUnauthorized)
	if err := store.Update(func(c *Config) { c.PairedOnly = true }); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.withPIN(func(http.ResponseWriter, *http.Request) { t.Fatal("unpaired access") })(rec, request("/api/info"))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("X-AirPane-Pairing") != "invite" {
		t.Fatal("unpaired controller should be directed to an invitation before entering a PIN")
	}
	rec = httptest.NewRecorder()
	s.handlePair(rec, request("/api/pair"))
	if rec.Code != http.StatusForbidden || rec.Header().Get("X-AirPane-Pairing") != "invite" {
		t.Fatal("PIN pairing allowed in code-only mode")
	}
	if err := identity.Authorize(peer.Grant{ID: laptop.ID, Name: "Laptop"}, identity.Invite()); err != nil {
		t.Fatal(err)
	}
	check(http.StatusOK)
	if err := s.Revoke(laptop.ID); err != nil {
		t.Fatal(err)
	}
	check(http.StatusUnauthorized)
}
