package lan

import (
	"net"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestActiveLANAdapters(t *testing.T) {
	var raw4, raw6 syscall.RawSockaddrAny
	v4 := (*windows.RawSockaddrInet4)(unsafe.Pointer(&raw4))
	v6 := (*windows.RawSockaddrInet6)(unsafe.Pointer(&raw6))
	v4.Family, v4.Addr = windows.AF_INET, [4]byte{192, 168, 7, 5}
	v6.Family, v6.Addr = windows.AF_INET6, [16]byte{0xfd, 0x11, 0, 1, 15: 1}
	uni := windows.IpAdapterUnicastAddress{DadState: windows.IpDadStatePreferred, OnLinkPrefixLength: 24,
		Address: windows.SocketAddress{Sockaddr: &raw4, SockaddrLength: int32(unsafe.Sizeof(*v4))}}
	second := windows.IpAdapterUnicastAddress{DadState: windows.IpDadStatePreferred, OnLinkPrefixLength: 64,
		Address: windows.SocketAddress{Sockaddr: &raw6, SockaddrLength: int32(unsafe.Sizeof(*v6))}}
	name, _ := windows.UTF16PtrFromString("以太网")
	nic := windows.IpAdapterAddresses{OperStatus: windows.IfOperStatusUp, IfType: windows.IF_TYPE_ETHERNET_CSMACD,
		IfIndex: 7, Luid: 123, FriendlyName: name, PhysicalAddressLength: 6, FirstUnicastAddress: &uni}
	nic.PhysicalAddress[5] = 17
	uni.Next = &second
	out := activeAdapters(&nic)
	if len(out) != 1 || out[0].Index != 7 || out[0].LUID != 123 || out[0].Name != "以太网" || len(out[0].Nets) != 2 {
		t.Fatalf("adapter=%+v", out)
	}
	nets := out[0].Nets
	if nets[0].MAC != "00:00:00:00:00:11" || !nets.Contains(net.ParseIP("192.168.7.21")) || nets.Contains(net.ParseIP("192.168.8.1")) || !nets.Contains(net.ParseIP("fd11:1::2")) {
		t.Fatal("wrong addresses or prefix masks")
	}
	v4.Addr[0] = 8
	v6.Addr[0] = 0x20
	if len(activeAdapters(&nic)) != 0 || nets[0].Network.IP[0] != 192 || nets[1].Network.IP[0] != 0xfd {
		t.Fatal("public address accepted or snapshot aliases OS buffer")
	}
	v4.Addr[0] = 192
	uni.Next = nil
	for _, state := range []int32{windows.IpDadStateTentative, windows.IpDadStateDuplicate, windows.IpDadStateInvalid} {
		uni.DadState = state
		if len(activeAdapters(&nic)) != 0 {
			t.Fatal("unusable address accepted")
		}
	}
	uni.DadState = windows.IpDadStatePreferred
	for _, prefix := range []uint8{0, 33, 255} {
		uni.OnLinkPrefixLength = prefix
		if len(activeAdapters(&nic)) != 0 {
			t.Fatal("malformed IPv4 mask accepted")
		}
	}
	uni.OnLinkPrefixLength = 24
	for _, kind := range []uint32{windows.IF_TYPE_SOFTWARE_LOOPBACK, windows.IF_TYPE_PPP, windows.IF_TYPE_TUNNEL} {
		nic.IfType = kind
		if len(activeAdapters(&nic)) != 0 {
			t.Fatal("tunnel or loopback accepted")
		}
	}
	nic.IfType = windows.IF_TYPE_IEEE80211
	nic.FriendlyName, _ = windows.UTF16PtrFromString("singbox_tun")
	if len(activeAdapters(&nic)) != 0 {
		t.Fatal("virtual adapter accepted")
	}
}
