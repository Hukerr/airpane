package discovery

import (
	"net"
	"testing"
)

func TestIsVirtualAdapterTokenBoundaries(t *testing.T) {
	// Physical NICs AND Mesh VPN overlays MUST be allowed for WebRTC ICE (IsVirtualAdapter == false)
	allowedForICE := []string{
		"Ethernet",
		"以太网",
		"Wi-Fi",
		"WLAN",
		"Intel(R) Ethernet Connection (17) I219-V",
		"Realtek Gaming 2.5GbE Family Controller",
		"Saturn NIC",
		"Neptune Gigabit",
		"Twg-Test-Card",
		"Tailscale",
		"ZeroTier One [8056c2e21c000001]",
		"EasyTier",
		"et0",
		"WireGuard Tunnel",
		"wg0",
		"Radmin VPN",
		"OpenVPN Data Channel Offload",
	}
	for _, name := range allowedForICE {
		if IsVirtualAdapter(name) {
			t.Errorf("NIC %q must NOT be excluded from ICE by IsVirtualAdapter", name)
		}
	}

	// Mesh VPN overlays MUST still be recognized as Mesh VPNs and excluded from physical-LAN-only WOL / GetBestLANIP
	meshOnly := []string{"Tailscale", "ZeroTier One [abc]", "EasyTier", "et0", "WireGuard Tunnel", "wg0", "Radmin VPN", "OpenVPN"}
	for _, name := range meshOnly {
		if !IsMeshVPNAdapter(name) {
			t.Errorf("Mesh adapter %q must match IsMeshVPNAdapter", name)
		}
		if !isIgnoredInterface(name) {
			t.Errorf("Mesh adapter %q must still be ignored by physical-LAN-only helpers", name)
		}
	}

	// Proxy TUNs and hypervisor/VM virtual adapters MUST stay blocked from ICE
	blockedVirtual := []string{
		"vEthernet (WSL (Hyper-V firewall))",
		"DockerNAT",
		"tun0",
		"TUN Adapter",
		"TAP-Windows Adapter V9",
		"Local Area Connection* 10",
		"本地连接* 11",
		"Microsoft Wi-Fi Direct Virtual Adapter",
		"Cloudflare WARP",
		"VMware Network Adapter VMnet8",
		"VirtualBox Host-Only Ethernet Adapter",
		"Clash Meta",
		"sing-box",
		"singbox_tun",
		"NordLynx",
	}
	for _, name := range blockedVirtual {
		if !IsVirtualAdapter(name) {
			t.Errorf("virtual/proxy adapter %q MUST be classified as virtual", name)
		}
	}
}

func TestClassifyInterfaceAndIP(t *testing.T) {
	cases := []struct {
		iface   string
		ip      string
		wantOK  bool
		wantKnd string
		wantEnc bool
	}{
		{"以太网", "192.168.50.202", true, "lan", false},
		{"以太网", "240e:3b4:1234::5", true, "ipv6", false},
		{"以太网", "fe80::1234", false, "", false},
		{"以太网", "2001:0000:4136::1", false, "", false},
		{"Tailscale", "100.88.12.34", true, "tailscale", true},
		{"Tailscale", "fd7a:115c:a1e0::2", true, "tailscale", true},
		{"ZeroTier One [8056c2e21c]", "10.147.20.15", true, "zerotier", true},
		{"et0", "10.126.126.2", true, "easytier", true},
		{"WireGuard Tunnel", "10.9.0.2", true, "wireguard", true},
		{"singbox_tun", "172.18.0.1", false, "", false},
		{"vEthernet (WSL)", "172.24.0.1", false, "", false},
		{"Loopback Pseudo-Interface 1", "127.0.0.1", false, "", false},
	}
	for _, tc := range cases {
		ep, ok := ClassifyInterfaceAndIP(tc.iface, net.ParseIP(tc.ip), 9477)
		if ok != tc.wantOK {
			t.Errorf("ClassifyInterfaceAndIP(%q, %q) ok=%v, want %v (ep=%+v)", tc.iface, tc.ip, ok, tc.wantOK, ep)
			continue
		}
		if ok && (ep.Kind != tc.wantKnd || ep.Encrypted != tc.wantEnc) {
			t.Errorf("ClassifyInterfaceAndIP(%q, %q) = (%q, enc=%v), want (%q, enc=%v)", tc.iface, tc.ip, ep.Kind, ep.Encrypted, tc.wantKnd, tc.wantEnc)
		}
	}
}

func TestParseTailscaleAndEasyTierPeers(t *testing.T) {
	tsJSON := []byte(`{
		"BackendState": "Running",
		"Self": {"TailscaleIPs": ["100.64.0.1", "fd7a:115c:a1e0::1"]},
		"Peer": {
			"k1": {"HostName": "DESKTOP-HOME", "DNSName": "desktop-home.tail1234.ts.net.", "OS": "windows", "TailscaleIPs": ["100.64.0.2", "fd7a:115c:a1e0::2"], "Online": true, "CurAddr": "1.2.3.4:41641"},
			"k2": {"HostName": "OFFLINE-PC", "OS": "windows", "TailscaleIPs": ["100.64.0.3"], "Online": false},
			"k3": {"HostName": "IPHONE", "OS": "iOS", "TailscaleIPs": ["100.64.0.4"], "Online": true},
			"k4": {"HostName": "SELF-DUP", "OS": "windows", "TailscaleIPs": ["100.64.0.1"], "Online": true}
		}
	}`)
	tsPeers := ParseTailscaleStatusJSON(tsJSON, 9477)
	if len(tsPeers) != 1 || tsPeers[0].IP != "100.64.0.2" || tsPeers[0].Hostname != "DESKTOP-HOME" || tsPeers[0].NetworkKind != "tailscale" || !tsPeers[0].Direct {
		t.Fatalf("unexpected Tailscale peers: %+v", tsPeers)
	}

	stoppedJSON := []byte(`{"BackendState": "Stopped", "Peer": {"k1": {"HostName": "A", "OS": "windows", "TailscaleIPs": ["100.64.0.9"], "Online": true}}}`)
	if got := ParseTailscaleStatusJSON(stoppedJSON, 9477); len(got) != 0 {
		t.Fatalf("stopped Tailscale daemon must return 0 peers, got %+v", got)
	}

	etJSON := []byte(`[
		{"ipv4": "10.126.126.1/24", "hostname": "MY-PC", "cost": "Local"},
		{"ipv4": "10.126.126.2/24", "hostname": "OFFICE-PC", "cost": "p2p"},
		{"ipv4": "", "hostname": "RELAY-NODE", "cost": "relay"}
	]`)
	etPeers := ParseEasyTierPeersJSON(etJSON, 9477)
	if len(etPeers) != 1 || etPeers[0].IP != "10.126.126.2" || etPeers[0].Hostname != "OFFICE-PC" || etPeers[0].NetworkKind != "easytier" || !etPeers[0].Direct {
		t.Fatalf("unexpected EasyTier peers: %+v", etPeers)
	}
}
