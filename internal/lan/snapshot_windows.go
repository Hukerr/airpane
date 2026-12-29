package lan

import (
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Adapter groups currently usable addresses by the interface that owns
// them. LUID and index allow a live hardware check without matching names.
type Adapter struct {
	Name  string
	Index uint32
	LUID  uint64
	Nets  Networks
}

// Adapters reads interfaces and unicast addresses together. On Windows,
// net.Interfaces followed by each Interface.Addrs repeats the entire system
// enumeration. Don't cache this across scans or trust decisions.
func Adapters() ([]Adapter, error) {
	const flags = windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER
	size := uint32(15 * 1024)
	for {
		buf := make([]byte, size)
		head := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, head, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW && size > uint32(len(buf)) {
			continue
		}
		if err != nil || size == 0 {
			return nil, err
		}
		return activeAdapters(head), nil
	}
}

func activeAdapters(head *windows.IpAdapterAddresses) []Adapter {
	var adapters []Adapter
	for a := head; a != nil; a = a.Next {
		if a.OperStatus != windows.IfOperStatusUp || a.FriendlyName == nil {
			continue
		}
		switch a.IfType {
		case windows.IF_TYPE_SOFTWARE_LOOPBACK, windows.IF_TYPE_PPP, windows.IF_TYPE_TUNNEL, windows.IF_TYPE_ATM:
			continue
		}
		name := windows.UTF16PtrToString(a.FriendlyName)
		if name == "" || Virtual(name) {
			continue
		}
		adapter := Adapter{Name: name, LUID: a.Luid, Index: a.IfIndex}
		if adapter.Index == 0 {
			adapter.Index = a.Ipv6IfIndex
		}
		var mac string
		if a.PhysicalAddressLength <= uint32(len(a.PhysicalAddress)) {
			mac = net.HardwareAddr(a.PhysicalAddress[:a.PhysicalAddressLength]).String()
		}
		for u := a.FirstUnicastAddress; u != nil; u = u.Next {
			if u.Address.Sockaddr == nil || u.DadState < windows.IpDadStateDeprecated {
				continue
			}
			ip := u.Address.IP()
			prefix := int(u.OnLinkPrefixLength)
			if !LocalIP(ip) || ip.IsLoopback() || prefix == 0 || prefix > len(ip)*8 {
				continue
			}
			// Do not retain the variable-size adapter buffer through an IP slice.
			network := &net.IPNet{IP: append(net.IP(nil), ip...), Mask: net.CIDRMask(prefix, len(ip)*8)}
			adapter.Nets = append(adapter.Nets, Interface{name, mac, network})
		}
		if len(adapter.Nets) != 0 {
			adapters = append(adapters, adapter)
		}
	}
	return adapters
}

func Snapshot() Networks {
	adapters, _ := Adapters()
	if len(adapters) == 1 {
		return adapters[0].Nets
	}
	var nets Networks
	for _, a := range adapters {
		nets = append(nets, a.Nets...)
	}
	return nets
}
