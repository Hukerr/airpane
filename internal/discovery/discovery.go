package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"airpane/internal/protocol"
)

const (
	MagicProbe = "AIRPANE_DISCOVER_V1"
	MagicHost  = "AIRPANE_HOST_V1"
)

// IsVirtualAdapter returns true for local virtual/TUN/hypervisor NICs that should be
// excluded from ICE candidate gathering (while keeping loopback & real LAN NICs).
func IsVirtualAdapter(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{
		"vethernet", "wsl", "hyper-v", "docker", "wintun", "utun", "tap-windows",
		"singbox", "sing-box", "mihomo", "clash", "vmware", "virtualbox", "vbox",
		"npcap", "teredo", "isatap", "radmin", "hamachi",
		"wireguard", "openvpn", "nordlynx", "cloudflare", "warp",
		"local area connection*", "本地连接*", "wi-fi direct",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	// Match "tun" / "wg" only on token boundaries so real NIC names like "Saturn" or "Neptune" are NOT excluded!
	for _, tok := range strings.FieldsFunc(low, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		if tok == "tun" || tok == "wg" || strings.HasPrefix(tok, "tun") && len(tok) <= 5 && isAllDigits(tok[3:]) ||
			strings.HasPrefix(tok, "wg") && len(tok) <= 4 && isAllDigits(tok[2:]) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isIgnoredInterface(name string) bool {
	if IsVirtualAdapter(name) {
		return true
	}
	low := strings.ToLower(name)
	for _, kw := range []string{"tailscale", "zerotier", "loopback"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// GetBestLANIP selects the primary physical LAN IPv4 address, filtering out WSL/Docker/TUN virtual adapters.
func GetBestLANIP() string {
	ip, _ := GetBestLANIPAndMAC()
	return ip
}

func defaultRouteLocalIPv4() string {
	// Zero-packet UDP dial queries the OS routing table for the active default outbound IPv4.
	for _, probe := range []string{"223.5.5.5:80", "1.1.1.1:80"} {
		conn, err := net.DialTimeout("udp4", probe, 120*time.Millisecond)
		if err == nil {
			localAddr, ok := conn.LocalAddr().(*net.UDPAddr)
			_ = conn.Close()
			if ok && localAddr != nil && localAddr.IP != nil {
				if ip4 := localAddr.IP.To4(); ip4 != nil && !ip4.IsLoopback() && !ip4.IsLinkLocalUnicast() {
					return ip4.String()
				}
			}
		}
	}
	return ""
}

// GetAllLANIPs returns all active physical IPv4 LAN addresses, with the best primary IP first.
func GetAllLANIPs() []string {
	primary, _ := GetBestLANIPAndMAC()
	seen := make(map[string]bool)
	var out []string
	if primary != "" && primary != "127.0.0.1" {
		seen[primary] = true
		out = append(out, primary)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 || isIgnoredInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			s := ip4.String()
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// GetBestLANIPAndMAC returns both the primary physical LAN IPv4 and its hardware MAC address (for WOL).
func GetBestLANIPAndMAC() (string, string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1", ""
	}
	routeIP := defaultRouteLocalIPv4()

	var routeMatchIP, routeMatchMAC string
	var rfc1918IP, rfc1918MAC string
	var fallbackIP, fallbackMAC string

	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 || isIgnoredInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		mac := iface.HardwareAddr.String()
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			ipStr := ip4.String()
			if routeIP != "" && ipStr == routeIP {
				routeMatchIP = ipStr
				routeMatchMAC = mac
				break
			}
			if rfc1918IP == "" && ((ip4[0] == 192 && ip4[1] == 168) || ip4[0] == 10 || (ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31)) {
				rfc1918IP = ipStr
				rfc1918MAC = mac
			}
			if fallbackIP == "" {
				fallbackIP = ipStr
				fallbackMAC = mac
			}
		}
		if routeMatchIP != "" {
			break
		}
	}
	if routeMatchIP != "" {
		return routeMatchIP, routeMatchMAC
	}
	if rfc1918IP != "" {
		return rfc1918IP, rfc1918MAC
	}
	if fallbackIP != "" {
		return fallbackIP, fallbackMAC
	}
	return "127.0.0.1", ""
}

type physicalNIC struct {
	localIP   net.IP
	bcastAddr net.IP
}

func activePhysicalNICs() []physicalNIC {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []physicalNIC
	seen := make(map[string]bool)
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 || (iface.Flags&net.FlagBroadcast) == 0 || isIgnoredInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			mask := ipNet.Mask
			if ip4 == nil || len(mask) != 4 || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			ones, bits := mask.Size()
			if bits != 32 || ones >= 31 {
				continue
			}
			key := ip4.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			bcast := net.IPv4(
				ip4[0]|^mask[0],
				ip4[1]|^mask[1],
				ip4[2]|^mask[2],
				ip4[3]|^mask[3],
			)
			out = append(out, physicalNIC{localIP: ip4, bcastAddr: bcast})
		}
	}
	return out
}

// SendWakeOnLAN broadcasts a 102-byte Wake-on-LAN magic packet out every physical LAN NIC
// (binding each physical IPv4 so VPN/TUN virtual adapters never swallow the broadcast).
func SendWakeOnLAN(macStr string) error {
	hw, err := net.ParseMAC(strings.TrimSpace(macStr))
	if err != nil || len(hw) != 6 {
		return fmt.Errorf("无效 MAC 地址: %q", macStr)
	}
	pkt := make([]byte, 102)
	for i := 0; i < 6; i++ {
		pkt[i] = 0xFF
	}
	for i := 0; i < 16; i++ {
		copy(pkt[6+i*6:], hw)
	}

	var sent int
	for _, nic := range activePhysicalNICs() {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: nic.localIP, Port: 0})
		if err != nil {
			continue
		}
		if _, err := conn.WriteToUDP(pkt, &net.UDPAddr{IP: nic.bcastAddr, Port: 9}); err == nil {
			sent++
		}
		if _, err := conn.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4bcast, Port: 9}); err == nil {
			sent++
		}
		_ = conn.Close()
	}
	if sent == 0 {
		conn, err := net.ListenPacket("udp4", ":0")
		if err != nil {
			return err
		}
		defer conn.Close()
		for _, dst := range subnetBroadcastAddrs(9) {
			if _, err := conn.WriteTo(pkt, dst); err == nil {
				sent++
			}
		}
	}
	if sent == 0 {
		return fmt.Errorf("广播唤醒包发送失败")
	}
	return nil
}

