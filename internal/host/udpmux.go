//go:build windows

package host

import (
	"errors"
	"io"
	"net"
	"sync/atomic"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

var (
	errInvalidUDPMuxAddr = errors.New("invalid UDP mux address")
	errNoIPv4UDPMux      = errors.New("IPv4 UDP mux unavailable")
	errNoIPv6UDPMux      = errors.New("IPv6 UDP mux unavailable")
)

type ifaceSnapshot struct {
	Name  string
	Flags net.Flags
	Addrs []net.IP
}

// dynamicDualStackUDPMux wraps separate IPv4 (0.0.0.0) and IPv6 ([::]) wildcard UDPMux instances.
// Unlike pion/ice's MultiUDPMuxDefault + UDPMuxDefault, it:
//  1. Strictly routes IPv4 candidates to mux4 and IPv6 candidates to mux6 (preventing [::] mux6 from
//     overwriting IPv4 addresses on Windows where udp6 sockets are IPv6-only).
//  2. Re-enumerates live OS interfaces on every session so NICs added after startup (e.g. turning on
//     built-in EasyTier or Tailscale later) are immediately advertised and reachable without restart.
//  3. Applies ifaceFilter (excluding proxy TUN / hypervisor / VM virtual NICs such as singbox_tun
//     and WSL vEthernet while keeping physical LAN and Mesh VPN adapters).
type dynamicDualStackUDPMux struct {
	mux4            ice.UDPMux
	port4           int
	mux6            ice.UDPMux
	port6           int
	ifaceFilter     func(string) bool
	includeLoopback bool
	listIfaces      func() ([]ifaceSnapshot, error)
	closed          atomic.Bool
}

var _ ice.UDPMux = (*dynamicDualStackUDPMux)(nil)

func newDynamicDualStackUDPMux(c4, c6 net.PacketConn, ifaceFilter func(string) bool, includeLoopback bool) *dynamicDualStackUDPMux {
	var mux4, mux6 ice.UDPMux
	var port4, port6 int
	if c4 != nil {
		if ua, ok := c4.LocalAddr().(*net.UDPAddr); ok && ua != nil {
			port4 = ua.Port
			mux4 = webrtc.NewICEUDPMux(nil, c4)
		}
	}
	if c6 != nil {
		if ua, ok := c6.LocalAddr().(*net.UDPAddr); ok && ua != nil {
			port6 = ua.Port
			mux6 = webrtc.NewICEUDPMux(nil, c6)
		}
	}
	if mux4 == nil && mux6 == nil {
		return nil
	}
	return &dynamicDualStackUDPMux{
		mux4:            mux4,
		port4:           port4,
		mux6:            mux6,
		port6:           port6,
		ifaceFilter:     ifaceFilter,
		includeLoopback: includeLoopback,
		listIfaces:      systemInterfaces,
	}
}

func (m *dynamicDualStackUDPMux) GetConn(ufrag string, addr net.Addr) (net.PacketConn, error) {
	if m.closed.Load() {
		return nil, io.ErrClosedPipe
	}
	ua, ok := addr.(*net.UDPAddr)
	if !ok || ua == nil || ua.IP == nil {
		return nil, errInvalidUDPMuxAddr
	}
	if ip4 := ua.IP.To4(); ip4 != nil {
		if m.mux4 == nil {
			return nil, errNoIPv4UDPMux
		}
		port := ua.Port
		if port == 0 {
			port = m.port4
		}
		return m.mux4.GetConn(ufrag, &net.UDPAddr{IP: cloneIP(ip4), Port: port})
	}
	if m.mux6 == nil {
		return nil, errNoIPv6UDPMux
	}
	port := ua.Port
	if port == 0 {
		port = m.port6
	}
	return m.mux6.GetConn(ufrag, &net.UDPAddr{IP: cloneIP(ua.IP.To16()), Port: port, Zone: ua.Zone})
}

func (m *dynamicDualStackUDPMux) RemoveConnByUfrag(ufrag string) {
	if m.mux4 != nil {
		m.mux4.RemoveConnByUfrag(ufrag)
	}
	if m.mux6 != nil {
		m.mux6.RemoveConnByUfrag(ufrag)
	}
}

func (m *dynamicDualStackUDPMux) Close() error {
	m.closed.Store(true)
	var firstErr error
	if m.mux4 != nil {
		if err := m.mux4.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if m.mux6 != nil {
		if err := m.mux6.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *dynamicDualStackUDPMux) GetListenAddresses() []net.Addr {
	if m.closed.Load() {
		return nil
	}
	listFn := m.listIfaces
	if listFn == nil {
		listFn = systemInterfaces
	}
	ifaces, err := listFn()
	if err != nil {
		return m.loopbackFallbackAddrs()
	}

	seen := make(map[string]bool)
	var v4Phys, v6Phys, v4Overlay, v6Overlay, v4Loop, v6Loop []net.Addr

	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		isLoopIface := ifc.Flags&net.FlagLoopback != 0
		if isLoopIface && !m.includeLoopback {
			continue
		}
		if !isLoopIface && m.ifaceFilter != nil && !m.ifaceFilter(ifc.Name) {
			continue
		}
		for _, rawIP := range ifc.Addrs {
			if rawIP == nil || rawIP.IsUnspecified() || rawIP.IsMulticast() {
				continue
			}
			if ip4 := rawIP.To4(); ip4 != nil {
				if m.mux4 == nil || ip4.IsLinkLocalUnicast() || ip4.IsLinkLocalMulticast() {
					continue
				}
				key := ip4.String()
				if seen[key] {
					continue
				}
				if ip4.IsLoopback() {
					if !m.includeLoopback {
						continue
					}
					seen[key] = true
					v4Loop = append(v4Loop, &net.UDPAddr{IP: cloneIP(ip4), Port: m.port4})
					continue
				}
				seen[key] = true
				ua := &net.UDPAddr{IP: cloneIP(ip4), Port: m.port4}
				if isOverlayTunnelIP(ip4) {
					v4Overlay = append(v4Overlay, ua)
				} else {
					v4Phys = append(v4Phys, ua)
				}
				continue
			}

			if m.mux6 == nil {
				continue
			}
			ip6 := rawIP.To16()
			if ip6 == nil || ip6.IsLinkLocalUnicast() || ip6.IsLinkLocalMulticast() {
				continue
			}
			key := ip6.String()
			if seen[key] {
				continue
			}
			if ip6.IsLoopback() {
				if !m.includeLoopback {
					continue
				}
				seen[key] = true
				v6Loop = append(v6Loop, &net.UDPAddr{IP: cloneIP(ip6), Port: m.port6})
				continue
			}
			if !isValidCandidateIPv6(ip6) {
				continue
			}
			seen[key] = true
			ua := &net.UDPAddr{IP: cloneIP(ip6), Port: m.port6}
			if isOverlayTunnelIP(ip6) {
				v6Overlay = append(v6Overlay, ua)
			} else {
				v6Phys = append(v6Phys, ua)
			}
		}
	}

	// Emit physical LAN / global IPv6 candidates BEFORE overlay mesh tunnel IPs so ICE checks
	// direct raw-UDP paths first while keeping mesh tunnels ready as seamless fallback.
	out := make([]net.Addr, 0, len(v4Phys)+len(v6Phys)+len(v4Overlay)+len(v6Overlay)+len(v4Loop)+len(v6Loop))
	out = append(out, v4Phys...)
	out = append(out, v6Phys...)
	out = append(out, v4Overlay...)
	out = append(out, v6Overlay...)
	out = append(out, v4Loop...)
	out = append(out, v6Loop...)
	if len(out) == 0 {
		return m.loopbackFallbackAddrs()
	}
	return out
}

func (m *dynamicDualStackUDPMux) loopbackFallbackAddrs() []net.Addr {
	if !m.includeLoopback {
		return nil
	}
	var out []net.Addr
	if m.mux4 != nil {
		out = append(out, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1).To4(), Port: m.port4})
	}
	if m.mux6 != nil {
		out = append(out, &net.UDPAddr{IP: cloneIP(net.IPv6loopback), Port: m.port6})
	}
	return out
}

