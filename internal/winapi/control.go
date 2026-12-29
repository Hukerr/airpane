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
	return controlLoginResult(shellExecuteRunAs(exe, args, true, windows.INFINITE))
}

func controlLoginResult(err error) error {
	var code helperExitError
	if errors.As(err, &code) {
		for _, failure := range controlFailures {
			if code == helperExitError(failure.code) {
				return failure.reason
			}
		}
		if code == ControlDeclined {
			return errors.New("已取消，原来的设置未更改")
		}
		return errors.New("切换未完成，请检查本机提示")
	}
	return err
}

const ControlDeclined = 45

var (
	ErrOrdinaryAccess  = errors.New("暂时无法使用当前账户的普通权限，请在本机桌面就绪后重试")
	ErrControlConfig   = errors.New("无法读取本机 AirPane 配置，请确认当前账户可以访问 host.json")
	ErrControlFormat   = errors.New("本机 AirPane 配置格式异常，请检查 host.json")
	ErrControlRollback = errors.New("切换失败且未能撤销登录任务，请在「设置 → 安全」检查管理员窗口控制")
	ErrControlRestart  = errors.New("已撤销登录任务，当前进程仍保留原权限。请从托盘彻底退出后正常启动")
	ErrControlDisabled = errors.New("请先在本机允许远端操控键鼠")
	ErrControlPorts    = errors.New("本机配置中的端口无效，请检查 AirPane 的监听和发现端口")
	ErrControlChanged  = errors.New("确认期间本机配置已变化，请重新确认")
)

// Only fixed messages pass back to the dashboard. Never expose paths,
// configuration contents, or account information via the helper exit code.
var controlFailures = [...]struct {
	code   int
	reason error
}{
	// A failed rollback takes precedence over the initial failure.
	{44, ErrControlRollback},
	{43, ErrControlRestart},
	{NetworkChangedExit, ErrNetworkChanged},
	{RuleConflictExit, ErrRuleConflict},
	{46, ErrOrdinaryAccess},
	{47, ErrControlConfig},
	{48, ErrControlDisabled},
	{49, ErrControlPorts},
	{50, ErrControlChanged},
	{51, ErrControlFormat},
}

func ControlFailureExit(err error) int {
	for _, failure := range controlFailures {
		if errors.Is(err, failure.reason) {
			return failure.code
		}
	}
	return 1
}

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
