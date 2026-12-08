//go:build windows

package mesh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"airpane/internal/discovery"
	"airpane/internal/protocol"
	"airpane/internal/updater"
	"airpane/internal/winapi"
)

// Manager owns the lifecycle of AirPane's on-demand EasyTier mesh VPN engine:
// official GitHub Release download (with SHA-256 verification), offline ZIP import,
// safe direct or UAC-elevated supervision, and live peer/virtual-IP status reporting.
type Manager struct {
	baseDir    string
	installDir string
	runDir     string
	cfgPath    string
	latestURL    string
	listURL      string
	latestWebURL string
	atomURL      string
	expandedBase string
	webBase      string

	metaCli  *http.Client
	dlCli    *http.Client
	childJob *winapi.ProcessJob

	onChange func()

	mu              sync.RWMutex
	cfg             Config
	stage           string
	percent         int
	downloadedBytes int64
	totalBytes      int64
	speedBps        float64
	message         string
	lastErr         string
	busyDownload    bool
	cancelDownload  context.CancelFunc

	directCmd *exec.Cmd
	directLog *os.File
	stopNonce string
	startedAt time.Time

	statusCacheMu   sync.Mutex
	cachedAt        time.Time
	cachedRunning   bool
	cachedVIP       string
	cachedPeers     []PeerStatus
	cachedConnUp    int
	cachedConnTotal int
	cachedTaskAt    time.Time
	cachedTaskValue bool
	cachedProxyAt   time.Time
	cachedProxyOn   bool
	cachedProxyName string
}

// NewManager creates an EasyTier Manager backed by %APPDATA%\AirPane (when baseDir is empty).
func NewManager(baseDir string, childJob *winapi.ProcessJob, onChange func()) *Manager {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = DefaultBaseDir()
	}
	absBase, err := filepath.Abs(baseDir)
	if err == nil {
		baseDir = absBase
	}
	cfgPath := filepath.Join(baseDir, "mesh.json")
	installDir := installDirForBase(baseDir)
	runDir := runDirForBase(baseDir)
	rawCfgBytes, rawReadErr := os.ReadFile(cfgPath)
	cfg := LoadConfig(cfgPath)
	if rawReadErr == nil && (strings.Contains(strings.ToLower(string(rawCfgBytes)), "public.easytier.top") ||
		strings.Contains(strings.ToLower(string(rawCfgBytes)), "public.easytier.cn")) {
		// Transparently migrate legacy mesh.json away from the retired official NXDOMAIN node.
		_ = SaveConfig(cfgPath, cfg)
	}

	if cfg.Version == "" {
		if vb, err := os.ReadFile(filepath.Join(installDir, "version.txt")); err == nil {
			cfg.Version = strings.TrimSpace(string(vb))
		}
	}

	netTr := winapi.NewInternetTransport()
	return &Manager{
		baseDir:    baseDir,
		installDir: installDir,
		runDir:     runDir,
		cfgPath:    cfgPath,
		latestURL:    EasyTierLatestAPI,
		listURL:      EasyTierRelListAPI,
		latestWebURL: EasyTierLatestWeb,
		atomURL:      EasyTierRelAtom,
		expandedBase: EasyTierExpandedBase,
		webBase:      updater.GitHubWebBase,
		metaCli:    &http.Client{Timeout: 12 * time.Second, Transport: netTr},
		dlCli:      &http.Client{Timeout: 0, Transport: netTr},
		childJob:   childJob,
		onChange:   onChange,
		cfg:        cfg,
		stage:      "idle",
		message:    "未开启",
	}
}

func (m *Manager) coreExePath() string {
	return filepath.Join(m.installDir, "easytier-core.exe")
}

func (m *Manager) cliExePath() string {
	return filepath.Join(m.installDir, "easytier-cli.exe")
}

// IsInstalled reports whether both easytier-core.exe and easytier-cli.exe exist in installDir.
func (m *Manager) IsInstalled() bool {
	return hasPEMagic(m.coreExePath()) && hasPEMagic(m.cliExePath())
}

// InstallDir returns the directory where EasyTier binaries are stored.
func (m *Manager) InstallDir() string {
	return m.installDir
}

func (m *Manager) notifyChanged() {
	if m.onChange != nil {
		go m.onChange()
	}
}

func (m *Manager) invalidateLiveCache() {
	m.statusCacheMu.Lock()
	m.cachedAt = time.Time{}
	m.statusCacheMu.Unlock()
}

func (m *Manager) setProgress(stage string, pct int, dl, total int64, speed float64, msg, errStr string) {
	m.mu.Lock()
	m.stage = stage
	m.percent = pct
	m.downloadedBytes = dl
	m.totalBytes = total
	m.speedBps = speed
	m.message = msg
	m.lastErr = errStr
	m.mu.Unlock()
}

// ensureCredentials populates a fresh random network name & secret if none are configured yet.
func (m *Manager) ensureCredentialsLocked() {
	if m.cfg.NetworkName == "" || m.cfg.NetworkSecret == "" {
		m.cfg.NetworkName, m.cfg.NetworkSecret = GenerateCredentials()
		m.cfg = NormalizeConfig(m.cfg)
		_ = SaveConfig(m.cfgPath, m.cfg)
	}
}

// MaybeAutoStart starts EasyTier quietly on daemon startup when AutoStart + Enabled are set.
// If the daemon is already elevated (e.g. via AirPane's high-privilege scheduled task),
// it connects silently with zero UAC popup; otherwise it marks stage "needs_auth" politely.
func (m *Manager) MaybeAutoStart() {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	if !cfg.Enabled || !cfg.AutoStart || !m.IsInstalled() {
		return
	}
	if cfg.NetworkName == "" || cfg.NetworkSecret == "" {
		return
	}
	if winapi.IsCurrentProcessElevated() {
		go func() {
			if err := m.Start(); err != nil {
				m.setProgress("error", 0, 0, 0, 0, "自动启动跨网组网失败", err.Error())
			}
		}()
		return
	}
	// Do not ambush the user with an unexpected UAC popup on non-elevated launch.
	m.setProgress("needs_auth", 0, 0, 0, 0, "已绑定跨网设备，点击「一键连回」即可自动上线（在「设置 → 常规」开启开机自动启动后可免弹窗静默连回）", "")
}

// CancelDownload aborts an active EasyTier release download.
func (m *Manager) CancelDownload() {
	m.mu.Lock()
	c := m.cancelDownload
	m.mu.Unlock()
	if c != nil {
		c()
	}
}

