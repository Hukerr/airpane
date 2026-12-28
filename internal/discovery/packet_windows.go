//go:build windows

package discovery

import (
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A wildcard socket is required for broadcast discovery. IP_PKTINFO reports
// the receiving interface even when both adapters have the same subnet.
func enablePacketInfo(c *net.UDPConn) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var optionErr error
	if err = raw.Control(func(fd uintptr) {
		optionErr = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, windows.IP_PKTINFO, 1)
	}); err != nil {
		return err
	}
	return optionErr
}

type packetInfo struct {
	header windows.WSACMSGHDR
	data   windows.IN_PKTINFO
}

func (p *packetInfo) bytes() []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), int(unsafe.Sizeof(*p)))
}

func (p *packetInfo) index(n int) int {
	if n != len(p.bytes()) || p.header.Len != uintptr(n) || p.header.Level != windows.IPPROTO_IP || p.header.Type != windows.IP_PKTINFO {
		return 0
	}
	return int(p.data.Ifindex)
}
