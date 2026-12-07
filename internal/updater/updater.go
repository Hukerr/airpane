//go:build windows

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"airpane/internal/protocol"
	"airpane/internal/winapi"
)

const (
	RepoOwner          = "Hukerr"
	RepoName           = "airpane"
	TargetAsset        = "AirPane.exe"
	GitHubWebBase      = "https://github.com"
	ReleasesAPI        = "https://api.github.com/repos/Hukerr/airpane/releases?per_page=10"
	ReleasesWeb        = "https://github.com/Hukerr/airpane/releases"
	ReleasesAtom       = "https://github.com/Hukerr/airpane/releases.atom"
	ExpandedAssetsBase = "https://github.com/Hukerr/airpane/releases/expanded_assets"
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
	apiURL       string
	atomURL      string
	expandedBase string
	webBase      string
	metaCli      *http.Client
	dlCli        *http.Client

	mu              sync.RWMutex
	lastInfo        *UpdateInfo
	lastETag        string
	lastCheckedAt   time.Time
	apiBlockedUntil time.Time
	progress        ProgressState
	busy            bool
	cancelApply     context.CancelFunc
	relaunchArgs    []string
}

func NewManager() *Manager {
	netTr := winapi.NewInternetTransport()
	return &Manager{
		apiURL:       ReleasesAPI,
		atomURL:      ReleasesAtom,
		expandedBase: ExpandedAssetsBase,
		webBase:      GitHubWebBase,
		metaCli:      &http.Client{Timeout: 12 * time.Second, Transport: netTr},
		dlCli:        &http.Client{Timeout: 0, Transport: netTr},
		progress: ProgressState{
			Stage:   "idle",
			Message: "就绪",
		},
	}
}

// SetRelaunchArgs records original daemon CLI flags (e.g. --tray, --port, --config)
// so self-update relaunches the new AirPane.exe with identical operational behavior.
func (m *Manager) SetRelaunchArgs(args []string) {
	m.mu.Lock()
	m.relaunchArgs = append([]string(nil), args...)
	m.mu.Unlock()
}

