package lan

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestDirectNetworks(t *testing.T) {
	var nets Networks
	for _, cidr := range []string{"192.168.8.12/24", "10.3.4.5/23", "fd42:2::8/64", "169.254.12.1/16"} {
		ip, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		nets = append(nets, Interface{Network: n})
	}
	for _, raw := range []string{"192.168.8.20", "::ffff:192.168.8.8", "10.3.5.1", "fd42:2::21", "127.0.0.1", "::1", "169.254.32.1"} {
		if !nets.Contains(net.ParseIP(raw)) {
			t.Errorf("rejected %q", raw)
		}
	}
	for _, raw := range []string{"192.168.9.8", "10.3.6.9", "fd42:3::1", "100.65.0.1", "::ffff:203.0.113.1", "203.0.113.1", "2001:db8::1", "0.0.0.0", "::", "fe80::1", "invalid"} {
		if nets.Contains(net.ParseIP(raw)) {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestDenyBeforeDial(t *testing.T) {
	for _, addr := range []string{"example.invalid:9477", "203.0.113.5:9477", "[2001:db8::c]:443", "[::ffff:203.0.113.4]:9477", "100.64.0.1:9477"} {
		if _, err := DialContext(context.Background(), "tcp", addr); !errors.Is(err, ErrOutside) {
			t.Errorf("dial %s returned %v", addr, err)
		}
	}
}
