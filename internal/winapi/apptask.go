//go:build windows

package winapi

import (
	"errors"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// Only access Task Scheduler on this computer.
func withTaskRoot(visit func(*ole.IDispatch) error) error {
	return withNetworkCOM(func() error {
		service, err := createDispatch("Schedule.Service")
		if err != nil {
			return err
		}
		defer service.Release()
		connected, err := oleutil.CallMethod(service, "Connect")
		if err != nil {
			return err
		}
		defer connected.Clear()
		root, err := oleutil.CallMethod(service, "GetFolder", `\`)
		if err != nil {
			return err
		}
		defer root.Clear()
		return visit(root.ToIDispatch())
	})
}

func withAppTask(name string, visit func(*ole.IDispatch, string) error) error {
	if name != scheduledTaskName && name != "SaveMMHostResident" {
		return errors.New("未知常驻任务")
	}
	return withTaskRoot(func(root *ole.IDispatch) error {
		task, err := oleutil.CallMethod(root, "GetTask", name)
		if err != nil {
			return err
		}
		defer task.Clear()
		doc, err := oleutil.GetProperty(task.ToIDispatch(), "Xml")
		if err != nil {
			return err
		}
		defer doc.Clear()
		return visit(root, doc.ToString())
	})
}

func AppTaskXML(name string) (doc string) {
	_ = withAppTask(name, func(_ *ole.IDispatch, value string) error { doc = value; return nil })
	return doc
}

func RemoveAppTask(name, approved string) error {
	return withAppTask(name, func(root *ole.IDispatch, value string) error {
		if value == "" || value != approved {
			return errors.New("常驻任务已变化")
		}
		result, err := oleutil.CallMethod(root, "DeleteTask", name, int32(0))
		if err == nil {
			result.Clear()
		}
		return err
	})
}
