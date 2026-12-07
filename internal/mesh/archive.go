package mesh

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	maxZipEntries        = 64
	maxZipSingleFileSize = 128 << 20 // 128 MiB per extracted file
	maxZipTotalSize      = 256 << 20 // 256 MiB total extracted size
)

type ghRelease struct {
	TagName    string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	HTMLURL    string    `json:"html_url"`
	Assets     []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"` // e.g. "sha256:27af..."
	BrowserDownloadURL string `json:"browser_download_url"`
}

// MatchWindowsAsset selects the official Windows x86_64/amd64 ZIP package from an EasyTier GitHub Release.
func MatchWindowsAsset(assets []ghAsset) *ghAsset {
	for i := range assets {
		low := strings.ToLower(strings.TrimSpace(assets[i].Name))
		if !strings.HasSuffix(low, ".zip") {
			continue
		}
		if strings.Contains(low, "easytier") && strings.Contains(low, "windows") &&
			(strings.Contains(low, "x86_64") || strings.Contains(low, "amd64") || strings.Contains(low, "x64")) &&
			!strings.Contains(low, "gui") && !strings.Contains(low, "arm") {
			return &assets[i]
		}
	}
	return nil
}

func parseSHA256Digest(digest string) string {
	d := strings.TrimSpace(strings.ToLower(digest))
	if strings.HasPrefix(d, "sha256:") {
		h := strings.TrimPrefix(d, "sha256:")
		if len(h) == 64 {
			return h
		}
	}
	return ""
}

var zipVerRe = regexp.MustCompile(`(?i)v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?`)

// SniffVersionFromFilename extracts a semver tag like "v2.6.4" from a zip filename if present.
func SniffVersionFromFilename(path string) string {
	base := filepath.Base(strings.TrimSpace(path))
	if m := zipVerRe.FindString(base); m != "" {
		return "v" + strings.TrimPrefix(strings.TrimPrefix(m, "v"), "V")
	}
	return ""
}

func hasPEMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [2]byte
	n, err := io.ReadFull(f, hdr[:])
	return err == nil && n == 2 && hdr[0] == 'M' && hdr[1] == 'Z'
}

