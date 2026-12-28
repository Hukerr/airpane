//go:build windows

package winapi

import (
	"fmt"
	"sort"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"airpane/internal/protocol"
)

var (
	procEnumDisplayMonitors  = modUser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW      = modUser32.NewProc("GetMonitorInfoW")
	procEnumDisplaySettingsW = modUser32.NewProc("EnumDisplaySettingsW")
	procCreateDXGIFactory1   = modDXGI.NewProc("CreateDXGIFactory1")
)

const (
	monitorInfoFPrimary = 0x00000001
	enumCurrentSettings = 0xFFFFFFFF
	dxgiErrorNotFound   = 0x887A0002
)

type rect struct {
	Left, Top, Right, Bottom int32
}

type monitorInfoExW struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
	SzDevice  [32]uint16
}

type devModeW struct {
	DmDeviceName         [32]uint16
	DmSpecVersion        uint16
	DmDriverVersion      uint16
	DmSize               uint16
	DmDriverExtra        uint16
	DmFields             uint32
	DmPositionX          int32
	DmPositionY          int32
	DmDisplayOrientation uint32
	DmDisplayFixedOutput uint32
	DmColor              int16
	DmDuplex             int16
	DmYResolution        int16
	DmTTOption           int16
	DmCollate            int16
	DmFormName           [32]uint16
	DmLogPixels          uint16
	DmBitsPerPel         uint32
	DmPelsWidth          uint32
	DmPelsHeight         uint32
	DmDisplayFlags       uint32
	DmDisplayFrequency   uint32
	DmICMMethod          uint32
	DmICMIntent          uint32
	DmMediaType          uint32
	DmDitherType         uint32
	DmReserved1          uint32
	DmReserved2          uint32
	DmPanningWidth       uint32
	DmPanningHeight      uint32
}

// DXGI COM structures (amd64 layout)
type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var iidIDXGIFactory1 = guid{
	Data1: 0x770aae78,
	Data2: 0xf26f,
	Data3: 0x4dba,
	Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87},
}

type dxgiAdapterDesc1 struct {
	Description           [128]uint16
	VendorId              uint32
	DeviceId              uint32
	SubSysId              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	AdapterLuid           [2]uint32
	Flags                 uint32
	_pad                  uint32
}

type dxgiOutputDesc struct {
	DeviceName         [32]uint16
	DesktopCoordinates rect
	AttachedToDesktop  int32
	Rotation           uint32
	Monitor            uintptr
}

type dxgiMapping struct {
	AdapterIdx  int
	OutputIdx   int
	AdapterName string
	Rect        rect
}

func comVTableMethod(obj uintptr, index uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + index*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(comVTableMethod(obj, 2), obj)
}