// StartDownload fetches the latest official EasyTier Windows x86_64 ZIP from GitHub Releases
// in the background, verifies SHA-256 digest when provided, extracts safely, and optionally
// launches EasyTier right after extraction completes.
func (m *Manager) StartDownload(autoStart bool) error {
	m.mu.Lock()
	if m.busyDownload {
		m.mu.Unlock()
		return fmt.Errorf("正在下载 EasyTier 组件，请稍候")
	}
	if autoStart {
		m.ensureCredentialsLocked()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.busyDownload = true
	m.cancelDownload = cancel
	m.stage = "checking"
	m.percent = 0
	m.downloadedBytes = 0
	m.totalBytes = 0
	m.speedBps = 0
	m.message = "正在连接 GitHub 获取 EasyTier 最新官方版本..."
	m.lastErr = ""
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.busyDownload = false
			m.cancelDownload = nil
			m.mu.Unlock()
			cancel()
		}()

		rel, asset, err := m.fetchLatestRelease(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				m.setProgress("idle", 0, 0, 0, 0, "已取消下载", "")
				return
			}
			m.setProgress("error", 0, 0, 0, 0, "获取 EasyTier 版本失败（也可手动下载官方 zip 后点「导入本地 zip 包」）", err.Error())
			return
		}

		tmpDir := filepath.Join(os.TempDir(), "AirPane")
		_ = os.MkdirAll(tmpDir, 0o755)
		tmpZip := filepath.Join(tmpDir, fmt.Sprintf("easytier-%d.zip.tmp", time.Now().UnixNano()))
		defer os.Remove(tmpZip)

		m.setProgress("downloading", 0, 0, asset.Size, 0,
			fmt.Sprintf("正在下载 EasyTier %s（约 %.1f MB）...", rel.TagName, float64(asset.Size)/(1024*1024)), "")

		gotHash, err := m.downloadFile(ctx, asset.BrowserDownloadURL, tmpZip, asset.Size, rel.TagName)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				m.setProgress("idle", 0, 0, 0, 0, "已取消下载", "")
				return
			}
			m.setProgress("error", 0, 0, 0, 0, "下载 EasyTier 失败（如果访问 GitHub 较慢，可点「导入本地 zip 包」）", err.Error())
			return
		}

		wantHash := parseSHA256Digest(asset.Digest)
		if wantHash != "" {
			m.setProgress("verifying", 96, asset.Size, asset.Size, 0, "正在校验文件 SHA-256 完整性...", "")
			if !strings.EqualFold(gotHash, wantHash) {
				m.setProgress("error", 0, 0, 0, 0, "SHA-256 校验未通过，已自动丢弃损坏文件", fmt.Sprintf("期望 %s，实际 %s", wantHash[:12], gotHash[:12]))
				return
			}
		}

		m.setProgress("extracting", 98, asset.Size, asset.Size, 0, "正在安全解压 EasyTier 组件...", "")
		wasRunning := m.isProcessRunning()
		if wasRunning {
			_ = m.stopInternal(false)
		}

		ver, err := ExtractEasyTierZip(tmpZip, m.installDir, rel.TagName)
		if err != nil {
			m.setProgress("error", 0, 0, 0, 0, "解压 EasyTier 组件失败", err.Error())
			return
		}
		if ver == "" {
			ver = rel.TagName
		}

		m.mu.Lock()
		m.cfg.Version = ver
		_ = SaveConfig(m.cfgPath, m.cfg)
		m.mu.Unlock()

		if autoStart || wasRunning {
			if err := m.startInternal(); err != nil {
				if strings.Contains(err.Error(), "UAC") || strings.Contains(err.Error(), "取消") {
					m.setProgress("needs_auth", 100, asset.Size, asset.Size, 0,
						fmt.Sprintf("EasyTier %s 已下载就绪，点击「一键开启」并允许管理员授权即可连接", ver), "")
					return
				}
				m.setProgress("error", 0, 0, 0, 0, "EasyTier 已安装，但启动失败", err.Error())
				return
			}
			return
		}

		m.setProgress("idle", 100, asset.Size, asset.Size, 0, fmt.Sprintf("EasyTier %s 已就绪", ver), "")
	}()

	return nil
}

func (m *Manager) fetchLatestRelease(ctx context.Context) (ghRelease, ghAsset, error) {
	tryFetch := func(u string, listMode bool) (ghRelease, ghAsset, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return ghRelease{}, ghAsset{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "AirPane/"+protocol.Version)
		resp, err := m.metaCli.Do(req)
		if err != nil {
			return ghRelease{}, ghAsset{}, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return ghRelease{}, ghAsset{}, updater.NewGitHubAPIError(resp.StatusCode, resp.Header, body)
		}
		if !listMode {
			var rel ghRelease
			if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
				return ghRelease{}, ghAsset{}, err
			}
			if a := MatchWindowsAsset(rel.Assets); a != nil {
				return rel, *a, nil
			}
			return ghRelease{}, ghAsset{}, fmt.Errorf("最新发版未包含 Windows x86_64 压缩包")
		}
		var rels []ghRelease
		if err := json.NewDecoder(resp.Body).Decode(&rels); err != nil {
			return ghRelease{}, ghAsset{}, err
		}
		for _, rel := range rels {
			if rel.Draft {
				continue
			}
			if a := MatchWindowsAsset(rel.Assets); a != nil {
				return rel, *a, nil
			}
		}
		return ghRelease{}, ghAsset{}, fmt.Errorf("未找到可用的 EasyTier Windows x86_64 压缩包")
	}

	rel, asset, err := tryFetch(m.latestURL, false)
	if err == nil {
		return rel, asset, nil
	}
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return ghRelease{}, ghAsset{}, err
	}
	rel, asset, listErr := tryFetch(m.listURL, true)
	if listErr == nil {
		return rel, asset, nil
	}
	if errors.Is(listErr, context.Canceled) || ctx.Err() != nil {
		return ghRelease{}, ghAsset{}, listErr
	}
	if !m.webFallbackEnabled() {
		return ghRelease{}, ghAsset{}, listErr
	}
	rel, asset, webErr := m.fetchLatestReleaseViaWeb(ctx)
	if webErr == nil {
		return rel, asset, nil
	}
	if errors.Is(webErr, context.Canceled) || ctx.Err() != nil {
		return ghRelease{}, ghAsset{}, webErr
	}
	return ghRelease{}, ghAsset{}, updater.FormatFallbackCheckError(listErr, webErr, "点「导入本地 zip 包」")
}

func (m *Manager) webFallbackEnabled() bool {
	if strings.TrimSpace(m.expandedBase) == "" {
		return false
	}
	defaultAPI := m.latestURL == EasyTierLatestAPI || m.listURL == EasyTierRelListAPI
	customWeb := m.latestWebURL != EasyTierLatestWeb || m.atomURL != EasyTierRelAtom
	return defaultAPI || customWeb
}

func (m *Manager) fetchLatestReleaseViaWeb(ctx context.Context) (ghRelease, ghAsset, error) {
	ua := "AirPane/" + protocol.Version
	var tags []string
	seen := make(map[string]struct{})
	addTag := func(tag string) {
		t := strings.TrimSpace(tag)
		if t == "" || strings.EqualFold(t, "nightly") {
			return
		}
		key := strings.ToLower(t)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		tags = append(tags, t)
	}

	var lastErr error
	if strings.TrimSpace(m.latestWebURL) != "" {
		if tag, err := updater.ResolveLatestReleaseTag(ctx, m.metaCli, m.latestWebURL, ua); err == nil {
			addTag(tag)
		} else if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return ghRelease{}, ghAsset{}, err
		} else {
			lastErr = err
		}
	}
	if len(tags) == 0 && strings.TrimSpace(m.atomURL) != "" {
		entries, err := updater.FetchWebReleasesAtom(ctx, m.metaCli, m.atomURL, ua)
		if err != nil {
			return ghRelease{}, ghAsset{}, err
		}
		for _, e := range entries {
			addTag(e.TagName)
			if len(tags) >= 4 {
				break
			}
		}
	}
	if len(tags) == 0 {
		if lastErr != nil {
			return ghRelease{}, ghAsset{}, lastErr
		}
		return ghRelease{}, ghAsset{}, fmt.Errorf("未找到可用的 EasyTier 稳定版本")
	}

	for _, tag := range tags {
		webAssets, err := updater.FetchWebExpandedAssets(ctx, m.metaCli, m.expandedBase, m.webBase, tag, ua)
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return ghRelease{}, ghAsset{}, err
			}
			lastErr = err
			continue
		}
		assets := make([]ghAsset, 0, len(webAssets))
		for _, wa := range webAssets {
			assets = append(assets, ghAsset{
				Name:               wa.Name,
				Size:               wa.Size,
				Digest:             wa.Digest,
				BrowserDownloadURL: wa.DownloadURL,
			})
		}
		if a := MatchWindowsAsset(assets); a != nil {
			return ghRelease{TagName: tag, Assets: assets}, *a, nil
		}
	}
	if lastErr != nil {
		return ghRelease{}, ghAsset{}, lastErr
	}
	return ghRelease{}, ghAsset{}, fmt.Errorf("未找到可用的 EasyTier Windows x86_64 压缩包")
}