// Cancel aborts an in-progress update download cleanly.
func (m *Manager) Cancel() {
	m.mu.Lock()
	c := m.cancelApply
	m.mu.Unlock()
	if c != nil {
		c()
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

// CleanupOldBinary deletes leftover AirPane.exe.old / AirPane.exe.<pid>.old and stale update temps
// from previous self-updates. Should ONLY be invoked by the single-instance daemon role after
// acquiring Local\AirPaneAppSingleton so child window launches never race with active updates!
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	dir := filepath.Dir(exe)
	base := filepath.Base(exe)
	removeRetry := func(p string) {
		for i := 0; i < 4; i++ {
			if err := os.Remove(p); err == nil || os.IsNotExist(err) {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	removeRetry(exe + ".old")
	removeRetry(exe + ".update.tmp")
	if entries, err := os.ReadDir(dir); err == nil {
		prefix := strings.ToLower(base) + "."
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			low := strings.ToLower(ent.Name())
			if strings.HasPrefix(low, prefix) && (strings.HasSuffix(low, ".old") || strings.HasSuffix(low, ".update.tmp")) {
				removeRetry(filepath.Join(dir, ent.Name()))
			}
		}
	}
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

// matchReleaseAsset selects the preferred Windows executable from a GitHub Release:
// 1. Versioned filename matching the release tag (e.g. AirPane-v0.3.5-beta.exe)
// 2. Canonical fallback AirPane.exe (for legacy releases and backwards-compatible auto-updates)
// 3. Any AirPane-*.exe executable asset
func matchReleaseAsset(assets []ghAsset, tagName string) *ghAsset {
	ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(tagName), "v"), "V")
	if ver != "" {
		for _, want := range []string{
			fmt.Sprintf("AirPane-v%s.exe", ver),
			fmt.Sprintf("AirPane-%s.exe", ver),
		} {
			for i := range assets {
				if strings.EqualFold(assets[i].Name, want) {
					return &assets[i]
				}
			}
		}
	}
	for i := range assets {
		if strings.EqualFold(assets[i].Name, TargetAsset) {
			return &assets[i]
		}
	}
	for i := range assets {
		low := strings.ToLower(strings.TrimSpace(assets[i].Name))
		if strings.HasPrefix(low, "airpane-") && strings.HasSuffix(low, ".exe") {
			return &assets[i]
		}
	}
	return nil
}

func (m *Manager) webFallbackEnabled() bool {
	if strings.TrimSpace(m.atomURL) == "" {
		return false
	}
	// Keep offline unit tests deterministic if a test overrides only apiURL.
	return m.apiURL == ReleasesAPI || m.atomURL != ReleasesAtom
}

func (m *Manager) recentUpdateInfo(maxAge time.Duration) (UpdateInfo, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.lastInfo == nil || !m.lastInfo.HasUpdate || m.lastInfo.DownloadURL == "" {
		return UpdateInfo{}, false
	}
	if time.Since(m.lastCheckedAt) > maxAge {
		return UpdateInfo{}, false
	}
	return *m.lastInfo, true
}

func (m *Manager) storeLastInfo(info UpdateInfo, etag string, fromAPI bool) {
	cp := info
	m.mu.Lock()
	m.lastInfo = &cp
	m.lastCheckedAt = time.Now()
	if fromAPI {
		m.lastETag = etag
		m.apiBlockedUntil = time.Time{}
	} else {
		// Clear API ETag so a subsequent 304 never serves stale metadata.
		m.lastETag = ""
	}
	m.mu.Unlock()
}

// Check queries GitHub Releases (including beta prereleases) for a newer AirPane executable asset.
// Uses ETag conditional requests on api.github.com to save rate-limit quota, and transparently falls
// back to GitHub's public releases.atom + expanded_assets web endpoints when shared proxy IPs hit
// HTTP 403/429 rate limits or api.github.com is unreachable.
func (m *Manager) Check(ctx context.Context) (UpdateInfo, error) {
	now := time.Now()
	m.mu.RLock()
	etag := m.lastETag
	blockedUntil := m.apiBlockedUntil
	var cached *UpdateInfo
	if m.lastInfo != nil {
		cp := *m.lastInfo
		cached = &cp
	}
	m.mu.RUnlock()

	if m.webFallbackEnabled() && now.Before(blockedUntil) {
		info, webErr := m.checkViaWebFeed(ctx)
		if webErr == nil {
			m.storeLastInfo(info, "", false)
			return info, nil
		}
		if errors.Is(webErr, context.Canceled) || ctx.Err() != nil {
			return UpdateInfo{}, webErr
		}
		return UpdateInfo{}, FormatFallbackCheckError(&ghAPIError{StatusCode: http.StatusForbidden, RateLimit: true}, webErr, "点「发版页」手动下载")
	}

	info, newETag, apiErr := m.checkViaAPI(ctx, etag, cached)
	if apiErr == nil {
		m.storeLastInfo(info, newETag, true)
		return info, nil
	}
	if errors.Is(apiErr, context.Canceled) || ctx.Err() != nil || !m.webFallbackEnabled() {
		return UpdateInfo{}, apiErr
	}

	webInfo, webErr := m.checkViaWebFeed(ctx)
	if webErr == nil {
		m.storeLastInfo(webInfo, "", false)
		return webInfo, nil
	}
	if errors.Is(webErr, context.Canceled) || ctx.Err() != nil {
		return UpdateInfo{}, webErr
	}
	return UpdateInfo{}, FormatFallbackCheckError(apiErr, webErr, "点「发版页」手动下载")
}

func (m *Manager) checkViaAPI(ctx context.Context, etag string, cached *UpdateInfo) (UpdateInfo, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.apiURL, nil)
	if err != nil {
		return UpdateInfo{}, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "AirPane/"+protocol.Version)
	if etag != "" && cached != nil {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := m.metaCli.Do(req)
	if err != nil {
		return UpdateInfo{}, "", &ghAPIError{Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && cached != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		nextETag := resp.Header.Get("ETag")
		if nextETag == "" {
			nextETag = etag
		}
		return *cached, nextETag, nil
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		apiErr := NewGitHubAPIError(resp.StatusCode, resp.Header, body)
		var ge *ghAPIError
		if errors.As(apiErr, &ge) && ge.RateLimit {
			until := ParseRateLimitReset(resp.Header, time.Now())
			m.mu.Lock()
			m.apiBlockedUntil = until
			m.mu.Unlock()
		}
		return UpdateInfo{}, "", apiErr
	}

	var releases []ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return UpdateInfo{}, "", fmt.Errorf("解析版本信息失败: %w", err)
	}

	cur := protocol.Version
	var best *UpdateInfo
	for _, rel := range releases {
		if rel.Draft {
			continue
		}
		matched := matchReleaseAsset(rel.Assets, rel.TagName)
		if matched == nil {
			continue
		}
		sha := ""
		if strings.HasPrefix(strings.ToLower(matched.Digest), "sha256:") {
			sha = strings.TrimSpace(matched.Digest[len("sha256:"):])
		}
		latest := strings.TrimPrefix(strings.TrimPrefix(rel.TagName, "v"), "V")
		cand := UpdateInfo{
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
		if best == nil || CompareVersions(cand.LatestVersion, best.LatestVersion) > 0 {
			cp := cand
			best = &cp
		}
	}
	nextETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if best != nil {
		return *best, nextETag, nil
	}

	// No AirPane.exe release found yet (e.g., only legacy v0.1 split releases exist)
	return UpdateInfo{
		CurrentVersion: cur,
		LatestVersion:  cur,
		HasUpdate:      false,
		ReleaseURL:     ReleasesWeb,
	}, nextETag, nil
}

func isReleaseSemVerTag(tag string) bool {
	v := parseSemVer(tag)
	return v.Major > 0 || v.Minor > 0 || v.Patch > 0
}

func (m *Manager) checkViaWebFeed(ctx context.Context) (UpdateInfo, error) {
	ua := "AirPane/" + protocol.Version
	entries, err := FetchWebReleasesAtom(ctx, m.metaCli, m.atomURL, ua)
	if err != nil {
		return UpdateInfo{}, fmt.Errorf("读取 releases.atom 失败: %w", err)
	}

	cur := protocol.Version
	candidates := make([]WebReleaseEntry, 0, len(entries))
	for _, e := range entries {
		if isReleaseSemVerTag(e.TagName) {
			candidates = append(candidates, e)
		}
	}
	if len(candidates) == 0 {
		return UpdateInfo{
			CurrentVersion: cur,
			LatestVersion:  cur,
			HasUpdate:      false,
			ReleaseURL:     ReleasesWeb,
		}, nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return CompareVersions(candidates[i].TagName, candidates[j].TagName) > 0
	})

	maxInspect := min(4, len(candidates))
	var lastAssetErr error
	for i := 0; i < maxInspect; i++ {
		e := candidates[i]
		webAssets, aerr := FetchWebExpandedAssets(ctx, m.metaCli, m.expandedBase, m.webBase, e.TagName, ua)
		var assets []ghAsset
		if aerr != nil {
			if errors.Is(aerr, context.Canceled) || ctx.Err() != nil {
				return UpdateInfo{}, aerr
			}
			lastAssetErr = aerr
		} else {
			assets = make([]ghAsset, 0, len(webAssets))
			for _, wa := range webAssets {
				assets = append(assets, ghAsset{
					Name:               wa.Name,
					Size:               wa.Size,
					Digest:             wa.Digest,
					BrowserDownloadURL: wa.DownloadURL,
				})
			}
		}

		matched := matchReleaseAsset(assets, e.TagName)
		if matched == nil && i == 0 && (aerr != nil || len(assets) == 0) {
			if probed := m.probeDirectReleaseAsset(ctx, e.TagName, ua); probed != nil {
				matched = probed
			}
		}
		if matched == nil {
			continue
		}

		sha := ""
		if strings.HasPrefix(strings.ToLower(matched.Digest), "sha256:") {
			sha = strings.TrimSpace(matched.Digest[len("sha256:"):])
		}
		latest := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(e.TagName), "v"), "V")
		relName := e.Title
		if relName == "" {
			relName = "AirPane v" + latest
		}
		relURL := e.HTMLURL
		if relURL == "" {
			relURL = ReleasesWeb + "/tag/" + url.PathEscape(e.TagName)
		}
		return UpdateInfo{
			CurrentVersion: cur,
			LatestVersion:  latest,
			HasUpdate:      CompareVersions(latest, cur) > 0,
			IsPrerelease:   parseSemVer(e.TagName).Pre != "",
			ReleaseName:    relName,
			ReleaseNotes:   e.Notes,
			ReleaseURL:     relURL,
			AssetName:      matched.Name,
			AssetSize:      matched.Size,
			DownloadURL:    matched.BrowserDownloadURL,
			SHA256:         sha,
			PublishedAt:    e.Updated,
		}, nil
	}

	topLatest := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(candidates[0].TagName), "v"), "V")
	if CompareVersions(topLatest, cur) > 0 && lastAssetErr != nil {
		return UpdateInfo{}, fmt.Errorf("发现新版本 v%s，但读取安装包列表失败: %w", topLatest, lastAssetErr)
	}
	return UpdateInfo{
		CurrentVersion: cur,
		LatestVersion:  cur,
		HasUpdate:      false,
		ReleaseURL:     ReleasesWeb,
	}, nil
}

