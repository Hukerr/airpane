//go:build windows

package mesh

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"airpane/internal/winapi"
)

const (
	supervisorMutexPrefix = "Local\\AirPaneEasyTierSup_"
	firewallRuleName      = "AirPane EasyTier"
)

func runDirForBase(baseDir string) string {
	return filepath.Join(baseDir, "easytier-run")
}

func installDirForBase(baseDir string) string {
	return filepath.Join(baseDir, "easytier")
}

func runtimeSpecPath(runDir string) string {
	return filepath.Join(runDir, "runtime.json")
}

func stopReqPath(runDir string) string {
	return filepath.Join(runDir, "stop.req")
}

func supervisorPIDPath(runDir string) string {
	return filepath.Join(runDir, "supervisor.pid")
}

func coreLogPath(runDir string) string {
	return filepath.Join(runDir, "easytier.log")
}

func supervisorErrPath(runDir string) string {
	return filepath.Join(runDir, "supervisor.err")
}

func sanitizeHostname(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "AirPane-PC"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 48 {
			break
		}
	}
	if b.Len() == 0 {
		return "AirPane-PC"
	}
	return b.String()
}

func validateRuntimeSpec(spec runtimeSpec) (runtimeSpec, error) {
	spec.NetworkName = strings.TrimSpace(spec.NetworkName)
	spec.NetworkSecret = strings.TrimSpace(spec.NetworkSecret)
	spec.Hostname = sanitizeHostname(spec.Hostname)
	spec.CustomIPv4 = strings.TrimSpace(spec.CustomIPv4)
	spec.RPCPortal = strings.TrimSpace(spec.RPCPortal)
	spec.DevName = strings.TrimSpace(spec.DevName)
	spec.StopNonce = strings.TrimSpace(spec.StopNonce)
	spec.Peers = CleanPeerList(spec.Peers)

	if err := ValidateConfig(Config{
		NetworkName:   spec.NetworkName,
		NetworkSecret: spec.NetworkSecret,
		CustomIPv4:    spec.CustomIPv4,
		Peers:         spec.Peers,
	}); err != nil {
		return spec, err
	}
	if !isValidLoopbackAddr(spec.RPCPortal) {
		spec.RPCPortal = DefaultRPCPortal
	}
	if spec.ListenPort != 0 && (spec.ListenPort < 1024 || spec.ListenPort > 65535) {
		spec.ListenPort = DefaultListenPort
	}
	if !devNameRe.MatchString(spec.DevName) {
		spec.DevName = DefaultDevName
	}
	return spec, nil
}

func canBindTCP4(addr string) bool {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func canBindTCPAndUDP(port int) bool {
	if port < 1024 || port > 65535 {
		return false
	}
	addr := fmt.Sprintf("0.0.0.0:%d", port)
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return false
	}
	defer ln.Close()
	pc, err := net.ListenPacket("udp4", addr)
	if err != nil {
		return false
	}
	_ = pc.Close()
	return true
}

// pickAvailableListenPort returns preferred if both tcp4 and udp4 can bind on it,
// otherwise transparently skips Windows Hyper-V/WSL2 excluded port ranges (WSAEACCES 10013)
// and busy ports (WSAEADDRINUSE 10048) to select a guaranteed-bindable port.
// Returns 0 as a last resort so easytier-core delegates ephemeral port selection to the OS.
func pickAvailableListenPort(preferred int) int {
	candidates := []int{preferred, DefaultListenPort, 19488, 21018, 31018, 39488, 41018, 45488}
	seen := make(map[int]bool, len(candidates))
	for _, p := range candidates {
		if p < 1024 || p > 65535 || seen[p] {
			continue
		}
		seen[p] = true
		if canBindTCPAndUDP(p) {
			return p
		}
	}
	for i := 0; i < 24; i++ {
		ln, err := net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			break
		}
		p := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		if p >= 1024 && canBindTCPAndUDP(p) {
			return p
		}
	}
	return 0
}

