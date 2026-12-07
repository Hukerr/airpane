package discovery

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"airpane/internal/protocol"
)

// MeshPeer describes a remote Windows computer discovered via a local Mesh VPN control plane
// (Tailscale or EasyTier) before verifying whether AirPane Host is listening on it.
type MeshPeer struct {
	Hostname     string
	DNSName      string
	IP           string
	Port         int
	NetworkKind  string // "tailscale" | "easytier"
	NetworkLabel string // "Tailscale" | "EasyTier"
	Direct       bool
}

func defaultRouteLocalIPv6() string {
	// Zero-packet UDP6 dial queries the OS IPv6 routing table for the preferred outbound global IPv6.
	for _, probe := range []string{"[2400:3200::1]:80", "[2606:4700:4700::1111]:80"} {
		conn, err := net.DialTimeout("udp6", probe, 120*time.Millisecond)
		if err == nil {
			localAddr, ok := conn.LocalAddr().(*net.UDPAddr)
			_ = conn.Close()
			if ok && localAddr != nil && localAddr.IP != nil && protocol.IsPublicGlobalIPv6(localAddr.IP) {
				return localAddr.IP.String()
			}
		}
	}
	return ""
}

// ClassifyInterfaceAndIP classifies a single OS interface + IP address into a structured NetworkEndpoint.
// Returns (ep, false) for loopback, link-local, proxy TUN / VM adapters, or unusable addresses.
func ClassifyInterfaceAndIP(ifaceName string, ip net.IP, port int) (protocol.NetworkEndpoint, bool) {
	if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return protocol.NetworkEndpoint{}, false
	}
	if port <= 0 {
		port = protocol.DefaultHTTPPort
	}
	lowName := strings.ToLower(strings.TrimSpace(ifaceName))
	if strings.Contains(lowName, "loopback") {
		return protocol.NetworkEndpoint{}, false
	}
	// Proxy/VM adapters (singbox_tun, Clash, WSL, Hyper-V, Docker, etc.) are never exposed as AirPane endpoints.
	if IsVirtualAdapter(ifaceName) {
		return protocol.NetworkEndpoint{}, false
	}

	portStr := strconv.Itoa(port)
	ip4 := ip.To4()
	meshKind, meshLabel := classifyMeshAdapterName(ifaceName)

	// 1. Named Mesh VPN adapters (Tailscale / EasyTier / ZeroTier / WireGuard / OpenVPN / Radmin / Hamachi / Nebula)
	if meshKind != "" {
		if ip4 != nil {
			ipStr := ip4.String()
			return protocol.NetworkEndpoint{
				Kind:      meshKind,
				Label:     meshLabel,
				Interface: ifaceName,
				IP:        ipStr,
				Addr:      net.JoinHostPort(ipStr, portStr),
				Encrypted: true,
				Priority:  meshPriority(meshKind, false),
			}, true
		}
		// Keep Tailscale fd7a:: or public global IPv6 on mesh adapters at secondary priority below IPv4
		if protocol.IsTailscaleIPv6(ip) || protocol.IsPublicGlobalIPv6(ip) {
			ipStr := ip.String()
			return protocol.NetworkEndpoint{
				Kind:      meshKind,
				Label:     meshLabel + " IPv6",
				Interface: ifaceName,
				IP:        ipStr,
				Addr:      net.JoinHostPort(ipStr, portStr),
				Encrypted: true,
				Priority:  meshPriority(meshKind, true),
			}, true
		}
		return protocol.NetworkEndpoint{}, false
	}

	// 2. Unlabeled Tailscale/EasyTier CGNAT (100.64.0.0/10) or Tailscale IPv6 ULA on non-proxy NICs
	if ip4 != nil && protocol.IsCGNATIP(ip4) {
		ipStr := ip4.String()
		return protocol.NetworkEndpoint{
			Kind:      "vpn",
			Label:     "虚拟组网",
			Interface: ifaceName,
			IP:        ipStr,
			Addr:      net.JoinHostPort(ipStr, portStr),
			Encrypted: true,
			Priority:  45,
		}, true
	}
	if ip4 == nil && protocol.IsTailscaleIPv6(ip) {
		ipStr := ip.String()
		return protocol.NetworkEndpoint{
			Kind:      "tailscale",
			Label:     "Tailscale IPv6",
			Interface: ifaceName,
			IP:        ipStr,
			Addr:      net.JoinHostPort(ipStr, portStr),
			Encrypted: true,
			Priority:  26,
		}, true
	}

	// 3. Physical LAN IPv4 (RFC1918 or direct physical IPv4)
	if ip4 != nil {
		ipStr := ip4.String()
		kind := "lan"
		label := "局域网"
		prio := 10
		if !ip4.IsPrivate() {
			kind = "wan"
			label = "公网 IPv4"
			prio = 65
		}
		return protocol.NetworkEndpoint{
			Kind:      kind,
			Label:     label,
			Interface: ifaceName,
			IP:        ipStr,
			Addr:      net.JoinHostPort(ipStr, portStr),
			Encrypted: false,
			Priority:  prio,
		}, true
	}

	// 4. Physical Global Unicast IPv6 (Chinese home broadband public IPv6!)
	if protocol.IsPublicGlobalIPv6(ip) {
		ipStr := ip.String()
		return protocol.NetworkEndpoint{
			Kind:      "ipv6",
			Label:     "公网 IPv6",
			Interface: ifaceName,
			IP:        ipStr,
			Addr:      net.JoinHostPort(ipStr, portStr),
			Encrypted: false,
			Priority:  60,
		}, true
	}

	return protocol.NetworkEndpoint{}, false
}

