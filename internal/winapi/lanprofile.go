//go:build windows

package winapi

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"

	"airpane/internal/lan"
)

// The token describes what the user saw, including the Windows network identity.
// Changing SSID on the same adapter or changing its category invalidates consent.
type LANProfile struct {
	Token      string `json:"token"`
	Name       string `json:"name"`
	Adapter    string `json:"adapter"`
	Category   string `json:"category"`
	readyToken string // Expected identity after an approved public -> private change.
}

var ErrNetworkChanged = errors.New("当前网络已变化，请重新确认网络名称")

func profileFor(id, adapter windows.GUID, name, alias string, category uint32) (LANProfile, bool) {
	categories := [...]string{"public", "private", "domain"}
	if id == (windows.GUID{}) || adapter == (windows.GUID{}) || category >= uint32(len(categories)) {
		return LANProfile{}, false
	}
	token := func(category uint32) string {
		data := fmt.Sprintf("%s/%s/%d/%q/%q", id.String(), adapter.String(), category, name, alias)
		return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	}
	return LANProfile{
		Token: token(category), readyToken: token(max(1, category)),
		Name: name, Adapter: alias, Category: categories[category],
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

func physicalLANAdapters() (map[windows.GUID]string, error) {
	eligible := make(map[string]bool)
	for _, iface := range lan.Snapshot() {
		eligible[iface.Name] = true
	}
	var table *windows.MibIfTable2
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormalWithoutStatistics, &table); err != nil {
		return nil, err
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	adapters := make(map[windows.GUID]string)
	rows := unsafe.Slice(&table.Table[0], table.NumEntries)
	for i := range rows {
		row := &rows[i]
		alias := windows.UTF16ToString(row.Alias[:])
		if eligible[alias] && row.OperStatus == windows.IfOperStatusUp &&
			(row.Type == windows.IF_TYPE_ETHERNET_CSMACD || row.Type == windows.IF_TYPE_IEEE80211) &&
			row.InterfaceAndOperStatusFlags&1 != 0 && !lan.Virtual(windows.UTF16ToString(row.Description[:])) {
			adapters[row.InterfaceGuid] = alias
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
	getName, setName, description, setDescription, networkID, domainType         uintptr
	connections, times, internet, connected, connectivity, category, setCategory uintptr
}

func networkGet[T any](obj *ole.IUnknown, method uintptr) (result T, err error) {
	hr, _, _ := syscall.SyscallN(method, uintptr(unsafe.Pointer(obj)), uintptr(unsafe.Pointer(&result)))
	if int32(hr) < 0 {
		return result, ole.NewError(hr)
	}
	return result, nil
}

type profileVisitor func(LANProfile, func() error) error

// Visit only live physical LANs. The setter targets the exact INetwork object,
// never the next network that happens to use the same interface index.
func visitProfiles(visit profileVisitor) error {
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

func visitConnection(conn *ole.IUnknown, adapters map[windows.GUID]string, visit profileVisitor) error {
	cv := (*connectionVTable)(unsafe.Pointer(conn.RawVTable))
	adapter, err := networkGet[windows.GUID](conn, cv.adapterID)
	if err != nil || adapters[adapter] == "" {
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
	if !ok {
		return nil
	}
	return visit(profile, func() error {
		// NLM_NETWORK_CATEGORY_PUBLIC -> NLM_NETWORK_CATEGORY_PRIVATE only.
		if current, err := networkGet[uint32](network, nv.category); err != nil || current != 0 {
			return ErrNetworkChanged
		}
		hr, _, _ := syscall.SyscallN(nv.setCategory, uintptr(unsafe.Pointer(network)), 1)
		if int32(hr) < 0 {
			return fmt.Errorf("Windows 未允许把此网络设为专用，请检查管理员策略 (%#x)", uint32(hr))
		}
		return nil
	})
}
