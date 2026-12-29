//go:build windows

package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"airpane/internal/host"
	"airpane/internal/protocol"
	"airpane/internal/updater"
	"airpane/internal/winapi"
)

// The authenticated dashboard can request a choice, never supply a path,
// account, command, or task. A second, native local confirmation is required.
func (d *daemonController) configureLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enable  *bool `json:"enable"`
		Confirm bool  `json:"confirm"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req) != nil || req.Enable == nil || !req.Confirm {
		http.Error(w, "请在本机确认要切换的选项", http.StatusBadRequest)
		return
	}
	fail := func(msg string) { writeJSON(w, map[string]any{"ok": false, "error": msg}) }
	if !d.adminMu.TryLock() {
		fail("正在等待本机确认")
		return
	}
	defer d.adminMu.Unlock()
	if d.customConfig {
		fail("使用指定端口或配置文件时无法切换，请按默认方式打开 AirPane")
		return
	}
	enable := *req.Enable
	if enable && !d.srv.ConfigStore().Get().AllowControl {
		fail("请先允许远端操控键鼠")
		return
	}
	progress, _ := d.upd.Status()
	switch progress.Stage {
	case "checking", "downloading", "verifying", "applying", "restarting":
		fail("正在更新，请稍后重试")
		return
	}
	if !d.srv.BeginLoginChange() {
		fail("请先断开正在控制本机的连接，再由本机用户确认")
		return
	}
	// On success, keep new sessions out until the old listeners close.
	if err := winapi.RequestControlLogin(enable); err != nil {
		d.srv.EndLoginChange()
		d.srv.InvalidateTaskCache()
		fail(err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
	d.triggerQuit()
}

// The brief installer exits before the regular single-instance tray takes
// over. There is no background helper, polling loop or additional socket.
func ConfigureControlLogin(mode string, owner int) (bool, error) {
	if (mode != "on" && mode != "off") || !winapi.IsCurrentProcessElevated() || !updater.SameAppProcess(owner) {
		return false, errors.New("请用当前已登录的 Windows 管理员账户，在本机 AirPane 设置中确认")
	}
	guard, first, err := winapi.AcquireSingleInstance("Local\\AirPaneAdminConfirmation")
	if err != nil || !first {
		return false, errors.New("本机已在等待权限确认")
	}
	defer guard.Release()
	enable := mode == "on"
	if enable {
		if err := winapi.CheckOrdinaryAccess(); err != nil {
			return false, err
		}
		if winapi.ReadLoginState().Installed {
			return false, errors.New("当前已有登录任务，请先关闭已有的管理员窗口控制")
		}
	}
	if !winapi.ApproveControlLogin(enable) {
		return false, nil
	}
	if !updater.SameAppProcess(owner) {
		return false, errors.New("原来的 AirPane 已退出，请重新打开设置")
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	dest := exe
	if enable {
		dest, err = winapi.InstallHostImage(protocol.Version, updater.CompareVersions)
		if err != nil {
			return false, err
		}
	}
	start := func() error {
		cmd := exec.Command(dest, "--control-switch", "--wait-pid="+strconv.Itoa(owner))
		cmd.Dir = filepath.Dir(dest)
		var err error
		if enable {
			err = cmd.Start()
		} else {
			err = winapi.StartOrdinary(cmd)
		}
		if err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil
	}
	activate := func() error {
		// Carry over only the current executable's previously approved LAN.
		token, ports := host.SavedLANGrant()
		if err := ports.CopyApprovedAccess(token); err != nil {
			return err
		}
		return winapi.ReplaceOrdinaryLogin(start)
	}
	err = switchLogin(enable, winapi.RegisterHostLogin, winapi.RemoveHostLogin, activate, start)
	return err == nil, err
}

// Removing an elevated login is final even if the ordinary restart fails.
// A failed opt-in must never leave a newly created login behind.
func switchLogin(enable bool, register, remove, activate, ordinary func() error) error {
	if !enable {
		if err := remove(); err != nil {
			return err
		}
		if err := ordinary(); err != nil {
			return fmt.Errorf("已撤销登录任务，当前进程仍保留原权限。请从托盘彻底退出后正常启动：%w", err)
		}
		return nil
	}
	if err := register(); err != nil {
		return err
	}
	if err := activate(); err != nil {
		if rollback := remove(); rollback != nil {
			return fmt.Errorf("切换失败且未能移除登录任务，请在设置中检查管理员窗口控制：%w", errors.Join(err, rollback))
		}
		return err
	}
	return nil
}
