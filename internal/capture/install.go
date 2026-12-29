//go:build windows

package capture

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"airpane/internal/winapi"
)

// Pin the package and its published checksum together. A moving release
// alias would make a freshly published archive fail verification.
const encoderURL = "https://www.gyan.dev/ffmpeg/builds/packages/ffmpeg-9.1-essentials_build.zip"
const encoderSHA = "b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd"

var installMu sync.Mutex

func managedEncoderPath() string {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "AirPane", "components", "ffmpeg.exe")
}

func InstallEncoder(ctx context.Context) error {
	if !installMu.TryLock() {
		return errors.New("桌面组件正在安装")
	}
	defer installMu.Unlock()
	if FindFFmpeg() != "" {
		return nil
	}
	dest := managedEncoderPath()
	if dest == "" {
		return errors.New("找不到本机应用目录")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, encoderURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Minute, Transport: winapi.NewInternetTransport()}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("桌面组件下载失败，请检查网络后重试: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("桌面组件下载失败（HTTP %d）", resp.StatusCode)
	}
	return winapi.AsOrdinary(func() error { return installArchive(resp.Body, dest, encoderSHA) })
}

func installArchive(src io.Reader, dest, digest string) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	pkg, err := os.CreateTemp(dir, "download-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(pkg.Name())
	defer pkg.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(pkg, hash), io.LimitReader(src, 200<<20))
	if err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return errors.New("桌面组件校验失败，请重新下载")
	}
	archive, err := zip.NewReader(pkg, n)
	if err != nil {
		return err
	}
	for _, entry := range archive.File {
		if path.Base(entry.Name) != "ffmpeg.exe" || !entry.Mode().IsRegular() || entry.UncompressedSize64 > 512<<20 {
			continue
		}
		input, err := entry.Open()
		if err != nil {
			return err
		}
		defer input.Close()
		out, err := os.CreateTemp(dir, "ffmpeg-*.tmp")
		if err != nil {
			return err
		}
		defer os.Remove(out.Name())
		_, copyErr := io.Copy(out, input)
		if err := out.Close(); err != nil {
			return err
		}
		if copyErr != nil {
			return copyErr
		}
		return os.Rename(out.Name(), dest)
	}
	return errors.New("下载包中缺少 ffmpeg.exe")
}