func (m *Manager) probeDirectReleaseAsset(ctx context.Context, tagName, userAgent string) *ghAsset {
	base := strings.TrimRight(strings.TrimSpace(m.webBase), "/")
	if base == "" {
		return nil
	}
	ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(tagName), "v"), "V")
	names := make([]string, 0, 2)
	if ver != "" {
		names = append(names, fmt.Sprintf("AirPane-v%s.exe", ver))
	}
	names = append(names, TargetAsset)

	escTag := url.PathEscape(strings.TrimSpace(tagName))
	for _, name := range names {
		u := fmt.Sprintf("%s/%s/%s/releases/download/%s/%s", base, RepoOwner, RepoName, escTag, url.PathEscape(name))
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := m.metaCli.Do(req)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && (resp.ContentLength <= 0 || resp.ContentLength >= 1024*1024) {
			size := resp.ContentLength
			if size < 0 {
				size = 0
			}
			return &ghAsset{
				Name:               name,
				Size:               size,
				BrowserDownloadURL: u,
			}
		}
	}
	return nil
}

// StartApply downloads the verified binary, atomically swaps the running AirPane.exe,
// schedules a detached restart, and invokes onReadyToQuit so the old daemon exits cleanly.
func (m *Manager) StartApply(force bool, onReadyToQuit func()) error {
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return fmt.Errorf("更新正在进行中")
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.busy = true
	m.cancelApply = cancel
	extraArgs := append([]string(nil), m.relaunchArgs...)
	m.progress = ProgressState{Stage: "checking", Message: "正在获取最新版本信息..."}
	m.mu.Unlock()

	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				m.setProgress(ProgressState{Stage: "error", Error: fmt.Sprintf("更新异常: %v", rec), Message: "更新异常中止"})
			}
			cancel()
			m.mu.Lock()
			m.busy = false
			m.cancelApply = nil
			m.mu.Unlock()
		}()

		var info UpdateInfo
		var err error
		if !force {
			if cached, ok := m.recentUpdateInfo(2 * time.Minute); ok {
				info = cached
			}
		}
		if info.DownloadURL == "" {
			info, err = m.Check(ctx)
			if err != nil {
				m.setProgress(ProgressState{Stage: "error", Error: err.Error(), Message: "检查更新失败"})
				return
			}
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

		// Use PID-scoped temp and backup filenames so lingering children never block future swaps
		tmpPath := fmt.Sprintf("%s.%d.update.tmp", exePath, os.Getpid())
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

		// 35-second read stall watchdog so a hung TCP socket never wedges m.busy permanently
		stallTimer := time.AfterFunc(35*time.Second, cancel)
		defer stallTimer.Stop()

		hasher := sha256.New()
		buf := make([]byte, 128*1024)
		var downloaded int64
		var lastBytes int64
		lastTick := time.Now()
		var speed float64

		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				stallTimer.Reset(35 * time.Second)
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
				m.setProgress(ProgressState{Stage: "error", Error: rerr.Error(), Message: "下载中断或超时"})
				return
			}
		}
		stallTimer.Stop()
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

		oldPath := fmt.Sprintf("%s.%d.old", exePath, os.Getpid())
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

		// Step 4: Spawn the freshly swapped AirPane.exe with retry; roll back if launch fails so host never goes offline!
		var launchErr error
		for attempt := 0; attempt < 5; attempt++ {
			if launchErr = spawnDetachedRelaunch(exePath, os.Getpid(), extraArgs); launchErr == nil {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if launchErr != nil {
			_ = os.Rename(exePath, tmpPath)
			_ = os.Rename(oldPath, exePath)
			_ = os.Remove(tmpPath)
			m.setProgress(ProgressState{
				Stage:   "error",
				Error:   "启动新版本失败（已自动回滚到当前版本）: " + launchErr.Error(),
				Message: "启动新版本失败已回滚",
			})
			return
		}

		m.setProgress(ProgressState{
			Stage:           "restarting",
			Percent:         100,
			DownloadedBytes: downloaded,
			TotalBytes:      total,
			Message:         fmt.Sprintf("已更新至 v%s，正在自动重启 AirPane...", info.LatestVersion),
		})

		time.Sleep(350 * time.Millisecond)
		if onReadyToQuit != nil {
			onReadyToQuit()
		}
	}()
	return nil
}