func (m *Manager) downloadFile(ctx context.Context, rawURL, dstPath string, expectedSize int64, tagName string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "AirPane/"+protocol.Version)
	resp, err := m.dlCli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载返回 HTTP %d", resp.StatusCode)
	}
	total := expectedSize
	if resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()

	hasher := sha256.New()
	buf := make([]byte, 64*1024)
	var downloaded int64
	started := time.Now()
	lastTick := time.Time{}

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return "", wErr
			}
			_, _ = hasher.Write(buf[:n])
			downloaded += int64(n)
			now := time.Now()
			if lastTick.IsZero() || now.Sub(lastTick) >= 160*time.Millisecond {
				elapsed := now.Sub(started).Seconds()
				speed := 0.0
				if elapsed > 0.1 {
					speed = float64(downloaded) / elapsed
				}
				pct := 0
				if total > 0 {
					pct = int((downloaded * 95) / total)
					if pct > 95 {
						pct = 95
					}
				}
				msg := fmt.Sprintf("正在下载 EasyTier %s (%.1f / %.1f MB)...",
					tagName, float64(downloaded)/(1024*1024), float64(max(total, downloaded))/(1024*1024))
				m.setProgress("downloading", pct, downloaded, total, speed, msg, "")
				lastTick = now
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return "", rErr
		}
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// ImportZip installs EasyTier from a user-selected local official Windows .zip package.
func (m *Manager) ImportZip(zipPath string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(zipPath))
	if clean == "" || !strings.EqualFold(filepath.Ext(clean), ".zip") {
		return "", fmt.Errorf("请选择 .zip 格式的 EasyTier 官方 Windows 压缩包")
	}
	st, err := os.Stat(clean)
	if err != nil || st.IsDir() {
		return "", fmt.Errorf("找不到指定的压缩包文件")
	}

	m.mu.Lock()
	if m.busyDownload {
		m.mu.Unlock()
		return "", fmt.Errorf("正在下载 EasyTier，请先等待完成或取消")
	}
	m.busyDownload = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.busyDownload = false
		m.mu.Unlock()
	}()

	wasRunning := m.isProcessRunning()
	if wasRunning {
		_ = m.stopInternal(false)
	}

	m.setProgress("extracting", 60, 0, 0, 0, "正在导入并校验本地 EasyTier 压缩包...", "")
	ver, err := ExtractEasyTierZip(clean, m.installDir, "")
	if err != nil {
		m.setProgress("error", 0, 0, 0, 0, "导入失败", err.Error())
		return "", err
	}
	if ver == "" {
		ver = m.probeBinaryVersion()
		if ver != "" {
			_ = os.WriteFile(filepath.Join(m.installDir, "version.txt"), []byte(ver+"\n"), 0o644)
		}
	}
	if ver == "" {
		ver = "本地导入版"
	}

	m.mu.Lock()
	m.cfg.Version = ver
	m.ensureCredentialsLocked()
	_ = SaveConfig(m.cfgPath, m.cfg)
	m.mu.Unlock()

	m.setProgress("idle", 100, 0, 0, 0, fmt.Sprintf("已成功导入 EasyTier (%s)", ver), "")
	if wasRunning {
		_ = m.startInternal()
	}
	return ver, nil
}

func (m *Manager) probeBinaryVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.coreExePath(), "--version")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return SniffVersionFromFilename("v" + strings.TrimPrefix(strings.TrimSpace(string(out)), "easytier-core "))
}

// Start launches the managed easytier-core.exe process (auto-generating credentials if empty).
// When the AirPane daemon is already elevated, it spawns directly (zero UAC popup);
// otherwise it launches the UAC-elevated AirPane.exe --easytier-supervisor helper.
func (m *Manager) Start() error {
	m.mu.RLock()
	busy := m.busyDownload
	m.mu.RUnlock()
	if busy {
		return fmt.Errorf("正在下载或导入 EasyTier，请稍候")
	}
	return m.startInternal()
}

