//go:build windows

package winapi

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// A regular account cannot install a login for a different administrator.
func SupportsControlLogin() bool { return !unsplitAccount() }

func ValidControlNetwork(token string) bool {
	if len(token) != 64 {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

// Only local confirmation can authorize a change. Never accept a path,
// account, task XML, arguments or an arbitrary administrator operation.
func RequestControlLogin(enable bool, token string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mode := "off"
	if enable {
		mode = "on"
	}
	args := fmt.Sprintf("--configure-control=%s --control-owner=%d", mode, os.Getpid())
	if token != "" {
		if !enable || !ValidControlNetwork(token) {
			return ErrNetworkChanged
		}
		args += " --allow-lan-network=" + token
	}
	err = shellExecuteRunAs(exe, args, true, windows.INFINITE)
	var code helperExitError
	if errors.As(err, &code) {
		if code == NetworkChangedExit {
			return ErrNetworkChanged
		}
		if code == ControlDeclined {
			return errors.New("已取消，原来的设置未更改")
		}
		return errors.New("切换未完成，请检查本机提示")
	}
	return err
}

const ControlDeclined = 45

func ApproveControlLogin(enable bool, network LANProfile) bool {
	msg := "关闭管理员窗口控制并以普通权限重启？\n\n将移除 AirPane 登录任务，登录后不再自动启动。需要时可在常规设置中开启普通自启。当前连接和文件传输会中断。"
	if enable {
		scope := "沿用已允许的局域网。"
		if network.Token != "" {
			scope = fmt.Sprintf("仅允许网络 %q（%q）同一子网内的设备连接。新设备仍需配对。", network.Name, network.Adapter)
		}
		msg = "允许所有获准操控本机的设备操作任务管理器等管理员窗口？\n\n" + scope +
			"\n\nAirPane 会在 Program Files 安装受保护的副本，并在你登录 Windows 后以管理员权限启动托盘，替代普通自启。\n\n现在将重启 AirPane，连接和传输会中断。可在「设置 → 安全」关闭。"
	}
	return appMessage("AirPane · 管理员窗口控制", msg, windows.MB_YESNO|windows.MB_DEFBUTTON2) == 6
}
