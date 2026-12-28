//go:build windows

package winapi

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

// INetFwRule.Interfaces expects SAFEARRAY(VARIANT), not the SAFEARRAY(BSTR)
// produced by go-ole for []string. Keep the array and BSTR owned by VARIANTs.
var (
	automation           = windows.NewLazySystemDLL("oleaut32.dll")
	createInterfaceArray = automation.NewProc("SafeArrayCreateVector")
	putInterfaceElement  = automation.NewProc("SafeArrayPutElement")
)

func setRuleInterface(rule *ole.IDispatch, alias string) error {
	if alias == "" {
		return errors.New("网卡名称为空")
	}
	ptr, _, _ := createInterfaceArray.Call(uintptr(ole.VT_VARIANT), 0, 1)
	if ptr == 0 {
		return errors.New("无法创建网卡列表")
	}
	array := ole.NewVariant(ole.VT_ARRAY|ole.VT_VARIANT, int64(ptr))
	defer array.Clear()
	name := ole.SysAllocStringLen(alias)
	if name == nil {
		return errors.New("无法读取网卡名称")
	}
	item := ole.NewVariant(ole.VT_BSTR, int64(uintptr(unsafe.Pointer(name))))
	defer item.Clear()
	var index int32
	hr, _, _ := putInterfaceElement.Call(ptr, uintptr(unsafe.Pointer(&index)), uintptr(unsafe.Pointer(&item)))
	runtime.KeepAlive(name)
	if int32(hr) < 0 {
		return ole.NewError(hr)
	}
	// PutProperty(&array) marshals a by-reference variant. Windows requires
	// VT_ARRAY|VT_VARIANT directly in the DISPPARAMS argument vector.
	id, err := rule.GetSingleIDOfName("Interfaces")
	if err != nil {
		return err
	}
	named := int32(ole.DISPID_PROPERTYPUT)
	params := struct {
		args          *ole.VARIANT
		names         *int32
		nArgs, nNamed uint32
	}{&array, &named, 1, 1}
	hr, _, _ = syscall.SyscallN(rule.VTable().Invoke,
		uintptr(unsafe.Pointer(rule)), uintptr(id), uintptr(unsafe.Pointer(ole.IID_NULL)),
		uintptr(ole.GetUserDefaultLCID()), ole.DISPATCH_PROPERTYPUT, uintptr(unsafe.Pointer(&params)), 0, 0, 0)
	if int32(hr) < 0 {
		return ole.NewError(hr)
	}
	return nil
}

func ruleHasInterface(rule *ole.IDispatch, alias string) bool {
	v, err := rule.GetProperty("Interfaces")
	if err != nil {
		return false
	}
	defer v.Clear()
	if v.VT != ole.VT_ARRAY|ole.VT_VARIANT || v.Val == 0 {
		return false
	}
	values := v.ToArray().ToValueArray()
	return len(values) == 1 && values[0] == alias
}