func (m *Manager) startInternal() error {
	if !m.IsInstalled() {
		return fmt.Errorf("尚未安装 EasyTier 组件")
	}

	m.mu.Lock()
	m.ensureCredentialsLocked()
	cfg := NormalizeConfig(m.cfg)
	if err := ValidateConfig(cfg); err != nil {
		m.mu.Unlock()
		return err
	}
	m.cfg = cfg
	m.cfg.Enabled = true
	if !m.cfg.AutoStartExplicit {
		m.cfg.AutoStart = true
	}
	_ = SaveConfig(m.cfgPath, m.cfg)
	m.mu.Unlock()

	if m.isProcessRunning() {
		m.invalidateLiveCache()
		m.setProgress("running", 100, 0, 0, 0, "跨网组网运行中", "")
		return nil
	}

	if err := os.MkdirAll(m.runDir, 0o755); err != nil {
		return err
	}

	// Automatically skip Windows Hyper-V/WSL2 excluded port ranges (WSAEACCES 10013) or busy ports.
	listenPort := pickAvailableListenPort(cfg.ListenPort)
	rpcPortal := pickAvailableRPCPortal(cfg.RPCPortal)
	if (listenPort > 0 && listenPort != cfg.ListenPort) || rpcPortal != cfg.RPCPortal {
		m.mu.Lock()
		if listenPort > 0 {
			m.cfg.ListenPort = listenPort
		}
		m.cfg.RPCPortal = rpcPortal
		cfg = m.cfg
		_ = SaveConfig(m.cfgPath, m.cfg)
		m.mu.Unlock()
	}

	hostName, _ := os.Hostname()
	nonce := randomToken(20)
	spec, err := validateRuntimeSpec(runtimeSpec{
		NetworkName:   cfg.NetworkName,
		NetworkSecret: cfg.NetworkSecret,
		Hostname:      hostName,
		Peers:         cfg.Peers,
		CustomIPv4:    cfg.CustomIPv4,
		RPCPortal:     rpcPortal,
		ListenPort:    listenPort,
		DevName:       cfg.DevName,
		StopNonce:     nonce,
	})
	if err != nil {
		return err
	}

	_ = os.Remove(stopReqPath(m.runDir))
	_ = os.Remove(supervisorErrPath(m.runDir))
	specBytes, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	tmpSpec := runtimeSpecPath(m.runDir) + ".tmp"
	if err := os.WriteFile(tmpSpec, specBytes, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpSpec, runtimeSpecPath(m.runDir)); err != nil {
		return err
	}

	m.mu.Lock()
	m.stopNonce = nonce
	m.startedAt = time.Now()
	m.mu.Unlock()

	if winapi.IsCurrentProcessElevated() {
		m.setProgress("starting", 100, 0, 0, 0, "正在后台启动跨网组网...", "")
		if err := m.startDirectElevated(spec); err != nil {
			m.setProgress("error", 0, 0, 0, 0, "启动跨网组网失败", err.Error())
			return err
		}
	} else {
		m.setProgress("starting", 100, 0, 0, 0, "请在弹出的 Windows 权限窗口点「是」以创建虚拟网卡...", "")
		exePath, err := os.Executable()
		if err != nil {
			return err
		}
		params := fmt.Sprintf("--easytier-supervisor --easytier-dir=%s --easytier-parent=%d",
			syscall.EscapeArg(m.baseDir), os.Getpid())
		if err := winapi.ShellExecuteRunAs(exePath, params, false); err != nil {
			if strings.Contains(err.Error(), "UAC") || strings.Contains(err.Error(), "取消") {
				m.setProgress("needs_auth", 0, 0, 0, 0, "已取消管理员授权，点击「一键开启」可重新启动", "")
			} else {
				m.setProgress("error", 0, 0, 0, 0, "拉起提权组网进程失败", err.Error())
			}
			return err
		}
	}

	// Wait briefly for easytier-core RPC portal or early exit error so UI feedback is immediate.
	deadline := time.Now().Add(4500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if eb, err := os.ReadFile(supervisorErrPath(m.runDir)); err == nil {
			msg := strings.TrimSpace(string(eb))
			if msg != "" {
				m.setProgress("error", 0, 0, 0, 0, "EasyTier 启动异常", msg)
				return errors.New(msg)
			}
		}
		if isRPCPortalListening(spec.RPCPortal) {
			break
		}
		time.Sleep(180 * time.Millisecond)
	}

	m.invalidateLiveCache()
	if m.isProcessRunning() {
		m.setProgress("running", 100, 0, 0, 0, "跨网组网已启动，正在协商虚拟 IP 与节点...", "")
		m.notifyChanged()
		// Trigger one more delayed refresh after DHCP IP finishes assigning (~2.5s)
		go func() {
			time.Sleep(2500 * time.Millisecond)
			m.invalidateLiveCache()
			m.notifyChanged()
		}()
		return nil
	}

	tail := readTailLog(coreLogPath(m.runDir), 2048)
	errMsg := "EasyTier 进程未能成功保持运行，请检查是否被杀毒软件拦截或端口被占用"
	if tail != "" {
		errMsg = tail
	}
	m.setProgress("error", 0, 0, 0, 0, "跨网组网启动失败", errMsg)
	return errors.New(errMsg)
}

func (m *Manager) startDirectElevated(spec runtimeSpec) error {
	coreExe := m.coreExePath()
	ensureEasyTierFirewallRule(coreExe)

	logFile, err := os.OpenFile(coreLogPath(m.runDir), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cmd := buildCoreCommand(coreExe, spec)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	if m.childJob != nil {
		m.childJob.AssignPID(cmd.Process.Pid)
	}
	m.mu.Lock()
	m.directCmd = cmd
	m.directLog = logFile
	m.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		_ = logFile.Close()
		m.mu.Lock()
		if m.directCmd == cmd {
			m.directCmd = nil
			m.directLog = nil
			if m.cfg.Enabled && waitErr != nil && m.stage == "running" {
				m.stage = "error"
				m.message = "跨网组网进程已退出"
				m.lastErr = waitErr.Error()
			}
		}
		m.mu.Unlock()
		m.invalidateLiveCache()
		m.notifyChanged()
	}()
	return nil
}