// pickAvailableRPCPortal returns preferred (127.0.0.1:<port>) if bindable,
// otherwise picks a free loopback port outside Windows excluded port ranges.
func pickAvailableRPCPortal(preferred string) string {
	candidates := []string{
		strings.TrimSpace(preferred),
		DefaultRPCPortal,
		"127.0.0.1:15908",
		"127.0.0.1:19588",
		"127.0.0.1:25898",
		"127.0.0.1:29588",
	}
	seen := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		if !isValidLoopbackAddr(c) || seen[c] {
			continue
		}
		seen[c] = true
		if canBindTCP4(c) {
			return c
		}
	}
	if ln, err := net.Listen("tcp4", "127.0.0.1:0"); err == nil {
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}
	return DefaultRPCPortal
}

// buildCoreCommand constructs the hidden easytier-core.exe process invocation.
// Network credentials are injected strictly via ET_NETWORK_NAME / ET_NETWORK_SECRET environment
// variables so secrets never appear in Windows process command lines.
func buildCoreCommand(coreExe string, spec runtimeSpec) *exec.Cmd {
	args := []string{
		"--hostname", spec.Hostname,
		"--dev-name", spec.DevName,
		"--rpc-portal", spec.RPCPortal,
		// List UDP before TCP and default to UDP so real-time WebRTC media avoids
		// UDP-over-TCP head-of-line blocking and multi-second send-buffer bloat;
		// keep TCP listener as fallback for UDP-restricted networks.
		"-l", fmt.Sprintf("udp://0.0.0.0:%d", spec.ListenPort),
		"-l", fmt.Sprintf("tcp://0.0.0.0:%d", spec.ListenPort),
	}
	if spec.CustomIPv4 != "" {
		args = append(args, "-i", spec.CustomIPv4)
	} else {
		args = append(args, "-d")
	}
	for _, p := range spec.Peers {
		args = append(args, "-p", p)
	}
	args = append(args, "--default-protocol", "udp", "--latency-first", "--multi-thread")

	cmd := exec.Command(coreExe, args...)
	cmd.Dir = filepath.Dir(coreExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW

	// Strip any inherited ET_* overrides before injecting validated credentials.
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(kv), "ET_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"ET_NETWORK_NAME="+spec.NetworkName,
		"ET_NETWORK_SECRET="+spec.NetworkSecret,
		"NO_COLOR=1",
	)
	cmd.Env = env
	return cmd
}

func ensureEasyTierFirewallRule(coreExe string) {
	if coreExe == "" {
		return
	}
	del := exec.Command("netsh.exe", "advfirewall", "firewall", "delete", "rule", "name="+firewallRuleName)
	del.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	_ = del.Run()

	add := exec.Command("netsh.exe", "advfirewall", "firewall", "add", "rule",
		"name="+firewallRuleName, "dir=in", "action=allow", "program="+coreExe, "profile=any")
	add.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	_ = add.Run()
}

