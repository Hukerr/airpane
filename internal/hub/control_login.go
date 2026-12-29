//go:build windows

package hub

import (
	"encoding/json"
	"errors"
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

// A managed restart will rebind the saved ports. Never authorize a guessed
// port on machines using temporary listeners or custom launch options.
func (d *daemonController) controlSetupAvailable() bool {
	if d.customConfig || !winapi.SupportsControlLogin() {
		return false
	}
	c := d.srv.ConfigStore().Get()
	return c.AllowControl && d.srv.LANPorts() == (winapi.LANPorts{
		TCP: c.Port, Discovery: c.DiscoverPort, Media: protocol.DefaultWebRTCUDPPort,
	})
}

// The authenticated dashboard can request a choice, never supply a path,
// account, command, or task. A second, native local confirmation is required.
func (d *daemonController) configureLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enable  *bool   `json:"enable"`
		Confirm bool    `json:"confirm"`
		Network *string `json:"network_token"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req) != nil || req.Enable == nil || !req.Confirm ||
		(req.Network != nil && (!*req.Enable || !winapi.ValidControlNetwork(*req.Network))) {
		http.Error(w, "请在本机确认要切换的选项", http.StatusBadRequest)
		return
	}
	fail := func(msg string) { writeJSON(w, map[string]any{"ok": false, "error": msg}) }
	if !d.adminMu.TryLock() {
		fail("正在等待本机确认")
		return
	}
	defer d.adminMu.Unlock()
	if !d.networkMu.TryLock() {
		fail("正在配置本机网络，请稍后重试")
		return
	}
	defer d.networkMu.Unlock()
	if d.customConfig {
		fail("使用指定端口或配置文件时无法切换，请按默认方式打开 AirPane")
		return
	}
	enable := *req.Enable
	if enable && !d.srv.ConfigStore().Get().AllowControl {
		fail("请先允许远端操控键鼠")
		return
	}
	var network string
	if req.Network != nil {
		if !d.controlSetupAvailable() {
			fail("当前账户或监听端口不支持完整控制，请选择普通连接")
			return
		}
		if len(d.listOutgoing()) != 0 {
			fail("请先结束正在进行的远程连接")
			return
		}
		network = *req.Network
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
	err := requestControlSetup(enable, network, winapi.ApprovedLAN, winapi.RequestControlLogin)
	if err != nil {
		d.srv.EndLoginChange()
		d.srv.InvalidateTaskCache()
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "changed": errors.Is(err, winapi.ErrNetworkChanged)})
		return
	}
	// Only the owner writes the local configuration. The replacement waits
	// for our exit and cannot accept a connection before loading this grant.
	if err := d.srv.ConfigStore().RememberControlChoice(network); err != nil && network != "" {
		winapi.AdminRestartNotice("完整控制已启用，但当前网络未保存。重启后请重新检查网络。")
	}
	writeJSON(w, map[string]any{"ok": true})
	d.triggerQuit()
}

// Ignore stale UI choices before asking Windows for consent. The elevated
// process re-resolves this same ID for its prompt and firewall transaction.
func requestControlSetup(enable bool, token string, lookup func(string) (winapi.LANProfile, error), request func(bool, string) error) error {
	if token != "" {
		if !enable || !winapi.ValidControlNetwork(token) {
			return winapi.ErrNetworkChanged
		}
		live, err := lookup(token)
		if err != nil {
			return err
		}
		if live.Token != token {
			return winapi.ErrNetworkChanged
		}
	}
	return request(enable, token)
}

// The brief installer exits before the regular single-instance tray takes
// over. There is no background helper, polling loop or additional socket.
func ConfigureControlLogin(mode string, owner int, network string) (bool, error) {
	if (mode != "on" && mode != "off") || (network != "" && (mode != "on" || !winapi.ValidControlNetwork(network))) ||
		!winapi.IsCurrentProcessElevated() || !updater.SameAppProcess(owner) {
		return false, errors.New("请用当前已登录的 Windows 管理员账户，在这台电脑上确认")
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
	var selected winapi.LANProfile
	if network != "" {
		selected, err = winapi.ApprovedLAN(network)
		if err != nil {
			return false, err
		}
	}
	if !winapi.ApproveControlLogin(enable, selected) {
		return false, nil
	}
	if !updater.SameAppProcess(owner) {
		return false, errors.New("原来的 AirPane 已退出，请重新打开 AirPane")
	}
	// Wi-Fi can also change while the native confirmation is visible.
	// Recheck before installing files or creating a login task.
	if network != "" {
		if _, err := winapi.ApprovedLAN(network); err != nil {
			return false, err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	dest := exe
	var token string
	var ports winapi.LANPorts
	if enable {
		// Read as the ordinary user before any side effects. Revalidate
		// after registration before opening the approved network.
		token, ports, err = host.SavedLANGrant()
		if err != nil {
			return false, err
		}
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
		// Explicit setup authorizes exactly the selected adapter. A legacy
		// settings-only request may only carry an existing complete grant.
		if err := verifyControlGrant(token, ports, host.SavedLANGrant); err != nil {
			return err
		}
		if network != "" {
			if err := ports.AllowManagedNetwork(network); err != nil {
				return err
			}
		} else if err := ports.CopyApprovedAccess(token); err != nil {
			return err
		}
		return winapi.ReplaceOrdinaryLogin(updater.IsOlderAirPaneLogin, start)
	}
	err = switchLogin(enable, winapi.RegisterHostLogin, winapi.RemoveHostLogin, activate, start)
	return err == nil, err
}

func verifyControlGrant(token string, ports winapi.LANPorts, read func() (string, winapi.LANPorts, error)) error {
	saved, current, err := read()
	if err != nil {
		return err
	}
	if current != ports || saved != token {
		return winapi.ErrControlChanged
	}
	return nil
}

// Removing an elevated login is final even if the ordinary restart fails.
// A failed opt-in must never leave a newly created login behind.
func switchLogin(enable bool, register, remove, activate, ordinary func() error) error {
	if !enable {
		if err := remove(); err != nil {
			return err
		}
		if err := ordinary(); err != nil {
			return errors.Join(winapi.ErrControlRestart, err)
		}
		return nil
	}
	if err := register(); err != nil {
		return err
	}
	if err := activate(); err != nil {
		if rollback := remove(); rollback != nil {
			return errors.Join(winapi.ErrControlRollback, err, rollback)
		}
		return err
	}
	return nil
}