// StartOrInstall is the single-button user entrypoint: downloads EasyTier first if missing,
// or starts it immediately if already installed.
func (m *Manager) StartOrInstall() (downloading bool, err error) {
	m.mu.RLock()
	busy := m.busyDownload
	m.mu.RUnlock()
	if busy {
		return true, nil
	}
	if !m.IsInstalled() {
		if err := m.StartDownload(true); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, m.Start()
}

// Stop terminates the managed EasyTier process cleanly (zero second UAC prompt) and persists Enabled=false.
func (m *Manager) Stop() error {
	return m.stopInternal(true)
}

// Shutdown stops EasyTier during AirPane daemon exit WITHOUT erasing the user's Enabled preference.
func (m *Manager) Shutdown() {
	m.CancelDownload()
	_ = m.stopInternal(false)
}

func (m *Manager) stopInternal(persistDisabled bool) error {
	m.mu.Lock()
	if persistDisabled {
		m.cfg.Enabled = false
		_ = SaveConfig(m.cfgPath, m.cfg)
	}
	dCmd := m.directCmd
	dLog := m.directLog
	nonce := m.stopNonce
	portal := m.cfg.RPCPortal
	m.mu.Unlock()

	if dCmd != nil && dCmd.Process != nil {
		_ = dCmd.Process.Kill()
		if dLog != nil {
			_ = dLog.Close()
		}
	}

	// Signal elevated supervisor (if running) to terminate easytier-core.exe immediately without UAC.
	if nonce == "" {
		if rawSpec, err := os.ReadFile(runtimeSpecPath(m.runDir)); err == nil {
			var spec runtimeSpec
			if json.Unmarshal(rawSpec, &spec) == nil {
				nonce = spec.StopNonce
			}
		}
	}
	if supAlive, supPID := m.supervisorPID(); supAlive {
		_ = os.MkdirAll(m.runDir, 0o755)
		_ = os.WriteFile(stopReqPath(m.runDir), []byte(nonce), 0o600)
		winapi.WaitForProcessExit(supPID, 3500*time.Millisecond)
	} else if isRPCPortalListening(portal) {
		_ = os.MkdirAll(m.runDir, 0o755)
		_ = os.WriteFile(stopReqPath(m.runDir), []byte(nonce), 0o600)
		deadline := time.Now().Add(2500 * time.Millisecond)
		for time.Now().Before(deadline) && isRPCPortalListening(portal) {
			time.Sleep(120 * time.Millisecond)
		}
	}
	_ = os.Remove(stopReqPath(m.runDir))

	m.invalidateLiveCache()
	if persistDisabled {
		m.setProgress("idle", 0, 0, 0, 0, "已停止跨网组网", "")
	}
	m.notifyChanged()
	return nil
}

func (m *Manager) supervisorPID() (bool, int) {
	b, err := os.ReadFile(supervisorPIDPath(m.runDir))
	if err != nil {
		return false, 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return false, 0
	}
	return winapi.IsProcessAlive(pid), pid
}

func (m *Manager) isProcessRunning() bool {
	m.mu.RLock()
	dCmd := m.directCmd
	portal := m.cfg.RPCPortal
	m.mu.RUnlock()

	if dCmd != nil && dCmd.Process != nil && winapi.IsProcessAlive(dCmd.Process.Pid) {
		return true
	}
	if alive, _ := m.supervisorPID(); alive {
		return true
	}
	return isRPCPortalListening(portal)
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// BuildShareCode ensures local mesh credentials exist and encodes a one-click shareable code
// with optional host metadata (PIN / hostname / LAN address / virtual IP).
func (m *Manager) BuildShareCode(meta InviteMeta) string {
	m.mu.Lock()
	m.ensureCredentialsLocked()
	cfg := m.cfg
	m.mu.Unlock()
	return BuildInviteCodeWithMeta(cfg, meta)
}

// JoinWithPayload applies a connection code from another computer, persists only mesh credentials
// (never PIN), installs/starts EasyTier, and returns the decoded pairing hints for one-click auto-auth.
func (m *Manager) JoinWithPayload(rawCode string, autoStartNow bool) (payload InvitePayload, downloading bool, err error) {
	payload, err = ParseInvitePayload(rawCode)
	if err != nil {
		return InvitePayload{}, false, err
	}
	wasRunning := m.isProcessRunning()
	m.mu.Lock()
	same := m.cfg.NetworkName == payload.NetworkName &&
		m.cfg.NetworkSecret == payload.NetworkSecret &&
		equalStringSlice(m.cfg.Peers, payload.Peers)
	if !same {
		m.cfg.NetworkName = payload.NetworkName
		m.cfg.NetworkSecret = payload.NetworkSecret
		m.cfg.Peers = payload.Peers
		m.cfg = NormalizeConfig(m.cfg)
		if err := SaveConfig(m.cfgPath, m.cfg); err != nil {
			m.mu.Unlock()
			return InvitePayload{}, false, err
		}
	}
	m.mu.Unlock()

	if !autoStartNow || (same && wasRunning) {
		return payload, false, nil
	}
	if wasRunning {
		_ = m.stopInternal(false)
	}
	dl, err := m.StartOrInstall()
	return payload, dl, err
}

// JoinWithInvite applies an invite code from another computer, persists it, and installs/starts EasyTier.
func (m *Manager) JoinWithInvite(rawCode string, autoStartNow bool) (downloading bool, err error) {
	_, dl, err := m.JoinWithPayload(rawCode, autoStartNow)
	return dl, err
}

// JoinWithPassphrase derives deterministic EasyTier network credentials from a user-chosen shared
// passphrase (server-less "same account" pairing), saves mesh.json, and installs/starts EasyTier.
// It also accepts "passphrase@server[:port]" to switch to a self-hosted relay in one line.
func (m *Manager) JoinWithPassphrase(passphrase string, autoStartNow bool) (downloading bool, err error) {
	_, dl, err := m.JoinWithPassphraseAndServer(passphrase, "", autoStartNow)
	return dl, err
}

// JoinWithPassphraseAndServer extends JoinWithPassphrase with optional inline ("@server") or
// explicit server override (bare IP, domain, host:port, or tcp:///udp:// URI).
func (m *Manager) JoinWithPassphraseAndServer(passphrase, server string, autoStartNow bool) (serverLabel string, downloading bool, err error) {
	phrase, overridePeers, serverLabel, err := ParsePassphraseInput(passphrase)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(server) != "" {
		explicitPeers, _ := filterRetiredPeers(CleanPeerList([]string{server}))
		if len(explicitPeers) == 0 {
			return "", false, fmt.Errorf("服务器地址格式无效，请填写有效的 IP 或域名（例如 203.0.113.10 或 relay.example.com:11010）")
		}
		overridePeers = explicitPeers
		_, serverLabel, _ = SummarizeCustomServer(overridePeers)
	}
	name, secret, err := DeriveCredentialsFromPassphrase(phrase)
	if err != nil {
		return "", false, err
	}
	wasRunning := m.isProcessRunning()
	m.mu.Lock()
	peersMatch := len(overridePeers) == 0 || equalStringSlice(m.cfg.Peers, overridePeers)
	same := m.cfg.NetworkName == name && m.cfg.NetworkSecret == secret && peersMatch
	if !same {
		m.cfg.NetworkName = name
		m.cfg.NetworkSecret = secret
		if len(overridePeers) > 0 {
			m.cfg.Peers = overridePeers
		} else if len(m.cfg.Peers) == 0 {
			m.cfg.Peers = DefaultPeers()
		}
		m.cfg = NormalizeConfig(m.cfg)
		if err := SaveConfig(m.cfgPath, m.cfg); err != nil {
			m.mu.Unlock()
			return "", false, err
		}
	}
	m.mu.Unlock()

	if !autoStartNow || (same && wasRunning) {
		return serverLabel, false, nil
	}
	if wasRunning {
		_ = m.stopInternal(false)
	}
	dl, err := m.StartOrInstall()
	return serverLabel, dl, err
}

// BuildRelayGuide ensures local mesh credentials exist (for the network whitelist) and returns
// copy-paste deployment commands for a self-hosted EasyTier relay server.
func (m *Manager) BuildRelayGuide(rawServer, relaySecret string, whitelistEnabled bool) (RelayDeployGuide, error) {
	m.mu.Lock()
	m.ensureCredentialsLocked()
	netName := m.cfg.NetworkName
	ver := m.cfg.Version
	curPeers := append([]string(nil), m.cfg.Peers...)
	m.mu.Unlock()

	srv := strings.TrimSpace(rawServer)
	if srv == "" {
		if custom, lbl, _ := SummarizeCustomServer(curPeers); custom && !strings.Contains(lbl, " ") {
			srv = lbl
		}
	}
	return BuildRelayDeployGuide(srv, netName, ver, relaySecret, whitelistEnabled)
}

// RelayProbeItem captures the reachability check outcome for a single relay URI.
type RelayProbeItem struct {
	URI       string `json:"uri"`
	Proto     string `json:"proto"`
	OK        bool   `json:"ok"`
	Method    string `json:"method"` // "handshake" | "tcp_dial"
	LatencyMs string `json:"latency_ms,omitempty"`
	LossRate  string `json:"loss_rate,omitempty"`
	NodeName  string `json:"node_name,omitempty"`
	Version   string `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

// RelayProbeResult summarizes a self-hosted EasyTier relay reachability test.
type RelayProbeResult struct {
	ServerLabel      string           `json:"server_label"`
	Peers            []string         `json:"peers"`
	AnyOK            bool             `json:"any_ok"`
	Method           string           `json:"method"` // "handshake" | "tcp_dial"
	ProxyTUNDetected bool             `json:"proxy_tun_detected,omitempty"`
	Items            []RelayProbeItem `json:"items"`
}

func parseRelayProbePeer(raw []byte) (ok bool, nodeName, latMs, lossRate, version string) {
	var items []struct {
		Hostname string `json:"hostname"`
		Cost     string `json:"cost"`
		LatMs    string `json:"lat_ms"`
		LossRate string `json:"loss_rate"`
		Version  string `json:"version"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return false, "", "", "", ""
	}
	for _, it := range items {
		costLow := strings.ToLower(strings.TrimSpace(it.Cost))
		if costLow == "local" {
			continue
		}
		if costLow == "p2p" || costLow == "direct" || strings.HasPrefix(it.Hostname, "PublicServer") {
			lat := strings.TrimSpace(it.LatMs)
			if lat == "-" || lat == "0" || lat == "0.000" {
				lat = ""
			}
			loss := strings.TrimSpace(it.LossRate)
			if loss == "-" {
				loss = ""
			}
			return true, strings.TrimSpace(it.Hostname), lat, loss, strings.TrimSpace(it.Version)
		}
	}
	return false, "", "", "", ""
}

func allocEphemeralLoopback() (string, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func (m *Manager) probeSinglePeerHandshake(ctx context.Context, uri string) RelayProbeItem {
	proto := "tcp"
	if u, err := url.Parse(uri); err == nil && u.Scheme != "" {
		proto = strings.ToLower(u.Scheme)
	}
	item := RelayProbeItem{URI: uri, Proto: proto, Method: "handshake"}

	portal, err := allocEphemeralLoopback()
	if err != nil {
		item.Error = "无法分配临时检测端口"
		return item
	}

	pCtx, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(pCtx, m.coreExePath(),
		"--no-tun",
		"--no-listener",
		"--rpc-portal", portal,
		"--hostname", "ap-probe",
		"-p", uri,
	)
	cmd.Dir = filepath.Dir(m.coreExePath())
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(kv), "ET_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"ET_NETWORK_NAME=ap-chk-"+randomToken(6),
		"ET_NETWORK_SECRET="+randomToken(12),
		"NO_COLOR=1",
	)
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		item.Error = "无法启动握手检测进程"
		return item
	}
	if m.childJob != nil {
		m.childJob.AssignPID(cmd.Process.Pid)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	connectedNoLatPolls := 0
	ticker := time.NewTicker(220 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-pCtx.Done():
			if item.OK {
				return item
			}
			item.Error = "握手超时（请检查云安全组、防火墙端口与服务状态）"
			return item
		case <-ticker.C:
			qCtx, qCancel := context.WithTimeout(pCtx, 700*time.Millisecond)
			qCmd := exec.CommandContext(qCtx, m.cliExePath(), "-p", portal, "-o", "json", "peer")
			qCmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
			raw, qErr := qCmd.Output()
			qCancel()
			if qErr == nil && len(raw) > 0 {
				if ok, nodeName, lat, loss, ver := parseRelayProbePeer(raw); ok {
					item.OK = true
					item.NodeName = nodeName
					item.LatencyMs = lat
					item.LossRate = loss
					item.Version = ver
					if lat != "" {
						return item
					}
					connectedNoLatPolls++
					if connectedNoLatPolls >= 3 {
						return item
					}
					continue
				}
			}
			if !item.OK {
				cCtx, cCancel := context.WithTimeout(pCtx, 500*time.Millisecond)
				cCmd := exec.CommandContext(cCtx, m.cliExePath(), "-p", portal, "-o", "json", "connector")
				cCmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
				cRaw, cErr := cCmd.Output()
				cCancel()
				if cErr == nil && len(cRaw) > 0 {
					if up, _ := ParseConnectorsOutput(cRaw); up > 0 {
						item.OK = true
						connectedNoLatPolls++
						if connectedNoLatPolls >= 3 {
							return item
						}
					}
				}
			}
		}
	}
}

