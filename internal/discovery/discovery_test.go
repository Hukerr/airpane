package discovery

import "testing"

func TestIsVirtualAdapterTokenBoundaries(t *testing.T) {
	physical := []string{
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
	for _, name := range physical {
		if IsVirtualAdapter(name) {
			t.Errorf("physical NIC %q must NOT be classified as virtual", name)
		}
	}

	virtual := []string{
		"vEthernet (WSL (Hyper-V firewall))",
		"DockerNAT",
		"WireGuard Tunnel",
		"wg0",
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
		"NordLynx",
	}
	for _, name := range virtual {
		if !IsVirtualAdapter(name) {
			t.Errorf("virtual adapter %q MUST be classified as virtual", name)
		}
	}
}
