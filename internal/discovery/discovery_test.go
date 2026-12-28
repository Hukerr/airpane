package discovery

import (
	"testing"
)

func TestIsVirtualAdapterTokenBoundaries(t *testing.T) {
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
	}
	for _, name := range allowedForICE {
		if IsVirtualAdapter(name) {
			t.Errorf("NIC %q must NOT be excluded from ICE by IsVirtualAdapter", name)
		}
	}

	blockedVirtual := []string{
		"Tailscale", "ZeroTier One [abc]", "EasyTier", "et0", "WireGuard Tunnel", "wg0", "Radmin VPN", "OpenVPN",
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
