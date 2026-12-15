package peer

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pion/turn/v5"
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
	if err := server.CheckRelay(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	badConfig := cfg
	badConfig.Key = rand.Text()
	if err := server.CheckRelay(ctx, badConfig); err == nil {
		t.Fatal("wrong registration key accepted")
	}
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
	payload := strings.Repeat("paired-transfer", 65536)
	upload, err := cli.Post("https://"+RelayAddr(server.ID)+"/api/files/upload", "application/octet-stream", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(upload.Body)
	upload.Body.Close()
	if err != nil || string(got) != payload {
		t.Fatalf("relayed file mismatch (%d bytes): %v", len(got), err)
	}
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

func TestMediaRelay(t *testing.T) {
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	cfg := RelayConfig{Relay: Relay{Address: udp.LocalAddr().String(), ID: strings.Repeat("1", 64)}, Key: rand.Text()}
	ice := cfg.ICE()
	if ice == nil || len(ice.URLs) != 2 {
		t.Fatal("missing UDP or TCP TURN credentials")
	}
	generator := func() *turn.RelayAddressGeneratorStatic {
		return &turn.RelayAddressGeneratorStatic{RelayAddress: net.IPv4(127, 0, 0, 1), Address: "127.0.0.1"}
	}
	s, err := turn.NewServer(turn.ServerConfig{
		Realm: "airpane", AuthHandler: turn.LongTermTURNRESTAuthHandler(cfg.Key, nil),
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: udp, RelayAddressGenerator: generator()}},
		ListenerConfigs:   []turn.ListenerConfig{{Listener: tcp, RelayAddressGenerator: generator()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			var socket net.PacketConn
			addr := udp.LocalAddr().String()
			if network == "tcp" {
				addr = tcp.Addr().String()
				stream, err := net.DialTimeout("tcp4", addr, 2*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				socket = turn.NewSTUNConn(stream)
			} else {
				local, err := net.ListenPacket("udp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				socket = local
			}
			defer socket.Close()
			client, err := turn.NewClient(&turn.ClientConfig{
				TURNServerAddr: addr, Conn: socket, Username: ice.Username, Password: ice.Credential, Realm: "airpane",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := client.Listen(); err != nil {
				t.Fatal(err)
			}
			media, err := client.Allocate()
			if err != nil {
				t.Fatal(err)
			}
			defer media.Close()
			dst, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()
			_ = dst.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := media.WriteTo([]byte("rtp"), dst.LocalAddr()); err != nil {
				t.Fatal(err)
			}
			var buf [16]byte
			n, _, err := dst.ReadFrom(buf[:])
			if err != nil || string(buf[:n]) != "rtp" {
				t.Fatalf("media relay failed: %v", err)
			}
		})
	}
}
