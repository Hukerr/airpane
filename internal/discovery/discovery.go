package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"airpane/internal/lan"
	"airpane/internal/protocol"
)

const (
	MagicProbe = "AIRPANE_DISCOVER_V1"
	MagicHost  = "AIRPANE_HOST_V1"
)

func IsVirtualAdapter(name string) bool { return lan.Virtual(name) }

func GetBestLANIP() string {
	ip, _ := GetBestLANIPAndMAC()
	return ip
}

func GetAllLANIPs() []string {
	var ips []string
	for _, nic := range lan.Snapshot() {
		ips = append(ips, nic.Network.IP.String())
	}
	return ips
}

func GetBestLANIPAndMAC() (string, string) {
	return PreferredAddress(lan.Snapshot())
}

func PreferredAddress(nics lan.Networks) (string, string) {
	for _, nic := range nics {
		if ip := nic.Network.IP.To4(); ip != nil && ip.IsPrivate() {
			return ip.String(), nic.MAC
		}
	}
	if len(nics) != 0 {
		return nics[0].Network.IP.String(), nics[0].MAC
	}
	return "", ""
}

func GetAllNetworkEndpoints(port int) []protocol.NetworkEndpoint {
	return Endpoints(lan.Snapshot(), port)
}

func Endpoints(nics lan.Networks, port int) []protocol.NetworkEndpoint {
	var out []protocol.NetworkEndpoint
	for _, nic := range nics {
		ip := nic.Network.IP.String()
		out = append(out, protocol.NetworkEndpoint{
			Kind: "lan", Label: "局域网", Interface: nic.Name, IP: ip,
			Addr: net.JoinHostPort(ip, strconv.Itoa(port)),
		})
	}
	return out
}

type physicalNIC struct {
	localIP, bcastAddr net.IP
}

func activePhysicalNICs(nets lan.Networks) []physicalNIC {
	var out []physicalNIC
	for _, nic := range nets {
		n := nic.Network
		ip := n.IP.To4()
		mask := n.Mask
		ones, bits := mask.Size()
		if ip == nil || bits != 32 || ones >= 31 {
			continue
		}
		bcast := net.IPv4(ip[0]|^mask[0], ip[1]|^mask[1], ip[2]|^mask[2], ip[3]|^mask[3])
		if lan.LocalIP(bcast) {
			out = append(out, physicalNIC{ip, bcast})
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
	for _, nic := range activePhysicalNICs(lan.Snapshot()) {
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
		return fmt.Errorf("广播唤醒包发送失败")
	}
	return nil
}

// StartResponder listens on UDP discoverPort and responds to LAN discovery probes.
func StartResponder(ctx context.Context, discoverPort int, provider func(net.IP, int) (protocol.DiscoveryPacket, bool)) error {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: discoverPort})
	if err != nil {
		return err
	}
	if err := enablePacketInfo(pc); err != nil {
		pc.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()

	go func() {
		buf := make([]byte, 2048)
		for {
			var info packetInfo
			n, control, _, remote, err := pc.ReadMsgUDP(buf, info.bytes())
			if err != nil {
				return
			}
			var req protocol.DiscoveryPacket
			if !lan.LocalIP(remote.IP) || json.Unmarshal(buf[:n], &req) != nil || req.Magic != MagicProbe || !lan.Allowed(remote.IP) {
				continue
			}
			resp, allowed := provider(remote.IP, info.index(control))
			if !allowed || resp.IP == "" {
				continue
			}
			resp.Magic = MagicHost
			data, err := json.Marshal(resp)
			if err == nil {
				// Select the same adapter for the response, never a different
				// NIC that happens to have the preferred route to this peer.
				if remote.IP.IsLoopback() {
					_, _ = pc.WriteToUDP(data, remote)
				} else {
					copy(info.data.Addr[:], net.ParseIP(resp.IP).To4())
					_, _, _ = pc.WriteMsgUDP(data, info.bytes(), remote)
				}
			}
		}
	}()

	return nil
}

// DiscoverHosts sends discovery only on physical LAN interfaces.
func DiscoverHosts(discoverPort int, timeout time.Duration) []protocol.DiscoveryPacket {
	probe, _ := json.Marshal(protocol.DiscoveryPacket{Magic: MagicProbe})
	nets := lan.Snapshot()
	nics := activePhysicalNICs(nets)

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
		targets := []*net.UDPAddr{{IP: nic.bcastAddr, Port: discoverPort}}
		targets = append(targets, &net.UDPAddr{IP: net.IPv4bcast, Port: discoverPort})
		sockets = append(sockets, nicSocket{
			conn:    c,
			targets: targets,
		})
	}
	if len(sockets) == 0 {
		return nil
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
				if remote.IP.IsLoopback() || !nets.Contains(remote.IP) || pkt.Port < 1 || pkt.Port > 65535 {
					continue
				}
				// Never trust a peer-supplied address instead of the datagram source.
				pkt.IP = remote.IP.String()
				pkt.NetworkKind, pkt.NetworkLabel = "lan", "局域网"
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
	record := func(pkt protocol.DiscoveryPacket) { seen[peerKey(pkt)] = pkt }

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
