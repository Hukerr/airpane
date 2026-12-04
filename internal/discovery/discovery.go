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
	low := strings.ToLower(name)
	for _, kw := range []string{"vethernet", "wsl", "hyper-v", "docker", "tun", "tap", "singbox", "sing-box", "mihomo", "clash", "vmware", "virtualbox", "npcap"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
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

// GetBestLANIPAndMAC returns both the primary physical LAN IPv4 and its hardware MAC address (for WOL).
func GetBestLANIPAndMAC() (string, string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1", ""
	}
	var fallbackIP, fallbackMAC string
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		ignored := isIgnoredInterface(iface.Name)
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
			if !ignored {
				mac := iface.HardwareAddr.String()
				if ip4[0] == 192 && ip4[1] == 168 {
					return ip4.String(), mac
				}
				if fallbackIP == "" {
					fallbackIP = ip4.String()
					fallbackMAC = mac
				}
			}
		}
	}
	if fallbackIP != "" {
		return fallbackIP, fallbackMAC
	}
	return "127.0.0.1", ""
}

// SendWakeOnLAN broadcasts a 102-byte Wake-on-LAN magic packet over all physical LAN subnets.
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
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return err
	}
	defer conn.Close()

	var sent int
	for _, dst := range subnetBroadcastAddrs(9) {
		if _, err := conn.WriteTo(pkt, dst); err == nil {
			sent++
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

// DiscoverHosts broadcasts a LAN UDP probe and returns all responding AirPane hosts.
func DiscoverHosts(discoverPort int, timeout time.Duration) []protocol.DiscoveryPacket {
	pc, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil
	}
	defer pc.Close()

	probe, _ := json.Marshal(protocol.DiscoveryPacket{Magic: MagicProbe})
	targets := subnetBroadcastAddrs(discoverPort)
	for _, dst := range targets {
		_, _ = pc.WriteTo(probe, dst)
	}

	_ = pc.SetReadDeadline(time.Now().Add(timeout))
	seen := make(map[string]protocol.DiscoveryPacket)
	buf := make([]byte, 4096)
	for {
		n, remote, err := pc.ReadFrom(buf)
		if err != nil {
			break
		}
		var pkt protocol.DiscoveryPacket
		if json.Unmarshal(buf[:n], &pkt) != nil || pkt.Magic != MagicHost {
			continue
		}
		if pkt.IP == "" {
			if ua, ok := remote.(*net.UDPAddr); ok {
				pkt.IP = ua.IP.String()
			}
		}
		key := pkt.IP
		seen[key] = pkt
	}

	out := make([]protocol.DiscoveryPacket, 0, len(seen))
	for _, h := range seen {
		out = append(out, h)
	}
	return out
}