// ProbeRelayServer tests whether a user-supplied EasyTier relay server is reachable.
// When EasyTier is already installed it performs real UDP/TCP handshakes via temporary
// non-elevated `easytier-core --no-tun --no-listener` processes (accurate even behind TUN proxies).
func (m *Manager) ProbeRelayServer(ctx context.Context, rawServer string) (RelayProbeResult, error) {
	peers, _ := filterRetiredPeers(CleanPeerList([]string{rawServer}))
	if len(peers) == 0 {
		return RelayProbeResult{}, fmt.Errorf("服务器地址格式无效，请填写有效的 IP 或域名（例如 203.0.113.10 或 relay.example.com:11010）")
	}
	if len(peers) > 4 {
		peers = peers[:4]
	}
	_, label, _ := SummarizeCustomServer(peers)
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
	}

	hasProxy, _ := DetectProxyTUN()
	res := RelayProbeResult{
		ServerLabel:      label,
		Peers:            peers,
		ProxyTUNDetected: hasProxy,
		Items:            make([]RelayProbeItem, len(peers)),
	}

	if m.IsInstalled() {
		res.Method = "handshake"
		var wg sync.WaitGroup
		for i, uri := range peers {
			i, uri := i, uri
			wg.Add(1)
			go func() {
				defer wg.Done()
				res.Items[i] = m.probeSinglePeerHandshake(ctx, uri)
			}()
		}
		wg.Wait()
	} else {
		res.Method = "tcp_dial"
		var wg sync.WaitGroup
		for i, uri := range peers {
			i, uri := i, uri
			wg.Add(1)
			go func() {
				defer wg.Done()
				u, err := url.Parse(uri)
				proto := "tcp"
				if err == nil && u.Scheme != "" {
					proto = strings.ToLower(u.Scheme)
				}
				if proto != "tcp" && proto != "ws" && proto != "wss" {
					res.Items[i] = RelayProbeItem{
						URI:    uri,
						Proto:  proto,
						Method: "tcp_dial",
						Error:  "需安装 EasyTier 组件后才可测真实 UDP 握手",
					}
					return
				}
				start := time.Now()
				d := net.Dialer{Timeout: 2500 * time.Millisecond}
				conn, dErr := d.DialContext(ctx, "tcp", u.Host)
				if dErr != nil {
					res.Items[i] = RelayProbeItem{
						URI:    uri,
						Proto:  proto,
						Method: "tcp_dial",
						Error:  "TCP 端口未连通",
					}
					return
				}
				_ = conn.Close()
				res.Items[i] = RelayProbeItem{
					URI:       uri,
					Proto:     proto,
					OK:        true,
					Method:    "tcp_dial",
					LatencyMs: fmt.Sprintf("%.1f", float64(time.Since(start).Microseconds())/1000.0),
				}
			}()
		}
		wg.Wait()
	}

	for _, it := range res.Items {
		if it.OK {
			res.AnyOK = true
			break
		}
	}
	return res, nil
}

// RotateCredentials generates a brand-new random network name & secret (and restarts if running).
func (m *Manager) RotateCredentials() error {
	wasRunning := m.isProcessRunning()
	name, secret := GenerateCredentials()
	m.mu.Lock()
	m.cfg.NetworkName = name
	m.cfg.NetworkSecret = secret
	m.cfg = NormalizeConfig(m.cfg)
	err := SaveConfig(m.cfgPath, m.cfg)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if wasRunning {
		_ = m.stopInternal(false)
		return m.Start()
	}
	return nil
}

// ConfigPatch represents partial user updates from /api/hub/mesh/config.
type ConfigPatch struct {
	AutoStart     *bool    `json:"auto_start"`
	NetworkName   *string  `json:"network_name"`
	NetworkSecret *string  `json:"network_secret"`
	Peers         []string `json:"peers"`
	HasPeers      bool     `json:"has_peers"`
	CustomIPv4    *string  `json:"custom_ipv4"`
	Restart       bool     `json:"restart"`
}

