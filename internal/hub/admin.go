//go:build windows

package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"

	"airpane/internal/updater"
	"airpane/internal/winapi"
)

// Only the authenticated, loopback-only dashboard has this endpoint.
// The caller cannot supply a path, command line, PID or elevated action.
func (d *daemonController) restartAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req) != nil || !req.Confirm {
		http.Error(w, "请先在本机确认", http.StatusBadRequest)
		return
	}
	if !d.adminMu.TryLock() {
		writeJSON(w, map[string]any{"ok": false, "error": "正在等待本机确认"})
		return
	}
	defer d.adminMu.Unlock()
	if err := d.startAdminRestart(); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// The old instance remains available until the elevated copy confirms.
	writeJSON(w, map[string]any{"ok": true})
}

func (d *daemonController) startAdminRestart() error {
	if d.customConfig {
		return errors.New("正在使用自定义配置，请退出后使用原启动参数以管理员身份运行")
	}
	if winapi.IsCurrentProcessElevated() {
		return errors.New("本机已使用管理员权限运行")
	}
	if !d.srv.ConfigStore().Get().AllowControl {
		return errors.New("请先允许远端操控键鼠")
	}
	progress, _ := d.upd.Status()
	switch progress.Stage {
	case "checking", "downloading", "verifying", "applying", "restarting":
		return errors.New("AirPane 正在更新，请稍后重试")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return winapi.ShellExecuteRunAs(exe, fmt.Sprintf("--admin-restart=%d", os.Getpid()), false)
}

// The elevated process asks before replacing the old one, even on computers
// where Windows policy suppresses the standard UAC consent dialog.
func ConfirmAdminRestart(pid int) bool {
	if !winapi.IsCurrentProcessElevated() || !updater.SameAppProcess(pid) {
		winapi.AdminRestartNotice("请用当前 Windows 账户确认管理员权限。原来的 AirPane 将继续运行。")
		return false
	}
	guard, first, err := winapi.AcquireSingleInstance("Local\\AirPaneAdminConfirmation")
	if err != nil || !first {
		return false
	}
	defer guard.Release()
	if !winapi.ApproveAdminRestart() {
		return false
	}
	if !updater.SameAppProcess(pid) || !QuitOldDaemon(pid) {
		winapi.AdminRestartNotice("无法确认原来的 AirPane 实例。请在托盘中彻底退出后，右键以管理员身份运行。")
		return false
	}
	return true
}