// subnetBroadcastAddrs returns directed broadcast addresses for all active physical IPv4 interfaces
// plus 255.255.255.255 so Windows multi-NIC/TUN machines reliably reach the physical LAN.
func subnetBroadcastAddrs(port int) []*net.UDPAddr {
	seen := make(map[string]bool)
	var out []*net.UDPAddr

	add := func(ip net.IP) {
		key := ip.String()
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, &net.UDPAddr{IP: ip, Port: port})
	}

	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 || isIgnoredInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			mask := ipNet.Mask
			if ip4 == nil || len(mask) != 4 || ip4.IsLinkLocalUnicast() {
				continue
			}
			bcast := net.IPv4(
				ip4[0]|^mask[0],
				ip4[1]|^mask[1],
				ip4[2]|^mask[2],
				ip4[3]|^mask[3],
			)
			add(bcast)
		}
	}
	add(net.IPv4bcast)
	return out
}

// StartResponder listens on UDP discoverPort and responds to LAN discovery probes.
func StartResponder(ctx context.Context, discoverPort int, provider func() protocol.DiscoveryPacket) error {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: discoverPort})
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()

	go func() {
		buf := make([]byte, 2048)
		for {
			n, remote, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var req protocol.DiscoveryPacket
			if json.Unmarshal(buf[:n], &req) != nil || req.Magic != MagicProbe {
				continue
			}
			resp := provider()
			resp.Magic = MagicHost
			if resp.IP == "" {
				resp.IP = GetBestLANIP()
			}
			data, err := json.Marshal(resp)
			if err == nil {
				_, _ = pc.WriteTo(data, remote)
			}
		}
	}()

	return nil
}

