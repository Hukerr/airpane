package peer

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestPairingAndRelay(t *testing.T) {
	open := func(dir string) *Identity {
		t.Helper()
		id, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	listen := func() net.Listener {
		t.Helper()
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	dir := t.TempDir()
	server, client, third := open(dir), open(t.TempDir()), open(t.TempDir())
	token := server.Invite()
	if err := server.Authorize(Grant{ID: client.ID, Name: "Laptop"}, token); err != nil {
		t.Fatal(err)
	}
	if err := server.Authorize(Grant{ID: third.ID, Name: "Other"}, token); err == nil {
		t.Fatal("single-use invitation accepted twice")
	}
	if err := server.Authorize(Grant{ID: third.ID, Name: "Other"}, server.Invite()); err != nil {
		t.Fatal(err)
	}
	if next := open(dir); next.ID != server.ID || !next.Allowed(client.ID) {
		t.Fatal("device identity did not survive reopening")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listener := Listen(listen(), server.ServerTLS())
	defer listener.Close()
	api := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			w.WriteHeader(204)
			return
		}
		if !server.Allowed(Fingerprint(r.TLS.PeerCertificates[0])) {
			w.WriteHeader(401)
			return
		}
		_, _ = io.Copy(w, r.Body)
	})}
	defer api.Close()
	go api.Serve(listener)
	res, err := http.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatal("plain reachability check failed")
	}
	relay := open(t.TempDir())
	ln := listen()
	cfg := RelayConfig{Relay: Relay{ID: relay.ID, Address: ln.Addr().String()}, Key: rand.Text()}
	broker := NewBroker(cfg.Key)
	go broker.Serve(ctx, ln, relay)
	listener.Register(ctx, server, cfg)
	deadline := time.Now().Add(4 * time.Second)
	for {
		broker.mu.Lock()
		ready := len(broker.waiting[server.ID]) > 0
		broker.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for registration")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tr := client.Transport(server.ID, cfg.Relay)
	defer tr.CloseIdleConnections()
	cli := &http.Client{Transport: tr, Timeout: 4 * time.Second}
	check := func(addr string, want int) {
		t.Helper()
		res, err := cli.Get("https://" + addr + "/api/info")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("status %d, want %d", res.StatusCode, want)
		}
	}
	check(listener.Addr().String(), 200)
	check(RelayAddr(server.ID), 200)
	if err := server.Revoke(client.ID); err != nil {
		t.Fatal(err)
	}
	check(RelayAddr(server.ID), 401)
	if !open(dir).Allowed(third.ID) || open(dir).Allowed(client.ID) {
		t.Fatal("revocation did not persist independently")
	}
	bad := &http.Client{Transport: client.Transport(third.ID, Relay{}), Timeout: 2 * time.Second}
	if _, err := bad.Get("https://" + listener.Addr().String()); err == nil {
		t.Fatal("wrong server public key accepted")
	}
}