func shortHex(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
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
			return fmt.Errorf("SHA-256 摘要不匹配 (got %s want %s)", shortHex(got, 12), shortHex(expectedSHA, 12))
		}
	}
	return nil
}

func buildRelaunchCommand(exePath string, oldPID int, extraArgs []string) (string, []string) {
	var args []string
	if oldPID > 0 {
		args = append(args, "--wait-pid", strconv.Itoa(oldPID))
	}
	args = append(args, extraArgs...)
	return exePath, args
}

func spawnDetachedRelaunch(exePath string, oldPID int, extraArgs []string) error {
	name, args := buildRelaunchCommand(exePath, oldPID, extraArgs)
	// Try CREATE_BREAKAWAY_FROM_JOB first so external job objects don't kill the relaunched binary;
	// fall back cleanly if breakaway is denied by parent job policy.
	const baseFlags = 0x00000200 | 0x00000008 // CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS
	const breakaway = 0x01000000              // CREATE_BREAKAWAY_FROM_JOB

	cmd := exec.Command(name, args...)
	cmd.Dir = filepath.Dir(exePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: baseFlags | breakaway}
	if err := cmd.Start(); err == nil {
		return nil
	}
	cmd2 := exec.Command(name, args...)
	cmd2.Dir = filepath.Dir(exePath)
	cmd2.SysProcAttr = &syscall.SysProcAttr{CreationFlags: baseFlags}
	return cmd2.Start()
}