// ExtractEasyTierZip safely extracts an official EasyTier Windows x86_64 archive into destDir.
// It blocks Zip-Slip traversal, symlinks, and zip bombs, flattens a single top-level folder,
// verifies both easytier-core.exe and easytier-cli.exe are valid Windows PE executables,
// and swaps the staging directory into destDir atomically.
func ExtractEasyTierZip(zipPath, destDir, versionHint string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("无法打开 zip 压缩包: %w", err)
	}
	defer zr.Close()

	if len(zr.File) == 0 {
		return "", fmt.Errorf("压缩包为空")
	}
	if len(zr.File) > maxZipEntries {
		return "", fmt.Errorf("压缩包内文件过多（%d 个），请确认这是 EasyTier 官方 Windows 压缩包", len(zr.File))
	}

	// Detect optional single top-level wrapper folder (e.g. "easytier-windows-x86_64/").
	commonPrefix := ""
	hasFile := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := strings.ReplaceAll(f.Name, "\\", "/")
		clean = strings.TrimPrefix(clean, "./")
		slash := strings.IndexByte(clean, '/')
		if slash <= 0 {
			commonPrefix = ""
			hasFile = true
			break
		}
		top := clean[:slash+1]
		if !hasFile {
			commonPrefix = top
			hasFile = true
		} else if commonPrefix != top {
			commonPrefix = ""
			break
		}
	}
	if !hasFile {
		return "", fmt.Errorf("压缩包内未找到可执行文件")
	}

	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("创建安装目录失败: %w", err)
	}
	stagingDir := fmt.Sprintf("%s.staging.%d", destDir, time.Now().UnixNano())
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return "", fmt.Errorf("创建临时解压目录失败: %w", err)
	}
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	var totalWritten int64
	absStage, err := filepath.Abs(stagingDir)
	if err != nil {
		return "", err
	}
	stagePrefix := absStage + string(os.PathSeparator)

	for _, f := range zr.File {
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return "", fmt.Errorf("压缩包包含不安全的符号链接: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		rel := strings.ReplaceAll(f.Name, "\\", "/")
		rel = strings.TrimPrefix(rel, "./")
		if commonPrefix != "" && strings.HasPrefix(rel, commonPrefix) {
			rel = strings.TrimPrefix(rel, commonPrefix)
		}
		rel = strings.TrimSpace(rel)
		if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
			return "", fmt.Errorf("压缩包内包含非法路径: %s", f.Name)
		}
		cleanedRel := filepath.Clean(filepath.FromSlash(rel))
		if cleanedRel == "." || cleanedRel == ".." || strings.HasPrefix(cleanedRel, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("压缩包内包含越界路径: %s", f.Name)
		}
		// Only extract expected EasyTier binary/driver/license/text files
		ext := strings.ToLower(filepath.Ext(cleanedRel))
		baseLow := strings.ToLower(filepath.Base(cleanedRel))
		allowed := ext == ".exe" || ext == ".dll" || ext == ".sys" || ext == ".cat" || ext == ".inf" ||
			ext == ".txt" || ext == ".md" || strings.HasPrefix(baseLow, "license")
		if !allowed {
			continue
		}

		dstPath := filepath.Join(absStage, cleanedRel)
		if !strings.HasPrefix(dstPath, stagePrefix) {
			return "", fmt.Errorf("压缩包路径越界校验失败: %s", f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return "", err
		}

		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("读取压缩包文件 %s 失败: %w", f.Name, err)
		}
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			_ = rc.Close()
			return "", err
		}
		n, cpErr := io.Copy(out, io.LimitReader(rc, maxZipSingleFileSize+1))
		closeErr := out.Close()
		_ = rc.Close()
		if cpErr != nil {
			return "", fmt.Errorf("解压文件 %s 失败: %w", f.Name, cpErr)
		}
		if closeErr != nil {
			return "", closeErr
		}
		if n > maxZipSingleFileSize {
			return "", fmt.Errorf("压缩包内文件 %s 体积异常过大", f.Name)
		}
		totalWritten += n
		if totalWritten > maxZipTotalSize {
			return "", fmt.Errorf("压缩包解压总大小超出安全上限")
		}
	}

	coreExe := filepath.Join(absStage, "easytier-core.exe")
	cliExe := filepath.Join(absStage, "easytier-cli.exe")
	if !hasPEMagic(coreExe) || !hasPEMagic(cliExe) {
		return "", fmt.Errorf("未在压缩包中找到 easytier-core.exe / easytier-cli.exe，请选择 EasyTier 官方 Windows x86_64 压缩包")
	}

	ver := strings.TrimSpace(versionHint)
	if ver == "" {
		ver = SniffVersionFromFilename(zipPath)
	}
	if ver != "" {
		_ = os.WriteFile(filepath.Join(absStage, "version.txt"), []byte(ver+"\n"), 0o644)
	}

	backupDir := fmt.Sprintf("%s.old.%d", destDir, time.Now().UnixNano())
	hadOld := false
	if _, err := os.Stat(destDir); err == nil {
		hadOld = true
		var renameErr error
		for i := 0; i < 12; i++ {
			if renameErr = os.Rename(destDir, backupDir); renameErr == nil {
				break
			}
			time.Sleep(180 * time.Millisecond)
		}
		if renameErr != nil {
			return "", fmt.Errorf("旧版 EasyTier 文件正被占用，请先停止组网后再试: %w", renameErr)
		}
	}

	if err := os.Rename(absStage, destDir); err != nil {
		if hadOld {
			_ = os.Rename(backupDir, destDir)
		}
		return "", fmt.Errorf("写入 EasyTier 安装目录失败: %w", err)
	}
	cleanupStaging = false
	if hadOld {
		for i := 0; i < 6; i++ {
			if os.RemoveAll(backupDir) == nil {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	return ver, nil
}
