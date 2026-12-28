package peer

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLANPairingAndTransfer(t *testing.T) {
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
	tr := client.Transport(server.ID)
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
	payload := strings.Repeat("paired-transfer", 65536)
	upload, err := cli.Post("https://"+listener.Addr().String()+"/api/files/upload", "application/octet-stream", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(upload.Body)
	upload.Body.Close()
	if err != nil || string(got) != payload {
		t.Fatalf("LAN file mismatch (%d bytes): %v", len(got), err)
	}
	if err := server.Revoke(client.ID); err != nil {
		t.Fatal(err)
	}
	check(listener.Addr().String(), 401)
	if !open(dir).Allowed(third.ID) || open(dir).Allowed(client.ID) {
		t.Fatal("revocation did not persist independently")
	}
	bad := &http.Client{Transport: client.Transport(third.ID), Timeout: 2 * time.Second}
	if _, err := bad.Get("https://" + listener.Addr().String()); err == nil {
		t.Fatal("wrong server public key accepted")
	}
}