func meshPriority(kind string, isV6 bool) int {
	base := 40
	switch kind {
	case "tailscale":
		base = 20
	case "easytier":
		base = 24
	case "zerotier":
		base = 28
	case "wireguard":
		base = 32
	case "vpn":
		base = 38
	}
	if isV6 {
		base += 6
	}
	return base
}

// GetAllNetworkEndpoints enumerates all usable LAN, Mesh VPN, and public IPv6 endpoints on this PC,
// sorted by priority (Primary LAN first, then Mesh VPN IPv4, then Public IPv6, with per-interface IPv6 dedup).
func GetAllNetworkEndpoints(port int) []protocol.NetworkEndpoint {
	if port <= 0 {
		port = protocol.DefaultHTTPPort
	}
	primaryLAN, _ := GetBestLANIPAndMAC()
	primaryV6 := defaultRouteLocalIPv6()

	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}

	seenAddr := make(map[string]bool)
	seenV6PerIface := make(map[string]int)
	var out []protocol.NetworkEndpoint

	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		// Sort interface addresses so default-route IPs appear first before capping temporary IPv6 privacy addresses.
		ips := make([]net.IP, 0, len(addrs))
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				ips = append(ips, ipNet.IP)
			}
		}
		sort.SliceStable(ips, func(i, j int) bool {
			si, sj := ips[i].String(), ips[j].String()
			if si == primaryLAN || si == primaryV6 {
				return true
			}
			if sj == primaryLAN || sj == primaryV6 {
				return false
			}
			// Prefer IPv4 before IPv6 on the same interface
			return (ips[i].To4() != nil) && (ips[j].To4() == nil)
		})

		for _, ip := range ips {
			ep, ok := ClassifyInterfaceAndIP(iface.Name, ip, port)
			if !ok {
				continue
			}
			if seenAddr[ep.Addr] {
				continue
			}
			// Boost exact OS default-route primary LAN / IPv6
			if ep.IP == primaryLAN && ep.Kind == "lan" {
				ep.Priority = 5
			}
			if ep.IP == primaryV6 && ep.Kind == "ipv6" {
				ep.Priority = 55
			}
			// Windows often assigns both permanent + temporary privacy IPv6 on the same NIC; keep only the primary one per NIC
			if ep.Kind == "ipv6" {
				if seenV6PerIface[iface.Name] >= 1 {
					continue
				}
				seenV6PerIface[iface.Name]++
			}
			// Skip redundant Tailscale IPv6 when Tailscale IPv4 is already present on the same NIC
			if ep.Kind == "tailscale" && strings.HasSuffix(ep.Label, "IPv6") {
				hasV4 := false
				for _, prev := range out {
					if prev.Kind == "tailscale" && !strings.HasSuffix(prev.Label, "IPv6") {
						hasV4 = true
						break
					}
				}
				if hasV4 {
					continue
				}
			}
			seenAddr[ep.Addr] = true
			out = append(out, ep)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].Addr < out[j].Addr
	})
	return out
}

