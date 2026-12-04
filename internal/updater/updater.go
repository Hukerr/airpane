//go:build windows

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

const (
	RepoOwner     = "Hukerr"
	RepoName      = "airpane"
	TargetAsset   = "AirPane.exe"
	ReleasesAPI   = "https://api.github.com/repos/Hukerr/airpane/releases?per_page=10"
	ReleasesWeb   = "https://github.com/Hukerr/airpane/releases"
)

// UpdateInfo describes the latest available AirPane release from GitHub.
type UpdateInfo struct {
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	HasUpdate      bool   `json:"has_update"`
	IsPrerelease   bool   `json:"is_prerelease"`
	ReleaseName    string `json:"release_name"`
	ReleaseNotes   string `json:"release_notes"`
	ReleaseURL     string `json:"release_url"`
	AssetName      string `json:"asset_name"`
	AssetSize      int64  `json:"asset_size"`
	DownloadURL    string `json:"download_url"`
	SHA256         string `json:"sha256,omitempty"`
	PublishedAt    string `json:"published_at"`
}

// ProgressState tracks live download / verification / apply status for the Hub UI.
type ProgressState struct {
	Stage           string  `json:"stage"` // "idle" | "checking" | "downloading" | "verifying" | "applying" | "restarting" | "error"
	Percent         int     `json:"percent"`
	DownloadedBytes int64   `json:"downloaded_bytes"`
	TotalBytes      int64   `json:"total_bytes"`
	SpeedBps        float64 `json:"speed_bps"`
	Message         string  `json:"message"`
	Error           string  `json:"error,omitempty"`
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt string    `json:"published_at"`
	Assets      []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"` // e.g. "sha256:abcd..."
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Manager coordinates checking, downloading, verifying, and atomically self-replacing AirPane.exe.
type Manager struct {
	apiURL  string
	metaCli *http.Client
	dlCli   *http.Client

	mu       sync.RWMutex
	lastInfo *UpdateInfo
	progress ProgressState
	busy     bool
}

func NewManager() *Manager {
	netTr := winapi.NewInternetTransport()
	return &Manager{
		apiURL:  ReleasesAPI,
		metaCli: &http.Client{Timeout: 12 * time.Second, Transport: netTr},
		dlCli:   &http.Client{Timeout: 0, Transport: netTr},
		progress: ProgressState{
			Stage:   "idle",
			Message: "就绪",
		},
	}
}

func (m *Manager) Status() (ProgressState, *UpdateInfo) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var infoCopy *UpdateInfo
	if m.lastInfo != nil {
		cp := *m.lastInfo
		infoCopy = &cp
	}
	return m.progress, infoCopy
}

func (m *Manager) setProgress(p ProgressState) {
	m.mu.Lock()
	m.progress = p
	m.mu.Unlock()
}

// CleanupOldBinary deletes any leftover AirPane.exe.old from a previous successful self-update.
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	_ = os.Remove(exe + ".old")
	_ = os.Remove(exe + ".update.tmp")
}

// parseSemVer parses versions like "v0.2.0-beta", "0.2.1", "v1.0.0-rc.1".
type semVer struct {
	Major int
	Minor int
	Patch int
	Pre   string
}

func parseSemVer(raw string) semVer {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	var v semVer
	v.Pre = pre
	if len(parts) > 0 {
		v.Major, _ = strconv.Atoi(parts[0])
	}
	if len(parts) > 1 {
		v.Minor, _ = strconv.Atoi(parts[1])
	}
	if len(parts) > 2 {
		v.Patch, _ = strconv.Atoi(parts[2])
	}
	return v
}

// CompareVersions returns >0 if latest > current, 0 if equal, <0 if latest < current.
func CompareVersions(latest, current string) int {
	a := parseSemVer(latest)
	b := parseSemVer(current)
	if a.Major != b.Major {
		if a.Major > b.Major {
			return 1
		}
		return -1
	}
	if a.Minor != b.Minor {
		if a.Minor > b.Minor {
			return 1
		}
		return -1
	}
	if a.Patch != b.Patch {
		if a.Patch > b.Patch {
			return 1
		}
		return -1
	}
	// Stable release (empty pre) > prerelease ("beta", "alpha")
	if a.Pre == b.Pre {
		return 0
	}
	if a.Pre == "" {
		return 1
	}
	if b.Pre == "" {
		return -1
	}
	return strings.Compare(a.Pre, b.Pre)
}

