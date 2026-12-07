//go:build windows

package host

import (
	"net"
	"strconv"
	"strings"

	"airpane/internal/protocol"
)

// defaultRemoteSTUNServers lists lightweight, no-auth STUN servers used only on cross-network
// (overlay mesh / WAN) signaling sessions so WebRTC media can try direct raw-UDP NAT traversal
// and bypass userspace TUN encryption/copying when the NAT permits. Bounded by a short timeout
// so unreachable STUN servers never delay connection setup.
var defaultRemoteSTUNServers = []string{
	"stun:stun.douyucdn.cn:18000",
	"stun:stun.hitv.com:3478",
	"stun:stun.miwifi.com:3478",
}

// isOverlayTunnelIP reports whether ip belongs to a userspace overlay / mesh VPN subnet
// (built-in EasyTier 10.126.126.0/24, RFC 6598 CGNAT 100.64.0.0/10, or Tailscale IPv6 ULA).
func isOverlayTunnelIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 10 && ip4[1] == 126 && ip4[2] == 126 {
			return true
		}
		return protocol.IsCGNATIP(ip4)
	}
	return protocol.IsTailscaleIPv6(ip)
}

// isRemoteSignalAddr reports whether an incoming HTTP signaling address came over an overlay
// mesh tunnel or public WAN IP rather than a direct physical LAN or loopback interface.
func isRemoteSignalAddr(remoteAddr string) bool {
	s := strings.TrimSpace(remoteAddr)
	if s == "" {
		return false
	}
	host := s
	if h, _, err := net.SplitHostPort(s); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if isOverlayTunnelIP(ip) {
		return true
	}
	return !ip.IsPrivate()
}

// deprioritizeOverlayCandidatesSDP lowers the RFC 8445 ICE candidate priority of overlay/mesh
// host candidates (type_pref=50, ~840M) below physical host (126, ~2122M), peer-reflexive
// prflx (110, ~1853M), and STUN server-reflexive srflx (100, ~1686M), while staying well above
// relay (0). This lets direct double-NAT LAN and STUN-punched UDP paths win media nomination
// automatically while keeping the overlay tunnel ready as an instant zero-config fallback.
func deprioritizeOverlayCandidatesSDP(sdp string) string {
	if sdp == "" || !strings.Contains(sdp, "a=candidate:") {
		return sdp
	}
	sep := "\n"
	if strings.Contains(sdp, "\r\n") {
		sep = "\r\n"
	}
	lines := strings.Split(sdp, sep)
	changed := false
	for i, ln := range lines {
		if !strings.HasPrefix(ln, "a=candidate:") {
			continue
		}
		fields := strings.Fields(ln)
		// RFC 8445: a=candidate:<foundation> <component> <transport> <priority> <ip> <port> typ <type> ...
		if len(fields) < 8 || fields[6] != "typ" || fields[7] != "host" {
			continue
		}
		if !strings.EqualFold(fields[2], "udp") {
			continue
		}
		ip := net.ParseIP(fields[4])
		if !isOverlayTunnelIP(ip) {
			continue
		}
		prio, err := strconv.ParseUint(fields[3], 10, 32)
		if err != nil {
			continue
		}
		const overlayTypePref uint64 = 50
		if (prio >> 24) <= overlayTypePref {
			continue
		}
		newPrio := (overlayTypePref << 24) | (prio & 0x00FFFFFF)
		fields[3] = strconv.FormatUint(newPrio, 10)
		lines[i] = strings.Join(fields, " ")
		changed = true
	}
	if !changed {
		return sdp
	}
	return strings.Join(lines, sep)
}