// UpdateConfig validates and saves advanced EasyTier settings, optionally restarting if running.
func (m *Manager) UpdateConfig(p ConfigPatch) error {
	m.mu.Lock()
	next := m.cfg
	if p.AutoStart != nil {
		next.AutoStart = *p.AutoStart
		next.AutoStartExplicit = true
	}
	if p.NetworkName != nil {
		next.NetworkName = strings.TrimSpace(*p.NetworkName)
	}
	if p.NetworkSecret != nil {
		next.NetworkSecret = strings.TrimSpace(*p.NetworkSecret)
	}
	if p.HasPeers {
		if !hasNonEmptyEntry(p.Peers) {
			next.Peers = DefaultPeers()
		} else {
			cleaned, removedRetired := filterRetiredPeers(CleanPeerList(p.Peers))
			if len(cleaned) == 0 {
				if removedRetired {
					next.Peers = DefaultPeers()
				} else {
					m.mu.Unlock()
					return fmt.Errorf("节点地址格式无效，请填写服务器 IP、域名或 tcp:///udp:// 地址（如 203.0.113.10）")
				}
			} else {
				next.Peers = cleaned
			}
		}
		if p.NetworkName == nil && p.NetworkSecret == nil && next.NetworkName == "" && next.NetworkSecret == "" {
			next.NetworkName, next.NetworkSecret = GenerateCredentials()
		}
	}
	if p.CustomIPv4 != nil {
		next.CustomIPv4 = strings.TrimSpace(*p.CustomIPv4)
	}
	next = NormalizeConfig(next)
	// Only enforce non-empty credentials when user explicitly edited them or wants to restart.
	if p.NetworkName != nil || p.NetworkSecret != nil || p.CustomIPv4 != nil || p.Restart {
		if err := ValidateConfig(next); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	if err := SaveConfig(m.cfgPath, next); err != nil {
		m.mu.Unlock()
		return err
	}
	m.cfg = next
	m.mu.Unlock()

	if p.Restart && m.isProcessRunning() {
		_ = m.stopInternal(false)
		return m.Start()
	}
	return nil
}

// Uninstall stops EasyTier and removes downloaded binaries & runtime logs (keeping mesh.json credentials optional? clears version & enabled).
func (m *Manager) Uninstall() error {
	m.CancelDownload()
	_ = m.stopInternal(true)

	winapi.RemoveDirWithRetry(m.installDir, 10, 200*time.Millisecond)
	winapi.RemoveDirWithRetry(m.runDir, 6, 150*time.Millisecond)
	if _, err := os.Stat(m.installDir); err == nil {
		return fmt.Errorf("部分 EasyTier 文件仍被占用，请稍后重试或重启 AirPane 后删除")
	}

	m.mu.Lock()
	m.cfg.Enabled = false
	m.cfg.Version = ""
	_ = SaveConfig(m.cfgPath, m.cfg)
	m.stage = "idle"
	m.percent = 0
	m.message = "已卸载 EasyTier 组件"
	m.lastErr = ""
	m.mu.Unlock()
	m.invalidateLiveCache()
	m.notifyChanged()
	return nil
}

var communityTCPPeerRe = regexp.MustCompile(`tcp://[A-Za-z0-9._\-]+:\d{1,5}`)

func isSafePublicPeerURI(raw string) bool {
	if !IsValidPeerURI(raw) || isRetiredDefaultPeer(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "tcp") {
		return false
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil || portStr == "22020" {
		// Skip EasyTier web-console ports (22020), only keep mesh relay ports.
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return false
		}
	}
	lowHost := strings.ToLower(host)
	return lowHost != "localhost" && !strings.HasSuffix(lowHost, ".local")
}

// RefreshCommunityPeers fetches active public EasyTier relay nodes from the community uptime page
// (merged with DefaultPeerNodes), probes TCP reachability in parallel, saves up to 4 fastest nodes,
// and restarts EasyTier if currently running.
func (m *Manager) RefreshCommunityPeers(ctx context.Context) ([]string, error) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	seen := make(map[string]bool)
	var candidates []string
	addCand := func(raw string) {
		s := strings.TrimSpace(raw)
		if !isSafePublicPeerURI(s) {
			return
		}
		k := strings.ToLower(s)
		if seen[k] {
			return
		}
		seen[k] = true
		candidates = append(candidates, s)
	}

	reqCtx, reqCancel := context.WithTimeout(ctx, 5500*time.Millisecond)
	if req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, CommunityUptimeStatus, nil); err == nil {
		req.Header.Set("User-Agent", "AirPane/"+protocol.Version)
		if resp, err := m.metaCli.Do(req); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				for _, match := range communityTCPPeerRe.FindAllString(string(body), 32) {
					addCand(match)
				}
			}
		}
	}
	reqCancel()

	// Always include built-in verified fallback nodes in the probe pool.
	for _, p := range DefaultPeerNodes {
		addCand(p)
	}

	type probeRes struct {
		uri string
		rtt time.Duration
		ok  bool
	}
	ch := make(chan probeRes, len(candidates))
	for _, c := range candidates {
		go func(uri string) {
			u, _ := url.Parse(uri)
			start := time.Now()
			d := net.Dialer{Timeout: 1800 * time.Millisecond}
			conn, err := d.DialContext(ctx, "tcp4", u.Host)
			if err != nil {
				ch <- probeRes{uri: uri}
				return
			}
			_ = conn.Close()
			ch <- probeRes{uri: uri, rtt: time.Since(start), ok: true}
		}(c)
	}

	var live []probeRes
	for range candidates {
		r := <-ch
		if r.ok {
			live = append(live, r)
		}
	}
	if len(live) == 0 {
		return nil, fmt.Errorf("暂时无法连通任何公益节点，请检查本机网络或代理设置后重试")
	}
	sort.Slice(live, func(i, j int) bool { return live[i].rtt < live[j].rtt })
	limit := min(4, len(live))
	picked := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		picked = append(picked, live[i].uri)
	}

	if err := m.UpdateConfig(ConfigPatch{
		Peers:    picked,
		HasPeers: true,
		Restart:  true,
	}); err != nil {
		return nil, err
	}
	return picked, nil
}

func (m *Manager) queryLiveRPC(force bool) (running bool, vip string, peers []PeerStatus, connUp, connTotal int) {
	m.statusCacheMu.Lock()
	if !force && !m.cachedAt.IsZero() && time.Since(m.cachedAt) < 1800*time.Millisecond {
		r, v, p, cu, ct := m.cachedRunning, m.cachedVIP, append([]PeerStatus(nil), m.cachedPeers...), m.cachedConnUp, m.cachedConnTotal
		m.statusCacheMu.Unlock()
		return r, v, p, cu, ct
	}
	m.statusCacheMu.Unlock()

	running = m.isProcessRunning()
	if running && hasPEMagic(m.cliExePath()) {
		m.mu.RLock()
		portal := m.cfg.RPCPortal
		devName := m.cfg.DevName
		m.mu.RUnlock()

		ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
		cmd := exec.CommandContext(ctx, m.cliExePath(), "-p", portal, "-o", "json", "peer")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
		if raw, err := cmd.Output(); err == nil && len(raw) > 0 {
			vip, peers = ParsePeersOutput(raw)
		}
		cancel()

		if vip == "" {
			nCtx, nCancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
			nCmd := exec.CommandContext(nCtx, m.cliExePath(), "-p", portal, "-o", "json", "node")
			nCmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
			if raw, err := nCmd.Output(); err == nil && len(raw) > 0 {
				vip = ParseNodeIPv4(raw)
			}
			nCancel()
		}
		if vip == "" {
			vip = findInterfaceIPv4(devName)
		}
		if vip == "" || len(peers) == 0 {
			cCtx, cCancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
			cCmd := exec.CommandContext(cCtx, m.cliExePath(), "-p", portal, "-o", "json", "connector")
			cCmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
			if raw, err := cCmd.Output(); err == nil && len(raw) > 0 {
				connUp, connTotal = ParseConnectorsOutput(raw)
			}
			cCancel()
		}
	}

	m.statusCacheMu.Lock()
	m.cachedAt = time.Now()
	m.cachedRunning = running
	m.cachedVIP = vip
	m.cachedPeers = append([]PeerStatus(nil), peers...)
	m.cachedConnUp = connUp
	m.cachedConnTotal = connTotal
	m.statusCacheMu.Unlock()
	return running, vip, peers, connUp, connTotal
}