// Check queries GitHub Releases (including beta prereleases) for a newer AirPane.exe asset.
func (m *Manager) Check(ctx context.Context) (UpdateInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.apiURL, nil)
	if err != nil {
		return UpdateInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "AirPane/"+protocol.Version)

	resp, err := m.metaCli.Do(req)
	if err != nil {
		return UpdateInfo{}, fmt.Errorf("连接 GitHub 检查更新失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return UpdateInfo{}, fmt.Errorf("GitHub API 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var releases []ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return UpdateInfo{}, fmt.Errorf("解析版本信息失败: %w", err)
	}

	cur := protocol.Version
	for _, rel := range releases {
		if rel.Draft {
			continue
		}
		var matched *ghAsset
		for i := range rel.Assets {
			if strings.EqualFold(rel.Assets[i].Name, TargetAsset) {
				matched = &rel.Assets[i]
				break
			}
		}
		if matched == nil {
			continue
		}
		sha := ""
		if strings.HasPrefix(strings.ToLower(matched.Digest), "sha256:") {
			sha = strings.TrimSpace(matched.Digest[len("sha256:"):])
		}
		latest := strings.TrimPrefix(strings.TrimPrefix(rel.TagName, "v"), "V")
		info := UpdateInfo{
			CurrentVersion: cur,
			LatestVersion:  latest,
			HasUpdate:      CompareVersions(latest, cur) > 0,
			IsPrerelease:   rel.Prerelease,
			ReleaseName:    rel.Name,
			ReleaseNotes:   rel.Body,
			ReleaseURL:     rel.HTMLURL,
			AssetName:      matched.Name,
			AssetSize:      matched.Size,
			DownloadURL:    matched.BrowserDownloadURL,
			SHA256:         sha,
			PublishedAt:    rel.PublishedAt,
		}
		m.mu.Lock()
		m.lastInfo = &info
		m.mu.Unlock()
		return info, nil
	}

	// No AirPane.exe release found yet (e.g., only legacy v0.1 split releases exist)
	info := UpdateInfo{
		CurrentVersion: cur,
		LatestVersion:  cur,
		HasUpdate:      false,
		ReleaseURL:     ReleasesWeb,
	}
	m.mu.Lock()
	m.lastInfo = &info
	m.mu.Unlock()
	return info, nil
}

// StartApply downloads the verified binary, atomically swaps the running AirPane.exe,
// schedules a detached restart, and invokes onReadyToQuit so the old daemon exits cleanly.
func (m *Manager) StartApply(force bool, onReadyToQuit func()) error {
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return fmt.Errorf("更新正在进行中")
	}
	m.busy = true
	m.progress = ProgressState{Stage: "checking", Message: "正在获取最新版本信息..."}
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.busy = false
			m.mu.Unlock()
		}()

		ctx := context.Background()
		info, err := m.Check(ctx)
		if err != nil {
			m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "检查更新失败"})
			return
		}
		if info.DownloadURL == "" {
			m.setProgress(ProgressState{Stage: "error", Error: "未在 GitHub Releases 找到 AirPane.exe 安装包", Message: "无可用更新包"})
			return
		}
		if !force && !info.HasUpdate {
			m.setProgress(ProgressState{Stage: "idle", Percent: 100, Message: "当前已是最新版本 v" + info.CurrentVersion})
			return
		}

		exePath, err := os.Executable()
		if err != nil {
			m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "无法定位当前程序路径"})
			return
		}

		tmpPath := exePath + ".update.tmp"
		_ = os.Remove(tmpPath)

		m.setProgress(ProgressState{
			Stage:      "downloading",
			TotalBytes: info.AssetSize,
			Message:    fmt.Sprintf("正在下载 AirPane v%s...", info.LatestVersion),
		})

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.DownloadURL, nil)
		if err != nil {
			m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "创建下载请求失败"})
			return
		}
		req.Header.Set("User-Agent", "AirPane/"+protocol.Version)

		resp, err := m.dlCli.Do(req)
		if err != nil {
			m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "下载失败，请检查网络"})
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			m.setProgress(ProgressState{Stage: "error", Error: fmt.Sprintf("HTTP %d", resp.StatusCode), Message: "下载链接响应异常"})
			return
		}

		total := resp.ContentLength
		if total <= 0 {
			total = info.AssetSize
		}

		out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			m.setProgress(ProgressState{Stage: "error", Error: "当前目录不可写入，请先在设置中点击「一键安装到本机」: " + err.Error(), Message: "写入临时文件失败"})
			return
		}

		hasher := sha256.New()
		buf := make([]byte, 128*1024)
		var downloaded int64
		var lastBytes int64
		lastTick := time.Now()
		var speed float64

		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := out.Write(buf[:n]); werr != nil {
					_ = out.Close()
					_ = os.Remove(tmpPath)
					m.setProgress(ProgressState{Stage: "error", Error: werr.Error(), Message: "写入磁盘失败"})
					return
				}
				_, _ = hasher.Write(buf[:n])
				downloaded += int64(n)

				now := time.Now()
				dt := now.Sub(lastTick).Seconds()
				if dt >= 0.15 {
					inst := float64(downloaded-lastBytes) / dt
					if speed == 0 {
						speed = inst
					} else {
						speed = speed*0.5 + inst*0.5
					}
					pct := 0
					if total > 0 {
						pct = int(min(99, (downloaded*100)/total))
					}
					m.setProgress(ProgressState{
						Stage:           "downloading",
						Percent:         pct,
						DownloadedBytes: downloaded,
						TotalBytes:      total,
						SpeedBps:        speed,
						Message:         fmt.Sprintf("正在下载 v%s...", info.LatestVersion),
					})
					lastTick = now
					lastBytes = downloaded
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = out.Close()
				_ = os.Remove(tmpPath)
				m.setProgress(ProgressState{Stage: "error", Error: rerr.Error(), Message: "下载中断"})
				return
			}
		}
		if err := out.Close(); err != nil {
			_ = os.Remove(tmpPath)
			m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "保存文件失败"})
			return
		}

		// Step 2: Verify PE header + SHA-256 integrity
		m.setProgress(ProgressState{
			Stage:           "verifying",
			Percent:         100,
			DownloadedBytes: downloaded,
			TotalBytes:      total,
			Message:         "正在校验安装包完整性 (SHA-256)...",
		})

		if err := verifyPEAndHash(tmpPath, info.SHA256, hasher.Sum(nil)); err != nil {
			_ = os.Remove(tmpPath)
			m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "安装包校验失败，已中止更新"})
			return
		}

		// Step 3: Atomic NTFS self-swap (Windows permits renaming a running exe on the same volume!)
		m.setProgress(ProgressState{
			Stage:           "applying",
			Percent:         100,
			DownloadedBytes: downloaded,
			TotalBytes:      total,
			Message:         "校验通过，正在原地替换新版本...",
		})

		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exePath, oldPath); err != nil {
			_ = os.Remove(tmpPath)
			m.setProgress(ProgressState{Stage: "error", Error: "无法替换当前程序: " + err.Error(), Message: "替换失败"})
			return
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			// Roll back immediately so the app is never missing!
			_ = os.Rename(oldPath, exePath)
			_ = os.Remove(tmpPath)
			m.setProgress(ProgressState{Stage: "error", Error: "写入新程序失败（已自动回滚）: " + err.Error(), Message: "替换失败已回滚"})
			return
		}

		m.setProgress(ProgressState{
			Stage:           "restarting",
			Percent:         100,
			DownloadedBytes: downloaded,
			TotalBytes:      total,
			Message:         fmt.Sprintf("已更新至 v%s，正在自动重启 AirPane...", info.LatestVersion),
		})

		// Spawn a detached relauncher OUTSIDE our Job Object so it waits for this PID to release
		// the singleton mutex and ports, then launches the freshly swapped AirPane.exe cleanly.
		_ = spawnDetachedRelaunch(exePath, os.Getpid())
		time.Sleep(350 * time.Millisecond)
		if onReadyToQuit != nil {
			onReadyToQuit()
		}
	}()
	return nil
}