// DiscoverMeshPeers queries locally installed Mesh VPN control planes (Tailscale & EasyTier)
// in parallel with a short timeout to automatically discover online remote Windows PCs.
func DiscoverMeshPeers(ctx context.Context, defaultPort int) []MeshPeer {
	if defaultPort <= 0 {
		defaultPort = protocol.DefaultHTTPPort
	}
	var (
		mu   sync.Mutex
		out  []MeshPeer
		seen = make(map[string]bool)
		wg   sync.WaitGroup
	)
	addAll := func(peers []MeshPeer) {
		mu.Lock()
		for _, p := range peers {
			key := strings.ToLower(p.IP)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, p)
		}
		mu.Unlock()
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		addAll(discoverTailscalePeers(ctx, defaultPort))
	}()
	go func() {
		defer wg.Done()
		addAll(discoverEasyTierPeers(ctx, defaultPort))
	}()
	wg.Wait()
	return out
}

func findExecutable(name string, extraPaths []string) string {
	if p, err := exec.LookPath(name); err == nil && p != "" {
		return p
	}
	for _, p := range extraPaths {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func discoverTailscalePeers(ctx context.Context, defaultPort int) []MeshPeer {
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	exe := findExecutable("tailscale.exe", []string{
		filepath.Join(pf, "Tailscale", "tailscale.exe"),
		filepath.Join(pf86, "Tailscale", "tailscale.exe"),
	})
	if exe == "" {
		return nil
	}
	runCtx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, "status", "--json")
	hideCmdWindow(cmd)
	raw, err := cmd.Output()
	if err != nil || len(raw) == 0 {
		return nil
	}
	return ParseTailscaleStatusJSON(raw, defaultPort)
}

func readManagedEasyTierRPCPortal(appDataDir string) string {
	const def = "127.0.0.1:15898"
	b, err := os.ReadFile(filepath.Join(appDataDir, "AirPane", "mesh.json"))
	if err != nil {
		return def
	}
	var cfg struct {
		RPCPortal string `json:"rpc_portal"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return def
	}
	p := strings.TrimSpace(cfg.RPCPortal)
	if strings.HasPrefix(p, "127.0.0.1:") {
		return p
	}
	return def
}

func runEasyTierCLICheck(ctx context.Context, exe, rpcPortal string, defaultPort int) []MeshPeer {
	if exe == "" {
		return nil
	}
	runCtx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	var args []string
	if rpcPortal != "" {
		args = append(args, "-p", rpcPortal)
	}
	args = append(args, "-o", "json", "peer")
	cmd := exec.CommandContext(runCtx, exe, args...)
	hideCmdWindow(cmd)
	raw, err := cmd.Output()
	if err != nil || len(raw) == 0 {
		return nil
	}
	return ParseEasyTierPeersJSON(raw, defaultPort)
}

func discoverEasyTierPeers(ctx context.Context, defaultPort int) []MeshPeer {
	var (
		out  []MeshPeer
		seen = make(map[string]bool)
	)
	merge := func(list []MeshPeer) {
		for _, p := range list {
			k := strings.ToLower(p.IP)
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, p)
		}
	}

	// 1. AirPane's managed EasyTier (runs on dedicated RPC portal 127.0.0.1:15898 to avoid conflicts)
	if appData, err := os.UserConfigDir(); err == nil && appData != "" {
		managedCLI := filepath.Join(appData, "AirPane", "easytier", "easytier-cli.exe")
		if st, err := os.Stat(managedCLI); err == nil && !st.IsDir() {
			portal := readManagedEasyTierRPCPortal(appData)
			merge(runEasyTierCLICheck(ctx, managedCLI, portal, defaultPort))
		}
	}

	// 2. Standalone user-installed EasyTier (default RPC portal 127.0.0.1:15888)
	pf := os.Getenv("ProgramFiles")
	localApp := os.Getenv("LOCALAPPDATA")
	exe := findExecutable("easytier-cli.exe", []string{
		filepath.Join(pf, "EasyTier", "easytier-cli.exe"),
		filepath.Join(localApp, "Programs", "EasyTier", "easytier-cli.exe"),
		filepath.Join(localApp, "EasyTier", "easytier-cli.exe"),
	})
	if exe != "" {
		merge(runEasyTierCLICheck(ctx, exe, "", defaultPort))
	}
	return out
}

// ParseTailscaleStatusJSON parses the output of `tailscale status --json` and returns online
// Windows peers (skipping self, offline nodes, and non-Windows mobile/router devices).
func ParseTailscaleStatusJSON(raw []byte, defaultPort int) []MeshPeer {
	if defaultPort <= 0 {
		defaultPort = protocol.DefaultHTTPPort
	}
	var st struct {
		BackendState string `json:"BackendState"`
		Self         struct {
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
		Peer map[string]struct {
			HostName     string   `json:"HostName"`
			DNSName      string   `json:"DNSName"`
			OS           string   `json:"OS"`
			TailscaleIPs []string `json:"TailscaleIPs"`
			Online       bool     `json:"Online"`
			CurAddr      string   `json:"CurAddr"`
		} `json:"Peer"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	if st.BackendState != "" && !strings.EqualFold(st.BackendState, "Running") {
		return nil
	}
	selfIPs := make(map[string]bool, len(st.Self.TailscaleIPs))
	for _, ip := range st.Self.TailscaleIPs {
		selfIPs[strings.ToLower(strings.TrimSpace(ip))] = true
	}

	var out []MeshPeer
	for _, p := range st.Peer {
		if !p.Online {
			continue
		}
		if p.OS != "" && !strings.EqualFold(p.OS, "windows") {
			continue
		}
		chosenIP := ""
		for _, candidate := range p.TailscaleIPs {
			c := strings.TrimSpace(candidate)
			if c == "" || selfIPs[strings.ToLower(c)] {
				continue
			}
			parsed := net.ParseIP(c)
			if parsed == nil {
				continue
			}
			if parsed.To4() != nil {
				chosenIP = parsed.String()
				break
			}
			if chosenIP == "" {
				chosenIP = parsed.String()
			}
		}
		if chosenIP == "" {
			continue
		}
		dnsName := strings.TrimSuffix(strings.TrimSpace(p.DNSName), ".")
		host := strings.TrimSpace(p.HostName)
		if host == "" && dnsName != "" {
			host = strings.Split(dnsName, ".")[0]
		}
		out = append(out, MeshPeer{
			Hostname:     host,
			DNSName:      dnsName,
			IP:           chosenIP,
			Port:         defaultPort,
			NetworkKind:  "tailscale",
			NetworkLabel: "Tailscale",
			Direct:       strings.TrimSpace(p.CurAddr) != "",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Hostname) < strings.ToLower(out[j].Hostname)
	})
	return out
}

// ParseEasyTierPeersJSON parses the output of `easytier-cli -o json peer` and returns online
// remote EasyTier mesh peers (skipping the Local self node and invalid/empty IPs).
func ParseEasyTierPeersJSON(raw []byte, defaultPort int) []MeshPeer {
	if defaultPort <= 0 {
		defaultPort = protocol.DefaultHTTPPort
	}
	var items []struct {
		CIDR     string `json:"cidr"`
		IPv4     string `json:"ipv4"`
		Hostname string `json:"hostname"`
		Cost     string `json:"cost"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []MeshPeer
	seen := make(map[string]bool)
	for _, it := range items {
		costLow := strings.ToLower(strings.TrimSpace(it.Cost))
		if costLow == "local" {
			continue
		}
		rawIP := strings.TrimSpace(it.IPv4)
		if rawIP == "" {
			rawIP = strings.TrimSpace(it.CIDR)
		}
		if idx := strings.Index(rawIP, "/"); idx > 0 {
			rawIP = rawIP[:idx]
		}
		ip := net.ParseIP(rawIP)
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		ipStr := ip.String()
		if seen[ipStr] {
			continue
		}
		seen[ipStr] = true
		host := strings.TrimSpace(it.Hostname)
		if host == "" {
			host = ipStr
		}
		out = append(out, MeshPeer{
			Hostname:     host,
			IP:           ipStr,
			Port:         defaultPort,
			NetworkKind:  "easytier",
			NetworkLabel: "EasyTier",
			Direct:       costLow == "p2p" || costLow == "direct",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Hostname) < strings.ToLower(out[j].Hostname)
	})
	return out
}
