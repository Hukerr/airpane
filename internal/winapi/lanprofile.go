//go:build windows

package winapi

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"

	"airpane/internal/lan"
)

// The same adapter, SSID or subnet can be used by unrelated networks.
// Consent includes the Windows network and adapter IDs, display values,
// category and directly connected prefixes, but survives DHCP host renewal.
type LANProfile struct {
	Token    string       `json:"token"`
	Name     string       `json:"name"`
	Adapter  string       `json:"adapter"`
	Category string       `json:"category"`
	Ready    bool         `json:"ready"`
	Index    int          `json:"-"`
	Nets     lan.Networks `json:"-"`
	ruleErr  error        // Current inspection only. Never persisted or sent to the UI.
}

type physicalAdapter struct {
	name  string
	index int
	nets  lan.Networks
}

func subnetList(nets lan.Networks) string {
	var prefixes []string
	for _, nic := range nets {
		n := nic.Network
		ones, bits := n.Mask.Size()
		if ones == 0 || !lan.LocalIP(n.IP) || n.IP.IsLoopback() {
			continue
		}
		mask := fmt.Sprint(ones)
		if bits == 32 {
			// INetFwRule returns IPv4 masks in dotted-decimal form.
			mask = net.IP(n.Mask).String()
		}
		prefixes = append(prefixes, n.IP.Mask(n.Mask).String()+"/"+mask)
	}
	slices.Sort(prefixes)
	return strings.Join(slices.Compact(prefixes), ",")
}

var ErrNetworkChanged = errors.New("当前网络已变化，请重新确认网络名称")

func profileFor(id, adapter windows.GUID, name string, nic physicalAdapter, category uint32) (LANProfile, bool) {
	categories := [...]string{"public", "private", "domain"}
	prefixes := subnetList(nic.nets)
	if id == (windows.GUID{}) || adapter == (windows.GUID{}) || category >= uint32(len(categories)) ||
		nic.name == "" || nic.index <= 0 || prefixes == "" {
		return LANProfile{}, false
	}
	data := fmt.Sprintf("lan-v2/%s/%s/%d/%q/%q/%s", id.String(), adapter.String(), category, name, nic.name, prefixes)
	return LANProfile{
		Token: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), Name: name, Adapter: nic.name,
		Category: categories[category], Index: nic.index, Nets: nic.nets,
	}, true
}

func withNetworkCOM(fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, ole.COINIT_MULTITHREADED)
	switch uint32(hr) {
	case 0, 1:
		defer procCoUninitialize.Call()
	case 0x80010106: // RPC_E_CHANGED_MODE, caller owns the apartment
	default:
		return ole.NewError(hr)
	}
	return fn()
}

func physicalLANAdapters() (map[windows.GUID]physicalAdapter, error) {
	nics, err := lan.Adapters()
	if err != nil {
		return nil, err
	}
	adapters := make(map[windows.GUID]physicalAdapter)
	for _, nic := range nics {
		if nic.LUID == 0 || nic.Index == 0 {
			continue
		}
		// Revalidate each active LAN adapter, not the whole device table.
		// If it changed between reads, don't associate it with an old grant.
		row := windows.MibIfRow2{InterfaceLuid: nic.LUID}
		if err := windows.GetIfEntry2Ex(windows.MibIfTableNormalWithoutStatistics, &row); err != nil {
			return nil, err
		}
		if row.InterfaceIndex == nic.Index && row.InterfaceLuid == nic.LUID &&
			windows.UTF16ToString(row.Alias[:]) == nic.Name && row.OperStatus == windows.IfOperStatusUp &&
			(row.Type == windows.IF_TYPE_ETHERNET_CSMACD || row.Type == windows.IF_TYPE_IEEE80211) &&
			row.InterfaceAndOperStatusFlags&1 != 0 && !lan.Virtual(windows.UTF16ToString(row.Description[:])) {
			adapters[row.InterfaceGuid] = physicalAdapter{nic.Name, int(nic.Index), nic.Nets}
		}
	}
	return adapters, nil
}