func verifyPEAndHash(filePath, expectedSHA string, actualSum []byte) error {
	fi, err := os.Stat(filePath)
	if err != nil {
		return err
	}
	if fi.Size() < 1024*1024 {
		return fmt.Errorf("安装包体积异常 (%d bytes)", fi.Size())
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	var hdr [2]byte
	_, err = io.ReadFull(f, hdr[:])
	_ = f.Close()
	if err != nil || hdr[0] != 'M' || hdr[1] != 'Z' {
		return fmt.Errorf("下载文件不是有效的 Windows 可执行程序")
	}
	if expectedSHA != "" {
		got := hex.EncodeToString(actualSum)
		if !strings.EqualFold(got, expectedSHA) {
			return fmt.Errorf("SHA-256 摘要不匹配 (got %s want %s)", got[:12], expectedSHA[:12])
		}
	}
	return nil
}

func buildRelaunchScript(exePath string, oldPID int) string {
	esc := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	waitOld := ""
	if oldPID > 0 {
		waitOld = fmt.Sprintf(
			`$deadline = (Get-Date).AddSeconds(6); `+
				`while ((Get-Date) -lt $deadline) { `+
				`if (-not (Get-Process -Id %d -ErrorAction SilentlyContinue)) { break } `+
				`Start-Sleep -Milliseconds 150 `+
				`}; `,
			oldPID,
		)
	}
	return fmt.Sprintf(
		`%sStart-Sleep -Milliseconds 250; Start-Process -FilePath '%s' -WorkingDirectory '%s'`,
		waitOld, esc(exePath), esc(filepath.Dir(exePath)),
	)
}

func spawnDetachedRelaunch(exePath string, oldPID int) error {
	ps := buildRelaunchScript(exePath, oldPID)
	encoded := winapi.EncodePowerShellUTF16Base64(ps)
	cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-EncodedCommand", encoded)
	// CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000 | 0x00000200 | 0x00000008}
	return cmd.Start()
}