func findInterfaceIPv4(targetName string) string {
	want := strings.ToLower(strings.TrimSpace(targetName))
	if want == "" {
		return ""
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if (iface.Flags & net.FlagUp) == 0 {
			continue
		}
		if !strings.Contains(strings.ToLower(iface.Name), want) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if ip4 := ipNet.IP.To4(); ip4 != nil && !ip4.IsLinkLocalUnicast() && !ip4.IsLoopback() {
					return ip4.String()
				}
			}
		}
	}
	return ""
}

// DetectProxyTUN checks if a local proxy TUN adapter (e.g. singbox_tun, Clash, Mihomo, WARP) is active.
func DetectProxyTUN() (bool, string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false, ""
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		if discovery.IsMeshVPNAdapter(iface.Name) {
			continue
		}
		low := strings.ToLower(strings.TrimSpace(iface.Name))
		for _, kw := range []string{"singbox", "sing-box", "clash", "mihomo", "flclash", "v2ray", "nekoray", "warp"} {
			if strings.Contains(low, kw) {
				return true, iface.Name
			}
		}
		for _, tok := range strings.FieldsFunc(low, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9')
		}) {
			if tok == "tun" || (strings.HasPrefix(tok, "tun") && len(tok) <= 5) {
				// Confirm digits after "tun"
				allDig := len(tok) > 3
				for i := 3; i < len(tok); i++ {
					if tok[i] < '0' || tok[i] > '9' {
						allDig = false
						break
					}
				}
				if tok == "tun" || allDig {
					return true, iface.Name
				}
			}
		}
	}
	return false, ""
}

func (m *Manager) cachedEnvChecks(force bool) (elevatedTask, hasProxy bool, proxyName string) {
	m.statusCacheMu.Lock()
	defer m.statusCacheMu.Unlock()
	now := time.Now()
	if force || m.cachedTaskAt.IsZero() || now.Sub(m.cachedTaskAt) > 10*time.Second {
		m.cachedTaskValue = winapi.IsElevatedTaskInstalled()
		m.cachedTaskAt = now
	}
	if force || m.cachedProxyAt.IsZero() || now.Sub(m.cachedProxyAt) > 8*time.Second {
		m.cachedProxyOn, m.cachedProxyName = DetectProxyTUN()
		m.cachedProxyAt = now
	}
	return m.cachedTaskValue, m.cachedProxyOn, m.cachedProxyName
}

// InvalidateTaskCache forces the next Status call to refresh the scheduled task flag.
func (m *Manager) InvalidateTaskCache() {
	m.statusCacheMu.Lock()
	m.cachedTaskAt = time.Time{}
	m.statusCacheMu.Unlock()
}

// Status returns a snapshot of installation, download progress, running state, virtual IP, and peers.
func (m *Manager) Status(force bool) Status {
	installed := m.IsInstalled()

	m.mu.RLock()
	cfg := m.cfg
	stage := m.stage
	pct := m.percent
	dl := m.downloadedBytes
	total := m.totalBytes
	speed := m.speedBps
	msg := m.message
	errStr := m.lastErr
	busy := m.busyDownload
	started := m.startedAt
	m.mu.RUnlock()

	if cfg.Version == "" && installed {
		if vb, err := os.ReadFile(filepath.Join(m.installDir, "version.txt")); err == nil {
			cfg.Version = strings.TrimSpace(string(vb))
		}
	}

	customRelay, customServer, customPort := SummarizeCustomServer(cfg.Peers)

	var running bool
	var vip string
	var peers []PeerStatus
	var connUp, connTotal int
	relayWarn := ""
	if !busy && installed {
		running, vip, peers, connUp, connTotal = m.queryLiveRPC(force)
		if customRelay {
			for i := range peers {
				if !peers[i].Direct && peers[i].ModeLabel == "公益节点中转" {
					peers[i].ModeLabel = "自建节点中转"
				}
			}
		}
		if running {
			stage = "running"
			errStr = ""
			if len(peers) > 0 {
				msg = fmt.Sprintf("已连通 %d 台组网电脑", len(peers))
			} else if vip != "" {
				msg = "已开启，等待另一台电脑输入口令加入..."
			} else {
				if started.IsZero() {
					if fi, err := os.Stat(runtimeSpecPath(m.runDir)); err == nil {
						started = fi.ModTime()
					}
				}
				if connUp == 0 && connTotal > 0 && !started.IsZero() && time.Since(started) >= 8*time.Second {
					if customRelay {
						relayWarn = fmt.Sprintf("暂未连上自建节点（%s），请确认云控制台安全组与系统防火墙已放行 %d（TCP/UDP）且 easytier-core 正在运行。", customServer, customPort)
					} else {
						relayWarn = "暂未连上任何牵线节点（可能节点失效或被网络/代理拦截），可点「刷新节点」自动测速切换，或配置自建服务器。"
					}
					msg = "牵线节点未连通"
				} else {
					msg = "正在向组网节点申请虚拟地址..."
				}
			}
		} else if stage == "running" {
			stage = "idle"
			if eb, err := os.ReadFile(supervisorErrPath(m.runDir)); err == nil {
				if t := strings.TrimSpace(string(eb)); t != "" {
					stage = "error"
					errStr = t
					msg = "EasyTier 进程意外停止"
				}
			}
			if stage == "idle" {
				msg = "未开启"
			}
		}
	}

	directCnt, relayCnt := 0, 0
	for _, p := range peers {
		if p.Direct {
			directCnt++
		} else {
			relayCnt++
		}
	}

	elevatedTask, hasProxy, proxyName := m.cachedEnvChecks(force)
	lastLog := ""
	if stage == "error" || relayWarn != "" {
		lastLog = readTailLog(coreLogPath(m.runDir), 1536)
	}

	return Status{
		Installed:        installed,
		Version:          cfg.Version,
		InstallDir:       m.installDir,
		Stage:            stage,
		Running:          running,
		Percent:          pct,
		DownloadedBytes:  dl,
		TotalBytes:       total,
		SpeedBps:         speed,
		Message:          msg,
		Error:            errStr,
		LastLog:          lastLog,
		VirtualIP:        vip,
		InviteCode:       BuildInviteCode(cfg),
		Peers:            peers,
		DirectCount:      directCnt,
		RelayCount:       relayCnt,
		ConnectedRelays:  connUp,
		TotalRelays:      connTotal,
		RelayWarning:     relayWarn,
		CustomRelay:      customRelay,
		CustomServer:     customServer,
		DefaultPeers:     DefaultPeers(),
		ElevatedDaemon:   winapi.IsCurrentProcessElevated(),
		ElevatedTask:     elevatedTask,
		ProxyTUNDetected: hasProxy,
		ProxyTUNName:     proxyName,
		Config:           cfg,
	}
}