func readTailLog(path string, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	if st.Size() > maxBytes {
		_, _ = f.Seek(st.Size()-maxBytes, 0)
	}
	buf := make([]byte, min(st.Size(), maxBytes))
	n, _ := f.Read(buf)
	txt := strings.TrimSpace(string(bytes.ToValidUTF8(buf[:n], []byte("?"))))
	lines := strings.Split(strings.ReplaceAll(txt, "\r\n", "\n"), "\n")
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// isRPCPortalListening checks whether easytier-core's local RPC portal is accepting TCP connections.
func isRPCPortalListening(portal string) bool {
	if !isValidLoopbackAddr(portal) {
		return false
	}
	c, err := net.DialTimeout("tcp4", portal, 180*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// RunSupervisor runs inside the UAC-elevated AirPane.exe helper role (--easytier-supervisor).
// It validates runtime.json, adds an inbound Windows Firewall rule for easytier-core.exe,
// binds easytier-core.exe to a KILL_ON_JOB_CLOSE Job Object, and shuts it down cleanly
// whenever stop.req matches StopNonce OR when parentPID exits (no second UAC needed to stop!).
func RunSupervisor(baseDir string, parentPID int) error {
	cleanBase := filepath.Clean(strings.TrimSpace(baseDir))
	if cleanBase == "" || !filepath.IsAbs(cleanBase) {
		return fmt.Errorf("无效的 EasyTier 数据目录")
	}
	installDir := installDirForBase(cleanBase)
	runDir := runDirForBase(cleanBase)
	_ = os.MkdirAll(runDir, 0o755)
	_ = os.Remove(supervisorErrPath(runDir))

	writeErr := func(err error) error {
		if err != nil {
			_ = os.WriteFile(supervisorErrPath(runDir), []byte(err.Error()+"\n"), 0o644)
		}
		return err
	}

	guard, acquired, _ := winapi.AcquireSingleInstance(supervisorMutexPrefix + winapi.SanitizeMutexKey(cleanBase))
	if !acquired {
		// Another supervisor for this baseDir is already alive — wait briefly in case it's stopping.
		for i := 0; i < 15; i++ {
			time.Sleep(150 * time.Millisecond)
			guard, acquired, _ = winapi.AcquireSingleInstance(supervisorMutexPrefix + winapi.SanitizeMutexKey(cleanBase))
			if acquired {
				break
			}
		}
		if !acquired {
			return writeErr(fmt.Errorf("EasyTier 组网进程已在运行中"))
		}
	}
	defer guard.Release()

	coreExe := filepath.Join(installDir, "easytier-core.exe")
	if !hasPEMagic(coreExe) {
		return writeErr(fmt.Errorf("未找到有效的 easytier-core.exe（请重新下载或导入 EasyTier 压缩包）"))
	}

	rawSpec, err := os.ReadFile(runtimeSpecPath(runDir))
	if err != nil {
		return writeErr(fmt.Errorf("读取 EasyTier 运行配置失败: %w", err))
	}
	var spec runtimeSpec
	if err := json.Unmarshal(rawSpec, &spec); err != nil {
		return writeErr(fmt.Errorf("解析 EasyTier 运行配置失败: %w", err))
	}
	spec, err = validateRuntimeSpec(spec)
	if err != nil {
		return writeErr(err)
	}
	// Re-verify bindability inside elevated helper (guards against Hyper-V/WSL2 excluded ports & race).
	if spec.ListenPort > 0 && !canBindTCPAndUDP(spec.ListenPort) {
		spec.ListenPort = pickAvailableListenPort(spec.ListenPort)
	}

	_ = os.Remove(stopReqPath(runDir))
	_ = os.WriteFile(supervisorPIDPath(runDir), []byte(strconv.Itoa(os.Getpid())), 0o644)
	defer os.Remove(supervisorPIDPath(runDir))

	ensureEasyTierFirewallRule(coreExe)

	logFile, err := os.OpenFile(coreLogPath(runDir), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return writeErr(fmt.Errorf("创建 EasyTier 日志文件失败: %w", err))
	}
	defer logFile.Close()

	job := winapi.NewKillOnCloseJob()
	if job != nil {
		defer job.Close()
	}

	cmd := buildCoreCommand(coreExe, spec)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		return writeErr(fmt.Errorf("启动 easytier-core.exe 失败: %w", err))
	}
	if job != nil {
		job.AssignPID(cmd.Process.Pid)
	}

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- cmd.Wait()
	}()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	stopPath := stopReqPath(runDir)
	for {
		select {
		case waitErr := <-doneCh:
			if waitErr != nil {
				return writeErr(fmt.Errorf("easytier-core 异常退出: %v", waitErr))
			}
			return nil
		case <-ticker.C:
			shouldStop := false
			if parentPID > 0 && !winapi.IsProcessAlive(parentPID) {
				shouldStop = true
			}
			if !shouldStop {
				if rawStop, rErr := os.ReadFile(stopPath); rErr == nil {
					got := strings.TrimSpace(string(rawStop))
					if spec.StopNonce == "" || got == spec.StopNonce {
						shouldStop = true
					}
				}
			}
			if shouldStop {
				_ = os.Remove(stopPath)
				_ = cmd.Process.Kill()
				select {
				case <-doneCh:
				case <-time.After(2 * time.Second):
				}
				return nil
			}
		}
	}
}