// DiscoverHosts binds a UDP socket directly on EVERY active physical IPv4 LAN interface
// (bypassing singbox_tun / Clash TUN / WSL virtual routes that otherwise swallow 255.255.255.255!)
// and collects all responding AirPane hosts, always preferring the real reachable remote source IP.
func DiscoverHosts(discoverPort int, timeout time.Duration) []protocol.DiscoveryPacket {
	probe, _ := json.Marshal(protocol.DiscoveryPacket{Magic: MagicProbe})
	nics := activePhysicalNICs()

	type nicSocket struct {
		conn    *net.UDPConn
		targets []*net.UDPAddr
	}
	var sockets []nicSocket
	for _, nic := range nics {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: nic.localIP, Port: 0})
		if err != nil {
			continue
		}
		sockets = append(sockets, nicSocket{
			conn: c,
			targets: []*net.UDPAddr{
				{IP: nic.bcastAddr, Port: discoverPort},
				{IP: net.IPv4bcast, Port: discoverPort},
			},
		})
	}
	// Fallback if no physical NIC sockets could be opened (e.g. loopback-only sandbox)
	if len(sockets) == 0 {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
		if err != nil {
			return nil
		}
		sockets = append(sockets, nicSocket{
			conn:    c,
			targets: subnetBroadcastAddrs(discoverPort),
		})
	}

	deadline := time.Now().Add(timeout)
	resCh := make(chan protocol.DiscoveryPacket, 64)
	doneCh := make(chan struct{}, len(sockets))

	for _, s := range sockets {
		s := s
		go func() {
			defer func() {
				_ = s.conn.Close()
				doneCh <- struct{}{}
			}()
			sendBurst := func() {
				for _, dst := range s.targets {
					_, _ = s.conn.WriteToUDP(probe, dst)
				}
			}
			sendBurst()
			var burstTimer *time.Timer
			if timeout >= 450*time.Millisecond {
				burstTimer = time.AfterFunc(220*time.Millisecond, sendBurst)
				defer burstTimer.Stop()
			}
			_ = s.conn.SetReadDeadline(deadline)
			buf := make([]byte, 4096)
			for {
				n, remote, err := s.conn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				var pkt protocol.DiscoveryPacket
				if json.Unmarshal(buf[:n], &pkt) != nil || pkt.Magic != MagicHost {
					continue
				}
				hostClaimedIP := strings.TrimSpace(pkt.IP)
				if remote != nil {
					if srcIP := remote.IP.To4(); srcIP != nil && !srcIP.IsLoopback() && !srcIP.IsUnspecified() {
						srcStr := srcIP.String()
						if hostClaimedIP != "" && hostClaimedIP != srcStr {
							pkt.ReportedIP = hostClaimedIP
						}
						pkt.IP = srcStr
					}
				}
				if pkt.IP == "" {
					continue
				}
				resCh <- pkt
			}
		}()
	}

	peerKey := func(pkt protocol.DiscoveryPacket) string {
		if pkt.MAC != "" {
			return fmt.Sprintf("mac:%s:%d", strings.ToLower(pkt.MAC), pkt.Port)
		}
		return fmt.Sprintf("ip:%s:%d", pkt.IP, pkt.Port)
	}

	seen := make(map[string]protocol.DiscoveryPacket)
	// Keep the FIRST reply per host (lowest-latency link, e.g. Gigabit Ethernet over Wi-Fi)
	record := func(pkt protocol.DiscoveryPacket) {
		k := peerKey(pkt)
		if _, exists := seen[k]; !exists {
			seen[k] = pkt
		}
	}

	finished := 0
	for finished < len(sockets) {
		select {
		case pkt := <-resCh:
			record(pkt)
		case <-doneCh:
			finished++
		}
	}
	// Drain any remaining buffered packets
	for {
		select {
		case pkt := <-resCh:
			record(pkt)
		default:
			out := make([]protocol.DiscoveryPacket, 0, len(seen))
			for _, h := range seen {
				out = append(out, h)
			}
			return out
		}
	}
}