// Windows SDK netlistmgr.h. The two GUID getters require the typed interfaces
// because Automation does not represent GUID out parameters as strings.
type managerVTable struct {
	ole.IDispatchVtbl
	getNetworks, getNetwork, getNetworkConnections uintptr
}
type connectionsVTable struct {
	ole.IDispatchVtbl
	newEnum, next uintptr
}
type connectionVTable struct {
	ole.IDispatchVtbl
	getNetwork, internet, connected, connectivity, connectionID, adapterID uintptr
}
type networkVTable struct {
	ole.IDispatchVtbl
	getName, setName, description, setDescription, networkID, domainType uintptr
	connections, times, internet, connected, connectivity, category      uintptr
}

func networkGet[T any](obj *ole.IUnknown, method uintptr) (result T, err error) {
	hr, _, _ := syscall.SyscallN(method, uintptr(unsafe.Pointer(obj)), uintptr(unsafe.Pointer(&result)))
	if int32(hr) < 0 {
		return result, ole.NewError(hr)
	}
	return result, nil
}

// NLM is read-only. Never change an adapter's system-wide network category.
func currentProfiles() ([]LANProfile, error) {
	var profiles []LANProfile
	err := visitProfiles(func(p LANProfile) { profiles = append(profiles, p) })
	return profiles, err
}

func visitProfiles(visit func(LANProfile)) error {
	adapters, err := physicalLANAdapters()
	if err != nil || len(adapters) == 0 {
		return err
	}
	manager, err := ole.CreateInstance(ole.NewGUID("{DCB00C01-570F-4A9B-8D69-199FDBA5723B}"),
		ole.NewGUID("{DCB00000-570F-4A9B-8D69-199FDBA5723B}"))
	if err != nil {
		return err
	}
	defer manager.Release()
	mv := (*managerVTable)(unsafe.Pointer(manager.RawVTable))
	enum, err := networkGet[*ole.IUnknown](manager, mv.getNetworkConnections)
	if err != nil {
		return err
	}
	defer enum.Release()
	ev := (*connectionsVTable)(unsafe.Pointer(enum.RawVTable))
	for {
		var conn *ole.IUnknown
		var count uint32
		hr, _, _ := syscall.SyscallN(ev.next, uintptr(unsafe.Pointer(enum)), 1,
			uintptr(unsafe.Pointer(&conn)), uintptr(unsafe.Pointer(&count)))
		if int32(hr) < 0 {
			return ole.NewError(hr)
		}
		if count == 0 {
			return nil
		}
		err := visitConnection(conn, adapters, visit)
		conn.Release()
		if err != nil {
			return err
		}
	}
}

func visitConnection(conn *ole.IUnknown, adapters map[windows.GUID]physicalAdapter, visit func(LANProfile)) error {
	cv := (*connectionVTable)(unsafe.Pointer(conn.RawVTable))
	adapter, err := networkGet[windows.GUID](conn, cv.adapterID)
	if err != nil || adapters[adapter].name == "" {
		return nil
	}
	connected, err := networkGet[int16](conn, cv.connected)
	if err != nil || connected == 0 {
		return err
	}
	network, err := networkGet[*ole.IUnknown](conn, cv.getNetwork)
	if err != nil {
		return err
	}
	defer network.Release()
	nv := (*networkVTable)(unsafe.Pointer(network.RawVTable))
	id, err := networkGet[windows.GUID](network, nv.networkID)
	if err != nil {
		return err
	}
	category, err := networkGet[uint32](network, nv.category)
	if err != nil {
		return err
	}
	name, err := networkGet[*uint16](network, nv.getName)
	if err != nil {
		return err
	}
	defer ole.SysFreeString((*int16)(unsafe.Pointer(name)))
	profile, ok := profileFor(id, adapter, ole.BstrToString(name), adapters[adapter], category)
	if ok {
		visit(profile)
	}
	return nil
}
