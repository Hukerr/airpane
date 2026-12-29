//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Only local confirmation can authorize a change. Never accept a path,
// account, task XML, arguments or an arbitrary administrator operation.
func RequestControlLogin(enable bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mode := "off"
	if enable {
		mode = "on"
	}
	err = shellExecuteRunAs(exe, fmt.Sprintf("--configure-control=%s --control-owner=%d", mode, os.Getpid()), true, windows.INFINITE)
	var code helperExitError
	if errors.As(err, &code) {
		if code == ControlDeclined {
			return errors.New("已取消，原来的设置未更改")
		}
		return errors.New("切换未完成，请检查本机提示")
	}
	return err
}

const ControlDeclined = 45

func ApproveControlLogin(enable bool) bool {
	msg := "关闭管理员窗口控制并以普通权限重启？\n\n将移除 AirPane 登录任务，登录后不再自动启动。需要时可在常规设置中开启普通自启。当前连接和文件传输会中断。"
	if enable {
		msg = "允许已获准操控本机的设备操作任务管理器等管理员窗口？\n\n仅在信任这些设备时开启。AirPane 会在 Program Files 安装受保护的副本，沿用已允许的局域网，并在你登录 Windows 后以管理员权限启动托盘。它会替代普通登录自启。\n\n现在将重启 AirPane，当前连接和文件传输会中断。可随时在「设置 → 安全」关闭。"
	}
	return appMessage("AirPane · 管理员窗口控制", msg, windows.MB_YESNO|windows.MB_DEFBUTTON2) == 6
}
