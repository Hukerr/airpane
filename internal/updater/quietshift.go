//go:build windows

package updater

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"airpane/internal/protocol"
	"airpane/internal/qsbridge"
	"airpane/internal/winapi"
)

// Set only by build.ps1. Local go run, unit tests, development builds and
// prerelease builds never silently replace themselves with a production EXE.
var releaseBuild string

func autoEnabled() bool {
	return releaseBuild == protocol.Version && releaseNumber(protocol.Version) > 0
}

type Upgrade struct {
	exe, dir, candidate string
	img                 imageSpec
	raw                 []byte
	set                 *componentSet
}

func (m *Manager) Request() error {
	if !autoEnabled() {
		return errors.New("开发版和预发布版不自动升级")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ready != nil || m.checks.Checking || m.progress.Stage == "checking" || m.progress.Stage == "downloading" || m.progress.Stage == "verifying" {
		return nil
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
	m.progress = ProgressState{Stage: "checking", Message: "正在核对签名清单"}
	return nil
}
func (m *Manager) Staged() <-chan struct{} { return m.staged }
func (m *Manager) Ready() *Upgrade {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ready
}
func (m *Manager) problem(where string, err error, to string) {
	code, httpStatus, msg := classifyFailure(err)
	m.mu.Lock()
	m.progress = ProgressState{Stage: "error", Message: msg, Error: msg}
	m.mu.Unlock()
	recordDiagnostic(where, to, code, httpStatus, "kept")
}
func classifyFailure(err error) (string, int, string) {
	var status httpFailure
	var nw net.Error
	switch {
	case errors.As(err, &status):
		return "HTTP", int(status), fmt.Sprintf("更新源暂不可用（HTTP %d）", int(status))
	case errors.Is(err, qsbridge.ErrConflict):
		return "SDK_CONFLICT", 0, "应用清单的两次核对结果不一致，已保留当前版本"
	case errors.Is(err, errSignature):
		return "SIGNATURE", 0, "更新签名无效，已保留当前版本"
	case errors.Is(err, errIdentity):
		return "IDENTITY", 0, "应用、版本或平台不匹配，已保留当前版本"
	case errors.Is(err, errIntegrity):
		return "INTEGRITY", 0, "更新文件校验失败，已保留当前版本"
	case errors.Is(err, errRejected):
		return "REJECTED", 0, "此版本未通过试运行，已隔离，等待更高版本"
	case errors.Is(err, errHealth):
		return "HEALTH", 0, "新版本未通过健康检查，已保留原版本"
	case errors.Is(err, errBusy):
		return "LOCK", 0, "更新文件被占用，请稍后重试"
	case errors.Is(err, os.ErrPermission):
		return "ACCESS", 0, "没有更新权限，请从可写目录正常启动 AirPane"
	case errors.As(err, &nw) || errors.Is(err, context.DeadlineExceeded):
		return "NETWORK", 0, "暂时无法访问更新源"
	default:
		return "DISK", 0, "无法准备更新，请检查磁盘空间和目录权限"
	}
}

func (m *Manager) Run(ctx context.Context) {
	if !autoEnabled() {
		return
	}
	c, err := trustedChannel()
	if err != nil {
		m.problem("configuration", err, "")
		return
	}
	exe, err := os.Executable()
	if err != nil {
		m.problem("configuration", err, "")
		return
	}
	m.maintenance = true
	go m.watchSDK(ctx)
	m.resumeStandby(ctx, c, exe)
	m.run(ctx, c, c.source(), exe)
}

func (m *Manager) run(ctx context.Context, c channel, src sourceFunc, exe string) {
	m.schedule(ctx, nativeClock(), func() bool {
		stage, target, err := m.stage(ctx, c, src, exe)
		if err != nil && ctx.Err() == nil {
			m.problem(stage, err, target)
		}
		return err == nil
	})
}

func (m *Manager) stage(ctx context.Context, c channel, src sourceFunc, exe string) (string, string, error) {
	m.stageMu.Lock()
	defer m.stageMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "manifest", "", err
	}
	raw, err := src(ctx, "latest.qsu", nil)
	if err != nil {
		return "manifest", "", err
	}
	img, err := c.decode(raw)
	if err != nil {
		return "manifest", "", err
	}
	if err := m.inspect(ctx, raw, img); err != nil {
		return "offer", "", err
	}
	current := releaseNumber(protocol.Version)
	target := versionName(img.serial)
	m.mu.Lock()
	deferReady := m.ready
	// A signed older response (e.g. a stale CDN) never displaces a staged update.
	if deferReady != nil && img.serial <= deferReady.img.serial {
		m.progress = waiting(deferReady.img)
		m.mu.Unlock()
		if img.serial == deferReady.img.serial && img.hash != deferReady.img.hash {
			return "manifest", target, errIntegrity
		}
		return "", "", nil
	}
	m.lastInfo = &UpdateInfo{CurrentVersion: protocol.Version, LatestVersion: target, HasUpdate: img.serial > current,
		ReleaseURL: ReleasesWeb + "/tag/v" + target, AssetName: TargetAsset, AssetSize: img.size, SHA256: img.hash}
	m.mu.Unlock()
	if img.serial == current {
		m.checkStandby(ctx, c, src, exe, raw, img)
	}
	if img.serial <= current {
		m.setProgress(ProgressState{Stage: "idle", Percent: 100, Message: "当前已是最新版本"})
		return "", "", nil
	}
	u := &Upgrade{exe: exe, dir: exe + ".quietshift", img: img, raw: raw}
	if err := winapi.CheckUpdateLocation(exe); err != nil {
		return "configuration", target, err
	}
	if err := safeDir(u.dir); err != nil {
		return "configuration", target, err
	}
	if err := u.resolveSet(ctx, c, src); err != nil {
		return "manifest", target, err
	}
	if _, err := os.Lstat(u.rejection()); err == nil {
		return "trial", target, errRejected
	} else if !os.IsNotExist(err) {
		return "trial", target, err
	}
	m.setProgress(ProgressState{Stage: "downloading", Message: "正在复用本机资源并下载更新", TotalBytes: img.size})
	candidate, err := assemble(ctx, src, exe, u.dir, img, func(count transferCount) {
		m.setProgress(ProgressState{Stage: "downloading", Percent: int(99 * count.total() / img.size), DownloadedBytes: count.Downloaded, TotalBytes: img.size,
			Message: fmt.Sprintf("校验进度 %d%% · 已复用 %.1f MB", 100*count.total()/img.size, float64(count.Reused)/(1<<20))})
	})
	if err != nil {
		return "blocks", target, err
	}
	if err := u.set.checkEmbedded(candidate); err != nil {
		_ = os.Remove(candidate)
		return "components", target, err
	}
	u.candidate = candidate
	m.mu.Lock()
	m.ready = u
	m.progress = waiting(img)
	select {
	case m.staged <- struct{}{}:
	default:
	}
	m.mu.Unlock()
	if deferReady != nil {
		os.Remove(deferReady.candidate)
	}
	return "", "", nil
}
func waiting(img imageSpec) ProgressState {
	return ProgressState{Stage: "waiting", Percent: 100, Message: "v" + versionName(img.serial) + " 已验签，远控、传输和编辑结束后自动切换"}
}
func (u *Upgrade) rejection() string {
	return filepath.Join(u.dir, "rejected-"+versionName(u.img.serial)+".json")
}
func (u *Upgrade) remember(c channel) error {
	f := filepath.Join(u.dir, "highest.qsu")
	b, err := readSmall(f, maxManifest)
	if err == nil {
		prev, e := c.decode(b)
		if e != nil {
			return e
		}
		if prev.serial > u.img.serial {
			return errRejected
		}
		if prev.serial == u.img.serial {
			if prev.hash != u.img.hash || sha(b) != sha(u.raw) {
				return errIntegrity
			}
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return commitFile(f, u.raw)
}

func (m *Manager) discard(u *Upgrade, err error) {
	m.mu.Lock()
	if m.ready == u {
		m.ready = nil
	}
	m.mu.Unlock()
	os.Remove(u.candidate)
	m.problem("activation", err, versionName(u.img.serial))
}
