//go:build !windows

package lan

import "net"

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
