// Package lan defines the address policy shared by discovery, HTTP and ICE.
package lan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"
)

var ErrOutside = errors.New("仅支持同一局域网内的电脑，请核对本机网段和对方地址")

// LocalIP checks the address class. A private address alone does not prove
// reachability on a physical network. Use Contains at the network boundary.
func LocalIP(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	a = a.Unmap()
	return a.IsLoopback() || (a.IsPrivate() && !overlay.Contains(a)) ||
		(a.Is4() && a.IsLinkLocalUnicast())
}

var overlay = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

func Virtual(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{
		"vethernet", "wsl", "hyper-v", "docker", "wintun", "utun", "tap-windows",
		"singbox", "sing-box", "mihomo", "clash", "v2ray", "nekoray", "vmware",
		"virtualbox", "vbox", "npcap", "teredo", "isatap", "nordlynx", "cloudflare", "warp",
		"local area connection*", "本地连接*", "wi-fi direct", "tailscale", "headscale",
		"zerotier", "easytier", "wireguard", "radmin", "hamachi", "nebula", "vpn",
	} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	for _, word := range strings.FieldsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		for _, prefix := range []string{"tun", "tap", "wg", "et"} {
			if suffix, ok := strings.CutPrefix(word, prefix); ok && strings.Trim(suffix, "0123456789") == "" {
				return true
			}
		}
	}
	return false
}

type Interface struct {
	Name    string
	MAC     string
	Network *net.IPNet
}

type Networks []Interface

// Snapshot is short lived. Refresh for each discovery pass, dial or session,
// so a Wi-Fi change never leaves a permanent list of trusted subnets.
func Snapshot() Networks {
	var nets Networks
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 || Virtual(iface.Name) {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			n, ok := addr.(*net.IPNet)
			if !ok || !LocalIP(n.IP) || n.IP.IsLoopback() {
				continue
			}
			if ones, _ := n.Mask.Size(); ones == 0 {
				continue
			}
			nets = append(nets, Interface{iface.Name, iface.HardwareAddr.String(), n})
		}
	}
	return nets
}

func (nets Networks) source(ip net.IP) net.IP {
	if ip.IsLoopback() {
		return ip
	}
	if !LocalIP(ip) {
		return nil
	}
	var best net.IP
	longest := 0
	for _, iface := range nets {
		n := iface.Network
		if bits, _ := n.Mask.Size(); n.Contains(ip) && bits > longest {
			best, longest = n.IP, bits
		}
	}
	return best
}

func (nets Networks) Contains(ip net.IP) bool { return nets.source(ip) != nil }

func Allowed(ip net.IP) bool {
	return ip.IsLoopback() || (LocalIP(ip) && Snapshot().Contains(ip))
}

func AllowedAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && Allowed(net.ParseIP(host))
}

// DialContext rejects names before DNS and pins the local source to a LAN
// interface. Reverse proxies, saved addresses and redirects use this same gate.
func DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if !LocalIP(ip) {
		return nil, ErrOutside
	}
	src := ip
	if !ip.IsLoopback() {
		src = Snapshot().source(ip)
	}
	if src == nil {
		return nil, ErrOutside
	}
	d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, LocalAddr: &net.TCPAddr{IP: src}}
	return d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
}