func enumDXGIOutputs() map[string]dxgiMapping {
	res := make(map[string]dxgiMapping)
	if procCreateDXGIFactory1.Find() != nil {
		return res
	}
	var factory uintptr
	hr, _, _ := procCreateDXGIFactory1.Call(
		uintptr(unsafe.Pointer(&iidIDXGIFactory1)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if hr != 0 || factory == 0 {
		return res
	}
	defer comRelease(factory)

	for adapterIdx := 0; adapterIdx < 16; adapterIdx++ {
		var adapter uintptr
		hr, _, _ := syscall.SyscallN(
			comVTableMethod(factory, 12), // IDXGIFactory1::EnumAdapters1
			factory,
			uintptr(adapterIdx),
			uintptr(unsafe.Pointer(&adapter)),
		)
		if uint32(hr) == dxgiErrorNotFound || hr != 0 || adapter == 0 {
			break
		}

		var aDesc dxgiAdapterDesc1
		hrDesc, _, _ := syscall.SyscallN(
			comVTableMethod(adapter, 10), // IDXGIAdapter1::GetDesc1
			adapter,
			uintptr(unsafe.Pointer(&aDesc)),
		)
		adapterName := ""
		if hrDesc == 0 {
			adapterName = windows.UTF16ToString(aDesc.Description[:])
		}

		for outputIdx := 0; outputIdx < 16; outputIdx++ {
			var output uintptr
			hrOut, _, _ := syscall.SyscallN(
				comVTableMethod(adapter, 7), // IDXGIAdapter::EnumOutputs
				adapter,
				uintptr(outputIdx),
				uintptr(unsafe.Pointer(&output)),
			)
			if uint32(hrOut) == dxgiErrorNotFound || hrOut != 0 || output == 0 {
				break
			}
			var oDesc dxgiOutputDesc
			hrODesc, _, _ := syscall.SyscallN(
				comVTableMethod(output, 7), // IDXGIOutput::GetDesc
				output,
				uintptr(unsafe.Pointer(&oDesc)),
			)
			if hrODesc == 0 {
				devName := windows.UTF16ToString(oDesc.DeviceName[:])
				if devName != "" {
					res[devName] = dxgiMapping{
						AdapterIdx:  adapterIdx,
						OutputIdx:   outputIdx,
						AdapterName: adapterName,
						Rect:        oDesc.DesktopCoordinates,
					}
				}
			}
			comRelease(output)
		}
		comRelease(adapter)
	}
	return res
}

// EnumAllDXGIAdapterNames enumerates all DXGI hardware/render adapters on the machine,
// including discrete GPUs (such as NVIDIA Optimus dGPUs) that have no monitor directly attached.
func EnumAllDXGIAdapterNames() []string {
	var names []string
	if procCreateDXGIFactory1.Find() != nil {
		return names
	}
	var factory uintptr
	hr, _, _ := procCreateDXGIFactory1.Call(
		uintptr(unsafe.Pointer(&iidIDXGIFactory1)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if hr != 0 || factory == 0 {
		return names
	}
	defer comRelease(factory)

	for adapterIdx := 0; adapterIdx < 16; adapterIdx++ {
		var adapter uintptr
		hr, _, _ := syscall.SyscallN(
			comVTableMethod(factory, 12), // IDXGIFactory1::EnumAdapters1
			factory,
			uintptr(adapterIdx),
			uintptr(unsafe.Pointer(&adapter)),
		)
		if uint32(hr) == dxgiErrorNotFound || hr != 0 || adapter == 0 {
			break
		}
		var aDesc dxgiAdapterDesc1
		hrDesc, _, _ := syscall.SyscallN(
			comVTableMethod(adapter, 10), // IDXGIAdapter1::GetDesc1
			adapter,
			uintptr(unsafe.Pointer(&aDesc)),
		)
		if hrDesc == 0 {
			if n := windows.UTF16ToString(aDesc.Description[:]); n != "" {
				names = append(names, n)
			}
		}
		comRelease(adapter)
	}
	return names
}

var (
	enumDispMu     sync.Mutex
	enumDispOnce   sync.Once
	enumDispCB     uintptr
	enumDispDXGI   map[string]dxgiMapping
	enumDispResult []protocol.DisplayInfo
)

// WindowRefreshRate reports the physical refresh rate of the viewer's monitor.
// A zero result leaves the stream limited by the host and encoder only.
func WindowRefreshRate(hwnd uintptr) int {
	if hwnd == 0 {
		return 0
	}
	hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNear)
	var mi monitorInfoExW
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return 0
	}
	var dm devModeW
	dm.DmSize = uint16(unsafe.Sizeof(dm))
	if r, _, _ := procEnumDisplaySettingsW.Call(
		uintptr(unsafe.Pointer(&mi.SzDevice[0])), uintptr(enumCurrentSettings), uintptr(unsafe.Pointer(&dm)),
	); r == 0 || dm.DmDisplayFrequency < 24 {
		return 0
	}
	return int(dm.DmDisplayFrequency)
}

func enumDisplayMonitorProc(hMonitor uintptr, hdc uintptr, lprc uintptr, dwData uintptr) uintptr {
	var mi monitorInfoExW
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	r, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&mi)))
	if r == 0 {
		return 1
	}
	devName := windows.UTF16ToString(mi.SzDevice[:])

	x := int(mi.RcMonitor.Left)
	y := int(mi.RcMonitor.Top)
	w := int(mi.RcMonitor.Right - mi.RcMonitor.Left)
	h := int(mi.RcMonitor.Bottom - mi.RcMonitor.Top)
	refresh := 60

	var dm devModeW
	dm.DmSize = uint16(unsafe.Sizeof(dm))
	devPtr, _ := windows.UTF16PtrFromString(devName)
	if r2, _, _ := procEnumDisplaySettingsW.Call(
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(enumCurrentSettings),
		uintptr(unsafe.Pointer(&dm)),
	); r2 != 0 {
		if dm.DmPelsWidth > 0 && dm.DmPelsHeight > 0 {
			x = int(dm.DmPositionX)
			y = int(dm.DmPositionY)
			w = int(dm.DmPelsWidth)
			h = int(dm.DmPelsHeight)
		}
		if dm.DmDisplayFrequency >= 24 {
			refresh = int(dm.DmDisplayFrequency)
		}
	}

	info := protocol.DisplayInfo{
		Name:        devName,
		X:           x,
		Y:           y,
		Width:       w,
		Height:      h,
		RefreshRate: refresh,
		Primary:     (mi.DwFlags & monitorInfoFPrimary) != 0,
		AdapterIdx:  -1,
		OutputIdx:   -1,
	}
	if m, ok := enumDispDXGI[devName]; ok {
		info.AdapterIdx = m.AdapterIdx
		info.OutputIdx = m.OutputIdx
		info.AdapterName = m.AdapterName
	}
	enumDispResult = append(enumDispResult, info)
	return 1
}

// EnumDisplays returns all active Windows monitors with exact physical pixel coordinates
// and DXGI adapter/output indices. Primary monitor is always placed first (ID=1).
// Uses a single static syscall.NewCallback so calling it infinitely over 24/7 uptime never leaks callback slots!
func EnumDisplays() ([]protocol.DisplayInfo, error) {
	enumDispOnce.Do(func() {
		enumDispCB = syscall.NewCallback(enumDisplayMonitorProc)
	})

	dxgiMap := enumDXGIOutputs()

	enumDispMu.Lock()
	enumDispDXGI = dxgiMap
	enumDispResult = nil
	r, _, err := procEnumDisplayMonitors.Call(0, 0, enumDispCB, 0)
	monitors := enumDispResult
	enumDispDXGI = nil
	enumDispResult = nil
	enumDispMu.Unlock()

	if r == 0 {
		return nil, fmt.Errorf("EnumDisplayMonitors failed: %w", err)
	}

	// Sort: primary first, then left-to-right, top-to-bottom
	sort.Slice(monitors, func(i, j int) bool {
		if monitors[i].Primary != monitors[j].Primary {
			return monitors[i].Primary
		}
		if monitors[i].X != monitors[j].X {
			return monitors[i].X < monitors[j].X
		}
		return monitors[i].Y < monitors[j].Y
	})

	for i := range monitors {
		monitors[i].ID = i + 1
		role := fmt.Sprintf("副屏 %d", monitors[i].ID)
		if monitors[i].Primary {
			role = fmt.Sprintf("主屏 %d", monitors[i].ID)
		}
		monitors[i].Label = fmt.Sprintf("%s (%dx%d@%dHz)", role, monitors[i].Width, monitors[i].Height, monitors[i].RefreshRate)
	}

	return monitors, nil
}