func systemInterfaces() ([]ifaceSnapshot, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]ifaceSnapshot, 0, len(ifaces))
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		snap := ifaceSnapshot{
			Name:  ifc.Name,
			Flags: ifc.Flags,
			Addrs: make([]net.IP, 0, len(addrs)),
		}
		for _, a := range addrs {
			switch v := a.(type) {
			case *net.IPNet:
				if v.IP != nil {
					snap.Addrs = append(snap.Addrs, v.IP)
				}
			case *net.IPAddr:
				if v.IP != nil {
					snap.Addrs = append(snap.Addrs, v.IP)
				}
			}
		}
		out = append(out, snap)
	}
	return out, nil
}

func isValidCandidateIPv6(ip net.IP) bool {
	if len(ip) != net.IPv6len {
		return false
	}
	// Reject deprecated RFC 4291 IPv4-compatible IPv6 addresses (::a.b.c.d)
	allZeroPrefix := true
	for i := 0; i < 12; i++ {
		if ip[i] != 0 {
			allZeroPrefix = false
			break
		}
	}
	if allZeroPrefix {
		return false
	}
	// Reject deprecated RFC 3879 site-local unicast addresses (fec0::/10)
	if ip[0] == 0xfe && ip[1]&0xc0 == 0xc0 {
		return false
	}
	return true
}

func cloneIP(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	cp := make(net.IP, len(ip))
	copy(cp, ip)
	return cp
}
