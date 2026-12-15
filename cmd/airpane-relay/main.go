// Command airpane-relay runs the optional personal signaling and TURN service.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/pion/turn/v5"

	"airpane/internal/peer"
)

func main() {
	dir := flag.String("data", "airpane-data", "private directory for server keys")
	addr := flag.String("listen", ":9480", "TCP and UDP listen address")
	public := flag.String("public-ip", "", "server public IPv4 address")
	flag.Parse()
	ip := net.ParseIP(*public).To4()
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		log.Fatal("set --public-ip to the server's public IPv4 address")
	}
	identity, err := peer.Open(*dir)
	if err != nil {
		log.Fatal(err)
	}
	keyPath := filepath.Join(*dir, "registration.key")
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		key = []byte(rand.Text() + rand.Text())
		err = os.WriteFile(keyPath, key, 0o600)
	}
	if err != nil || len(strings.TrimSpace(string(key))) < 20 {
		log.Fatal("cannot read a valid registration.key")
	}
	secret := strings.TrimSpace(string(key))
	tcp, err := net.Listen("tcp4", *addr)
	if err != nil {
		log.Fatal(err)
	}
	defer tcp.Close()
	udp, err := net.ListenPacket("udp4", *addr)
	if err != nil {
		log.Fatal(err)
	}
	defer udp.Close()
	host, port, _ := net.SplitHostPort(tcp.Addr().String())
	n, _ := strconv.Atoi(port)
	turnTCP, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(n+1)))
	if err != nil {
		log.Fatal(err)
	}
	defer turnTCP.Close()
	permit := func(_ net.Addr, dst net.IP) bool {
		return dst.IsGlobalUnicast() && !dst.IsPrivate()
	}
	generator := func() *turn.RelayAddressGeneratorPortRange {
		return &turn.RelayAddressGeneratorPortRange{
			RelayAddress: ip, Address: "0.0.0.0", MinPort: 49000, MaxPort: 49100,
		}
	}
	server, err := turn.NewServer(turn.ServerConfig{
		Realm: "airpane", AuthHandler: turn.LongTermTURNRESTAuthHandler(secret, nil),
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn: udp, RelayAddressGenerator: generator(), PermissionHandler: permit,
		}},
		ListenerConfigs: []turn.ListenerConfig{{
			Listener: turnTCP, RelayAddressGenerator: generator(), PermissionHandler: permit,
		}},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer server.Close()
	fmt.Printf("Address %s\nFingerprint %s\nRegistration key file %s\n", net.JoinHostPort(ip.String(), port), identity.ID, keyPath)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := peer.NewBroker(secret).Serve(ctx, tcp, identity); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
